package board

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/helper"
	"github.com/ejsadiarin/coreban/internal/offline"
	"github.com/ejsadiarin/coreban/internal/settings"
)

// Handler serves the boards API. Reads resolve the owner through a
// targeted read (act_as); writes always bind to the caller.
type Handler struct {
	Store *Store
	// Settings gives each owner's timezone, which card dues are read and
	// shown in.
	Settings *settings.Store
}

// zoned is a response holding times to show in the owner's timezone.
type zoned[T any] interface {
	inZone(loc *time.Location) T
}

// respondZoned writes v with its times in the owner's timezone.
func respondZoned[T zoned[T]](h *Handler, w http.ResponseWriter, r *http.Request, owner uuid.UUID, status int, v T) {
	loc, err := h.Settings.Zone(r.Context(), owner)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to load your timezone")
		return
	}
	helper.RespondJSON(w, status, v.inZone(loc))
}

// currentWeek is the week holding now in the owner's timezone, and that
// zone. It writes 500 when the zone can't be read.
func (h *Handler) currentWeek(w http.ResponseWriter, r *http.Request, owner uuid.UUID) (time.Time, *time.Location, bool) {
	loc, err := h.Settings.Zone(r.Context(), owner)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to load your timezone")
		return time.Time{}, nil, false
	}
	return weekOf(time.Now(), loc), loc, true
}

// Mount registers the boards routes on r.
func (h *Handler) Mount(r chi.Router) {
	r.Get("/", h.list)
	r.Post("/", h.create)
	r.Get("/{id}", h.get)
	r.Patch("/{id}", h.edit)
	r.Delete("/{id}", h.remove)
	r.Route("/{id}/cards", h.mountCards)
	r.Route("/{id}/columns", h.mountColumns)
	r.Route("/{id}/labels", h.mountLabels)
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.ResolveTargetUser(w, r)
	if !ok {
		return
	}
	boards, err := h.Store.List(r.Context(), owner)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to list boards")
		return
	}
	helper.RespondJSON(w, http.StatusOK, boards)
}

// offlineWrite is what any create or edit may carry for the web's Outbox
// queue (ADR-0007): the id the web picked for a new record, and when the
// device made the write (RFC 3339, capped at now; absent is now).
type offlineWrite struct {
	ID       *string `json:"id"`
	EditedAt *string `json:"edited_at"`
}

// editedAt reads the write's edit time, writing 400 for a malformed one.
func (o offlineWrite) editedAt(w http.ResponseWriter) (time.Time, bool) {
	at, err := offline.Time("edited_at", o.EditedAt, time.Now())
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return time.Time{}, false
	}
	return at, true
}

// create reads a create's id and edit time, writing 400 for a malformed
// one.
func (o offlineWrite) create(w http.ResponseWriter) (New, bool) {
	id, given, err := offline.ParseID(o.ID)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return New{}, false
	}
	at, ok := o.editedAt(w)
	return New{ID: id, IDGiven: given, EditedAt: at}, ok
}

// createdStatus is 201 for a record just created, 200 for one a resend
// found already there.
func createdStatus(created bool) int {
	if created {
		return http.StatusCreated
	}
	return http.StatusOK
}

type nameRequest struct {
	offlineWrite
	Name string `json:"name"`
}

// decodeName reads {"name": …} and writes 400 unless it holds a non-blank
// name.
func decodeName(w http.ResponseWriter, r *http.Request) (nameRequest, bool) {
	var req nameRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxBoardRequestBody)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "invalid request body")
		return req, false
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "name is required")
		return req, false
	}
	return req, true
}

type createBoardRequest struct {
	offlineWrite
	Name string `json:"name"`
	// ColumnIDs are the web's picks for the default columns, in Todo,
	// Doing, Done order (coreban#43). Absent, coreban picks them.
	ColumnIDs []string `json:"column_ids"`
}

// decodeCreateBoard reads {"name": …} and optional column_ids, writing 400
// for an invalid one.
func decodeCreateBoard(w http.ResponseWriter, r *http.Request) (createBoardRequest, bool) {
	var req createBoardRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxBoardRequestBody)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "invalid request body")
		return req, false
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "name is required")
		return req, false
	}
	return req, true
}

