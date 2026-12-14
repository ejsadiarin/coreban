package board_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"
)

// familyCard is a card read with its parent and subtasks (coreban#72).
type familyCard struct {
	ID       string  `json:"id"`
	Title    string  `json:"title"`
	ParentID *string `json:"parent_id"`
	Parent   *struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	} `json:"parent"`
	Subtasks []struct {
		ID     string `json:"id"`
		Title  string `json:"title"`
		Status string `json:"status"`
	} `json:"subtasks"`
	ParentGone bool `json:"parent_gone"`
}

func (k familyCard) subtaskTitles() []string {
	var out []string
	for _, s := range k.Subtasks {
		out = append(out, s.Title+":"+s.Status)
	}
	return out
}

func (o owner) family(b board, id string) familyCard {
	o.t.Helper()
	rec := o.do(http.MethodGet, cardsPath(b)+"/"+id, nil)
	if rec.Code != http.StatusOK {
		o.t.Fatalf("get card: status = %d, body %s", rec.Code, rec.Body)
	}
	return decode[familyCard](o.t, rec)
}

func (o owner) subtask(b board, parent string, title string) familyCard {
	o.t.Helper()
	rec := o.do(http.MethodPost, cardsPath(b), map[string]any{"column_id": b.Columns[0].ID, "title": title, "parent_id": parent})
	if rec.Code != http.StatusCreated {
		o.t.Fatalf("create subtask %q: status = %d, body %s", title, rec.Code, rec.Body)
	}
	return decode[familyCard](o.t, rec)
}

func (o owner) setParent(b board, id string, parent any) *httptest.ResponseRecorder {
	o.t.Helper()
	return o.do(http.MethodPatch, cardsPath(b)+"/"+id, map[string]any{"parent_id": parent})
}

func TestACardHasSubtasksThatAreCardsOfTheirOwn(t *testing.T) {
	o, _ := newOwner(t)
	b := o.create("Internship")
	epic := o.createCard(b, b.Columns[0], "Internship documents")
	moa := o.subtask(b, epic.ID, "2 MOAs")
	ctp := o.subtask(b, epic.ID, "CTP")
	if moa.ParentID == nil || *moa.ParentID != epic.ID || moa.Parent == nil || moa.Parent.Title != "Internship documents" {
		t.Fatalf("subtask parent = %v %v, want the epic", moa.ParentID, moa.Parent)
	}

	// A subtask moves on its own; its parent shows where it stands.
	o.mustMove(b, card{ID: ctp.ID}, b.Columns[2], 0)
	got := o.family(b, epic.ID)
	if want := []string{"2 MOAs:todo", "CTP:done"}; !slices.Equal(got.subtaskTitles(), want) {
		t.Errorf("subtasks = %v, want %v", got.subtaskTitles(), want)
	}
	// The board's cards carry them too.
	for _, col := range o.get(b).Columns {
		for _, k := range col.Cards {
			if k.ID == epic.ID {
				full := o.family(b, k.ID)
				if len(full.Subtasks) != 2 {
					t.Errorf("board's epic has %d subtasks, want 2", len(full.Subtasks))
				}
			}
		}
	}

	// An archived subtask leaves its parent's list.
	o.patchCard(b, card{ID: moa.ID}, map[string]any{"archived": true})
	if got := o.family(b, epic.ID).subtaskTitles(); !slices.Equal(got, []string{"CTP:done"}) {
		t.Errorf("subtasks after archiving one = %v, want only CTP", got)
	}

	// Unlinking makes it a plain card; linking an existing card adds it.
	if rec := o.setParent(b, ctp.ID, nil); rec.Code != http.StatusOK {
		t.Fatalf("unlink: status = %d, body %s", rec.Code, rec.Body)
	}
	if got := o.family(b, ctp.ID); got.ParentID != nil || got.Parent != nil {
		t.Errorf("unlinked card parent = %v, want none", got.ParentID)
	}
	letter := o.createCard(b, b.Columns[0], "Endorsement letter")
	if rec := o.setParent(b, letter.ID, epic.ID); rec.Code != http.StatusOK {
		t.Fatalf("link: status = %d, body %s", rec.Code, rec.Body)
	}
	if got := o.family(b, epic.ID).subtaskTitles(); !slices.Equal(got, []string{"Endorsement letter:todo"}) {
		t.Errorf("subtasks after linking = %v", got)
	}

	// Deleting the parent leaves its subtasks as plain cards.
	if rec := o.do(http.MethodDelete, cardsPath(b)+"/"+epic.ID, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete epic: status = %d", rec.Code)
	}
	if got := o.family(b, letter.ID); got.ParentID != nil {
		t.Errorf("subtask of a deleted card has parent %v, want none", *got.ParentID)
	}
}

