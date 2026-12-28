package reminder_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ejsadiarin/coreban/internal/reminder"
	"github.com/ejsadiarin/coreban/internal/testharness"
)

// Reminders that didn't reach anyone must say so (coregateway#273, #277).

// down can't take a reminder yet, for the owners whose topics it names (all
// of them when it names none); the rest go to inbox.
type down struct {
	inbox
	topics map[string]bool
}

func (d *down) Notify(ctx context.Context, n reminder.Notification) error {
	if len(d.topics) == 0 || d.topics[n.Topic] {
		return fmt.Errorf("ntfy unreachable: %w", reminder.ErrRetryLater)
	}
	return d.inbox.Notify(ctx, n)
}

func tryAt(t *testing.T, n reminder.Notifier, now time.Time) error {
	t.Helper()
	return reminder.NewDispatcher(testharness.Postgres(t), n, func() time.Time { return now }).Tick(context.Background())
}

func TestARecurringReminderWaitsUpToAnHourForNtfy(t *testing.T) {
	o, topic := subscribed(t, "UTC")
	o.createScheduled("vitamins", daily("07:00"))
	at := parseNext(t, o.list()[0])

	if err := tryAt(t, &down{}, at); !errors.Is(err, reminder.ErrRetryLater) {
		t.Fatalf("tick while ntfy is down = %v, want ErrRetryLater", err)
	}
	if d := o.list()[0].LastDelivery; d == nil || d.Error == nil || !strings.Contains(*d.Error, "ntfy unreachable") {
		t.Fatalf("last_delivery = %+v, want the failure said", d)
	}
	n := &inbox{}
	tickAt(t, context.Background(), n, at.Add(40*time.Minute))
	tickAt(t, context.Background(), n, at.Add(41*time.Minute))
	got := n.to(topic)
	if len(got) != 1 || !got[0].Late || !got[0].At.Equal(at) {
		t.Fatalf("once ntfy was back: %+v, want the 07:00 one once, late", got)
	}
	r := o.list()[0]
	if r.LastDelivery == nil || r.LastDelivery.Error != nil {
		t.Errorf("last_delivery = %+v, want it sent", r.LastDelivery)
	}
	tickAt(t, context.Background(), n, at.AddDate(0, 0, 1))
	if got := n.to(topic); len(got) != 2 || got[1].Late {
		t.Errorf("the next day: %+v, want one more, on time", got)
	}
}

func TestARecurringReminderNtfyNeverTookIsGivenUpAndSaysSo(t *testing.T) {
	o, topic := subscribed(t, "UTC")
	o.createScheduled("vitamins", daily("07:00"))
	at := parseNext(t, o.list()[0])
	_ = tryAt(t, &down{}, at)
	if err := tryAt(t, &down{}, at.Add(61*time.Minute)); err != nil {
		t.Fatalf("the last try = %v, want it given up", err)
	}
	n := &inbox{}
	tickAt(t, context.Background(), n, at.Add(62*time.Minute))
	if got := n.to(topic); len(got) != 0 {
		t.Errorf("sent %+v after giving up", got)
	}
	if d := o.list()[0].LastDelivery; d == nil || d.Error == nil {
		t.Errorf("last_delivery = %+v, want the failure kept", d)
	}
}

func TestAOneOffNobodyTookForADayIsGivenUp(t *testing.T) {
	o, topic := subscribed(t, "UTC")
	at := future(time.UTC, 2*time.Hour)
	o.create("old news", wall(at))
	_ = tryAt(t, &down{}, at)
	if err := tryAt(t, &down{}, at.Add(25*time.Hour)); err != nil {
		t.Fatalf("a day later = %v, want it given up", err)
	}
	n := &inbox{}
	tickAt(t, context.Background(), n, at.Add(26*time.Hour))
	r := o.list()[0]
	if len(n.to(topic)) != 0 || r.NextFireAt != nil || r.LastDelivery == nil || r.LastDelivery.Error == nil {
		t.Errorf("reminder = %+v, sent %+v, want it not sent and saying why", r, n.to(topic))
	}
}

