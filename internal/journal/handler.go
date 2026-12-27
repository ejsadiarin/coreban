package journal

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ejsadiarin/coreban/internal/auth"
	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/helper"
)

// Handler serves the journal (coregateway#177) to the one admin who holds
// it, and its setting to every admin.
type Handler struct {
	Pool   *pgxpool.Pool
	Folder *Folder
}

// Mount wires the routes under /journal.
func (h *Handler) Mount(r chi.Router) {
	r.Get("/", h.status)
	r.Put("/", h.set)
	r.Group(func(r chi.Router) {
		r.Use(h.holderOnly)
		r.Get("/entries", h.list)
		r.Get("/entries/{name}", h.read)
		r.Put("/entries/{name}", h.write)
		r.Put("/entries/{name}/name", h.rename)
		r.Delete("/entries/{name}", h.trash)
		r.Get("/assets/{file}", h.asset)
		r.Post("/assets", h.upload)
	})
}

// Status is the journal as Settings shows it to an admin.
type Status struct {
	// On is whether the caller holds the journal.
	On bool `json:"on"`
	// HeldElsewhere is whether another account does: one at a time.
	HeldElsewhere bool `json:"held_elsewhere"`
	// Available is whether the journal's folder is there to read.
	Available bool `json:"available"`
	// Entries is how many entries the folder holds, while On.
	Entries int `json:"entries"`
}

const (
	msgAdmin         = "only an admin can keep the journal"
	msgAssetTooLarge = "an attachment may be at most 100 MB"
)

// noTable reports a database without the journal's table: migration
// 00039 isn't applied yet.
func noTable(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "42P01"
}

func (h *Handler) failed(w http.ResponseWriter, err error, what string) {
	if noTable(err) {
		helper.RespondErrorJSON(w, http.StatusServiceUnavailable, "the journal needs its database migration (00039_journal)")
		return
	}
	slog.Error("journal: "+what, "error", err)
	helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to "+what)
}

// caller is the account the request is from, never one acted as: the
// journal is only ever its holder's own.
func caller(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	if _, actAs := auth.ActAsFromContext(r.Context()); actAs {
		helper.RespondErrorJSON(w, http.StatusForbidden, "the journal is only its holder's")
		return uuid.Nil, false
	}
	return helper.GetUserID(w, r)
}

func (h *Handler) owner(r *http.Request) (uuid.UUID, bool, error) {
	o, err := dbgen.New(h.Pool).GetJournalOwner(r.Context())
	if err != nil || !o.Valid {
		return uuid.Nil, false, err
	}
	return uuid.UUID(o.Bytes), true, nil
}

func (h *Handler) status(w http.ResponseWriter, r *http.Request) {
	me, ok := caller(w, r)
	if !ok {
		return
	}
	if !auth.HasScope(r.Context(), "admin") {
		helper.RespondErrorJSON(w, http.StatusForbidden, msgAdmin)
		return
	}
	s, err := h.statusOf(r, me)
	if err != nil {
		h.failed(w, err, "read the journal")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	helper.RespondJSON(w, http.StatusOK, s)
}

func (h *Handler) statusOf(r *http.Request, me uuid.UUID) (Status, error) {
	s := Status{Available: h.Folder.Available()}
	o, held, err := h.owner(r)
	if err != nil || !held {
		return s, err
	}
	if o != me {
		s.HeldElsewhere = true
		return s, nil
	}
	s.On = true
	if s.Available {
		s.Entries, _ = h.Folder.Count()
	}
	return s, nil
}

// set turns the journal on, for an admin, or off. Anyone may turn their
// own off: the gateway does it before an account stops being an admin, or
// is deleted, so the journal is never left with an account that may not.
func (h *Handler) set(w http.ResponseWriter, r *http.Request) {
	me, ok := caller(w, r)
	if !ok {
		return
	}
	var req struct {
		On *bool `json:"on"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.On == nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "on must be true or false")
		return
	}
	admin := auth.HasScope(r.Context(), "admin")
	if *req.On && !admin {
		helper.RespondErrorJSON(w, http.StatusForbidden, msgAdmin)
		return
	}
	q := dbgen.New(h.Pool)
	if *req.On {
		n, err := q.ClaimJournal(r.Context(), me)
		if err != nil {
			h.failed(w, err, "change the journal")
			return
		}
		if n == 0 {
			helper.RespondErrorJSON(w, http.StatusConflict, "another account keeps the journal; it must turn it off first")
			return
		}
	} else if _, err := q.ReleaseJournal(r.Context(), pgtype.UUID{Bytes: me, Valid: true}); err != nil && !noTable(err) {
		// Without its table nobody holds the journal: off is already so.
		h.failed(w, err, "change the journal")
		return
	}
	if !admin {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s, err := h.statusOf(r, me)
	if err != nil {
		h.failed(w, err, "read the journal")
		return
	}
	helper.RespondJSON(w, http.StatusOK, s)
}

// holderOnly lets through only the admin who holds the journal, and only
// while its folder is there.
func (h *Handler) holderOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		me, ok := caller(w, r)
		if !ok {
			return
		}
		if !auth.HasScope(r.Context(), "admin") {
			helper.RespondErrorJSON(w, http.StatusForbidden, msgAdmin)
			return
		}
		o, held, err := h.owner(r)
		if err != nil {
			h.failed(w, err, "read the journal")
			return
		}
		if !held || o != me {
			helper.RespondErrorJSON(w, http.StatusForbidden, "turn the journal on in Settings to read it")
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		next.ServeHTTP(w, r)
	})
}

// param is a path parameter, decoded: chi routes on the raw path when the
// request's path holds escapes Go wouldn't write itself.
func param(r *http.Request, key string) string {
	v := chi.URLParam(r, key)
	if r.URL.RawPath != "" {
		if d, err := url.PathUnescape(v); err == nil {
			return d
		}
	}
	return v
}

func (h *Handler) refuse(w http.ResponseWriter, err error, what string) {
	switch {
	case errors.Is(err, ErrUnavailable):
		helper.RespondErrorJSON(w, http.StatusServiceUnavailable, "the journal's folder isn't there; check that it is mounted")
	case errors.Is(err, ErrBadName):
		helper.RespondErrorJSON(w, http.StatusBadRequest, "that isn't a name an entry can have: no slashes or any of : * ? \" < > | # ^ [ ]")
	case errors.Is(err, ErrNotFound):
		helper.RespondErrorJSON(w, http.StatusNotFound, "this entry isn't in the journal any more: it was renamed or deleted in the folder")
	case errors.Is(err, ErrExists):
		helper.RespondErrorJSON(w, http.StatusConflict, "an entry by that name is already in the journal")
	case errors.Is(err, ErrTooLarge):
		helper.RespondErrorJSON(w, http.StatusRequestEntityTooLarge, "too large for the journal")
	default:
		slog.Error("journal: "+what, "error", err)
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to "+what)
	}
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	entries, err := h.Folder.List(strings.Fields(r.URL.Query().Get("q")))
	if err != nil {
		h.refuse(w, err, "read the journal")
		return
	}
	helper.RespondJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (h *Handler) read(w http.ResponseWriter, r *http.Request) {
	full, err := h.Folder.Read(param(r, "name"))
	if err != nil {
		h.refuse(w, err, "read the entry")
		return
	}
	helper.RespondJSON(w, http.StatusOK, full)
}

func (h *Handler) write(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Text *string `json:"text"`
		// Base is the text the edit started from; absent or null makes a
		// new entry.
		Base *string `json:"base"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 3*MaxEntryBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Text == nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "text is required")
		return
	}
	done, err := h.Folder.Write(r.Context(), param(r, "name"), *req.Text, req.Base)
	if err != nil {
		h.refuse(w, err, "write the entry")
		return
	}
	status := http.StatusOK
	if done.Created {
		status = http.StatusCreated
	}
	helper.RespondJSON(w, status, done)
}

