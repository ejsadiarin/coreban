package board_test

import (
	"net/http"
	"slices"
	"testing"
	"time"
)

// boardWeek is a week of a board: its goal and retro note.
type boardWeek struct {
	Week  string  `json:"week"`
	Goal  *string `json:"goal"`
	Retro *string `json:"retro"`
}

// weekReview is a Week review, with each group's card titles.
type weekReview struct {
	boardWeek
	Completed []plannedCard `json:"completed"`
	Slipped   []plannedCard `json:"slipped"`
	Archived  []plannedCard `json:"archived"`
	Remaining []plannedCard `json:"remaining"`
}

func titles(ks []plannedCard) []string {
	out := []string{}
	for _, k := range ks {
		out = append(out, k.Title)
	}
	return out
}

func weekPath(b board, week string) string { return boardPath(b) + "/weeks/" + week }

func (o owner) review(b board, week string) weekReview {
	o.t.Helper()
	return decode[weekReview](o.t, o.must(http.MethodGet, weekPath(b, week)+"/review", nil, http.StatusOK))
}

func TestAWeekHasAnOptionalGoalAndRetroNote(t *testing.T) {
	o, _ := newOwner(t)
	b := o.create("Work")
	o.setCadence(b, "weekly")
	now := thisWeek()

	got := decode[boardWeek](t, o.must(http.MethodGet, weekPath(b, now), nil, http.StatusOK))
	if got.Week != now || got.Goal != nil || got.Retro != nil {
		t.Fatalf("untouched week = %+v, want %s with no goal or retro", got, now)
	}
	got = decode[boardWeek](t, o.must(http.MethodPatch, weekPath(b, now), map[string]any{"goal": "  Ship v1  "}, http.StatusOK))
	if got.Goal == nil || *got.Goal != "Ship v1" || got.Retro != nil {
		t.Errorf("after setting the goal: %+v, want goal Ship v1 and no retro", got)
	}
	got = decode[boardWeek](t, o.must(http.MethodPatch, weekPath(b, now), map[string]any{"retro": "Went well."}, http.StatusOK))
	if got.Goal == nil || *got.Goal != "Ship v1" || got.Retro == nil || *got.Retro != "Went well." {
		t.Errorf("after the retro: %+v, want both", got)
	}
	got = decode[boardWeek](t, o.must(http.MethodPatch, weekPath(b, now), map[string]any{"goal": nil}, http.StatusOK))
	if got.Goal != nil || got.Retro == nil {
		t.Errorf("after clearing the goal: %+v, want only the retro", got)
	}
	if got := decode[boardWeek](t, o.must(http.MethodGet, weekPath(b, weekAfter(now, 1)), nil, http.StatusOK)); got.Goal != nil {
		t.Errorf("next week's goal = %v, want none: one goal per week", *got.Goal)
	}

	if rec := o.do(http.MethodPatch, weekPath(b, "2026-12-01"), map[string]any{"goal": "x"}); rec.Code != http.StatusBadRequest {
		t.Errorf("a Tuesday: status = %d, want 400", rec.Code)
	}
	if rec := o.do(http.MethodPatch, weekPath(b, now), map[string]any{}); rec.Code != http.StatusBadRequest {
		t.Errorf("nothing to change: status = %d, want 400", rec.Code)
	}
	plain := o.create("Home")
	if rec := o.do(http.MethodPatch, weekPath(plain, now), map[string]any{"goal": "x"}); rec.Code != http.StatusConflict {
		t.Errorf("goal on a continuous board: status = %d, want 409", rec.Code)
	}
	them, _ := newOwner(t)
	if rec := them.do(http.MethodPatch, weekPath(b, now), map[string]any{"goal": "mine"}); rec.Code != http.StatusNotFound {
		t.Errorf("another owner's goal: status = %d, want 404", rec.Code)
	}
	if rec := them.do(http.MethodGet, weekPath(b, now)+"/review", nil); rec.Code != http.StatusNotFound {
		t.Errorf("another owner's review: status = %d, want 404", rec.Code)
	}
}

func TestTheGoalAndRetroApplyByEditTime(t *testing.T) {
	o, _ := newOwner(t)
	b := o.create("Work")
	o.setCadence(b, "weekly")
	path := weekPath(b, thisWeek())
	at := time.Now()

	o.must(http.MethodPatch, path, map[string]any{"goal": "new", "retro": "new", "edited_at": stamp(at)}, http.StatusOK)
	got := decode[boardWeek](t, o.must(http.MethodPatch, path,
		map[string]any{"goal": "old", "retro": "newer", "edited_at": stamp(at.Add(-time.Minute))}, http.StatusOK))
	if *got.Goal != "new" || *got.Retro != "new" {
		t.Errorf("an older edit applied: goal %q retro %q", *got.Goal, *got.Retro)
	}
	got = decode[boardWeek](t, o.must(http.MethodPatch, path,
		map[string]any{"retro": "newest", "edited_at": stamp(at.Add(time.Second))}, http.StatusOK))
	if *got.Goal != "new" || *got.Retro != "newest" {
		t.Errorf("a newer retro edit: goal %q retro %q, want new and newest", *got.Goal, *got.Retro)
	}
}

