package push

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/alert"
	"github.com/ejsadiarin/coreban/internal/reminder"
)

// subscriber is the contact in every push's VAPID token. An https URL, not
// an address: the library prefixes anything else with mailto:, and Apple
// refuses a malformed one while still answering 201 (coreban#56).
const subscriber = "https://github.com/ejsadiarin/coreban"

// ttl is how long a push service keeps a reminder for a device that is
// off or offline before dropping it. Firefox refuses a push without one.
const ttl = 12 * time.Hour

// maxBody bounds the reminder text in a push: a push carries at most about
// 4 KB once encrypted, and a notification shows a few lines anyway.
const maxBody = 1000

// Payload is what the web app's service worker gets (web/public/sw.js) and
// shows as a notification.
type Payload struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	// Tag groups a reminder's notifications, so a newer one replaces it.
	Tag string `json:"tag"`
	// URL is the page a tap opens: the reminder's card, else the reminders.
	URL      string `json:"url"`
	Reminder string `json:"reminder_id"`
	Card     string `json:"card_id,omitempty"`
	Board    string `json:"board_id,omitempty"`
	Late     bool   `json:"late"`
	// Level is how hard it gets attention; an emergency stays on the screen
	// until dismissed, where the browser allows it.
	Level alert.Level `json:"level"`
	// Test is one the owner asked for, with no reminder to snooze.
	Test bool `json:"test,omitempty"`
	// Quests is a daily quest message, with nothing to snooze or complete.
	Quests bool `json:"quests,omitempty"`
	// Money is about the owner's budget, with nothing to snooze either.
	Money bool `json:"money,omitempty"`
	// Alerted says ntfy already took it, so an Android device shows this
	// one silently: Android stops the vibration that is playing when
	// another notification vibrates, which cut ntfy's long "max" one down
	// to what "high" feels like (coregateway#208).
	Alerted bool `json:"alerted,omitempty"`
	// What the notification's actions (coreban#57) need to queue their
	// writes with no page open: whose reminder it is, so only that
	// account's device acts on it; its message, which Snooze repeats; and
	// the column Done moves the card to (its board's first Done column).
	Owner      string `json:"owner"`
	Message    string `json:"message"`
	DoneColumn string `json:"done_column_id,omitempty"`
}

// payloadOf is n as the web shows it, worded as ntfy words it.
func payloadOf(n reminder.Notification) Payload {
	p := Payload{
		Title:    n.Title(),
		Body:     n.Message,
		Tag:      "reminder-" + n.Reminder.String(),
		URL:      n.Path(),
		Level:    n.Level,
		Test:     n.Test,
		Alerted:  n.Alerted,
		Reminder: n.Reminder.String(),
		Late:     n.Late,
		Owner:    n.Owner.String(),
		Message:  n.Message,
	}
	if n.Quests() {
		// The evening's replaces the morning's.
		p.Quests, p.Tag, p.Reminder = true, "quests", ""
	}
	if n.Money() {
		// Reminder is made from the occasion, so two never replace each other.
		p.Money, p.Tag, p.Reminder = true, "money-"+n.Reminder.String(), ""
	}
	if n.Late {
		p.Body += "\n\nIt was set for " + n.At.Format("Mon 2 Jan 15:04") + " (" + n.At.Location().String() + ")."
	}
	if n.Card != nil {
		p.Card, p.Board = n.Card.ID.String(), n.Card.BoardID.String()
		if n.DoneColumn != uuid.Nil {
			p.DoneColumn = n.DoneColumn.String()
		}
	}
	p.Body, p.Message = clip(p.Body), clip(p.Message)
	return p
}

