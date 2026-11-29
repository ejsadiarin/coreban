package board

import (
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/helper"
)

// mountLabels registers the label routes under /boards/{id}/labels.
func (h *Handler) mountLabels(r chi.Router) {
	r.Get("/", h.listLabels)
	r.Post("/", h.createLabel)
	r.Patch("/{labelID}", h.renameLabel)
	r.Delete("/{labelID}", h.deleteLabel)
}

func (h *Handler) listLabels(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.ResolveTargetUser(w, r)
	if !ok {
		return
	}
	boardID, ok := boardID(w, r)
	if !ok {
		return
	}
	labels, err := h.Store.ListLabels(r.Context(), owner, boardID)
	if !respondLabelError(w, err, "failed to list labels") {
		helper.RespondJSON(w, http.StatusOK, labels)
	}
}

func (h *Handler) createLabel(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	boardID, ok := boardID(w, r)
	if !ok {
		return
	}
	req, ok := decodeName(w, r)
	if !ok {
		return
	}
	n, ok := req.create(w)
	if !ok {
		return
	}
	l, created, matched, err := h.Store.CreateLabel(r.Context(), owner, boardID, n, req.Name)
	if !respondLabelError(w, err, "failed to create label") {
		helper.RespondJSON(w, createdStatus(created), labelCreated{Label: l, Matched: matched})
	}
}

// labelCreated answers a label create: the label, and whether a label
// with that name was already on the board (coreban#42), which the web uses
// to point queued writes at it.
type labelCreated struct {
	Label
	Matched bool `json:"matched,omitempty"`
}

func (h *Handler) renameLabel(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	boardID, labelID, ok := labelIDs(w, r)
	if !ok {
		return
	}
	req, ok := decodeName(w, r)
	if !ok {
		return
	}
	at, ok := req.editedAt(w)
	if !ok {
		return
	}
	l, err := h.Store.RenameLabel(r.Context(), owner, boardID, labelID, req.Name, at)
	if !respondLabelError(w, err, "failed to rename label") {
		helper.RespondJSON(w, http.StatusOK, l)
	}
}

func (h *Handler) deleteLabel(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	boardID, labelID, ok := labelIDs(w, r)
	if !ok {
		return
	}
	if !respondLabelError(w, h.Store.DeleteLabel(r.Context(), owner, boardID, labelID), "failed to delete label") {
		w.WriteHeader(http.StatusNoContent)
	}
}

// setCardLabel returns the handler that applies (on) or removes the
// {labelID} label on the {cardID} card, answering 200 with the card and
// whether the change applied. Its body is optional: {"edited_at": …} says
// when the device made the change (ADR-0007).
func (h *Handler) setCardLabel(on bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		owner, ok := helper.GetUserID(w, r)
		if !ok {
			return
		}
		boardID, cardID, ok := cardIDs(w, r)
		if !ok {
			return
		}
		labelID, ok := labelIDParam(w, r)
		if !ok {
			return
		}
		var req offlineWrite
		if !decodeOptionalBody(w, r, &req) {
			return
		}
		at, ok := req.editedAt(w)
		if !ok {
			return
		}
		c, applied, err := h.Store.SetCardLabel(r.Context(), owner, boardID, cardID, labelID, on, at)
		if !respondLabelError(w, err, "failed to change the card's labels") {
			respondZoned(h, w, r, owner, http.StatusOK, cardLabelChange{Card: c, Applied: applied})
		}
	}
}

// cardLabelChange answers a label applied to or removed from a card: the
// card as coreban now has it, and whether the change applied (false when
// a newer change to that label on the card was already there).
type cardLabelChange struct {
	Card
	Applied bool `json:"applied"`
}

func (c cardLabelChange) inZone(loc *time.Location) cardLabelChange {
	c.Card = c.Card.inZone(loc)
	return c
}

// labelIDs parses the {id} and {labelID} URL params. A malformed label ID
// answers 404, like any label not on the owner's board.
func labelIDs(w http.ResponseWriter, r *http.Request) (uuid.UUID, uuid.UUID, bool) {
	boardID, ok := boardID(w, r)
	if !ok {
		return uuid.Nil, uuid.Nil, false
	}
	labelID, ok := labelIDParam(w, r)
	return boardID, labelID, ok
}

// labelIDParam parses {labelID}; a malformed one answers 404.
func labelIDParam(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "labelID"))
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusNotFound, "label not found")
		return uuid.Nil, false
	}
	return id, true
}

// respondLabelError writes the response for a non-nil label store error and
// reports whether it did.
func respondLabelError(w http.ResponseWriter, err error, msg string) bool {
	var taken *LabelTakenError
	switch {
	case errors.As(err, &taken):
		helper.RespondErrorJSON(w, http.StatusConflict, taken.Error())
	case errors.Is(err, ErrLabelNotFound):
		helper.RespondErrorJSON(w, http.StatusNotFound, "label not found")
	default:
		return respondCardError(w, err, msg)
	}
	return true
}
