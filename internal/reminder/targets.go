package reminder

import (
	"context"
	"errors"
	"log/slog"
	"strings"
)

// ErrNoTarget is a Notifier's answer when the owner has no target of its
// kind (no ntfy topic, no device subscribed to Web Push): nothing was tried.
var ErrNoTarget = errors.New("no notification target")

// Target is one kind of notification target, named in errors.
type Target struct {
	Name     string
	Notifier Notifier
}

// Targets sends each notification to every target its owner has, and is
// itself a Notifier for the dispatcher. One occurrence is sent at most once
// (ADR-0002): if any target took it, it counts as sent, and a target that
// failed meanwhile is logged, not retried, so the others never get it
// twice. Only when no target took it and one may later does it wrap
// ErrRetryLater, and the dispatcher puts it back.
//
// Order matters: the first is the one that rings. Those after it are told an
// earlier one took the notification (Notification.Alerted).
type Targets []Target

func (ts Targets) Notify(ctx context.Context, n Notification) error {
	var failed []string
	var errs []error
	delivered := false
	for _, t := range ts {
		n.Alerted = delivered
		err := t.Notifier.Notify(ctx, n)
		switch {
		case err == nil:
			delivered = true
		case errors.Is(err, ErrNoTarget):
		default:
			failed = append(failed, t.Name+": "+err.Error())
			errs = append(errs, err)
		}
	}
	switch {
	case delivered:
		if len(failed) > 0 {
			slog.Warn("reminders: sent, but a target failed", "owner", n.Owner, "failed", strings.Join(failed, "; "))
		}
		return nil
	case len(errs) == 0:
		return ErrNoTarget
	}
	err := errors.New(strings.Join(failed, "; "))
	for _, e := range errs {
		if errors.Is(e, ErrRetryLater) {
			return errors.Join(ErrRetryLater, err)
		}
	}
	return err
}
