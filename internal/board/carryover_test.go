package board_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/testharness"
)

// clockedOwner is an owner whose coreban runs on a clock the test moves,
// starting on a Wednesday at noon UTC three weeks before this one.
type clockedOwner struct {
	owner
	now *time.Time
	// start is the Monday of the week the clock starts in.
	start string
}

func newClockedOwner(t *testing.T) clockedOwner { return newClockedOwnerIn(t, "") }

// newClockedOwnerIn is a clocked owner whose timezone at the gateway is tz.
func newClockedOwnerIn(t *testing.T, tz string) clockedOwner {
	t.Helper()
	id := testharness.Identity{Owner: uuid.New(), Scopes: []string{"coreban:read", "coreban:write"}, Timezone: tz}
	s := testharness.Server(t, id)
	start, _ := time.Parse(time.DateOnly, weekAfter(thisWeek(), -3))
	now := start.Add(2*24*time.Hour + 12*time.Hour)
	s.Weeks.Now = func() time.Time { return now }
	return clockedOwner{owner: owner{t: t, h: s.Routes(), id: id}, now: &now, start: start.Format(time.DateOnly)}
}

// week is the Monday n weeks after the clock's first week.
func (o clockedOwner) week(n int) string { return weekAfter(o.start, n) }

func (o clockedOwner) advance(weeks int) { *o.now = o.now.AddDate(0, 0, 7*weeks) }

// slippedCard is a planned card with the weeks it slipped out of.
type slippedCard struct {
	plannedCard
	Slipped []string `json:"slipped"`
}

func (o clockedOwner) card(b board, title string) slippedCard {
	o.t.Helper()
	rec := o.do(http.MethodGet, cardsPath(b), nil)
	for _, k := range decode[[]slippedCard](o.t, rec) {
		if k.Title == title {
			return k
		}
	}
	rec = o.do(http.MethodGet, cardsPath(b)+"?archived=true", nil)
	for _, k := range decode[[]slippedCard](o.t, rec) {
		if k.Title == title {
			return k
		}
	}
	o.t.Fatalf("no card %q", title)
	return slippedCard{}
}

func (o clockedOwner) weeklyBoard(name string) (board, weeklyBoard) {
	o.t.Helper()
	b := o.create(name)
	return b, o.setCadence(b, "weekly")
}

func TestAnUnfinishedCardCarriesOverWhenItsWeekEnds(t *testing.T) {
	o := newClockedOwner(t)
	b, wb := o.weeklyBoard("Work")
	o.newCard(wb, map[string]any{"title": "Ship v1"})
	won := o.newCard(wb, map[string]any{"title": "Quick win"})
	o.mustMove(b, card{ID: won.ID}, wb.Columns[2], 0)
	shelved := o.newCard(wb, map[string]any{"title": "Shelved"})
	o.patchCard(b, card{ID: shelved.ID}, map[string]any{"archived": true})

	o.advance(1)

	k := o.card(b, "Ship v1")
	if k.plannedWeek() != o.week(1) || !slices.Equal(k.Weeks, []string{o.week(0), o.week(1)}) || !slices.Equal(k.Slipped, []string{o.week(0)}) {
		t.Errorf("unfinished card after its week: week %s weeks %v slipped %v; want %s, [%s %s], [%s]",
			k.plannedWeek(), k.Weeks, k.Slipped, o.week(1), o.week(0), o.week(1), o.week(0))
	}
	for _, title := range []string{"Quick win", "Shelved"} {
		if k := o.card(b, title); k.plannedWeek() != o.week(0) || len(k.Slipped) != 0 {
			t.Errorf("%s: week %s slipped %v, want it to stay in %s", title, k.plannedWeek(), k.Slipped, o.week(0))
		}
	}
	if got := titlesIn(o.weekly(b, "")); !slices.Equal(got, []string{"Ship v1"}) {
		t.Errorf("this week = %v, want [Ship v1]", got)
	}
	if got := titlesIn(o.weekly(b, "?week="+o.week(0))); !slices.Equal(got, []string{"Quick win"}) {
		t.Errorf("last week = %v, want [Quick win]", got)
	}
}

// Nothing reads the board while three weeks pass; the card is then
// completed. It still slipped out of each week it passed through.
func TestCarryOverAcrossSeveralWeeksNeedsNoReads(t *testing.T) {
	o := newClockedOwner(t)
	b, wb := o.weeklyBoard("Work")
	k := o.newCard(wb, map[string]any{"title": "Fix the NAS"})

	o.advance(3)
	o.mustMove(b, card{ID: k.ID}, wb.Columns[2], 0)

	got := o.card(b, "Fix the NAS")
	if got.plannedWeek() != o.week(3) ||
		!slices.Equal(got.Weeks, []string{o.week(0), o.week(1), o.week(2), o.week(3)}) ||
		!slices.Equal(got.Slipped, []string{o.week(0), o.week(1), o.week(2)}) {
		t.Errorf("after three weeks: week %s weeks %v slipped %v", got.plannedWeek(), got.Weeks, got.Slipped)
	}
}

