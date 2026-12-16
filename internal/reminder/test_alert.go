package reminder

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/alert"
	"github.com/ejsadiarin/coreban/internal/helper"
)

// testMessage says what the owner should be feeling.
var testMessage = map[alert.Level]string{
	alert.Normal:    "This is Normal: an ordinary notification.",
	alert.High:      "This is High: it shows over what's on your screen.",
	alert.Emergency: "This is Emergency. When your phone does this, Core needs you.",
}

// test sends the caller one notification at the level asked for, now, to
// every target they have, so they can feel it. Quiet hours don't lower it:
// they asked for this level. Nothing is stored.
func (h *Handler) test(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	var req struct {
		Level alert.Level `json:"level"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if !req.Level.Valid() || req.Level == alert.Silent {
		helper.RespondErrorJSON(w, http.StatusBadRequest, `level must be "normal", "high" or "emergency"`)
		return
	}
	if h.Notifier == nil {
		helper.RespondErrorJSON(w, http.StatusServiceUnavailable, "this server doesn't send notifications")
		return
	}
	s, err := h.Settings.Get(r.Context(), owner)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to load your notification target")
		return
	}
	alerts, err := (&alert.Store{Pool: h.Settings.Pool}).Get(r.Context(), owner)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to load your alert settings")
		return
	}
	n := Notification{
		Owner: owner, Reminder: uuid.New(), Message: testMessage[req.Level], At: h.Now(), Level: req.Level, Test: true,
	}
	if s.NtfyTopic != nil {
		n.Topic = *s.NtfyTopic
	}
	if alerts.CoreURL != nil {
		n.CoreURL = *alerts.CoreURL
	}
	switch err := h.Notifier.Notify(r.Context(), n); {
	case errors.Is(err, ErrNoTarget):
		helper.RespondErrorJSON(w, http.StatusConflict, "you have no notification target yet")
	case err != nil:
		slog.WarnContext(r.Context(), "reminders: test alert failed", "owner", owner, "error", err)
		helper.RespondErrorJSON(w, http.StatusBadGateway, "couldn't send it: "+err.Error())
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
