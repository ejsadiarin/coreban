package board_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

func (o owner) transfer(from board, k card, body map[string]any) (int, familyCard) {
	o.t.Helper()
	rec := o.do(http.MethodPost, cardsPath(from)+"/"+k.ID+"/transfer", body)
	if rec.Code != http.StatusOK {
		return rec.Code, familyCard{}
	}
	return rec.Code, decode[familyCard](o.t, rec)
}

func TestACardMovesToAnotherBoardWithItsSubtasks(t *testing.T) {
	o, _ := newOwner(t)
	from := o.create("School")
	to := o.create("Internship")
	urgent := o.addLabel(from, "Urgent")
	o.addLabel(from, "DLSU")
	o.addLabel(to, "urgent")

	epic := o.createCard(from, from.Columns[0], "Internship documents")
	parentOf := o.createCard(from, from.Columns[0], "Everything")
	o.setParent(from, epic.ID, parentOf.ID)
	ctp := o.subtask(from, epic.ID, "CTP")
	sign := o.subtask(from, ctp.ID, "Sign it myself")
	o.mustMove(from, card{ID: sign.ID}, from.Columns[2], 0)
	if rec := o.do(http.MethodPut, cardPath(from, epic)+"/labels/"+urgent.ID, nil); rec.Code != http.StatusNoContent && rec.Code != http.StatusOK {
		t.Fatalf("label: %d", rec.Code)
	}

	code, moved := o.transfer(from, epic, map[string]any{"board_id": to.ID})
	if code != http.StatusOK {
		t.Fatalf("transfer: status = %d", code)
	}
	if moved.ParentID != nil {
		t.Errorf("moved card's parent = %v, want none: it left its board", *moved.ParentID)
	}
	if got := moved.subtaskTitles(); len(got) != 1 || got[0] != "CTP:todo" {
		t.Errorf("moved card's subtasks = %v, want CTP", got)
	}

	// The whole tree is on the new board, each in a column of its status.
	view := o.get(to)
	where := map[string]string{}
	for _, col := range view.Columns {
		for _, k := range col.Cards {
			where[k.Title] = col.Name
			if k.Title == "Internship documents" && (len(k.Labels) != 1 || k.Labels[0].Name != "urgent") {
				t.Errorf("labels = %v, want the new board's urgent only", k.Labels)
			}
		}
	}
	want := map[string]string{"Internship documents": "Todo", "CTP": "Todo", "Sign it myself": "Done"}
	for title, col := range want {
		if where[title] != col {
			t.Errorf("%s is in %q on the new board, want %q", title, where[title], col)
		}
	}
	for _, col := range o.get(from).Columns {
		for _, k := range col.Cards {
			if k.Title != "Everything" {
				t.Errorf("%s is still on the old board", k.Title)
			}
		}
	}
	if got := o.family(from, parentOf.ID); len(got.Subtasks) != 0 {
		t.Errorf("old parent's subtasks = %v, want none", got.subtaskTitles())
	}

	// A column named on the target is where it goes.
	k := o.createCard(from, from.Columns[0], "Plain")
	if code, _ := o.transfer(from, k, map[string]any{"board_id": to.ID, "column_id": to.Columns[1].ID}); code != http.StatusOK {
		t.Fatalf("transfer to a column: %d", code)
	}
	for _, c := range o.get(to).Columns[1].Cards {
		if c.Title == "Plain" {
			return
		}
	}
	t.Errorf("Plain isn't in the column it was sent to")
}

func TestAMoveToABoardNeedsOneOfTheOwners(t *testing.T) {
	o, _ := newOwner(t)
	other, _ := newOwner(t)
	from := o.create("Mine")
	to := o.create("Also mine")
	theirs := other.create("Theirs")
	k := o.createCard(from, from.Columns[0], "Card")

	cases := []struct {
		name string
		body map[string]any
		want int
	}{
		{"the same board", map[string]any{"board_id": from.ID}, http.StatusBadRequest},
		{"no board", map[string]any{}, http.StatusBadRequest},
		{"someone else's board", map[string]any{"board_id": theirs.ID}, http.StatusNotFound},
		{"a board that isn't there", map[string]any{"board_id": uuid.NewString()}, http.StatusNotFound},
		{"a column of another board", map[string]any{"board_id": to.ID, "column_id": from.Columns[0].ID}, http.StatusBadRequest},
	}
	for _, c := range cases {
		if code, _ := o.transfer(from, k, c.body); code != c.want {
			t.Errorf("%s: status = %d, want %d", c.name, code, c.want)
		}
	}
	if code, _ := o.transfer(to, k, map[string]any{"board_id": from.ID}); code != http.StatusNotFound {
		t.Errorf("a card not on the board it's moved from: status = %d, want 404", code)
	}
}

func TestACardMovedToAWeeklyBoardGoesIntoThisWeek(t *testing.T) {
	o, _ := newOwner(t)
	from := o.create("Continuous")
	to := o.create("Weekly")
	weekly := o.setCadence(to, "weekly")
	k := o.createCard(from, from.Columns[0], "Card")
	if code, _ := o.transfer(from, k, map[string]any{"board_id": to.ID}); code != http.StatusOK {
		t.Fatalf("transfer: %d", code)
	}
	if got := titlesIn(o.weekly(board{ID: weekly.ID}, "")); len(got) != 1 || got[0] != "Card" {
		t.Errorf("this week on the weekly board = %v, want the card", got)
	}
}
