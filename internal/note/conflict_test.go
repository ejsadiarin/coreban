package note_test

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// Two edits of one text made from the same text merge line by line, and
// where both changed the same lines the one that loses is kept as a
// conflict copy, not dropped (coreban#61).

type conflictCopy struct {
	CopyID    string `json:"copy_id"`
	OfID      string `json:"of_id"`
	FirstLine string `json:"first_line"`
}

func (o owner) conflicts() []conflictCopy {
	o.t.Helper()
	rec := o.do(http.MethodGet, "/api/coreban/notes/conflicts", nil)
	if rec.Code != http.StatusOK {
		o.t.Fatalf("conflicts: status = %d, body %s", rec.Code, rec.Body)
	}
	return decode[[]conflictCopy](o.t, rec)
}

func (o owner) read(id string) note {
	o.t.Helper()
	rec := o.do(http.MethodGet, "/api/coreban/notes/"+id, nil)
	if rec.Code != http.StatusOK {
		o.t.Fatalf("get: status = %d, body %s", rec.Code, rec.Body)
	}
	return decode[note](o.t, rec)
}

func TestEditsOfDifferentLinesFromOneTextBothApply(t *testing.T) {
	o, _ := newOwner(t)
	t0 := time.Now().Add(-time.Hour)
	base := "Plan\none\ntwo\nthree"
	n := o.post(base)

	// B, made later, arrives first; A, made earlier from the same text,
	// arrives late. Neither is lost.
	o.edit(n.ID, map[string]any{"text": "Plan\none\ntwo\nTHREE", "base": base, "edited_at": stamp(t0.Add(5 * time.Minute))})
	got := o.edit(n.ID, map[string]any{"text": "Plan\nONE\ntwo\nthree", "base": base, "edited_at": stamp(t0)})
	if got.Text != "Plan\nONE\ntwo\nTHREE" {
		t.Errorf("text = %q, want both edits", got.Text)
	}
	if c := o.conflicts(); len(c) != 0 {
		t.Errorf("conflicts = %+v, want none", c)
	}
}

func TestAnEditFromTheTextAsItIsAppliesWhateverItsTime(t *testing.T) {
	o, _ := newOwner(t)
	n := o.post("v1")
	o.edit(n.ID, map[string]any{"text": "v2", "edited_at": stamp(time.Now())})
	// A slow clock: an hour behind, but made from v2.
	got := o.edit(n.ID, map[string]any{"text": "v3", "base": "v2", "edited_at": stamp(time.Now().Add(-time.Hour))})
	if got.Text != "v3" {
		t.Errorf("text = %q, want v3", got.Text)
	}
}

func TestEditsOfTheSameLinesKeepTheLoserAsAConflictCopy(t *testing.T) {
	o, _ := newOwner(t)
	t0 := time.Now().Add(-time.Hour)
	base := "Plan\ndraft"
	n := o.post(base)

	// The later edit arrives first; the earlier one loses, and is kept.
	o.edit(n.ID, map[string]any{"text": "Plan\nlater", "base": base, "edited_at": stamp(t0.Add(5 * time.Minute))})
	got := o.edit(n.ID, map[string]any{"text": "Plan\nearlier", "base": base, "edited_at": stamp(t0)})
	if got.Text != "Plan\nlater" {
		t.Errorf("text = %q, want the later edit", got.Text)
	}
	c := o.conflicts()
	if len(c) != 1 || c[0].OfID != n.ID {
		t.Fatalf("conflicts = %+v, want one copy of the note", c)
	}
	if copied := o.read(c[0].CopyID); copied.Text != "Plan\nearlier" {
		t.Errorf("copy = %q, want the earlier edit", copied.Text)
	}

	// The other way round: the later edit arrives last, wins, and the text
	// it replaced is kept.
	m := o.post(base)
	o.edit(m.ID, map[string]any{"text": "Plan\nearlier", "base": base, "edited_at": stamp(t0)})
	if got := o.edit(m.ID, map[string]any{"text": "Plan\nlater", "base": base, "edited_at": stamp(t0.Add(time.Minute))}); got.Text != "Plan\nlater" {
		t.Errorf("text = %q, want the later edit", got.Text)
	}
	c = o.conflicts()
	if len(c) != 2 || c[0].OfID != m.ID {
		t.Fatalf("conflicts = %+v, want a copy of the second note first", c)
	}
	if copied := o.read(c[0].CopyID); copied.Text != "Plan\nearlier" {
		t.Errorf("copy = %q, want the replaced text", copied.Text)
	}

	// A copy archived is a copy dealt with.
	o.edit(c[0].CopyID, map[string]any{"archived": true})
	if c := o.conflicts(); len(c) != 1 {
		t.Errorf("conflicts = %+v, want one left", c)
	}
}

func TestAPagesConflictCopyIsAPageTitledAsOne(t *testing.T) {
	o, _ := newOwner(t)
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	base := "Trip\nday one"
	n := o.post(base)
	o.edit(n.ID, map[string]any{"page": true})
	o.edit(n.ID, map[string]any{"text": "Trip\nday 1", "base": base, "edited_at": stamp(t0.Add(time.Minute))})
	o.edit(n.ID, map[string]any{"text": "Trip\nfirst day", "base": base, "edited_at": stamp(t0)})
	c := o.conflicts()
	if len(c) != 1 || c[0].FirstLine != "Trip (conflict copy, 8 Dec 2026 10:00 UTC)" {
		t.Fatalf("conflicts = %+v", c)
	}
	rec := o.do(http.MethodGet, "/api/coreban/notes/"+c[0].CopyID, nil)
	if !strings.Contains(rec.Body.String(), `"page_made_at":"`) {
		t.Errorf("copy = %s, want a page", rec.Body)
	}
}

func TestWithoutABaseTheNewerTextStillWinsWhole(t *testing.T) {
	o, _ := newOwner(t)
	t0 := time.Now().Add(-time.Hour)
	n := o.post("Plan\none\ntwo")
	o.edit(n.ID, map[string]any{"text": "Plan\none\nTWO", "edited_at": stamp(t0.Add(time.Minute))})
	if got := o.edit(n.ID, map[string]any{"text": "Plan\nONE\ntwo", "edited_at": stamp(t0)}); got.Text != "Plan\none\nTWO" {
		t.Errorf("text = %q, want the newer edit whole", got.Text)
	}
	if c := o.conflicts(); len(c) != 0 {
		t.Errorf("conflicts = %+v, want none", c)
	}
}
