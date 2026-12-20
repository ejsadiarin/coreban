package board

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/helper"
)

// mountTemplates registers the template routes under /boards/{id}/templates
// (coreban#58).
func (h *Handler) mountTemplates(r chi.Router) {
	r.Get("/", h.listTemplates)
	r.Post("/", h.createTemplate)
	r.Patch("/{templateID}", h.editTemplate)
	r.Delete("/{templateID}", h.deleteTemplate)
}

func (h *Handler) listTemplates(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.ResolveTargetUser(w, r)
	if !ok {
		return
	}
	boardID, ok := boardID(w, r)
	if !ok {
		return
	}
	ts, err := h.Store.ListTemplates(r.Context(), owner, boardID)
	if !respondTemplateError(w, err, "failed to list templates") {
		helper.RespondJSON(w, http.StatusOK, ts)
	}
}

func (h *Handler) createTemplate(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	boardID, ok := boardID(w, r)
	if !ok {
		return
	}
	req, ok := decodeTemplate(w, r)
	if !ok {
		return
	}
	if req.Name == nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "name is required")
		return
	}
	n, ok := req.create(w)
	if !ok {
		return
	}
	t, created, err := h.Store.CreateTemplate(r.Context(), owner, boardID, n, req.edit())
	if !respondTemplateError(w, err, "failed to create template") {
		helper.RespondJSON(w, createdStatus(created), t)
	}
}

func (h *Handler) editTemplate(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	boardID, ok := boardID(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "templateID"))
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusNotFound, "template not found")
		return
	}
	req, ok := decodeTemplate(w, r)
	if !ok {
		return
	}
	at, ok := req.editedAt(w)
	if !ok {
		return
	}
	t, err := h.Store.EditTemplate(r.Context(), owner, boardID, id, req.edit(), at)
	if !respondTemplateError(w, err, "failed to edit template") {
		helper.RespondJSON(w, http.StatusOK, t)
	}
}

func (h *Handler) deleteTemplate(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	boardID, ok := boardID(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "templateID"))
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusNotFound, "template not found")
		return
	}
	if !respondTemplateError(w, h.Store.DeleteTemplate(r.Context(), owner, boardID, id), "failed to delete template") {
		w.WriteHeader(http.StatusNoContent)
	}
}

// Limits on a template's text.
const (
	maxTemplateName        = 100
	maxTemplateTitle       = 500
	maxTemplateDescription = 20000
)

// templateRequest is a template create or edit: {"name", "title",
// "description", "label_ids", "column_id", "reminders"}, each optional on
// an edit; column_id null clears it.
type templateRequest struct {
	offlineWrite
	Name        *string             `json:"name"`
	Title       *string             `json:"title"`
	Description *string             `json:"description"`
	LabelIDs    *[]string           `json:"label_ids"`
	ColumnID    json.RawMessage     `json:"column_id"`
	Reminders   *[]TemplateReminder `json:"reminders"`
	labelIDs    *[]uuid.UUID
	columnID    *uuid.UUID
}

func (t templateRequest) edit() TemplateEdit {
	return TemplateEdit{Name: t.Name, Title: t.Title, Description: t.Description, LabelIDs: t.labelIDs,
		SetColumn: len(t.ColumnID) > 0, ColumnID: t.columnID, Reminders: t.Reminders}
}

// Limits on a template reminder: a year before, at most.
const (
	maxReminderMinutes = 365 * 1440
	maxReminderDays    = 365
)

var clockTime = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

// CheckTemplateReminder says what is wrong with a template reminder, if anything:
// it must be one kind, in range, with a time of day as HH:MM.
func CheckTemplateReminder(r TemplateReminder) string {
	kinds := 0
	for _, set := range []bool{r.Minutes != nil, r.Days != nil, r.Start != ""} {
		if set {
			kinds++
		}
	}
	switch {
	case kinds != 1:
		return "must have one of minutes, days (with a time) or start"
	case r.Minutes != nil && r.Time != "":
		return "minutes takes no time"
	case r.Minutes != nil && (*r.Minutes < 0 || *r.Minutes > maxReminderMinutes):
		return fmt.Sprintf("minutes must be from 0 to %d", maxReminderMinutes)
	case r.Days != nil && (*r.Days < 0 || *r.Days > maxReminderDays):
		return fmt.Sprintf("days must be from 0 to %d", maxReminderDays)
	case r.Days != nil && !clockTime.MatchString(r.Time):
		return "days needs a time such as 09:00"
	case r.Start != "" && (r.Time != "" || !clockTime.MatchString(r.Start)):
		return "start must be a time such as 08:00"
	}
	return ""
}

// decodeTemplate reads a templateRequest, writing 400 for an invalid one.
func decodeTemplate(w http.ResponseWriter, r *http.Request) (templateRequest, bool) {
	var req templateRequest
	if !decodeBody(w, r, &req) {
		return req, false
	}
	bad := func(msg string) (templateRequest, bool) {
		helper.RespondErrorJSON(w, http.StatusBadRequest, msg)
		return req, false
	}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" {
			return bad("name is required")
		}
		req.Name = &name
	}
	switch {
	case req.Name != nil && len([]rune(*req.Name)) > maxTemplateName:
		return bad("name is over 100 characters")
	case req.Title != nil && len([]rune(*req.Title)) > maxTemplateTitle:
		return bad("title is over 500 characters")
	case req.Description != nil && len([]rune(*req.Description)) > maxTemplateDescription:
		return bad("description is over 20000 characters")
	}
	if req.LabelIDs != nil {
		ids := make([]uuid.UUID, 0, len(*req.LabelIDs))
		for _, s := range *req.LabelIDs {
			id, err := uuid.Parse(s)
			if err != nil {
				return bad("label_ids holds an id that is not a UUID")
			}
			ids = append(ids, id)
		}
		req.labelIDs = &ids
	}
	if len(req.ColumnID) > 0 && string(req.ColumnID) != "null" {
		var s string
		if json.Unmarshal(req.ColumnID, &s) != nil {
			return bad("column_id must be a column's id or null")
		}
		id, err := uuid.Parse(s)
		if err != nil {
			return bad("column_id must be a column's id or null")
		}
		req.columnID = &id
	}
	if req.Reminders != nil {
		rs := *req.Reminders
		if rs == nil {
			rs = []TemplateReminder{}
		}
		if len(rs) > MaxTemplateReminders {
			return bad(fmt.Sprintf("reminders holds over %d", MaxTemplateReminders))
		}
		seen := map[string]bool{}
		out := []TemplateReminder{}
		for i, r := range rs {
			if msg := CheckTemplateReminder(r); msg != "" {
				return bad(fmt.Sprintf("reminders[%d] %s", i, msg))
			}
			// The same reminder twice is one.
			key, _ := json.Marshal(r)
			if !seen[string(key)] {
				seen[string(key)] = true
				out = append(out, r)
			}
		}
		req.Reminders = &out
	}
	return req, true
}

// respondTemplateError writes the response for a non-nil template store
// error and reports whether it did.
func respondTemplateError(w http.ResponseWriter, err error, msg string) bool {
	switch {
	case errors.Is(err, ErrTemplateNotFound):
		helper.RespondErrorJSON(w, http.StatusNotFound, "template not found")
	case errors.Is(err, ErrTemplateLabel), errors.Is(err, ErrTemplateColumn):
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
	default:
		return respondStoreError(w, err, msg)
	}
	return true
}