// trash deletes an entry: its file moves to the folder's .trash.
func (h *Handler) trash(w http.ResponseWriter, r *http.Request) {
	if err := h.Folder.Trash(r.Context(), param(r, "name")); err != nil {
		h.refuse(w, err, "delete the entry")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) rename(w http.ResponseWriter, r *http.Request) {
	var req struct {
		To string `json:"to"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "to is required")
		return
	}
	full, err := h.Folder.Rename(r.Context(), param(r, "name"), strings.TrimSpace(req.To))
	if err != nil {
		h.refuse(w, err, "rename the entry")
		return
	}
	helper.RespondJSON(w, http.StatusOK, full)
}

// asset serves a file from the assets folder. The holder's browser may
// keep it for a day; nothing in between may.
func (h *Handler) asset(w http.ResponseWriter, r *http.Request) {
	name := param(r, "file")
	fh, info, err := h.Folder.OpenAsset(name)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		h.refuse(w, err, "read the attachment")
		return
	}
	defer fh.Close()
	ct := ContentType(name)
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	if !strings.HasPrefix(ct, "image/") && !strings.HasPrefix(ct, "video/") {
		w.Header().Set("Content-Disposition", "attachment")
	}
	http.ServeContent(w, r, "", info.ModTime(), fh)
}

// upload saves the request's body as an attachment of ?entry=, with the
// extension ?ext=, and answers the name it was saved as.
func (h *Handler) upload(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ext := q.Get("ext")
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	zone := time.UTC
	if tz, _, ok := auth.TimezoneFromContext(r.Context()); ok {
		if loc, err := time.LoadLocation(tz); err == nil {
			zone = loc
		}
	}
	if r.ContentLength > MaxAssetBytes {
		helper.RespondErrorJSON(w, http.StatusRequestEntityTooLarge, msgAssetTooLarge)
		return
	}
	name, err := h.Folder.AddAsset(r.Context(), q.Get("entry"), ext, zone, r.Body)
	if errors.Is(err, ErrBadName) {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "the journal takes images, videos and PDFs, for an entry by its name")
		return
	}
	if errors.Is(err, ErrTooLarge) {
		helper.RespondErrorJSON(w, http.StatusRequestEntityTooLarge, msgAssetTooLarge)
		return
	}
	if errors.Is(err, syscall.ENOSPC) {
		helper.RespondErrorJSON(w, http.StatusInsufficientStorage, "the journal's disk is full")
		return
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "the upload was cut short")
		return
	}
	if err != nil {
		h.refuse(w, err, "save the attachment")
		return
	}
	helper.RespondJSON(w, http.StatusCreated, map[string]string{"name": name})
}