// clip keeps s within maxBody bytes, cut at a character.
func clip(s string) string {
	if len(s) <= maxBody {
		return s
	}
	cut := maxBody
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// Sender is the Web Push notification target: it sends a reminder to every
// device its owner subscribed. It is a reminder.Notifier.
type Sender struct {
	Store *Store
	// Client defaults to one with a ten-second timeout.
	Client webpush.HTTPClient
}

var defaultClient = &http.Client{Timeout: 10 * time.Second}

// Notify sends n to each of its owner's devices. Like reminder.Targets
// across targets: if any device took it, it is sent; otherwise it wraps
// reminder.ErrRetryLater when a device may take it later. A device the
// push service no longer knows (404, 410) is forgotten. An owner with no
// devices gets reminder.ErrNoTarget.
func (s *Sender) Notify(ctx context.Context, n reminder.Notification) error {
	subs, err := s.Store.list(ctx, n.Owner)
	if err != nil {
		return fmt.Errorf("list devices: %w", err)
	}
	if len(subs) == 0 {
		return reminder.ErrNoTarget
	}
	public, private, err := s.Store.Keys(ctx)
	if err != nil {
		return err
	}
	body, err := json.Marshal(payloadOf(n))
	if err != nil {
		return err
	}
	opts := &webpush.Options{
		HTTPClient:      s.Client,
		Subscriber:      subscriber,
		TTL:             int(ttl.Seconds()),
		Urgency:         webpush.UrgencyHigh,
		VAPIDPublicKey:  public,
		VAPIDPrivateKey: private,
		// Pending pushes of one reminder collapse into the newest
		// (a Topic is at most 32 URL-safe characters).
		Topic: strings.ReplaceAll(n.Reminder.String(), "-", ""),
	}
	if n.Quests() {
		opts.Topic = "quests"
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = defaultClient
	}
	if n.Level == alert.Normal {
		// An ordinary notification needn't wake a sleeping phone: a
		// catch-up after downtime, say, or one in quiet hours.
		opts.Urgency = webpush.UrgencyNormal
	}

	delivered, retry := 0, false
	var failed []string
	for _, sub := range subs {
		err := s.send(ctx, body, sub.Endpoint, sub.P256dh, sub.Auth, opts)
		switch {
		case err == nil:
			delivered++
		case errors.Is(err, errGone):
			if gerr := s.Store.gone(ctx, sub.Endpoint); gerr != nil {
				slog.Warn("push: can't forget a gone device", "error", gerr)
			}
			failed = append(failed, err.Error())
		default:
			retry = retry || errors.Is(err, reminder.ErrRetryLater)
			failed = append(failed, err.Error())
		}
	}
	switch {
	case delivered > 0:
		if len(failed) > 0 {
			slog.Warn("push: sent, but some devices failed", "owner", n.Owner, "delivered", delivered, "failed", strings.Join(failed, "; "))
		}
		return nil
	case retry:
		return fmt.Errorf("%w: %s", reminder.ErrRetryLater, strings.Join(failed, "; "))
	}
	return errors.New(strings.Join(failed, "; "))
}

// errGone is a device the push service no longer knows: unsubscribed,
// expired, or its browser's data cleared.
var errGone = errors.New("a device's subscription has expired; turn notifications on again there")

// send makes one attempt to one device.
func (s *Sender) send(ctx context.Context, body []byte, endpoint, p256dh, auth string, opts *webpush.Options) error {
	sub := &webpush.Subscription{Endpoint: endpoint, Keys: webpush.Keys{P256dh: p256dh, Auth: auth}}
	resp, err := webpush.SendNotificationWithContext(ctx, body, sub, opts)
	if err != nil {
		if ctx.Err() == nil && isNetwork(err) {
			return fmt.Errorf("%w: push service unreachable: %w", reminder.ErrRetryLater, err)
		}
		return fmt.Errorf("push: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	switch code := resp.StatusCode; {
	case code/100 == 2:
		return nil
	case code == http.StatusNotFound || code == http.StatusGone:
		return errGone
	case code >= 500 || code == http.StatusTooManyRequests:
		return fmt.Errorf("%w: push service answered %s", reminder.ErrRetryLater, resp.Status)
	default:
		return fmt.Errorf("push service answered %s", resp.Status)
	}
}

// isNetwork tells a request that got no answer (the library returns the
// HTTP client's *url.Error as is) from a failure to build one, such as a
// device's malformed key, which no retry fixes.
func isNetwork(err error) bool {
	var urlErr *url.Error
	return errors.As(err, &urlErr)
}
