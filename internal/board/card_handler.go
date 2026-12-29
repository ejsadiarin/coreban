package board

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/feedlink"
	"github.com/ejsadiarin/coreban/internal/helper"
	"github.com/ejsadiarin/coreban/internal/moment"
)

// maxBoardRequestBody bounds board, column and card request bodies; a
// card's markdown description is the largest thing they carry.
const maxBoardRequestBody = 256 << 10

// mountCards registers the card routes under /boards/{id}/cards.
func (h *Handler) mountCards(r chi.Router) {
	r.Get("/", h.listCards)
	r.Post("/", h.createCard)
	r.Get("/{cardID}", h.getCard)
	r.Patch("/{cardID}", h.editCard)
	r.Delete("/{cardID}", h.deleteCard)
	r.Post("/{cardID}/move", h.moveCard)
	r.Post("/{cardID}/transfer", h.transferCard)
	r.Put("/{cardID}/labels/{labelID}", h.setCardLabel(true))
	r.Delete("/{cardID}/labels/{labelID}", h.setCardLabel(false))
	r.Put("/{cardID}/blockers/{blockerID}", h.setCardBlocker(true))
	r.Delete("/{cardID}/blockers/{blockerID}", h.setCardBlocker(false))
}

type createCardRequest struct {
	offlineWrite
	ColumnID uuid.UUID `json:"column_id"`
	Title    string    `json:"title"`
	// Note, when set, gives the card a note in the Feed: "new" adds one,
	// a plain note's id converts that note (ADR-0003).
	Note *string `json:"note"`
	// Week, on a weekly board, is the week's Monday the card goes into or
	// null for the Backlog; absent is the current week (ADR-0008), or a
	// subtask's parent's.
	Week json.RawMessage `json:"week"`
	// ParentID, when set, makes the card a subtask of that card on the
	// board (coreban#72).
	ParentID *uuid.UUID `json:"parent_id"`
}

// decodeBody reads a bounded JSON body into v, writing 400 on failure.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBoardRequestBody)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}

// decodeOptionalBody is decodeBody for a body that may be left out.
func decodeOptionalBody(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBoardRequestBody)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}

func (h *Handler) createCard(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	boardID, ok := boardID(w, r)
	if !ok {
		return
	}
	var req createCardRequest
	if !decodeBody(w, r, &req) {
		return
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "title is required")
		return
	}
	link, err := feedlink.Parse(req.Note)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	plan, err := parsePlan(req.Week)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	n, ok := req.create(w)
	if !ok {
		return
	}
	plan.Queued = n.IDGiven || req.EditedAt != nil
	if req.ParentID != nil && *req.ParentID == uuid.Nil {
		req.ParentID = nil
	}
	c, created, err := h.Store.CreateCard(r.Context(), owner, boardID, req.ColumnID, n, title, link, plan, req.ParentID)
	if !respondCardError(w, err, "failed to create card") {
		respondZoned(h, w, r, owner, createdStatus(created), c)
	}
}

func (h *Handler) getCard(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.ResolveTargetUser(w, r)
	if !ok {
		return
	}
	boardID, cardID, ok := cardIDs(w, r)
	if !ok {
		return
	}
	c, err := h.Store.GetCard(r.Context(), owner, boardID, cardID)
	if !respondCardError(w, err, "failed to fetch card") {
		respondZoned(h, w, r, owner, http.StatusOK, c)
	}
}

// cardList is a list response of cards.
type cardList []Card

func (l cardList) inZone(loc *time.Location) cardList {
	out := make(cardList, len(l))
	for i, c := range l {
		out[i] = c.inZone(loc)
	}
	return out
}

// listCards lists the board's cards in priority order, or with
// ?archived=true its archived cards, most recently archived first. With
// ?backlog=true only a weekly board's cards in its Backlog.
func (h *Handler) listCards(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.ResolveTargetUser(w, r)
	if !ok {
		return
	}
	boardID, ok := boardID(w, r)
	if !ok {
		return
	}
	archived, backlog := r.URL.Query().Get("archived") == "true", r.URL.Query().Get("backlog") == "true"
	if archived && backlog {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "archived and backlog can't be listed together")
		return
	}
	cards, err := h.Store.ListCards(r.Context(), owner, boardID, archived, backlog)
	if !respondCardError(w, err, "failed to list cards") {
		respondZoned(h, w, r, owner, http.StatusOK, cardList(cards))
	}
}

func (h *Handler) deleteCard(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	boardID, cardID, ok := cardIDs(w, r)
	if !ok {
		return
	}
	if !respondCardError(w, h.Store.DeleteCard(r.Context(), owner, boardID, cardID), "failed to delete card") {
		w.WriteHeader(http.StatusNoContent)
	}
}

// editCardRequest is a partial edit: absent fields are left unchanged.
// Due is null to clear it, else {"date": "2026-11-14"} or {"at": …} (an
// RFC 3339 instant, or a wall-clock time read in the owner's timezone),
// either with an optional "start": an earlier day the card runs from.
type editCardRequest struct {
	offlineWrite
	Title       *string         `json:"title"`
	Description *string         `json:"description"`
	Due         json.RawMessage `json:"due"`
	Archived    *bool           `json:"archived"`
	// Week plans the card into a week's Monday, or null for the Backlog.
	Week json.RawMessage `json:"week"`
	// ParentID makes the card a subtask of that card on the board, or a
	// plain card when null (coreban#72).
	ParentID json.RawMessage `json:"parent_id"`
}

type dueRequest struct {
	Date  *string `json:"date"`
	At    *string `json:"at"`
	Start *string `json:"start"`
}