func TestAWeekReviewSortsTheWeeksCardsOnce(t *testing.T) {
	o := newClockedOwner(t)
	b, wb := o.weeklyBoard("Work")
	o.must(http.MethodPatch, weekPath(b, o.week(0)), map[string]any{"goal": "Ship v1"}, http.StatusOK)
	done := o.newCard(wb, map[string]any{"title": "Done"})
	o.newCard(wb, map[string]any{"title": "Slips"})
	shelved := o.newCard(wb, map[string]any{"title": "Shelved"})
	gone := o.newCard(wb, map[string]any{"title": "Deleted"})
	o.mustMove(b, card{ID: done.ID}, wb.Columns[2], 0)
	o.patchCard(b, card{ID: shelved.ID}, map[string]any{"archived": true})
	o.must(http.MethodDelete, cardsPath(b)+"/"+gone.ID, nil, http.StatusNoContent)

	soFar := o.review(b, o.week(0))
	if !slices.Equal(titles(soFar.Remaining), []string{"Slips"}) || len(soFar.Slipped) != 0 {
		t.Errorf("this week so far: remaining %v slipped %v, want [Slips] and none", titles(soFar.Remaining), titles(soFar.Slipped))
	}

	o.advance(1)
	o.must(http.MethodPatch, weekPath(b, o.week(0)), map[string]any{"retro": "Slipped on Slips."}, http.StatusOK)
	r := o.review(b, o.week(0))
	if r.Goal == nil || *r.Goal != "Ship v1" || r.Retro == nil || *r.Retro != "Slipped on Slips." {
		t.Errorf("review goal %v retro %v", r.Goal, r.Retro)
	}
	for group, got := range map[string][]plannedCard{"completed": r.Completed, "slipped": r.Slipped, "archived": r.Archived, "remaining": r.Remaining} {
		want := map[string][]string{"completed": {"Done"}, "slipped": {"Slips"}, "archived": {"Shelved"}, "remaining": {}}[group]
		if !slices.Equal(titles(got), want) {
			t.Errorf("last week's %s = %v, want %v", group, titles(got), want)
		}
	}
	if now := o.review(b, o.week(1)); !slices.Equal(titles(now.Remaining), []string{"Slips"}) {
		t.Errorf("this week's remaining = %v, want [Slips]", titles(now.Remaining))
	}

	// A board switched back to continuous keeps its past reviews.
	o.setCadence(b, "continuous")
	if r := o.review(b, o.week(0)); !slices.Equal(titles(r.Completed), []string{"Done"}) || r.Goal == nil {
		t.Errorf("review after switching back: completed %v goal %v", titles(r.Completed), r.Goal)
	}
}

// A board switched to continuous mid-week: once the week ends, its
// unfinished card is slipped in its review, while the board is continuous
// and after it is weekly again.
func TestAReviewOfAWeekLeftWhileContinuous(t *testing.T) {
	o := newClockedOwner(t)
	b, wb := o.weeklyBoard("Work")
	o.newCard(wb, map[string]any{"title": "Left unfinished"})
	o.setCadence(b, "continuous")
	o.advance(1)

	if r := o.review(b, o.week(0)); !slices.Equal(titles(r.Slipped), []string{"Left unfinished"}) || len(r.Remaining) != 0 {
		t.Errorf("while continuous: slipped %v remaining %v, want [Left unfinished] and none", titles(r.Slipped), titles(r.Remaining))
	}
	o.setCadence(b, "weekly")
	if r := o.review(b, o.week(0)); !slices.Equal(titles(r.Slipped), []string{"Left unfinished"}) {
		t.Errorf("weekly again: slipped %v, want [Left unfinished]", titles(r.Slipped))
	}
	if r := o.review(b, o.week(1)); !slices.Equal(titles(r.Remaining), []string{"Left unfinished"}) {
		t.Errorf("this week: remaining %v, want [Left unfinished]", titles(r.Remaining))
	}
}

func TestAGoalOrRetroIsClearedByBlankAndCapped(t *testing.T) {
	o, _ := newOwner(t)
	b := o.create("Work")
	o.setCadence(b, "weekly")
	path := weekPath(b, thisWeek())
	o.must(http.MethodPatch, path, map[string]any{"goal": "Ship v1", "retro": "Fine."}, http.StatusOK)
	if got := decode[boardWeek](t, o.must(http.MethodPatch, path, map[string]any{"retro": "   "}, http.StatusOK)); got.Retro != nil || got.Goal == nil {
		t.Errorf("a blank retro: %+v, want the retro cleared and the goal kept", got)
	}
	long := make([]rune, 501)
	for i := range long {
		long[i] = 'x'
	}
	if rec := o.do(http.MethodPatch, path, map[string]any{"goal": string(long)}); rec.Code != http.StatusBadRequest {
		t.Errorf("a 501-character goal: status = %d, want 400", rec.Code)
	}
	if rec := o.do(http.MethodPatch, path, map[string]any{"goal": 7}); rec.Code != http.StatusBadRequest {
		t.Errorf("a number goal: status = %d, want 400", rec.Code)
	}
}
