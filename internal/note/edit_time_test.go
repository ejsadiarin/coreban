package note_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
)

// A note's edits apply field by field by the device's edit time, so the
// latest edit of each field wins whatever order they arrive in (ADR-0007).

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func (o owner) edit(id string, body map[string]any) note {
	o.t.Helper()
	rec := o.patch(id, body)
	if rec.Code != http.StatusOK {
		o.t.Fatalf("edit %v: status = %d, body %s", body, rec.Code, rec.Body)
	}
	return decode[note](o.t, rec)
}

func TestEditsToDifferentFieldsArrivingOutOfOrderBothApply(t *testing.T) {
	o, _ := newOwner(t)
	t0 := time.Now().Add(-time.Hour)

	// Archived on one device, then edited on another that was offline
	// before it heard: the older text edit still applies.
	n := o.post("draft")
	o.edit(n.ID, map[string]any{"archived": true, "edited_at": stamp(t0.Add(2 * time.Minute))})
	got := o.edit(n.ID, map[string]any{"text": "final", "edited_at": stamp(t0.Add(time.Minute))})
	if got.Text != "final" || got.ArchivedAt == nil {
		t.Errorf("note = %+v, want the new text and still archived", got)
	}

	// And the other way round.
	m := o.post("draft")
	o.edit(m.ID, map[string]any{"text": "final", "edited_at": stamp(t0.Add(2 * time.Minute))})
	got = o.edit(m.ID, map[string]any{"archived": true, "edited_at": stamp(t0.Add(time.Minute))})
	if got.Text != "final" || got.ArchivedAt == nil {
		t.Errorf("note = %+v, want the new text and archived", got)
	}
}

func TestTheOlderOfTwoEditsToOneFieldIsIgnored(t *testing.T) {
	o, _ := newOwner(t)
	t0 := time.Now().Add(-time.Hour)
	n := o.post("v1")
	o.edit(n.ID, map[string]any{"text": "v3", "edited_at": stamp(t0.Add(3 * time.Minute))})
	if got := o.edit(n.ID, map[string]any{"text": "v2", "edited_at": stamp(t0.Add(2 * time.Minute))}); got.Text != "v3" {
		t.Errorf("text = %q, want the later edit v3", got.Text)
	}
	if got := o.edit(n.ID, map[string]any{"text": "v3 again", "edited_at": stamp(t0.Add(3 * time.Minute))}); got.Text != "v3 again" {
		t.Errorf("text = %q, want an equal edit time to apply", got.Text)
	}

	// Archived is a field too: an older restore loses to a later archive.
	o.edit(n.ID, map[string]any{"archived": true, "edited_at": stamp(t0.Add(5 * time.Minute))})
	if got := o.edit(n.ID, map[string]any{"archived": false, "edited_at": stamp(t0.Add(4 * time.Minute))}); got.ArchivedAt == nil {
		t.Errorf("note = %+v, want it still archived", got)
	}
}

func TestAnEditTimeInTheFutureIsCappedAtNow(t *testing.T) {
	o, _ := newOwner(t)
	n := o.post("v1")
	o.edit(n.ID, map[string]any{"text": "fast clock", "edited_at": stamp(time.Now().Add(24 * time.Hour))})
	time.Sleep(5 * time.Millisecond)
	if got := o.edit(n.ID, map[string]any{"text": "real clock", "edited_at": stamp(time.Now())}); got.Text != "real clock" {
		t.Errorf("text = %q, want a later edit to beat the capped one", got.Text)
	}
	// No edit time is now: it beats an edit made an hour ago.
	o.edit(n.ID, map[string]any{"text": "plain"})
	if got := o.edit(n.ID, map[string]any{"text": "stale", "edited_at": stamp(time.Now().Add(-time.Hour))}); got.Text != "plain" {
		t.Errorf("text = %q, want the edit without a time (now) kept", got.Text)
	}
}

func TestAnEditNeedsAnRFC3339EditTimeAndANoteThatIsThere(t *testing.T) {
	o, _ := newOwner(t)
	n := o.post("hi")
	if rec := o.patch(n.ID, map[string]any{"text": "x", "edited_at": "yesterday"}); rec.Code != http.StatusBadRequest {
		t.Errorf("bad edited_at: status = %d, want 400", rec.Code)
	}
	if rec := o.do(http.MethodDelete, "/api/coreban/notes/"+n.ID, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: status = %d", rec.Code)
	}
	if rec := o.patch(n.ID, map[string]any{"text": "x", "edited_at": stamp(time.Now())}); rec.Code != http.StatusNotFound {
		t.Errorf("edit of a deleted note: status = %d, want 404", rec.Code)
	}
	if rec := o.patch(uuid.NewString(), map[string]any{"archived": true}); rec.Code != http.StatusNotFound {
		t.Errorf("edit of a missing note: status = %d, want 404", rec.Code)
	}
}

func TestArchivingAgainDoesNotLetALaterEditIntoAnArchivedNote(t *testing.T) {
	o, _ := newOwner(t)
	t0 := time.Now().Add(-time.Hour)
	n := o.post("draft")
	o.edit(n.ID, map[string]any{"archived": true, "edited_at": stamp(t0.Add(3 * time.Minute))})
	o.edit(n.ID, map[string]any{"archived": true, "edited_at": stamp(t0.Add(5 * time.Minute))})
	// Made at t0+4m, after the note was archived at t0+3m.
	if rec := o.patch(n.ID, map[string]any{"text": "while archived", "edited_at": stamp(t0.Add(4 * time.Minute))}); rec.Code != http.StatusConflict {
		t.Errorf("edit made while archived: status = %d, want 409", rec.Code)
	}
}

func TestACardArchivedThroughItsNoteStaysArchivedAgainstAnOlderRestore(t *testing.T) {
	o, _ := newOwner(t)
	t0 := time.Now().Add(-time.Hour)
	rec := o.do(http.MethodPost, "/api/coreban/boards", map[string]string{"name": "Home"})
	b := decode[struct {
		ID      string `json:"id"`
		Columns []struct {
			ID string `json:"id"`
		} `json:"columns"`
	}](t, rec)
	rec = o.do(http.MethodPost, "/api/coreban/boards/"+b.ID+"/cards",
		map[string]any{"column_id": b.Columns[0].ID, "title": "Fix the NAS", "note": "new", "edited_at": stamp(t0)})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create card: status = %d, body %s", rec.Code, rec.Body)
	}
	cardPath := "/api/coreban/boards/" + b.ID + "/cards/" + decode[note](t, rec).ID
	feed := o.linkedFeed()
	o.edit(feed[len(feed)-1].ID, map[string]any{"archived": true, "edited_at": stamp(t0.Add(3 * time.Minute))})

	rec = o.do(http.MethodPatch, cardPath, map[string]any{"archived": false, "edited_at": stamp(t0.Add(2 * time.Minute))})
	if got := decode[note](t, rec); rec.Code != http.StatusOK || got.ArchivedAt == nil {
		t.Errorf("older restore: status = %d, body %s; want the card still archived", rec.Code, rec.Body)
	}
}
