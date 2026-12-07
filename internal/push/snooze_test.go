package push_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
)

// A notification's Snooze (web/public/sw.js, coreban#57) creates a one-off
// reminder with the web's id at a JavaScript toISOString() moment, ten
// minutes on: coreban must take that form and send it then.
func TestASnoozeFromANotificationIsSentTenMinutesOn(t *testing.T) {
	o := newOwner(t)
	d := newDevice(t)
	o.subscribe(d)
	tapped := time.Now().UTC()
	at := tapped.Add(10 * time.Minute)
	id := uuid.NewString()
	rec := o.do(http.MethodPost, "/api/coreban/reminders", map[string]any{
		"id":        id,
		"message":   "stretch",
		"schedule":  map[string]any{"kind": "once", "at": at.Format("2006-01-02T15:04:05.000Z")},
		"edited_at": tapped.Format("2006-01-02T15:04:05.000Z"),
	})
	expect(t, rec, http.StatusCreated)
	svc := newPushService()

	if err := tick(t, svc, at.Add(-time.Second)); err != nil {
		t.Fatalf("tick before: %v", err)
	}
	if reqs, _ := svc.pushes(d.endpoint); len(reqs) != 0 {
		t.Fatalf("sent %d before its moment", len(reqs))
	}
	if err := tick(t, svc, at.Add(time.Second)); err != nil {
		t.Fatalf("tick at: %v", err)
	}
	if reqs, _ := svc.pushes(d.endpoint); len(reqs) != 1 {
		t.Errorf("pushes at its moment = %d, want 1", len(reqs))
	}
	// The Outbox resending it (a lost reply) changes nothing.
	expect(t, o.do(http.MethodPost, "/api/coreban/reminders", map[string]any{
		"id": id, "message": "stretch", "schedule": map[string]any{"kind": "once", "at": at.Format(time.RFC3339Nano)},
	}), http.StatusOK)
}
