package board_test

import (
	"net/http"
	"slices"
	"testing"
	"time"
)

// thisWeekPage is the This week read: every weekly board's current week.
type thisWeekPage struct {
	Week   string `json:"week"`
	Boards []struct {
		weeklyBoard
		Name string  `json:"name"`
		Goal *string `json:"goal"`
	} `json:"boards"`
}

const thisWeekPath = "/api/coreban/boards/this-week"

func (o owner) thisWeek() thisWeekPage {
	o.t.Helper()
	return decode[thisWeekPage](o.t, o.must(http.MethodGet, thisWeekPath, nil, http.StatusOK))
}

func TestThisWeekShowsEveryWeeklyBoardsCurrentWeek(t *testing.T) {
	o := newClockedOwner(t)
	work, ww := o.weeklyBoard("Work")
	home, hw := o.weeklyBoard("Home")
	o.create("Reading list") // continuous: not on the page
	o.must(http.MethodPatch, weekPath(work, o.week(0)), map[string]any{"goal": "Ship v1"}, http.StatusOK)

	o.newCard(ww, map[string]any{"title": "Ship v1"})
	o.newCard(ww, map[string]any{"title": "Next week", "week": o.week(1)})
	o.newCard(ww, map[string]any{"title": "Someday", "week": nil})
	shelved := o.newCard(ww, map[string]any{"title": "Shelved"})
	o.patchCard(work, card{ID: shelved.ID}, map[string]any{"archived": true})
	fixed := o.newCard(hw, map[string]any{"title": "Fix the sink"})
	o.mustMove(home, card{ID: fixed.ID}, hw.Columns[2], 0)
	o.newCard(hw, map[string]any{"title": "Mow the lawn"})

	page := o.thisWeek()
	if page.Week != o.week(0) {
		t.Errorf("week = %s, want %s", page.Week, o.week(0))
	}
	if len(page.Boards) != 2 || page.Boards[0].Name != "Work" || page.Boards[1].Name != "Home" {
		t.Fatalf("boards = %+v, want Work and Home only, oldest first", page.Boards)
	}
	w, h := page.Boards[0], page.Boards[1]
	if w.Goal == nil || *w.Goal != "Ship v1" || h.Goal != nil {
		t.Errorf("goals: work %v home %v, want Ship v1 and none", w.Goal, h.Goal)
	}
	if got := titlesIn(w.weeklyBoard); !slices.Equal(got, []string{"Ship v1"}) {
		t.Errorf("work this week = %v, want [Ship v1]", got)
	}
	if len(h.Columns) != 3 || h.Columns[2].ID != hw.Columns[2].ID || len(h.Columns[2].Cards) != 1 || h.Columns[2].Cards[0].Title != "Fix the sink" {
		t.Errorf("home's columns = %+v, want its own three with Fix the sink in Done", h.Columns)
	}
	if h.Week == nil || *h.Week != o.week(0) {
		t.Errorf("home's week = %v, want %s", h.Week, o.week(0))
	}

	// Nothing read the boards as the week ended: the page carries over first.
	o.advance(1)
	page = o.thisWeek()
	if page.Week != o.week(1) || page.Boards[0].Goal != nil {
		t.Errorf("next week: week %s goal %v, want %s and no goal yet", page.Week, page.Boards[0].Goal, o.week(1))
	}
	if got := titlesIn(page.Boards[0].weeklyBoard); !slices.Equal(got, []string{"Ship v1", "Next week"}) {
		t.Errorf("work next week = %v, want the carried-over card and the planned one", got)
	}
	if got := titlesIn(page.Boards[1].weeklyBoard); !slices.Equal(got, []string{"Mow the lawn"}) {
		t.Errorf("home next week = %v, want [Mow the lawn]", got)
	}

	them := newClockedOwner(t)
	if got := them.thisWeek(); len(got.Boards) != 0 {
		t.Errorf("another owner's page = %+v, want no boards", got.Boards)
	}
}

// On a Sunday evening in UTC it is already Monday in Manila: the owner's
// page shows the next week.
func TestThisWeekIsTheOwnersWeek(t *testing.T) {
	o := newClockedOwnerIn(t, "Asia/Manila")
	_, wb := o.weeklyBoard("Work")
	o.newCard(wb, map[string]any{"title": "Ship v1"})
	sunday, _ := time.Parse(time.DateOnly, o.week(1))
	*o.now = sunday.Add(-4 * time.Hour) // Sunday 20:00 UTC, Monday 04:00 in Manila

	got := o.thisWeek()
	if got.Week != o.week(1) || *got.Boards[0].Week != o.week(1) {
		t.Errorf("week = %s, board's %s, want %s (Monday in Manila)", got.Week, *got.Boards[0].Week, o.week(1))
	}
	if titles := titlesIn(got.Boards[0].weeklyBoard); !slices.Equal(titles, []string{"Ship v1"}) {
		t.Errorf("Manila's week = %v, want the card carried over into it", titles)
	}
}