// parseDue reads a requested due for an owner in loc; nil clears it. Its
// error text is the 400 detail.
func parseDue(raw json.RawMessage, loc *time.Location) (*Due, error) {
	if string(raw) == "null" {
		return nil, nil
	}
	var req dueRequest
	if err := json.Unmarshal(raw, &req); err != nil || (req.Date == nil) == (req.At == nil) {
		return nil, errors.New("due must have a date or an at, not both")
	}
	var due Due
	if req.Date != nil {
		d := strings.TrimSpace(*req.Date)
		if _, err := time.Parse(dateLayout, d); err != nil {
			return nil, errors.New("due.date must be a date such as 2026-11-14")
		}
		due.Date = d
	} else {
		at, ok := moment.Parse(strings.TrimSpace(*req.At), loc)
		if !ok {
			return nil, errors.New("due.at must be a date and time such as 2026-11-14T17:00")
		}
		due.At = &at
	}
	if req.Start != nil {
		start := strings.TrimSpace(*req.Start)
		if _, err := time.Parse(dateLayout, start); err != nil {
			return nil, errors.New("due.start must be a date such as 2026-11-12")
		}
		// The due's own day, its instant's in the owner's zone.
		day := due.Date
		if due.At != nil {
			day = due.At.In(loc).Format(dateLayout)
		}
		if start > day {
			return nil, errors.New("due.start must be on or before the due's day")
		}
		// Starting on the due's day is no span at all.
		if start < day {
			due.Start = start
		}
	}
	return &due, nil
}

func (h *Handler) editCard(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	boardID, cardID, ok := cardIDs(w, r)
	if !ok {
		return
	}
	var req editCardRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if req.Title != nil {
		title := strings.TrimSpace(*req.Title)
		if title == "" {
			helper.RespondErrorJSON(w, http.StatusBadRequest, "title cannot be blank")
			return
		}
		req.Title = &title
	}
	at, ok := req.editedAt(w)
	if !ok {
		return
	}
	plan, err := parsePlan(req.Week)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	plan.Queued = req.EditedAt != nil
	e := CardEdit{Title: req.Title, Description: req.Description, Archived: req.Archived, Plan: plan}
	if len(req.ParentID) > 0 {
		if err := json.Unmarshal(req.ParentID, &e.Parent); err != nil {
			helper.RespondErrorJSON(w, http.StatusBadRequest, "parent_id must be a card id or null")
			return
		}
		e.SetParent = true
	}
	if len(req.Due) > 0 {
		loc, err := h.Settings.Zone(r.Context(), owner)
		if err != nil {
			helper.RespondServerError(w, err, "failed to load your timezone")
			return
		}
		due, err := parseDue(req.Due, loc)
		if err != nil {
			helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
			return
		}
		e.SetDue, e.Due = true, due
	}
	c, err := h.Store.EditCard(r.Context(), owner, boardID, cardID, e, at)
	if !respondCardError(w, err, "failed to edit card") {
		respondZoned(h, w, r, owner, http.StatusOK, c)
	}
}

// moveCardRequest names the destination column and the slot among that
// column's other cards, top first.
type moveCardRequest struct {
	offlineWrite
	ColumnID uuid.UUID `json:"column_id"`
	Index    int       `json:"index"`
}

func (h *Handler) moveCard(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	boardID, cardID, ok := cardIDs(w, r)
	if !ok {
		return
	}
	var req moveCardRequest
	if !decodeBody(w, r, &req) {
		return
	}
	at, ok := req.editedAt(w)
	if !ok {
		return
	}
	// Only a move from the web's queue (with its edit time) can have
	// waited while its column was deleted.
	c, err := h.Store.MoveCard(r.Context(), owner, boardID, cardID, req.ColumnID, req.Index, at, req.EditedAt != nil)
	if !respondCardError(w, err, "failed to move card") {
		respondZoned(h, w, r, owner, http.StatusOK, c)
	}
}

// cardIDs parses the {id} and {cardID} URL params. A malformed card ID
// answers 404, like any card the owner can't see.
func cardIDs(w http.ResponseWriter, r *http.Request) (uuid.UUID, uuid.UUID, bool) {
	boardID, ok := boardID(w, r)
	if !ok {
		return uuid.Nil, uuid.Nil, false
	}
	cardID, err := uuid.Parse(chi.URLParam(r, "cardID"))
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusNotFound, "card not found")
		return uuid.Nil, uuid.Nil, false
	}
	return boardID, cardID, true
}

// respondCardError writes the response for a non-nil card store error and
// reports whether it did.
func respondCardError(w http.ResponseWriter, err error, msg string) bool {
	switch {
	case errors.Is(err, ErrCardNotFound):
		helper.RespondErrorJSON(w, http.StatusNotFound, "card not found")
	case errors.Is(err, ErrCardArchived):
		helper.RespondErrorJSON(w, http.StatusConflict, "the card is archived; restore it first")
	case errors.Is(err, ErrColumnNotFound):
		helper.RespondErrorJSON(w, http.StatusBadRequest, "column_id is not a column on this board")
	case errors.Is(err, ErrNotWeekly), errors.Is(err, ErrWeekEnded):
		helper.RespondErrorJSON(w, http.StatusConflict, err.Error())
	case errors.Is(err, ErrParentNotFound), errors.Is(err, ErrParentSelf):
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrParentCycle):
		helper.RespondErrorJSON(w, http.StatusConflict, err.Error())
	case errors.Is(err, ErrPastWeek):
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, feedlink.ErrNotLinkable):
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
	default:
		return respondStoreError(w, err, msg)
	}
	return true
}
