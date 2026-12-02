package board

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/helper"
)

// mountWeeks registers the routes of one week of a board, under
// /boards/{id}/weeks/{week}.
func (h *Handler) mountWeeks(r chi.Router) {
	r.Get("/", h.getWeek)
	r.Patch("/", h.editWeek)
	r.Get("/review", h.review)
}

// weekParam parses the {week} URL param, a week's Monday, writing 400
// otherwise.
func weekParam(w http.ResponseWriter, r *http.Request) (time.Time, bool) {
	week, err := parseWeek(chi.URLParam(r, "week"))
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return time.Time{}, false
	}
	return week, true
}

// weekIDs parses the {id} and {week} URL params.
func weekIDs(w http.ResponseWriter, r *http.Request) (uuid.UUID, time.Time, bool) {
	boardID, ok := boardID(w, r)
	if !ok {
		return uuid.Nil, time.Time{}, false
	}
	week, ok := weekParam(w, r)
	return boardID, week, ok
}

// respondWeekError writes the response for a non-nil week store error and
// reports whether it did.
func respondWeekError(w http.ResponseWriter, err error, msg string) bool {
	if errors.Is(err, ErrNotWeekly) {
		helper.RespondErrorJSON(w, http.StatusConflict, err.Error())
		return true
	}
	return respondStoreError(w, err, msg)
}

func (h *Handler) getWeek(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.ResolveTargetUser(w, r)
	if !ok {
		return
	}
	boardID, week, ok := weekIDs(w, r)
	if !ok {
		return
	}
	bw, err := h.Store.GetWeek(r.Context(), owner, boardID, week)
	if !respondWeekError(w, err, "failed to fetch week") {
		helper.RespondJSON(w, http.StatusOK, bw)
	}
}

// editWeekRequest is a partial edit: an absent field is left as it is;
// null or blank clears it.
type editWeekRequest struct {
	offlineWrite
	Goal  json.RawMessage `json:"goal"`
	Retro json.RawMessage `json:"retro"`
}

// parseWeekText reads a week's optional goal or retro note from an edit:
// unset when absent, cleared when null or blank, else the trimmed text of
// at most limit characters.
func parseWeekText(raw json.RawMessage, field string, limit int) (TextEdit, error) {
	if len(raw) == 0 {
		return TextEdit{}, nil
	}
	var s *string
	if err := json.Unmarshal(raw, &s); err != nil {
		return TextEdit{}, fmt.Errorf("%s must be a string or null", field)
	}
	if s == nil {
		return TextEdit{Set: true}, nil
	}
	t := strings.TrimSpace(*s)
	switch {
	case t == "":
		return TextEdit{Set: true}, nil
	case utf8.RuneCountInString(t) > limit:
		return TextEdit{}, fmt.Errorf("%s must be at most %d characters", field, limit)
	}
	return TextEdit{Set: true, Text: &t}, nil
}

func (h *Handler) editWeek(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	boardID, week, ok := weekIDs(w, r)
	if !ok {
		return
	}
	var req editWeekRequest
	if !decodeBody(w, r, &req) {
		return
	}
	goal, err := parseWeekText(req.Goal, "goal", maxGoal)
	retro, err2 := parseWeekText(req.Retro, "retro", maxRetro)
	if err = errors.Join(err, err2); err == nil && !goal.Set && !retro.Set {
		err = errors.New("goal or retro is required")
	}
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	at, ok := req.editedAt(w)
	if !ok {
		return
	}
	bw, err := h.Store.EditWeek(r.Context(), owner, boardID, week, WeekEdit{Goal: goal, Retro: retro}, at)
	if !respondWeekError(w, err, "failed to edit week") {
		helper.RespondJSON(w, http.StatusOK, bw)
	}
}

func (h *Handler) review(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.ResolveTargetUser(w, r)
	if !ok {
		return
	}
	boardID, week, ok := weekIDs(w, r)
	if !ok {
		return
	}
	rv, err := h.Store.Review(r.Context(), owner, boardID, week)
	if !respondWeekError(w, err, "failed to fetch the week review") {
		respondZoned(h, w, r, owner, http.StatusOK, rv)
	}
}
