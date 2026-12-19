package quest

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/helper"
	"github.com/ejsadiarin/coreban/internal/offline"
)

// maxBody bounds a quest request.
const maxBody = 8 << 10

// clockSlack is how far ahead of coreban's a device's clock may be when it
// ticks a quest just after its midnight.
const clockSlack = 10 * time.Minute

// Handler serves the owner's quests. Reads resolve the owner through a
// targeted read (act_as); writes always bind to the caller.
type Handler struct {
	Store *Store
	// Zones says which timezone an owner's dates are in.
	Zones interface {
		Zone(ctx context.Context, owner uuid.UUID) (*time.Location, error)
		// Ensure keeps the zone, which quest messages are timed in.
		Ensure(ctx context.Context, owner uuid.UUID, zone *time.Location) error
	}
	Now func() time.Time
	// Changed, when set, tells the dispatcher an owner's quests changed, so
	// it may have a message to time.
	Changed func()
}

// Mount registers the quest routes on r.
func (h *Handler) Mount(r chi.Router) {
	r.Get("/", h.list)
	r.Post("/", h.create)
	r.Get("/summary", h.summary)
	r.Patch("/{id}", h.edit)
	r.Delete("/{id}", h.remove)
	r.Put("/{id}/days/{date}", h.putDay)
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}

// failed writes the response for a non-nil error and reports whether it did.
func failed(w http.ResponseWriter, err error, msg string) bool {
	var invalid errInvalid
	switch {
	case err == nil:
		return false
	case errors.As(err, &invalid):
		helper.RespondErrorJSON(w, http.StatusBadRequest, invalid.Error())
	case errors.Is(err, ErrNotFound):
		helper.RespondErrorJSON(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrCapReached), errors.Is(err, offline.ErrIDTaken):
		helper.RespondErrorJSON(w, http.StatusConflict, err.Error())
	default:
		helper.RespondErrorJSON(w, http.StatusInternalServerError, msg)
	}
	return true
}

func (h *Handler) changed() {
	if h.Changed != nil {
		h.Changed()
	}
}

// questID parses {id}; a malformed one answers 404 like any quest the owner
// can't see.
func questID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusNotFound, ErrNotFound.Error())
		return uuid.Nil, false
	}
	return id, true
}

// editedAt reads a write's edited_at, with its date for the owner.
func (h *Handler) editedAt(raw *string, loc *time.Location) (at, day time.Time, err error) {
	at, err = offline.Time("edited_at", raw, h.Now())
	if err != nil {
		return at, day, errInvalid(err.Error())
	}
	return at, Date(at, loc), nil
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.ResolveTargetUser(w, r)
	if !ok {
		return
	}
	loc, err := h.Zones.Zone(r.Context(), owner)
	if failed(w, err, "failed to list quests") {
		return
	}
	from := Date(h.Now(), loc).AddDate(0, 0, -BackDays)
	out, err := h.Store.List(r.Context(), owner, from, r.URL.Query().Get("archived") == "include", loc)
	if !failed(w, err, "failed to list quests") {
		helper.RespondJSON(w, http.StatusOK, out)
	}
}

func (h *Handler) summary(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.ResolveTargetUser(w, r)
	if !ok {
		return
	}
	window := 30
	if raw := r.URL.Query().Get("days"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 366 {
			helper.RespondErrorJSON(w, http.StatusBadRequest, "days must be 1 to 366")
			return
		}
		window = n
	}
	loc, err := h.Zones.Zone(r.Context(), owner)
	if failed(w, err, "failed to sum up your quests") {
		return
	}
	out, err := h.Store.Summary(r.Context(), owner, Date(h.Now(), loc), window)
	if !failed(w, err, "failed to sum up your quests") {
		helper.RespondJSON(w, http.StatusOK, out)
	}
}

// respond writes one quest as the owner sees it now.
func (h *Handler) respond(w http.ResponseWriter, r *http.Request, owner, id uuid.UUID, loc *time.Location, status int) {
	q, err := h.Store.Get(r.Context(), owner, id, Date(h.Now(), loc).AddDate(0, 0, -BackDays), loc)
	if !failed(w, err, "failed to fetch the quest") {
		helper.RespondJSON(w, status, q)
	}
}

