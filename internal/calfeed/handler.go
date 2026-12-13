package calfeed

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/board"
	"github.com/ejsadiarin/coreban/internal/helper"
	"github.com/ejsadiarin/coreban/internal/offline"
)

// Zones gives an owner's timezone, which events are read by day in.
type Zones interface {
	Zone(ctx context.Context, owner uuid.UUID) (*time.Location, error)
}

// Handler serves /calendars: the owner's calendar feeds and their events.
type Handler struct {
	Store *Store
	Zones Zones
}

// Mount registers the calendar routes.
func (h *Handler) Mount(r chi.Router) {
	r.Get("/", h.list)
	r.Post("/", h.create)
	r.Get("/events", h.events)
	r.Patch("/{id}", h.edit)
	r.Delete("/{id}", h.remove)
	r.Post("/{id}/sync", h.syncNow)
	r.Get("/{id}/address", h.address)
}

// address reveals one of the caller's own feeds' secret address, when they
// ask to see it. Never on a targeted read: only the caller's own feeds.
func (h *Handler) address(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	id, ok := feedID(w, r)
	if !ok {
		return
	}
	address, err := h.Store.Address(r.Context(), owner, id)
	if !respondError(w, err, "failed to read the address") {
		w.Header().Set("Cache-Control", "no-store")
		helper.RespondJSON(w, http.StatusOK, map[string]string{"address": address})
	}
}

const (
	maxName        = 100
	maxRequestBody = 16 << 10
	// maxSpan is the most days one events read may cover.
	maxSpan = 400
)

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.ResolveTargetUser(w, r)
	if !ok {
		return
	}
	feeds, err := h.Store.List(r.Context(), owner)
	if !respondError(w, err, "failed to list calendars") {
		helper.RespondJSON(w, http.StatusOK, feeds)
	}
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	req, ok := decode(w, r)
	if !ok {
		return
	}
	if req.Address == nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "address is required")
		return
	}
	id, _, err := offline.ParseID(req.ID)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	// Unnamed, a feed starts as its hint and takes the calendar's own
	// name from its first fetch.
	adopt := req.Name == nil
	name := Hint(*req.Address)
	if req.Name != nil {
		name = *req.Name
	}
	created, err := h.Store.Create(r.Context(), owner, id, name, req.Color, *req.Address)
	if respondError(w, err, "failed to add calendar") {
		return
	}
	if !created {
		// A resend of a create that already happened: answer with the
		// feed as it stands, and leave its fetching to the syncer.
		f, err := h.Store.Get(r.Context(), owner, id)
		if !respondError(w, err, "failed to add calendar") {
			helper.RespondJSON(w, http.StatusOK, f)
		}
		return
	}
	h.syncThenRespond(w, r, owner, id, adopt, http.StatusCreated)
}

func (h *Handler) edit(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	id, ok := feedID(w, r)
	if !ok {
		return
	}
	req, ok := decode(w, r)
	if !ok {
		return
	}
	changed, err := h.Store.Edit(r.Context(), owner, id, Edit{Name: req.Name, SetColor: req.SetColor, Color: req.Color, Shown: req.Shown, Address: req.Address})
	if respondError(w, err, "failed to edit calendar") {
		return
	}
	if changed {
		h.syncThenRespond(w, r, owner, id, false, http.StatusOK)
		return
	}
	f, err := h.Store.Get(r.Context(), owner, id)
	if !respondError(w, err, "failed to edit calendar") {
		helper.RespondJSON(w, http.StatusOK, f)
	}
}

