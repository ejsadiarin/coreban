package note_test

import (
	"strings"
	"testing"
	"time"
)

// A pinned note keeps its place in the Feed and carries when it was
// pinned; the Feed can be narrowed to pinned notes (coreban#50).

type pinned struct {
	ID         string  `json:"id"`
	Text       string  `json:"text"`
	PinnedAt   *string `json:"pinned_at"`
	ArchivedAt *string `json:"archived_at"`
}

func (o owner) pin(id string, on bool, at time.Time) pinned {
	o.t.Helper()
	rec := o.patch(id, map[string]any{"pinned": on, "edited_at": stamp(at)})
	if rec.Code != 200 {
		o.t.Fatalf("pin %v: status = %d, body %s", on, rec.Code, rec.Body)
	}
	return decode[pinned](o.t, rec)
}

func TestANoteIsPinnedAndUnpinnedThroughItsEdit(t *testing.T) {
	o, _ := newOwner(t)
	n := o.post("keep this close")
	if got := o.pin(n.ID, true, time.Now()); got.PinnedAt == nil || got.Text != "keep this close" {
		t.Fatalf("pinned note = %+v, want pinned_at set and its text kept", got)
	}
	if got := o.pin(n.ID, false, time.Now()); got.PinnedAt != nil {
		t.Errorf("unpinned note = %+v, want pinned_at null", got)
	}
}

func TestAnOlderUnpinDoesNotUndoANewerPin(t *testing.T) {
	o, _ := newOwner(t)
	t0 := time.Now().Add(-time.Hour)
	n := o.post("v1")
	o.pin(n.ID, true, t0.Add(2*time.Minute))
	if got := o.pin(n.ID, false, t0.Add(time.Minute)); got.PinnedAt == nil {
		t.Errorf("note = %+v, want it still pinned", got)
	}
	// And pinning again keeps when it was first pinned.
	first := o.pin(n.ID, true, t0.Add(3*time.Minute)).PinnedAt
	if again := o.pin(n.ID, true, t0.Add(4*time.Minute)).PinnedAt; *again != *first {
		t.Errorf("pinned_at = %s, want it kept at %s", *again, *first)
	}
}

func TestTheFeedNarrowsToPinnedNotesInFeedOrder(t *testing.T) {
	o, _ := newOwner(t)
	now := time.Now()
	a := o.post("first")
	o.post("not pinned")
	b := o.post("second")
	c := o.post("archived")
	// Pinned in the other order: the view keeps Feed order.
	o.pin(b.ID, true, now)
	o.pin(a.ID, true, now)
	o.pin(c.ID, true, now)
	o.edit(c.ID, map[string]any{"archived": true})

	if got := joined(o.feed("?pinned=only").Notes); got != "first,second" {
		t.Errorf("pinned view = %s, want first,second", got)
	}
	if got := joined(o.feed("?pinned=only&archived=include").Notes); got != "first,second,archived" {
		t.Errorf("pinned view with archived = %s, want first,second,archived", got)
	}
	p := o.feed("?pinned=only&limit=1")
	if got := joined(p.Notes); got != "second" || p.Older == nil {
		t.Fatalf("first page = %s (older %v), want second with an older page", got, p.Older)
	}
	if got := joined(o.feed("?pinned=only&limit=1&before=" + *p.Older).Notes); got != "first" {
		t.Errorf("older page = %s, want first", got)
	}
	if rec := o.do("GET", "/api/coreban/notes?pinned=yes", nil); rec.Code != 400 {
		t.Errorf("pinned=yes: status = %d, want 400", rec.Code)
	}
}

func TestASearchNarrowsToPinnedNotes(t *testing.T) {
	o, _ := newOwner(t)
	a := o.post("router password")
	o.post("router firmware")
	o.pin(a.ID, true, time.Now())
	if got := joined(o.search(map[string]any{"q": "router", "pinned": "only"}).Notes); got != "router password" {
		t.Errorf("pinned search = %s, want router password", got)
	}
}

func joined(ns []note) string { return strings.Join(texts(ns), ",") }
