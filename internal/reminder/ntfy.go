package reminder

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ejsadiarin/coreban/internal/alert"
)

// ntfyAttempts is how many times Ntfy tries a send that fails for a reason
// that may pass (the server unreachable, a 5xx, or 429).
const ntfyAttempts = 3

// Ntfy delivers notifications by publishing to a topic on an ntfy server
// with coreban's access token.
type Ntfy struct {
	// URL is the server's base URL; the topic is appended as a path.
	URL   string
	Token string
	// Backoff is the wait before the first retry, doubling after; zero
	// means one second.
	Backoff time.Duration
	// Client defaults to one with a ten-second timeout.
	Client *http.Client
}

var defaultNtfyClient = &http.Client{Timeout: 10 * time.Second}

// Notify publishes n to its topic: the message as the body, at the ntfy
// priority of its level, opening CORE when tapped if its address is known. A
// late one has its moment appended. A failure that outlasts every try but
// may still pass wraps ErrRetryLater. An owner with no topic gets
// ErrNoTarget.
func (s *Ntfy) Notify(ctx context.Context, n Notification) error {
	if n.Topic == "" {
		return ErrNoTarget
	}
	endpoint, err := url.JoinPath(s.URL, n.Topic)
	if err != nil {
		return fmt.Errorf("ntfy URL: %w", err)
	}
	m := publication{title: n.Title(), tags: "alarm_clock", priority: ntfyPriority(n.Level), body: n.Message}
	if n.CoreURL != "" {
		m.click = n.CoreURL + n.Path()
	}
	if n.Quests() {
		m.tags = "crossed_swords"
	}
	if n.Money() {
		m.tags = "moneybag"
	}
	if n.Late {
		m.tags = "hourglass"
		// The IANA zone name, not the abbreviation: Asia/Manila is "PST",
		// which reads as US Pacific.
		m.body += "\n\nIt was set for " + n.At.Format("Mon 2 Jan 15:04") + " (" + n.At.Location().String() + ")."
	}
	client := s.Client
	if client == nil {
		client = defaultNtfyClient
	}
	wait := s.Backoff
	if wait == 0 {
		wait = time.Second
	}

	for attempt := 1; ; attempt++ {
		retry, err := s.publish(ctx, client, endpoint, m)
		if err == nil || !retry {
			return err
		}
		if attempt == ntfyAttempts {
			return fmt.Errorf("%w: %w", ErrRetryLater, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait *= 2
	}
}

// publication is one ntfy publish: its body and the headers that shape how the
// phone shows it.
type publication struct {
	title, tags, priority, body string
	// click is the URL a tap opens, empty for ntfy's own app.
	click string
}

// ntfyPriority is l as ntfy names it. "max" is the phone's longest
// vibration, and the only one the ntfy app can let through Do Not Disturb.
func ntfyPriority(l alert.Level) string {
	switch l {
	case alert.Normal:
		return "default"
	case alert.Emergency:
		return "max"
	}
	return "high"
}

// publish makes one attempt and reports whether a failure may pass.
func (s *Ntfy) publish(ctx context.Context, client *http.Client, endpoint string, m publication) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(m.body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+s.Token)
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	req.Header.Set("Title", m.title)
	req.Header.Set("Tags", m.tags)
	req.Header.Set("Priority", m.priority)
	if m.click != "" {
		req.Header.Set("Click", m.click)
	}
	resp, err := client.Do(req)
	if err != nil {
		return ctx.Err() == nil, fmt.Errorf("ntfy unreachable: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode/100 == 2 {
		return false, nil
	}
	retry := resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests
	return retry, fmt.Errorf("ntfy answered %s", resp.Status)
}