func TestSubtasksAreOneLevelDeepOnTheSameBoard(t *testing.T) {
	o, _ := newOwner(t)
	b := o.create("Work")
	other := o.create("Home")
	epic := o.createCard(b, b.Columns[0], "Epic")
	sub := o.subtask(b, epic.ID, "Sub")
	plain := o.createCard(b, b.Columns[0], "Plain")
	away := o.createCard(other, other.Columns[0], "Away")

	cases := []struct {
		name   string
		id     string
		parent any
		want   int
	}{
		{"under a subtask", plain.ID, sub.ID, http.StatusConflict},
		{"a card with subtasks under another", epic.ID, plain.ID, http.StatusConflict},
		{"its own parent", plain.ID, plain.ID, http.StatusBadRequest},
		{"a card on another board", plain.ID, away.ID, http.StatusBadRequest},
		{"a card that isn't there", plain.ID, uuid.NewString(), http.StatusBadRequest},
		{"not an id", plain.ID, "nope", http.StatusBadRequest},
	}
	for _, c := range cases {
		if rec := o.setParent(b, c.id, c.parent); rec.Code != c.want {
			t.Errorf("%s: status = %d, want %d (%s)", c.name, rec.Code, c.want, rec.Body)
		}
	}
	rec := o.do(http.MethodPost, cardsPath(b), map[string]any{"column_id": b.Columns[0].ID, "title": "Deeper", "parent_id": sub.ID})
	if rec.Code != http.StatusConflict {
		t.Errorf("create under a subtask: status = %d, want 409", rec.Code)
	}

	// From the Outbox (with its id), a parent that can't take it makes a
	// plain card rather than losing it (ADR-0007).
	rec = o.do(http.MethodPost, cardsPath(b), map[string]any{"id": uuid.NewString(), "column_id": b.Columns[0].ID, "title": "Queued", "parent_id": uuid.NewString()})
	if rec.Code != http.StatusCreated {
		t.Fatalf("queued create under a gone parent: status = %d, body %s", rec.Code, rec.Body)
	}
	if got := decode[familyCard](t, rec); got.ParentID != nil || !got.ParentGone {
		t.Errorf("queued card parent = %v gone = %v, want a plain card with parent_gone", got.ParentID, got.ParentGone)
	}
}

func TestALinkLosesToALaterOneByEditTime(t *testing.T) {
	o, _ := newOwner(t)
	b := o.create("Work")
	a := o.createCard(b, b.Columns[0], "A")
	z := o.createCard(b, b.Columns[0], "Z")
	k := o.createCard(b, b.Columns[0], "K")
	later := "2026-01-02T00:00:00Z"
	earlier := "2026-01-01T00:00:00Z"
	if rec := o.do(http.MethodPatch, cardsPath(b)+"/"+k.ID, map[string]any{"parent_id": a.ID, "edited_at": later}); rec.Code != http.StatusOK {
		t.Fatalf("link: status = %d", rec.Code)
	}
	if rec := o.do(http.MethodPatch, cardsPath(b)+"/"+k.ID, map[string]any{"parent_id": z.ID, "edited_at": earlier}); rec.Code != http.StatusOK {
		t.Fatalf("older link: status = %d", rec.Code)
	}
	if got := o.family(b, k.ID); got.ParentID == nil || *got.ParentID != a.ID {
		t.Errorf("parent = %v, want A (the later link)", got.ParentID)
	}
}

func TestASubtaskGoesIntoItsParentsWeek(t *testing.T) {
	o, _ := newOwner(t)
	created := o.create("Weekly")
	b := o.setCadence(created, "weekly")
	next := weekAfter(thisWeek(), 1)
	epic := o.newCard(b, map[string]any{"title": "Epic", "week": next})
	sub := o.newCard(b, map[string]any{"title": "Sub", "parent_id": epic.ID})
	if got := sub.plannedWeek(); got != next {
		t.Errorf("subtask week = %q, want its parent's %q", got, next)
	}
	backlog := o.newCard(b, map[string]any{"title": "Later", "week": nil})
	sub = o.newCard(b, map[string]any{"title": "Later sub", "parent_id": backlog.ID})
	if got := sub.plannedWeek(); got != "backlog" {
		t.Errorf("subtask of a Backlog card week = %q, want the Backlog", got)
	}
	sub = o.newCard(b, map[string]any{"title": "Now sub", "parent_id": epic.ID, "week": thisWeek()})
	if got := sub.plannedWeek(); got != thisWeek() {
		t.Errorf("subtask planned on purpose week = %q, want %q", got, thisWeek())
	}
}
