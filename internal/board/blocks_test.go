package board_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

// linkedCard is a card read with what blocks it and what it blocks
// (coreban#77).
type linkedCard struct {
	ID        string `json:"id"`
	BlockedBy []link `json:"blocked_by"`
	Blocks    []link `json:"blocks"`
}

type link struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Status   string `json:"status"`
	Archived bool   `json:"archived"`
}

func (o owner) block(b board, id, blocker, method string, body any) *httptest.ResponseRecorder {
	o.t.Helper()
	return o.do(method, cardsPath(b)+"/"+id+"/blockers/"+blocker, body)
}

func (o owner) links(b board, id string) linkedCard {
	o.t.Helper()
	return decode[linkedCard](o.t, o.do(http.MethodGet, cardsPath(b)+"/"+id, nil))
}

func linkTitles(ls []link) []string {
	out := []string{}
	for _, l := range ls {
		out = append(out, l.Title+":"+l.Status)
	}
	return out
}

func TestACardWaitsForTheCardsThatBlockIt(t *testing.T) {
	o, _ := newOwner(t)
	b := o.create("Release")
	build := o.createCard(b, b.Columns[0], "Build")
	test := o.createCard(b, b.Columns[0], "Test")
	ship := o.createCard(b, b.Columns[0], "Ship")

	if got := o.links(b, ship.ID); got.BlockedBy == nil || got.Blocks == nil {
		t.Errorf("a card with no links reads %+v, want empty lists", got)
	}
	for range 2 { // safe to repeat
		if rec := o.block(b, ship.ID, build.ID, http.MethodPut, nil); rec.Code != http.StatusOK {
			t.Fatalf("block: status = %d, body %s", rec.Code, rec.Body)
		}
	}
	o.block(b, ship.ID, test.ID, http.MethodPut, nil)
	o.mustMove(b, build, b.Columns[2], 0)
	if got := linkTitles(o.links(b, ship.ID).BlockedBy); !slices.Equal(got, []string{"Build:done", "Test:todo"}) {
		t.Errorf("Ship is blocked by %v", got)
	}
	if got := linkTitles(o.links(b, build.ID).Blocks); !slices.Equal(got, []string{"Ship:todo"}) {
		t.Errorf("Build blocks %v", got)
	}

	// Taken off, and a deleted card's links go with it.
	if rec := o.block(b, ship.ID, build.ID, http.MethodDelete, nil); rec.Code != http.StatusOK {
		t.Fatalf("unblock: status = %d, body %s", rec.Code, rec.Body)
	}
	o.do(http.MethodDelete, cardsPath(b)+"/"+test.ID, nil)
	if got := o.links(b, ship.ID).BlockedBy; len(got) != 0 {
		t.Errorf("Ship is still blocked by %v", got)
	}
	// So is taking off one that is already gone.
	if rec := o.block(b, ship.ID, test.ID, http.MethodDelete, nil); rec.Code != http.StatusOK {
		t.Errorf("unblock a deleted card: status = %d", rec.Code)
	}
}

func TestBlocksNeverFormACircleOrLeaveTheBoard(t *testing.T) {
	o, _ := newOwner(t)
	b, other := o.create("One"), o.create("Two")
	x := o.createCard(b, b.Columns[0], "X")
	y := o.createCard(b, b.Columns[0], "Y")
	z := o.createCard(b, b.Columns[0], "Z")
	away := o.createCard(other, other.Columns[0], "Away")
	o.block(b, y.ID, x.ID, http.MethodPut, nil)
	o.block(b, z.ID, y.ID, http.MethodPut, nil)

	for name, c := range map[string]struct {
		card, blocker string
		want          int
	}{
		"itself":           {x.ID, x.ID, http.StatusBadRequest},
		"straight back":    {x.ID, y.ID, http.StatusConflict},
		"the long way":     {x.ID, z.ID, http.StatusConflict},
		"on another board": {x.ID, away.ID, http.StatusNotFound},
		"not an id":        {x.ID, "nope", http.StatusNotFound},
	} {
		if rec := o.block(b, c.card, c.blocker, http.MethodPut, nil); rec.Code != c.want {
			t.Errorf("%s: status = %d, want %d", name, rec.Code, c.want)
		}
	}
	stranger, _ := newOwner(t)
	if rec := stranger.block(b, z.ID, x.ID, http.MethodPut, nil); rec.Code != http.StatusNotFound {
		t.Errorf("a stranger: status = %d, want 404", rec.Code)
	}
}

// A change sent late loses to a newer one to the same link (ADR-0007).
func TestALateBlockLosesToANewerChange(t *testing.T) {
	o, _ := newOwner(t)
	b := o.create("Late")
	x := o.createCard(b, b.Columns[0], "X")
	y := o.createCard(b, b.Columns[0], "Y")
	now := time.Now()
	o.block(b, x.ID, y.ID, http.MethodDelete, map[string]any{"edited_at": now.Add(-time.Minute)})
	o.block(b, x.ID, y.ID, http.MethodPut, map[string]any{"edited_at": now.Add(-time.Hour)})
	if got := o.links(b, x.ID).BlockedBy; len(got) != 0 {
		t.Errorf("the older link came back: %v", got)
	}
}

func TestMovingACardKeepsBlocksOnlyAmongWhatMoves(t *testing.T) {
	o, _ := newOwner(t)
	from, to := o.create("From"), o.create("To")
	epic := o.createCard(from, from.Columns[0], "Epic")
	stays := o.createCard(from, from.Columns[0], "Stays")
	one, two := o.subtask(from, epic.ID, "One"), o.subtask(from, epic.ID, "Two")
	o.block(from, two.ID, one.ID, http.MethodPut, nil)
	o.block(from, one.ID, stays.ID, http.MethodPut, nil)
	o.block(from, stays.ID, epic.ID, http.MethodPut, nil)
	if code, _ := o.transfer(from, epic, map[string]any{"board_id": to.ID}); code != http.StatusOK {
		t.Fatalf("transfer: status = %d", code)
	}
	if got := linkTitles(o.links(to, two.ID).BlockedBy); !slices.Equal(got, []string{"One:todo"}) {
		t.Errorf("Two is blocked by %v, want One", got)
	}
	if got := o.links(to, one.ID).BlockedBy; len(got) != 0 {
		t.Errorf("One is still blocked by %v", got)
	}
	if got := o.links(from, stays.ID).BlockedBy; len(got) != 0 {
		t.Errorf("Stays is still blocked by %v", got)
	}
}
