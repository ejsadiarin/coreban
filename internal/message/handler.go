package message

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/helper"
)

const (
	defaultLimit = 50
	maxLimit     = 500
	maxBody      = 32 << 10
)

// Handler serves the owner's messages. Reads resolve the owner through a
// targeted read (act_as); writes always bind to the caller.
type Handler struct {
	Store *Store
	// Zones says which timezone an owner's times are shown in.
	Zones interface {
		Zone(ctx context.Context, owner uuid.UUID) (*time.Location, error)
	}
	Now func() time.Time
}

// Mount registers the message routes on r.
func (h *Handler) Mount(r chi.Router) {
	r.Get("/", h.list)
	r.Post("/read", h.read)
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.ResolveTargetUser(w, r)
	if !ok {
		return
	}
	limit := defaultLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxLimit {
			helper.RespondErrorJSON(w, http.StatusBadRequest, "limit must be 1 to "+strconv.Itoa(maxLimit))
			return
		}
		limit = n
	}
	loc, err := h.Zones.Zone(r.Context(), owner)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to list messages")
		return
	}
	messages, unread, err := h.Store.List(r.Context(), owner, limit, h.Now(), loc)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to list messages")
		return
	}
	helper.RespondJSON(w, http.StatusOK, map[string]any{"messages": messages, "unread": unread})
}

func (h *Handler) read(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	var req struct {
		IDs []uuid.UUID `json:"ids"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(req.IDs) == 0 || len(req.IDs) > maxLimit {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "ids must name 1 to "+strconv.Itoa(maxLimit)+" messages")
		return
	}
	if err := h.Store.Read(r.Context(), owner, req.IDs, h.Now()); err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to mark messages read")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
