package push

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/ejsadiarin/coreban/internal/helper"
	"github.com/ejsadiarin/coreban/internal/settings"
)

// maxDeviceBody bounds a device's subscription: an endpoint and two keys.
const maxDeviceBody = 8 << 10

// Handler serves Web Push: coreban's public key, which a device subscribes
// with, and the caller's own devices. Writes always bind to the caller.
type Handler struct {
	Store    *Store
	Settings *settings.Store
	// Changed, when set, is told a device was added, so the reminder
	// dispatcher wakes for reminders the owner had nowhere to send.
	Changed func()
}

// Mount registers the push routes on r.
func (h *Handler) Mount(r chi.Router) {
	r.Get("/", h.key)
	r.Put("/devices", h.add)
	r.Delete("/devices", h.remove)
}

// key answers coreban's VAPID public key (applicationServerKey).
func (h *Handler) key(w http.ResponseWriter, r *http.Request) {
	public, _, err := h.Store.Keys(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "push: VAPID keys", "error", err)
		helper.RespondErrorJSON(w, http.StatusServiceUnavailable, "push notifications are unavailable")
		return
	}
	helper.RespondJSON(w, http.StatusOK, map[string]string{"public_key": public})
}

// add registers the calling device: PushSubscription.toJSON() as sent.
// Sending it again (the browser renewed it) replaces it.
func (h *Handler) add(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	var sub Subscription
	r.Body = http.MaxBytesReader(w, r.Body, maxDeviceBody)
	if err := json.NewDecoder(r.Body).Decode(&sub); err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := sub.validate(); err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	zone, err := h.Settings.Zone(r.Context(), owner)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to load your timezone")
		return
	}
	if err := h.Settings.Ensure(r.Context(), owner, zone); err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to save the device")
		return
	}
	if err := h.Store.Put(r.Context(), owner, sub); err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to save the device")
		return
	}
	if h.Changed != nil {
		h.Changed()
	}
	w.WriteHeader(http.StatusNoContent)
}

// remove forgets one of the caller's devices, named by its endpoint in the
// query (?endpoint=). One that is already gone, or never was theirs, is
// answered the same: there is nothing of theirs left to remove.
func (h *Handler) remove(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	endpoint := r.URL.Query().Get("endpoint")
	if endpoint == "" {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "endpoint is required")
		return
	}
	if _, err := h.Store.Remove(r.Context(), owner, endpoint); err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to remove the device")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
