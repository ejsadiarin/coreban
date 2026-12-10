package vault

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ejsadiarin/coreban/internal/auth"
	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/helper"
)

// Handler serves the vault's setting: whether the caller's pages are
// mirrored to it. Only admins may (coreban#60), and only one account at
// a time; the setting is kept on the server, not the device.
type Handler struct {
	Pool *pgxpool.Pool
	Now  func() time.Time
}

// Mount wires the routes under /vault.
func (h *Handler) Mount(r chi.Router) {
	r.Get("/", h.status)
	r.Put("/", h.set)
	r.Get("/free-name", h.freeName)
}

// workerGone is how long after it last marked the vault a worker counts
// as not running: it marks it every minute while it runs.
const workerGone = 3 * time.Minute

// Status is the vault as Settings shows it to an admin.
type Status struct {
	// Mirroring is whether the caller's pages are mirrored.
	Mirroring bool `json:"mirroring"`
	// HeldElsewhere is whether another account's are: one at a time.
	HeldElsewhere bool `json:"held_elsewhere"`
	// WorkerRunning is whether the coreban-vault-worker was seen lately.
	WorkerRunning bool       `json:"worker_running"`
	WorkerSeenAt  *time.Time `json:"worker_seen_at"`
	// Pages is how many of the caller's pages have a file, while mirroring.
	Pages int32 `json:"pages"`
	// LastError is the worker's latest problem with the caller's vault.
	LastError   *string    `json:"last_error"`
	LastErrorAt *time.Time `json:"last_error_at"`
}

// admin answers the caller, or 403 for anyone who isn't an admin.
func admin(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return uuid.Nil, false
	}
	if !auth.HasScope(r.Context(), "admin") {
		helper.RespondErrorJSON(w, http.StatusForbidden, "only an admin can mirror pages to the vault")
		return uuid.Nil, false
	}
	return owner, true
}

func (h *Handler) status(w http.ResponseWriter, r *http.Request) {
	owner, ok := admin(w, r)
	if !ok {
		return
	}
	s, err := h.read(r, owner)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to read the vault")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	helper.RespondJSON(w, http.StatusOK, s)
}

func (h *Handler) read(r *http.Request, owner uuid.UUID) (Status, error) {
	q := dbgen.New(h.Pool)
	v, err := q.GetVault(r.Context())
	if err != nil {
		return Status{}, err
	}
	now := time.Now
	if h.Now != nil {
		now = h.Now
	}
	var s Status
	if v.WorkerSeenAt.Valid {
		at := v.WorkerSeenAt.Time
		s.WorkerSeenAt = &at
		s.WorkerRunning = now().Sub(at) < workerGone
	}
	if !v.OwnerID.Valid {
		return s, nil
	}
	if uuid.UUID(v.OwnerID.Bytes) != owner {
		s.HeldElsewhere = true
		return s, nil
	}
	s.Mirroring = true
	if v.LastError.Valid {
		s.LastError = &v.LastError.String
		at := v.LastErrorAt.Time
		s.LastErrorAt = &at
	}
	s.Pages, err = q.CountVaultPages(r.Context(), owner)
	return s, err
}

// set turns mirroring on, for an admin, or off. Anyone may turn their own
// off: the gateway does it for an account that stops being an admin, or is
// deleted, so the vault never keeps mirroring for them.
func (h *Handler) set(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	var req struct {
		Mirror *bool `json:"mirror"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Mirror == nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "mirror must be true or false")
		return
	}
	if *req.Mirror && !auth.HasScope(r.Context(), "admin") {
		helper.RespondErrorJSON(w, http.StatusForbidden, "only an admin can mirror pages to the vault")
		return
	}
	err := pgx.BeginFunc(r.Context(), h.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		if !*req.Mirror {
			_, err := q.ReleaseVault(r.Context(), pgtype.UUID{Bytes: owner, Valid: true})
			return err
		}
		n, err := q.ClaimVault(r.Context(), owner)
		if err != nil {
			return err
		}
		if n == 0 {
			return errHeld
		}
		// The files another account left stay on disk; the vault keeps
		// only the new holder's.
		return q.ForgetOtherVaultOwners(r.Context(), owner)
	})
	if errors.Is(err, errHeld) {
		helper.RespondErrorJSON(w, http.StatusConflict, "another account mirrors its pages to the vault; it must turn it off first")
		return
	}
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to change the vault")
		return
	}
	if !auth.HasScope(r.Context(), "admin") {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s, err := h.read(r, owner)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to read the vault")
		return
	}
	helper.RespondJSON(w, http.StatusOK, s)
}

var errHeld = errors.New("the vault is held by another account")

// freeName answers the first of name, "name 2", "name 3", … that nothing
// in the vault's attachments folder holds yet, case aside: none of the
// caller's attachments, reserved or attached, and no file the vault keeps
// there. The worker numbers a clash the same way, so a page's text can
// link an attachment by the name it gets on disk (coreban#64).
func (h *Handler) freeName(w http.ResponseWriter, r *http.Request) {
	owner, ok := admin(w, r)
	if !ok {
		return
	}
	name := r.URL.Query().Get("name")
	if strings.TrimSpace(name) == "" || len(name) > 255 || strings.ContainsAny(name, `/\`) || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "name must be a file name, without slashes")
		return
	}
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	names, err := dbgen.New(h.Pool).AttachmentNamesFrom(r.Context(), dbgen.AttachmentNamesFromParams{Owner: owner, Prefix: base})
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to read the vault's names")
		return
	}
	taken := make(map[string]bool, len(names))
	for _, n := range names {
		taken[n] = true
	}
	free := name
	for i := 2; taken[strings.ToLower(free)]; i++ {
		free = fmt.Sprintf("%s %d%s", base, i, ext)
	}
	w.Header().Set("Cache-Control", "no-store")
	helper.RespondJSON(w, http.StatusOK, map[string]string{"name": free})
}
