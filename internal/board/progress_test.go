package board_test

import (
	"net/http"
	"testing"
)

// listedBoard is a board as the list gives it: with its progress.
type listedBoard struct {
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	Progress map[string]int `json:"progress"`
}

func (o owner) listProgress() map[string]map[string]int {
	o.t.Helper()
	out := map[string]map[string]int{}
	for _, b := range decode[[]listedBoard](o.t, o.must(http.MethodGet, "/api/coreban/boards", nil, http.StatusOK)) {
		out[b.Name] = b.Progress
	}
	return out
}

func TestTheBoardListCountsEachBoardsUnarchivedCardsByStatus(t *testing.T) {
	o := newClockedOwner(t)
	home := o.create("Home")
	o.createCard(home, home.Columns[0], "Mow the lawn")
	o.createCard(home, home.Columns[0], "Fix the sink")
	fixed := o.createCard(home, home.Columns[1], "Paint the fence")
	o.mustMove(home, fixed, home.Columns[2], 0)
	shelved := o.createCard(home, home.Columns[1], "Shelved")
	o.patchCard(home, shelved, map[string]any{"archived": true})
	o.create("Empty")

	// A weekly board counts the current week's cards only.
	_, ww := o.weeklyBoard("Work")
	o.newCard(ww, map[string]any{"title": "This week"})
	o.newCard(ww, map[string]any{"title": "Next week", "week": o.week(1)})
	o.newCard(ww, map[string]any{"title": "Someday", "week": nil})

	got := o.listProgress()
	want := map[string]map[string]int{
		"Home":  {"todo": 2, "in_progress": 0, "done": 1},
		"Empty": {"todo": 0, "in_progress": 0, "done": 0},
		"Work":  {"todo": 1, "in_progress": 0, "done": 0},
	}
	for name, w := range want {
		for status, n := range w {
			if got[name][status] != n {
				t.Errorf("%s %s = %d, want %d (progress %v)", name, status, got[name][status], n, got[name])
			}
		}
	}

	// When the week ends, the unfinished card carries over and the planned
	// one joins it.
	o.advance(1)
	if got := o.listProgress()["Work"]["todo"]; got != 2 {
		t.Errorf("work next week todo = %d, want 2", got)
	}
}