func (h *Handler) remove(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	id, ok := feedID(w, r)
	if !ok {
		return
	}
	if !respondError(w, h.Store.Delete(r.Context(), owner, id), "failed to remove calendar") {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (h *Handler) syncNow(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	id, ok := feedID(w, r)
	if !ok {
		return
	}
	h.syncThenRespond(w, r, owner, id, false, http.StatusOK)
}

// syncThenRespond fetches the feed now and answers with it as it then
// stands: a failed fetch shows in its last_error, not as an HTTP error.
func (h *Handler) syncThenRespond(w http.ResponseWriter, r *http.Request, owner, id uuid.UUID, adopt bool, status int) {
	if respondError(w, h.Store.SyncOwned(r.Context(), owner, id, adopt), "failed to sync calendar") {
		return
	}
	f, err := h.Store.Get(r.Context(), owner, id)
	if !respondError(w, err, "failed to sync calendar") {
		helper.RespondJSON(w, status, f)
	}
}

// events answers GET /calendars/events?from=YYYY-MM-DD&to=YYYY-MM-DD: the
// shown feeds' events on those days (inclusive) in the owner's timezone.
func (h *Handler) events(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.ResolveTargetUser(w, r)
	if !ok {
		return
	}
	from, err1 := time.Parse(time.DateOnly, r.URL.Query().Get("from"))
	to, err2 := time.Parse(time.DateOnly, r.URL.Query().Get("to"))
	switch {
	case err1 != nil || err2 != nil:
		helper.RespondErrorJSON(w, http.StatusBadRequest, "from and to must be dates (YYYY-MM-DD)")
		return
	case to.Before(from):
		helper.RespondErrorJSON(w, http.StatusBadRequest, "to must not be before from")
		return
	case to.Sub(from) > maxSpan*24*time.Hour:
		helper.RespondErrorJSON(w, http.StatusBadRequest, "from and to may be at most 400 days apart")
		return
	}
	zone, err := h.Zones.Zone(r.Context(), owner)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to read your timezone")
		return
	}
	events, err := h.Store.Events(r.Context(), owner, from, to, zone)
	if !respondError(w, err, "failed to list events") {
		helper.RespondJSON(w, http.StatusOK, events)
	}
}

// request is a feed create or edit: {"name", "color", "shown",
// "address"}, each optional on an edit. color null is automatic.
type request struct {
	ID       *string // create only: the web's own id (ADR-0007)
	Name     *string
	SetColor bool
	Color    *string
	Shown    *bool
	Address  *string
}

func decode(w http.ResponseWriter, r *http.Request) (request, bool) {
	var body struct {
		ID      *string         `json:"id"`
		Name    *string         `json:"name"`
		Color   json.RawMessage `json:"color"`
		Shown   *bool           `json:"shown"`
		Address *string         `json:"address"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "invalid request body")
		return request{}, false
	}
	bad := func(msg string) (request, bool) {
		helper.RespondErrorJSON(w, http.StatusBadRequest, msg)
		return request{}, false
	}
	req := request{ID: body.ID, Shown: body.Shown}
	if body.Name != nil {
		name := strings.TrimSpace(*body.Name)
		switch {
		case name == "":
			return bad("name must not be blank")
		case len([]rune(name)) > maxName:
			return bad("name is over 100 characters")
		}
		req.Name = &name
	}
	if len(body.Color) > 0 {
		req.SetColor = true
		if err := json.Unmarshal(body.Color, &req.Color); err != nil || (req.Color != nil && !slices.Contains(board.LabelColors, *req.Color)) {
			return bad("color must be null or one of " + strings.Join(board.LabelColors, ", "))
		}
	}
	if body.Address != nil {
		a, err := NormalizeAddress(*body.Address)
		if err != nil {
			return bad(err.Error())
		}
		req.Address = &a
	}
	return req, true
}

func feedID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusNotFound, ErrNotFound.Error())
		return uuid.Nil, false
	}
	return id, true
}

// respondError writes the response for a non-nil store error and reports
// whether it did.
func respondError(w http.ResponseWriter, err error, msg string) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, ErrNotFound):
		helper.RespondErrorJSON(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrTooMany), errors.Is(err, offline.ErrIDTaken):
		helper.RespondErrorJSON(w, http.StatusConflict, err.Error())
	default:
		helper.RespondErrorJSON(w, http.StatusInternalServerError, msg)
	}
	return true
}