func TestACardReopenedAfterItsWeekComesBackWithoutSlipping(t *testing.T) {
	o := newClockedOwner(t)
	b, wb := o.weeklyBoard("Work")
	k := o.newCard(wb, map[string]any{"title": "Ship v1"})
	o.mustMove(b, card{ID: k.ID}, wb.Columns[2], 0)

	o.advance(2)
	for _, week := range []any{nil, o.week(2), o.week(3)} {
		if rec := o.plan(wb, k, week); rec.Code != http.StatusConflict {
			t.Errorf("plan a completed card out of an ended week into %v: status = %d, want 409", week, rec.Code)
		}
	}
	rec := o.move(b, card{ID: k.ID}, column{ID: wb.Columns[0].ID}, 0)
	if moved := decode[slippedCard](t, rec); moved.plannedWeek() != o.week(2) {
		t.Errorf("the reopening move's response shows week %s, want %s", moved.plannedWeek(), o.week(2))
	}

	got := o.card(b, "Ship v1")
	if got.plannedWeek() != o.week(2) || !slices.Equal(got.Weeks, []string{o.week(0), o.week(2)}) || len(got.Slipped) != 0 {
		t.Errorf("reopened card: week %s weeks %v slipped %v; want %s, [%s %s], none",
			got.plannedWeek(), got.Weeks, got.Slipped, o.week(2), o.week(0), o.week(2))
	}
}

func TestWeeksABoardSpendsContinuousAreNotSlips(t *testing.T) {
	o := newClockedOwner(t)
	b, wb := o.weeklyBoard("Work")
	o.newCard(wb, map[string]any{"title": "Ship v1"})
	o.setCadence(b, "continuous")

	o.advance(2)
	o.setCadence(b, "weekly")

	// It slips out of the week it was left in, not the continuous weeks.
	got := o.card(b, "Ship v1")
	if got.plannedWeek() != o.week(2) || !slices.Equal(got.Weeks, []string{o.week(0), o.week(2)}) ||
		!slices.Equal(got.Slipped, []string{o.week(0)}) {
		t.Errorf("after two continuous weeks: week %s weeks %v slipped %v; want %s, [%s %s], [%s]",
			got.plannedWeek(), got.Weeks, got.Slipped, o.week(2), o.week(0), o.week(2), o.week(0))
	}
}

// Archiving a card through its note counts its carry-over first; restoring
// it later brings it into this week.
func TestACardArchivedAndRestoredThroughItsNoteFollowsTheWeeks(t *testing.T) {
	o := newClockedOwner(t)
	b, wb := o.weeklyBoard("Work")
	k := o.newCard(wb, map[string]any{"title": "Ship v1", "note": "new"})
	notePath := "/api/coreban/notes/" + o.noteOf(k.ID)

	o.advance(1)
	o.must(http.MethodPatch, notePath, map[string]any{"archived": true}, http.StatusOK)
	if got := o.card(b, "Ship v1"); got.plannedWeek() != o.week(1) || !slices.Equal(got.Slipped, []string{o.week(0)}) {
		t.Errorf("archived through its note: week %s slipped %v; want %s, [%s]", got.plannedWeek(), got.Slipped, o.week(1), o.week(0))
	}

	o.advance(2)
	o.must(http.MethodPatch, notePath, map[string]any{"archived": false}, http.StatusOK)
	if got := o.card(b, "Ship v1"); got.plannedWeek() != o.week(3) || !slices.Equal(got.Slipped, []string{o.week(0)}) {
		t.Errorf("restored through its note: week %s slipped %v; want %s, [%s]", got.plannedWeek(), got.Slipped, o.week(3), o.week(0))
	}
}

// noteOf is the id of the Feed note linked to card id.
func (o clockedOwner) noteOf(cardID string) string {
	o.t.Helper()
	rec := o.do(http.MethodGet, "/api/coreban/notes", nil)
	page := decode[struct {
		Notes []struct {
			ID   string `json:"id"`
			Link *struct {
				Card *struct {
					ID string `json:"id"`
				} `json:"card"`
			} `json:"link"`
		} `json:"notes"`
	}](o.t, rec)
	for _, n := range page.Notes {
		if n.Link != nil && n.Link.Card != nil && n.Link.Card.ID == cardID {
			return n.ID
		}
	}
	o.t.Fatalf("no note for card %s in %s", cardID, rec.Body)
	return ""
}