// createRequest is a new quest. id is the one the web picked and edited_at
// when the device made it (ADR-0007); the quest counts from that date.
type createRequest struct {
	ID       *string  `json:"id"`
	EditedAt *string  `json:"edited_at"`
	Title    string   `json:"title"`
	Detail   string   `json:"detail"`
	Area     string   `json:"area"`
	Kind     string   `json:"kind"`
	Days     []int    `json:"days"`
	Goal     int32    `json:"goal"`
	Unit     string   `json:"unit"`
	Step     int32    `json:"step"`
	Parts    []Part   `json:"parts"`
	Position *float64 `json:"position"`
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	var req createRequest
	if !decode(w, r, &req) {
		return
	}
	id, _, err := offline.ParseID(req.ID)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	loc, err := h.Zones.Zone(r.Context(), owner)
	if failed(w, err, "failed to create the quest") {
		return
	}
	at, day, err := h.editedAt(req.EditedAt, loc)
	if failed(w, err, "") {
		return
	}
	days, err := WeekdaysOf(req.Days)
	if failed(w, err, "") {
		return
	}
	if req.Kind == "" {
		req.Kind = "plain"
	}
	if req.Goal == 0 {
		req.Goal = 1
	}
	if req.Step == 0 {
		req.Step = 1
	}
	f, err := Fields{Title: req.Title, Detail: req.Detail, Area: req.Area, Kind: req.Kind, Days: days,
		Goal: req.Goal, Unit: req.Unit, Step: req.Step, Parts: req.Parts}.Normalize()
	if failed(w, err, "") {
		return
	}
	created, err := h.Store.Create(r.Context(), owner, New{ID: id, Made: at, Day: day, Position: req.Position, Fields: f})
	if failed(w, err, "failed to create the quest") {
		return
	}
	if err := h.Zones.Ensure(r.Context(), owner, loc); err != nil {
		// The quest is saved; only its messages would have no zone to go by.
		slog.WarnContext(r.Context(), "quests: can't keep the owner's timezone", "owner", owner, "error", err)
	}
	h.changed()
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	h.respond(w, r, owner, id, loc, status)
}

// editRequest is a partial edit: absent fields are left unchanged.
type editRequest struct {
	EditedAt *string  `json:"edited_at"`
	Title    *string  `json:"title"`
	Detail   *string  `json:"detail"`
	Area     *string  `json:"area"`
	Kind     *string  `json:"kind"`
	Days     []int    `json:"days"`
	Goal     *int32   `json:"goal"`
	Unit     *string  `json:"unit"`
	Step     *int32   `json:"step"`
	Parts    *[]Part  `json:"parts"`
	Position *float64 `json:"position"`
	Archived *bool    `json:"archived"`
}

func (h *Handler) edit(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	id, ok := questID(w, r)
	if !ok {
		return
	}
	var req editRequest
	if !decode(w, r, &req) {
		return
	}
	loc, err := h.Zones.Zone(r.Context(), owner)
	if failed(w, err, "failed to edit the quest") {
		return
	}
	at, day, err := h.editedAt(req.EditedAt, loc)
	if failed(w, err, "") {
		return
	}
	e := Edit{At: at, Day: day, Title: req.Title, Detail: req.Detail, Area: req.Area, Kind: req.Kind,
		Goal: req.Goal, Unit: req.Unit, Step: req.Step, Parts: req.Parts, Position: req.Position, Archived: req.Archived}
	if req.Days != nil {
		days, err := WeekdaysOf(req.Days)
		if failed(w, err, "") {
			return
		}
		e.Days = &days
	}
	if failed(w, h.Store.Edit(r.Context(), owner, id, e), "failed to edit the quest") {
		return
	}
	h.changed()
	h.respond(w, r, owner, id, loc, http.StatusOK)
}

func (h *Handler) remove(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	id, ok := questID(w, r)
	if !ok {
		return
	}
	if !failed(w, h.Store.Delete(r.Context(), owner, id), "failed to delete the quest") {
		w.WriteHeader(http.StatusNoContent)
	}
}

// putDay sets how far a quest got on a date: today, or up to BackDays back.
func (h *Handler) putDay(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	id, ok := questID(w, r)
	if !ok {
		return
	}
	day, err := time.Parse(time.DateOnly, chi.URLParam(r, "date"))
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "the date must be written as YYYY-MM-DD")
		return
	}
	var req struct {
		Progress *int32 `json:"progress"`
		// Parts is each part's count, for a quest with parts.
		Parts    []int32 `json:"parts"`
		EditedAt *string `json:"edited_at"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Parts != nil && len(req.Parts) > MaxParts {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "a quest has at most "+strconv.Itoa(MaxParts)+" parts")
		return
	}
	if req.Progress == nil && req.Parts != nil {
		req.Progress = new(int32)
	}
	if req.Progress == nil || *req.Progress < 0 || *req.Progress > maxAmount {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "progress must be 0 to "+strconv.Itoa(maxAmount))
		return
	}
	loc, err := h.Zones.Zone(r.Context(), owner)
	if failed(w, err, "failed to save the quest's day") {
		return
	}
	now := h.Now()
	if day.After(Date(now.Add(clockSlack), loc)) || day.Before(Date(now, loc).AddDate(0, 0, -BackDays)) {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "a quest's day can be today or up to "+strconv.Itoa(BackDays)+" days back")
		return
	}
	at, _, err := h.editedAt(req.EditedAt, loc)
	if failed(w, err, "") {
		return
	}
	if failed(w, h.Store.PutDay(r.Context(), owner, id, day, *req.Progress, req.Parts, at), "failed to save the quest's day") {
		return
	}
	if today := Date(now, loc); day.Equal(today) && (*req.Progress > 0 || len(req.Parts) > 0) {
		// The tick is saved; only its message would be missing.
		if err := h.Store.cleared(r.Context(), owner, today, now); err != nil {
			slog.WarnContext(r.Context(), "quests: can't keep the all cleared message", "owner", owner, "error", err)
		}
	}
	h.respond(w, r, owner, id, loc, http.StatusOK)
}