// dies is a dispatcher's process ending mid-send: Notify never returns.
type dies struct{}

func (dies) Notify(context.Context, reminder.Notification) error { panic("killed") }

func TestAReminderClaimedByADispatcherThatDiedSaysItMayNotHaveGoneOut(t *testing.T) {
	o, _ := subscribed(t, "UTC")
	at := future(time.UTC, 2*time.Hour)
	r := o.create("the dentist", wall(at))
	func() {
		defer func() { _ = recover() }()
		_ = tryAt(t, dies{}, at)
	}()
	d := o.list()[0].LastDelivery
	if d == nil || d.Error == nil || *d.Error != reminder.MayNotHaveSent {
		t.Fatalf("last_delivery = %+v, want %q", d, reminder.MayNotHaveSent)
	}
	var kept int
	if err := testharness.Postgres(t).QueryRow(context.Background(),
		`SELECT count(*) FROM messages WHERE reminder_id = $1`, r.ID).Scan(&kept); err != nil || kept != 1 {
		t.Errorf("messages = %d (%v), want the one kept with the claim", kept, err)
	}
}

func TestOneOwnersUnreachableTargetHoldsNobodyElseUp(t *testing.T) {
	a, topicA := subscribed(t, "UTC")
	b, topicB := subscribed(t, "UTC")
	at := future(time.UTC, 2*time.Hour)
	a.create("first", wall(at))
	a.create("second", wall(at))
	b.create("theirs", wall(at.Add(time.Minute)))
	n := &down{topics: map[string]bool{topicA: true}}
	if err := tryAt(t, n, at.Add(time.Minute)); !errors.Is(err, reminder.ErrRetryLater) {
		t.Fatalf("tick = %v, want ErrRetryLater, to try again soon", err)
	}
	if got := n.to(topicB); len(got) != 1 {
		t.Errorf("the other owner got %+v, want theirs", got)
	}
	back := &inbox{}
	tickAt(t, context.Background(), back, at.Add(2*time.Minute))
	if got := back.to(topicA); len(got) != 2 {
		t.Errorf("once back: %+v, want both", got)
	}
}

func TestAReminderMovedOfflineToATimeThatPassedSendsOnceLate(t *testing.T) {
	o, topic := subscribed(t, "UTC")
	now := time.Now().UTC()
	r := o.madeOffline("call home", once(wall(future(time.UTC, 24*time.Hour))), now.Add(-time.Hour))
	edit := map[string]any{"schedule": once(now.Add(-5 * time.Minute).Format(time.RFC3339)), "edited_at": stamp(now.Add(-10 * time.Minute))}
	expect(t, o.do(http.MethodPatch, reminders+"/"+r.ID, edit), http.StatusOK)
	n := &inbox{}
	tickAt(t, context.Background(), n, now)
	if got := n.to(topic); len(got) != 1 || !got[0].Late {
		t.Fatalf("sent %+v, want it once, late", got)
	}
	// The Outbox may send the same edit again: it already rang.
	expect(t, o.do(http.MethodPatch, reminders+"/"+r.ID, edit), http.StatusOK)
	tickAt(t, context.Background(), n, now.Add(time.Minute))
	if got := n.to(topic); len(got) != 1 {
		t.Errorf("sent %d after the edit came again, want still 1", len(got))
	}
}

func TestAnEditToATimeAlreadyPastWhenItWasMadeDoesNotSend(t *testing.T) {
	o, topic := subscribed(t, "UTC")
	now := time.Now().UTC()
	r := o.madeOffline("call home", once(wall(future(time.UTC, 24*time.Hour))), now.Add(-time.Hour))
	edit := map[string]any{"schedule": once(now.Add(-20 * time.Minute).Format(time.RFC3339)), "edited_at": stamp(now.Add(-10 * time.Minute))}
	expect(t, o.do(http.MethodPatch, reminders+"/"+r.ID, edit), http.StatusBadRequest)
	n := &inbox{}
	tickAt(t, context.Background(), n, now)
	if got := n.to(topic); len(got) != 0 {
		t.Errorf("sent %+v, want nothing", got)
	}
}