// parseColumnIDs reads a board create's optional default-column ids.
func parseColumnIDs(w http.ResponseWriter, raw []string) ([]uuid.UUID, bool) {
	if raw == nil {
		return nil, true
	}
	if len(raw) != len(defaultColumns) {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "column_ids must have one id per default column")
		return nil, false
	}
	out := make([]uuid.UUID, len(raw))
	seen := make(map[uuid.UUID]bool, len(raw))
	for i, s := range raw {
		id, err := uuid.Parse(strings.TrimSpace(s))
		if err != nil || id == uuid.Nil {
			helper.RespondErrorJSON(w, http.StatusBadRequest, "column_ids must be non-nil UUIDs")
			return nil, false
		}
		if seen[id] {
			helper.RespondErrorJSON(w, http.StatusBadRequest, "column_ids must be different ids")
			return nil, false
		}
		seen[id] = true
		out[i] = id
	}
	return out, true
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	req, ok := decodeCreateBoard(w, r)
	if !ok {
		return
	}
	columnIDs, ok := parseColumnIDs(w, req.ColumnIDs)
	if !ok {
		return
	}
	n, ok := req.create(w)
	if !ok {
		return
	}
	week, _, ok := h.currentWeek(w, r, owner)
	if !ok {
		return
	}
	b, created, err := h.Store.Create(r.Context(), owner, n, req.Name, columnIDs, week)
	if !respondStoreError(w, err, "failed to create board") {
		respondZoned(h, w, r, owner, createdStatus(created), b)
	}
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.ResolveTargetUser(w, r)
	if !ok {
		return
	}
	id, ok := boardID(w, r)
	if !ok {
		return
	}
	week, _, ok := h.currentWeek(w, r, owner)
	if !ok {
		return
	}
	if raw := r.URL.Query().Get("week"); raw != "" {
		var err error
		if week, err = parseWeek(raw); err != nil {
			helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	b, err := h.Store.Get(r.Context(), owner, id, week)
	if !respondStoreError(w, err, "failed to fetch board") {
		respondZoned(h, w, r, owner, http.StatusOK, b)
	}
}

// editBoardRequest is a partial edit: absent fields are left unchanged.
type editBoardRequest struct {
	offlineWrite
	Name    *string  `json:"name"`
	Cadence *Cadence `json:"cadence"`
}

func (h *Handler) edit(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	id, ok := boardID(w, r)
	if !ok {
		return
	}
	var req editBoardRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if req.Name == nil && req.Cadence == nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "name or cadence is required")
		return
	}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" {
			helper.RespondErrorJSON(w, http.StatusBadRequest, "name is required")
			return
		}
		req.Name = &name
	}
	if req.Cadence != nil && !req.Cadence.Valid() {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "cadence must be continuous or weekly")
		return
	}
	at, ok := req.editedAt(w)
	if !ok {
		return
	}
	week, _, ok := h.currentWeek(w, r, owner)
	if !ok {
		return
	}
	b, err := h.Store.Edit(r.Context(), owner, id, BoardEdit{Name: req.Name, Cadence: req.Cadence}, at, week)
	if !respondStoreError(w, err, "failed to edit board") {
		respondZoned(h, w, r, owner, http.StatusOK, b)
	}
}

func (h *Handler) remove(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	id, ok := boardID(w, r)
	if !ok {
		return
	}
	if !respondStoreError(w, h.Store.Delete(r.Context(), owner, id), "failed to delete board") {
		w.WriteHeader(http.StatusNoContent)
	}
}

// boardID parses the {id} URL param. Malformed IDs answer 404, like any
// board the owner can't see.
func boardID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusNotFound, "board not found")
		return uuid.Nil, false
	}
	return id, true
}

// respondStoreError writes the response for a non-nil store error and
// reports whether it did.
func respondStoreError(w http.ResponseWriter, err error, msg string) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, ErrNotFound):
		helper.RespondErrorJSON(w, http.StatusNotFound, "board not found")
	case errors.Is(err, offline.ErrIDTaken):
		helper.RespondErrorJSON(w, http.StatusConflict, err.Error())
	default:
		helper.RespondErrorJSON(w, http.StatusInternalServerError, msg)
	}
	return true
}
