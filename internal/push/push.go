// Package push delivers reminders by Web Push (coreban#56): the browser's
// own push service (FCM for Chrome, Mozilla's for Firefox, Apple's for
// Safari) wakes the CORE web app's service worker on each device the owner
// turned notifications on for, and it shows the reminder as a CORE
// notification. Each such device is one of the owner's notification
// targets, beside their ntfy topic.
package push

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"

	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
)

// Subscription is one device's push subscription, as the browser's
// PushSubscription.toJSON() gives it.
type Subscription struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

// pushHosts are the push services coreban sends to, by host suffix. coreban
// POSTs to whatever endpoint a device registered, so anything else (an
// internal host, say) is refused when it is registered.
var pushHosts = []string{
	".googleapis.com",     // Chrome, Edge on Android, Brave, Samsung Internet (FCM)
	".mozilla.com",        // Firefox (autopush)
	".push.apple.com",     // Safari, and every iOS browser
	".notify.windows.com", // Edge on Windows (WNS)
}

func validEndpoint(endpoint string) bool {
	if len(endpoint) > 2048 {
		return false
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	host := "." + strings.ToLower(u.Hostname())
	for _, h := range pushHosts {
		if strings.HasSuffix(host, h) {
			return true
		}
	}
	return false
}

// validate checks a subscription a device sent; its error is shown as is.
func (s Subscription) validate() error {
	switch {
	case !validEndpoint(s.Endpoint):
		return errors.New("endpoint must be an https URL of a browser push service")
	case s.Keys.P256dh == "" || len(s.Keys.P256dh) > 256:
		return errors.New("keys.p256dh is missing or too long")
	case s.Keys.Auth == "" || len(s.Keys.Auth) > 256:
		return errors.New("keys.auth is missing or too long")
	}
	return nil
}

// Store keeps the owners' subscriptions and coreban's VAPID key pair,
// through internal/db/queries/push.sql.
type Store struct {
	Pool *pgxpool.Pool

	mu   sync.Mutex
	keys *vapidKeys
}

type vapidKeys struct{ public, private string }

// Keys is coreban's VAPID key pair, made and stored the first time it is
// needed rather than at start, so coreban starts even before the
// migration that holds it has run. Two processes making one at once both
// end up with the one stored first.
func (s *Store) Keys(ctx context.Context) (public, private string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.keys != nil {
		return s.keys.public, s.keys.private, nil
	}
	q := dbgen.New(s.Pool)
	row, err := q.GetVAPIDKeys(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		priv, pub, gerr := webpush.GenerateVAPIDKeys()
		if gerr != nil {
			return "", "", fmt.Errorf("generate VAPID keys: %w", gerr)
		}
		if err := q.InsertVAPIDKeys(ctx, dbgen.InsertVAPIDKeysParams{PublicKey: pub, PrivateKey: priv}); err != nil {
			return "", "", fmt.Errorf("store VAPID keys: %w", err)
		}
		row, err = q.GetVAPIDKeys(ctx)
	}
	if err != nil {
		return "", "", fmt.Errorf("load VAPID keys: %w", err)
	}
	s.keys = &vapidKeys{public: row.PublicKey, private: row.PrivateKey}
	return row.PublicKey, row.PrivateKey, nil
}

// Put registers s as one of owner's devices. It must be validated.
func (s *Store) Put(ctx context.Context, owner uuid.UUID, sub Subscription) error {
	return dbgen.New(s.Pool).PutPushSubscription(ctx, dbgen.PutPushSubscriptionParams{
		Endpoint: sub.Endpoint, OwnerID: owner, P256dh: sub.Keys.P256dh, Auth: sub.Keys.Auth,
	})
}

// Remove drops one of owner's devices, reporting whether it was theirs.
func (s *Store) Remove(ctx context.Context, owner uuid.UUID, endpoint string) (bool, error) {
	n, err := dbgen.New(s.Pool).DeleteOwnerPushSubscription(ctx, dbgen.DeleteOwnerPushSubscriptionParams{
		Endpoint: endpoint, OwnerID: owner,
	})
	return n > 0, err
}

// list is owner's devices.
func (s *Store) list(ctx context.Context, owner uuid.UUID) ([]dbgen.ListPushSubscriptionsRow, error) {
	return dbgen.New(s.Pool).ListPushSubscriptions(ctx, owner)
}

// gone drops a subscription the push service no longer knows.
func (s *Store) gone(ctx context.Context, endpoint string) error {
	return dbgen.New(s.Pool).DeletePushSubscription(ctx, endpoint)
}
