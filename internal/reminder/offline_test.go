package reminder_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Reminders through the web's Outbox queue (ADR-0007): creates take the
// web's id, edits apply field by field by edit time, and a reminder made
// offline whose time passed before it synced is sent once if that was
// less than a day ago.

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func TestAReminderCreatedWithTheWebsIdIsCreatedOnce(t *testing.T) {
	o, _ := newOwner(t)
	id := uuid.NewString()
	at := wall(future(time.UTC, 2*time.Hour))
	rec := o.do(http.MethodPost, reminders, map[string]any{"id": id, "message": "first", "schedule": once(at)})
	expect(t, rec, http.StatusCreated)
	if got := decode[item](t, rec); got.ID != id {
		t.Fatalf("id = %s, want the web's %s", got.ID, id)
	}
	rec = o.do(http.MethodPost, reminders, map[string]any{"id": id, "message": "resent", "schedule": once(at)})
	expect(t, rec, http.StatusOK)
	if got := decode[item](t, rec); got.ID != id || got.Message != "first" {
		t.Errorf("resend = %+v, want the reminder as it was", got)
	}
	if got := o.list(); len(got) != 1 {
		t.Errorf("reminders = %+v, want one", got)
	}
}

func TestAReminderIdMustBeAUUIDAndNotAnotherOwners(t *testing.T) {
	o, _ := newOwner(t)
	other, _ := newOwner(t)
	at := wall(future(time.UTC, 2*time.Hour))
	theirs := other.create("their secret", at)
	for _, bad := range []string{"nope", "", uuid.Nil.String()} {
		rec := o.do(http.MethodPost, reminders, map[string]any{"id": bad, "message": "x", "schedule": once(at)})
		expect(t, rec, http.StatusBadRequest)
	}
	rec := o.do(http.MethodPost, reminders, map[string]any{"id": theirs.ID, "message": "x", "schedule": once(at)})
	expect(t, rec, http.StatusConflict)
	if strings.Contains(rec.Body.String(), "secret") {
		t.Errorf("409 body %s reveals their reminder", rec.Body)
	}
	if got := o.list(); len(got) != 0 {
		t.Errorf("reminders = %+v, want none", got)
	}
	if got := other.list(); len(got) != 1 || got[0].Message != "their secret" {
		t.Errorf("their reminders = %+v, want theirs untouched", got)
	}
}

func TestReminderEditsApplyFieldByFieldByEditTime(t *testing.T) {
	o, _ := newOwner(t)
	t0 := time.Now().Add(-time.Hour)
	at := future(time.UTC, 5*time.Hour)
	rec := o.do(http.MethodPost, reminders, map[string]any{"message": "v1", "schedule": once(wall(at)), "edited_at": stamp(t0)})
	expect(t, rec, http.StatusCreated)
	path := reminders + "/" + decode[item](t, rec).ID

	later := future(time.UTC, 9*time.Hour)
	expect(t, o.do(http.MethodPatch, path, map[string]any{"message": "v3", "edited_at": stamp(t0.Add(3 * time.Minute))}), http.StatusOK)
	rec = o.do(http.MethodPatch, path, map[string]any{"message": "v2", "schedule": once(wall(later)), "edited_at": stamp(t0.Add(2 * time.Minute))})
	expect(t, rec, http.StatusOK)
	got := decode[item](t, rec)
	if got.Message != "v3" || got.Schedule.At != later.Format(time.RFC3339) {
		t.Errorf("reminder = %+v, want message v3 kept and the schedule moved to %s", got, later.Format(time.RFC3339))
	}

	// A future edit time is capped at now, so a later real edit wins.
	expect(t, o.do(http.MethodPatch, path, map[string]any{"message": "fast clock", "edited_at": stamp(time.Now().Add(24 * time.Hour))}), http.StatusOK)
	time.Sleep(5 * time.Millisecond)
	if got := decode[item](t, o.do(http.MethodPatch, path, map[string]any{"message": "real clock"})); got.Message != "real clock" {
		t.Errorf("message = %q, want the later edit to beat the capped one", got.Message)
	}

	expect(t, o.do(http.MethodPatch, path, map[string]any{"message": "x", "edited_at": "soon"}), http.StatusBadRequest)
	expect(t, o.do(http.MethodDelete, path, nil), http.StatusNoContent)
	expect(t, o.do(http.MethodPatch, path, map[string]any{"message": "x", "edited_at": stamp(time.Now())}), http.StatusNotFound)
}

func TestAReminderForACardThatIsGoneIsNotFound(t *testing.T) {
	o, _ := newOwner(t)
	b := o.board()
	k := o.card(b, "Soon gone")
	expect(t, o.do(http.MethodDelete, cardURL(k), nil), http.StatusNoContent)
	at := wall(future(time.UTC, time.Hour))
	expect(t, o.do(http.MethodPost, reminders, map[string]any{"message": "x", "schedule": once(at), "card_id": k.ID}), http.StatusNotFound)
	if got := o.list(); len(got) != 0 {
		t.Errorf("reminders = %+v, want none", got)
	}
}

