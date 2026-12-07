package board

import (
	"errors"
	"net/http"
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
// "description", "label_ids"}, each optional on an edit.
type templateRequest struct {
	offlineWrite
	Name        *string   `json:"name"`
	Title       *string   `json:"title"`
	Description *string   `json:"description"`
	LabelIDs    *[]string `json:"label_ids"`
	labelIDs    *[]uuid.UUID
}

func (t templateRequest) edit() TemplateEdit {
	return TemplateEdit{Name: t.Name, Title: t.Title, Description: t.Description, LabelIDs: t.labelIDs}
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
	return req, true
}

// respondTemplateError writes the response for a non-nil template store
// error and reports whether it did.
func respondTemplateError(w http.ResponseWriter, err error, msg string) bool {
	switch {
	case errors.Is(err, ErrTemplateNotFound):
		helper.RespondErrorJSON(w, http.StatusNotFound, "template not found")
	case errors.Is(err, ErrTemplateLabel):
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
	default:
		return respondStoreError(w, err, msg)
	}
	return true
}
