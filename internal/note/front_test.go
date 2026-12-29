package note_test

import (
	"net/http"
	"testing"
	"time"
)

type fronted struct {
	Text      string    `json:"text"`
	Front     string    `json:"front"`
	PostedAt  time.Time `json:"posted_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// A page's front matter is kept beside its text, and its date moves the
// page in the Feed (coreban#78).
func TestAPagesFrontMatterLeavesItsTextAndMovesItsDate(t *testing.T) {
	o, _ := newOwner(t)
	const text = "A saved post\n\n---\n\n> quoted, as it came"
	n := o.post(text)
	o.makePage(n.ID, true, time.Now())
	set := func(front string, at time.Time) fronted {
		t.Helper()
		rec := o.patch(n.ID, map[string]any{"front": front, "edited_at": stamp(at)})
		if rec.Code != http.StatusOK {
			t.Fatalf("front: status = %d, body %s", rec.Code, rec.Body)
		}
		return decode[fronted](t, rec)
	}
	before := decode[fronted](t, o.do(http.MethodGet, "/api/coreban/notes/"+n.ID, nil))

	got := set("tags:\n  - AI", time.Now())
	if got.Front != "tags:\n  - AI" || got.Text != text || !got.PostedAt.Equal(before.PostedAt) {
		t.Errorf("tagged = %+v, want its text and date as they were", got)
	}
	got = set("core_id: x\r\ndate: 2026-01-05T7:30\r\ntags:\r\n  - AI\r\n", time.Now())
	if got.Front != "date: 2026-01-05T7:30\ntags:\n  - AI" || got.PostedAt.Minute() != 30 || got.Text != text {
		t.Errorf("dated = %+v, want the date moved, the vault's key dropped", got)
	}
	if d := time.Date(2026, 1, 5, 7, 30, 0, 0, time.UTC).Sub(got.PostedAt).Abs(); d > 14*time.Hour {
		t.Errorf("posted_at = %v, want 5 Jan 07:30 in the owner's zone", got.PostedAt)
	}
	if late := set("date: 2999-01-01", time.Now()); late.PostedAt.After(time.Now()) || late.Front != "date: 2999-01-01" {
		t.Errorf("a date to come = %+v, want the note no later than now", late)
	}
	moved := set("date: 2026-01-05T7:30", time.Now())
	if again := set("date: 2999-01-01\ntags: [x]", time.Now()); again.PostedAt.Equal(moved.PostedAt) {
		t.Error("a changed date moved nothing")
	} else if tagged := set("date: 2999-01-01\ntags: [y]", time.Now()); !tagged.PostedAt.Equal(again.PostedAt) {
		t.Errorf("a tag moved the note from %v to %v", again.PostedAt, tagged.PostedAt)
	}
	if old := set("tags: [old]", time.Now().Add(-time.Hour)); old.Front != "date: 2999-01-01\ntags: [y]" {
		t.Errorf("an older edit won: %+v", old)
	}
	if rec := o.patch(n.ID, map[string]any{"front": "a: 1\n---\nb: 2"}); rec.Code != http.StatusBadRequest {
		t.Errorf("a --- line: status = %d, want 400", rec.Code)
	}
}