// madeOffline creates a reminder as the web's queue sends it: made at
// made, arriving now.
func (o owner) madeOffline(message string, sched map[string]any, made time.Time) item {
	o.t.Helper()
	rec := o.do(http.MethodPost, reminders, map[string]any{"message": message, "schedule": sched, "edited_at": stamp(made)})
	expect(o.t, rec, http.StatusCreated)
	return decode[item](o.t, rec)
}

func TestAOneOffMadeOfflineSendsLateOnceWithinADay(t *testing.T) {
	o, topic := subscribed(t, "UTC")
	now := time.Now().UTC()
	made := now.Add(-25 * time.Hour)
	ctx := context.Background()

	// Just inside the window: its moment passed 23h59m ago.
	inside := now.Add(-24*time.Hour + time.Minute).Truncate(time.Minute).Add(time.Minute)
	r := o.madeOffline("inside", once(wall(inside)), made)
	if r.NextFireAt == nil {
		t.Fatalf("reminder = %+v, want its late moment kept as next", r)
	}
	// Just outside: 24h01m ago.
	outside := now.Add(-24*time.Hour - time.Minute).Truncate(time.Minute)
	if r := o.madeOffline("outside", once(wall(outside)), made); r.NextFireAt != nil {
		t.Errorf("reminder = %+v, want nothing left to send", r)
	}

	n := &inbox{}
	tickAt(t, ctx, n, time.Now())
	tickAt(t, ctx, n, time.Now().Add(time.Minute))
	got := n.to(topic)
	if len(got) != 1 || got[0].Message != "inside" || !got[0].Late {
		t.Errorf("sent %+v, want only the reminder inside the window, once, late", got)
	}

	// Made offline, but its moment was already past when it was made.
	rec := o.do(http.MethodPost, reminders, map[string]any{"message": "x", "schedule": once(wall(made.Add(-time.Hour))), "edited_at": stamp(made)})
	expect(t, rec, http.StatusBadRequest)
}

func TestARecurringReminderMadeOfflineSendsItsFirstTimeLateWithinADay(t *testing.T) {
	o, topic := subscribed(t, "UTC")
	now := time.Now().UTC()
	ctx := context.Background()
	hhmm := func(t time.Time) string { return t.Format("15:04") }

	// Made 25h ago; its first time, 23h ago, is inside the window.
	first := now.Add(-23 * time.Hour).Truncate(time.Minute)
	r := o.madeOffline("inside", daily(hhmm(first)), now.Add(-25*time.Hour))
	if next := parseNext(t, r); !next.Equal(first) {
		t.Errorf("next = %s, want the late first time %s", next, first)
	}
	// Made 26h ago; its first time, 25h ago, is outside: the next comes.
	late := now.Add(-25 * time.Hour).Truncate(time.Minute)
	r = o.madeOffline("outside", daily(hhmm(late)), now.Add(-26*time.Hour))
	if next := parseNext(t, r); !next.After(now) {
		t.Errorf("next = %s, want the next time after now", next)
	}

	n := &inbox{}
	tickAt(t, ctx, n, now)
	tickAt(t, ctx, n, now.Add(time.Minute))
	got := n.to(topic)
	if len(got) != 1 || got[0].Message != "inside" || !got[0].At.Equal(first) {
		t.Fatalf("sent %+v, want only the first time inside the window, once", got)
	}
	// It carries on with its schedule, a day after the late one.
	tickAt(t, ctx, n, first.Add(24*time.Hour))
	if got := n.to(topic); len(got) != 2 || !got[1].At.Equal(first.Add(24*time.Hour)) {
		t.Errorf("sent %+v, want the next day's time too", got)
	}
}

func TestADueScheduleChangesOnlyWithTheCardItCameFrom(t *testing.T) {
	o, _ := newOwner(t)
	t0 := time.Now().Add(-time.Hour)
	b := o.board()
	a, bk, c := o.card(b, "A"), o.card(b, "B"), o.card(b, "C")
	o.patchCard(bk, map[string]any{"due": map[string]string{"at": stamp(time.Now().Add(72 * time.Hour))}})
	at := wall(future(time.UTC, 5*time.Hour))
	rec := o.do(http.MethodPost, reminders, map[string]any{"message": "x", "schedule": once(at), "card_id": a.ID, "edited_at": stamp(t0)})
	expect(t, rec, http.StatusCreated)
	r := decode[item](t, rec)
	path := reminders + "/" + r.ID
	expect(t, o.do(http.MethodPatch, path, map[string]any{"card_id": c.ID, "edited_at": stamp(t0.Add(2 * time.Minute))}), http.StatusOK)

	// Made before the move to C: its card loses, so its due schedule must too.
	rec = o.do(http.MethodPatch, path, map[string]any{"card_id": bk.ID, "schedule": map[string]any{"kind": "due"}, "edited_at": stamp(t0.Add(time.Minute))})
	expect(t, rec, http.StatusOK)
	got := decode[item](t, rec)
	if got.Card == nil || got.Card.ID != c.ID || got.Schedule.At != r.Schedule.At {
		t.Errorf("reminder = %+v, want it still on C at its old time %s", got, r.Schedule.At)
	}
}
