package export

import (
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ejsadiarin/coreban/internal/attachment"
	"github.com/ejsadiarin/coreban/internal/auth"
	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/helper"
)

// MaxImportBytes caps an import's part, alone or as the multipart "part"
// field (coregateway ADR-0008). The files after it are held to the owner's
// attachment quota instead.
const MaxImportBytes = 25 << 20

type Handler struct {
	Store *Store
	// Quota is how many attachment bytes one owner may store (0: none);
	// admins have none.
	Quota int64
}

// Mount serves GET /export, GET /export/missing,
// GET /export/media/{id}[?poster=true] and POST /import[?dry_run=true].
func (h *Handler) Mount(r chi.Router) {
	r.Get("/export", h.export)
	r.Get("/export/missing", h.missing)
	r.Get("/export/media/{id}", h.media)
	r.Post("/import", h.importPart)
}

// missing lists the owner's attachments whose file, or poster, isn't in
// storage at its size: what a full export will leave out. A zip downloads
// outside the page that asked for it, so the page asks this to say so.
func (h *Handler) missing(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Has("user_id") {
		helper.RespondErrorJSON(w, http.StatusForbidden, "an export of another user leaves out their attachments")
		return
	}
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	if h.Store.Bucket == nil {
		helper.RespondErrorJSON(w, http.StatusServiceUnavailable, attachment.ErrNoBucket.Error())
		return
	}
	missing, err := h.Store.MissingFiles(r.Context(), owner)
	if err != nil {
		slog.Error("export.missing: failed", "error", err, "owner", owner)
		helper.RespondServerError(w, err, "couldn't check your files")
		return
	}
	helper.RespondJSON(w, http.StatusOK, map[string]any{"missing": missing})
}

// media streams one of the owner's posted attachment files (or its video's
// poster) for a full export. An admin's targeted read never gets files, as
// in the Feed.
func (h *Handler) media(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Has("user_id") {
		helper.RespondErrorJSON(w, http.StatusForbidden, "an export of another user leaves out their attachments")
		return
	}
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "invalid attachment id")
		return
	}
	if h.Store.Bucket == nil {
		helper.RespondErrorJSON(w, http.StatusServiceUnavailable, attachment.ErrNoBucket.Error())
		return
	}
	a, err := dbgen.New(h.Store.Pool).PartAttachment(r.Context(), dbgen.PartAttachmentParams{ID: id, OwnerID: owner})
	if errors.Is(err, pgx.ErrNoRows) {
		helper.RespondErrorJSON(w, http.StatusNotFound, "attachment not found")
		return
	}
	if err != nil {
		slog.Error("export.media: lookup failed", "error", err, "owner", owner)
		helper.RespondServerError(w, err, "couldn't read this file")
		return
	}
	key := attachment.Key(owner, a.ID)
	if r.URL.Query().Get("poster") == "true" {
		if !a.PosterBytes.Valid {
			helper.RespondErrorJSON(w, http.StatusNotFound, "this attachment has no poster")
			return
		}
		key = attachment.PosterKey(owner, a.ID)
	}
	body, size, contentType, ok, err := h.Store.Bucket.Open(r.Context(), key)
	if err != nil {
		slog.Error("export.media: open failed", "error", err, "key", key)
		helper.RespondServerError(w, err, "couldn't read this file")
		return
	}
	if !ok {
		helper.RespondErrorJSON(w, http.StatusNotFound, "this file isn't in storage")
		return
	}
	defer body.Close()
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	if _, err := io.Copy(w, body); err != nil {
		slog.Warn("export.media: copy stopped", "error", err, "key", key)
	}
}

// export is the kanban part, for the owner or a targeted read. With
// ?secrets=true, which the gateway sends only for an export it encrypts,
// it carries the owner's calendar feeds and their secret addresses; never
// on a targeted read.
func (h *Handler) export(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.ResolveTargetUser(w, r)
	if !ok {
		return
	}
	secrets := r.URL.Query().Get("secrets") == "true"
	if secrets {
		if caller, _ := auth.UserIDFromContext(r.Context()); caller != owner {
			helper.RespondErrorJSON(w, http.StatusForbidden, "an export of another user never carries their calendars' addresses")
			return
		}
	}
	part, err := h.Store.Export(r.Context(), owner, secrets)
	if err != nil {
		slog.Error("export: failed", "error", err, "owner", owner)
		helper.RespondServerError(w, err, "couldn't export your kanban data")
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="`+fileName(r, h.Store.now())+`"`)
	helper.RespondJSON(w, http.StatusOK, part)
}

// fileName dates the file in the zone the token carries, UTC without one.
func fileName(r *http.Request, now time.Time) string {
	loc := time.UTC
	if tz, _, ok := auth.TimezoneFromContext(r.Context()); ok {
		if l, err := time.LoadLocation(tz); err == nil {
			loc = l
		}
	}
	return "coregateway-" + PartName + "-" + now.In(loc).Format(time.DateOnly) + ".json"
}

// importPart loads a kanban part into the caller's own data. A file it
// can't read is a 400; a file it refuses is a 422 carrying the failed
// result. The demo guest can't import.
func (h *Handler) importPart(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	if auth.HasScope(r.Context(), "guest") {
		helper.RespondErrorJSON(w, http.StatusForbidden, "the demo account can't import")
		return
	}
	opts := ImportOptions{Quota: h.Quota}
	if auth.HasScope(r.Context(), "admin") {
		opts.Quota, opts.Admin = 0, true
	}
	var raw []byte
	var err error
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt == "multipart/form-data" {
		raw, opts.Files, err = readMultipart(r)
	} else {
		raw, err = io.ReadAll(http.MaxBytesReader(w, r.Body, MaxImportBytes))
	}
	if err != nil {
		var tooBig *http.MaxBytesError
		var bad badRequest
		switch {
		case errors.As(err, &tooBig):
			helper.RespondErrorJSON(w, http.StatusRequestEntityTooLarge, "import file is larger than 25 MB")
		case errors.As(err, &bad):
			helper.RespondErrorJSON(w, http.StatusBadRequest, bad.Error())
		default:
			slog.Error("import: reading the request failed", "error", err, "owner", owner)
			helper.RespondErrorJSON(w, http.StatusBadRequest, "invalid request body")
		}
		return
	}
	data, version, err := ReadPart(raw)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := h.Store.Import(r.Context(), owner, data, version, r.URL.Query().Get("dry_run") == "true", opts)
	var bad badRequest
	var stream *StreamError
	switch {
	case errors.Is(err, ErrTooLarge):
		helper.RespondErrorJSON(w, http.StatusRequestEntityTooLarge, err.Error())
		return
	case errors.As(err, &bad):
		helper.RespondErrorJSON(w, http.StatusBadRequest, bad.Error())
		return
	case errors.As(err, &stream):
		slog.Warn("import: the request broke off", "error", err, "owner", owner)
		helper.RespondErrorJSON(w, http.StatusBadRequest, "the import's files couldn't be read")
		return
	case err != nil:
		slog.Error("import: failed", "error", err, "owner", owner)
		helper.RespondServerError(w, err, "couldn't import your kanban data")
		return
	}
	status := http.StatusOK
	if res.Status == StatusFailed {
		status = http.StatusUnprocessableEntity
	}
	helper.RespondJSON(w, status, res)
}
