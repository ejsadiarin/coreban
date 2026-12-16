package alert

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/ejsadiarin/coreban/internal/helper"
)

// maxBody bounds an alert settings request.
const maxBody = 4 << 10

// Handler serves the owner's alert settings. Reads resolve the owner
// through a targeted read (act_as); writes always bind to the caller.
type Handler struct {
	Store *Store
	// Changed, when set, tells the dispatcher the quest times may have moved.
	Changed func()
}

// Mount registers the alert settings routes on r.
func (h *Handler) Mount(r chi.Router) {
	r.Get("/", h.get)
	r.Put("/", h.put)
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.ResolveTargetUser(w, r)
	if !ok {
		return
	}
	v, err := h.Store.Get(r.Context(), owner)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to fetch alert settings")
		return
	}
	helper.RespondJSON(w, http.StatusOK, v)
}

func (h *Handler) put(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	// What a request leaves out stays as it is, so an older open tab can't
	// reset a setting it doesn't know.
	req, err := h.Store.Get(r.Context(), owner)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to fetch alert settings")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "invalid request body")
		return
	}
	v, err := normalize(req)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.Store.Put(r.Context(), owner, v); err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to save alert settings")
		return
	}
	if h.Changed != nil {
		h.Changed()
	}
	saved, err := h.Store.Get(r.Context(), owner)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to fetch alert settings")
		return
	}
	helper.RespondJSON(w, http.StatusOK, saved)
}
