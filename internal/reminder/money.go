package reminder

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/alert"
	"github.com/ejsadiarin/coreban/internal/helper"
	"github.com/ejsadiarin/coreban/internal/message"
)

const (
	maxMoneyKey   = 300
	maxMoneyTitle = 120
	maxMoneyBody  = 600
)

// Money keeps a nudge about the caller's budget and sends it to their
// notification targets (coregateway#242). corefinance works nudges out; the
// web passes them on. It is kept before it is sent, and only the request
// that kept it sends, so each goes out at most once (ADR-0002).
func (h *Handler) Money(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	var req struct {
		Key    string `json:"key"`
		Title  string `json:"title"`
		Body   string `json:"body"`
		Urgent bool   `json:"urgent"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	req.Title, req.Body = strings.TrimSpace(req.Title), strings.TrimSpace(req.Body)
	if req.Key == "" || req.Title == "" || req.Body == "" ||
		len(req.Key) > maxMoneyKey || utf8.RuneCountInString(req.Title) > maxMoneyTitle || utf8.RuneCountInString(req.Body) > maxMoneyBody {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "key, title and body are required, and must be short")
		return
	}
	now := h.Now()
	added, err := message.AddMoney(r.Context(), h.Store.Pool, owner, req.Key, req.Title, req.Body, now)
	if message.NoTable(err) || message.NoColumn(err) {
		helper.RespondErrorJSON(w, http.StatusServiceUnavailable, "this needs the latest database migration")
		return
	}
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to keep the message")
		return
	}
	// Kept either way: what follows only decides whether a phone hears it.
	defer w.WriteHeader(http.StatusNoContent)
	if !added || h.Notifier == nil {
		return
	}
	s, err := h.Settings.Get(r.Context(), owner)
	if err != nil {
		slog.WarnContext(r.Context(), "money message kept, not sent: settings", "owner", owner, "error", err)
		return
	}
	alerts, err := (&alert.Store{Pool: h.Settings.Pool}).Get(r.Context(), owner)
	if err != nil {
		alerts = alert.Default()
	}
	loc, err := h.Settings.Zone(r.Context(), owner)
	if err != nil {
		slog.WarnContext(r.Context(), "money message kept, not sent: timezone", "owner", owner, "error", err)
		return
	}
	want := alerts.Reminders
	if !req.Urgent && want != alert.Silent {
		want = alert.Normal
	}
	n := Notification{
		Owner: owner, Kind: message.Money, Reminder: uuid.NewSHA1(owner, []byte(req.Key)),
		Heading: req.Title, Message: req.Body, At: now.In(loc), Level: alerts.LevelAt(want, now.In(loc), false),
	}
	if n.Level == alert.Silent {
		return
	}
	if s.NtfyTopic != nil {
		n.Topic = *s.NtfyTopic
	}
	if alerts.CoreURL != nil {
		n.CoreURL = *alerts.CoreURL
	}
	if err := h.Notifier.Notify(r.Context(), n); err != nil && !errors.Is(err, ErrNoTarget) {
		slog.WarnContext(r.Context(), "money message kept, not sent", "owner", owner, "error", err)
	}
}
