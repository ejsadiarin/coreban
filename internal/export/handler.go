package export

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ejsadiarin/coreban/internal/auth"
	"github.com/ejsadiarin/coreban/internal/helper"
)

// MaxImportBytes caps an import body (coregateway ADR-0008).
const MaxImportBytes = 25 << 20

type Handler struct {
	Store *Store
}

// Mount serves GET /export and POST /import[?dry_run=true].
func (h *Handler) Mount(r chi.Router) {
	r.Get("/export", h.export)
	r.Post("/import", h.importPart)
}

// export is the kanban part, for the owner or a targeted read.
func (h *Handler) export(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.ResolveTargetUser(w, r)
	if !ok {
		return
	}
	part, err := h.Store.Export(r.Context(), owner)
	if err != nil {
		slog.Error("export: failed", "error", err, "owner", owner)
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "couldn't export your kanban data")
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
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxImportBytes))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			helper.RespondErrorJSON(w, http.StatusRequestEntityTooLarge, "import file is larger than 25 MB")
			return
		}
		helper.RespondErrorJSON(w, http.StatusBadRequest, "invalid request body")
		return
	}
	data, version, err := ReadPart(raw)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := h.Store.Import(r.Context(), owner, data, version, r.URL.Query().Get("dry_run") == "true")
	if err != nil {
		slog.Error("import: failed", "error", err, "owner", owner)
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "couldn't import your kanban data")
		return
	}
	status := http.StatusOK
	if res.Status == StatusFailed {
		status = http.StatusUnprocessableEntity
	}
	helper.RespondJSON(w, status, res)
}
