package board_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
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

func TestSubtasksNestButNeverUnderThemselves(t *testing.T) {
	o, _ := newOwner(t)
	b := o.create("Work")
	other := o.create("Home")
	epic := o.createCard(b, b.Columns[0], "Internship documents")
	ctp := o.subtask(b, epic.ID, "CTP")
	sign := o.subtask(b, ctp.ID, "Sign it myself")
	tim := o.subtask(b, ctp.ID, "Email Tim")
	o.subtask(b, sign.ID, "Find a pen")
	away := o.createCard(other, other.Columns[0], "Away")

	// The parent shows the whole tree.
	type node struct {
		Title    string `json:"title"`
		Subtasks []node `json:"subtasks"`
	}
	type treeCard struct {
		Subtasks []node `json:"subtasks"`
	}
	rec := o.do(http.MethodGet, cardsPath(b)+"/"+epic.ID, nil)
	got := decode[treeCard](t, rec)
	if len(got.Subtasks) != 1 || got.Subtasks[0].Title != "CTP" || len(got.Subtasks[0].Subtasks) != 2 ||
		got.Subtasks[0].Subtasks[0].Title != "Sign it myself" || len(got.Subtasks[0].Subtasks[0].Subtasks) != 1 {
		t.Errorf("tree = %+v, want CTP > (Sign it myself > Find a pen, Email Tim)", got.Subtasks)
	}

	cases := []struct {
		name   string
		id     string
		parent any
		want   int
	}{
		{"under its own subtask", epic.ID, ctp.ID, http.StatusConflict},
		{"under a subtask two levels down", epic.ID, sign.ID, http.StatusConflict},
		{"its own parent", ctp.ID, ctp.ID, http.StatusBadRequest},
		{"a card on another board", ctp.ID, away.ID, http.StatusBadRequest},
		{"a card that isn't there", ctp.ID, uuid.NewString(), http.StatusBadRequest},
		{"not an id", ctp.ID, "nope", http.StatusBadRequest},
		// Moving within the tree is fine.
		{"a subtask under its sibling", tim.ID, sign.ID, http.StatusOK},
	}
	for _, c := range cases {
		if rec := o.setParent(b, c.id, c.parent); rec.Code != c.want {
			t.Errorf("%s: status = %d, want %d (%s)", c.name, rec.Code, c.want, rec.Body)
		}
	}

	// From the Outbox (with its id), a parent that is gone makes a plain
	// card rather than losing it (ADR-0007).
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

// Links made at once around a ring of cards never all land: the last
// would close a cycle (coreban#73).
func TestLinksMadeAtOnceCloseNoCycle(t *testing.T) {
	o, _ := newOwner(t)
	b := o.create("Work")
	ring := make([]card, 4)
	for i := range ring {
		ring[i] = o.createCard(b, b.Columns[0], fmt.Sprintf("card %d", i))
	}
	for round := 0; round < 5; round++ {
		for _, k := range ring {
			o.setParent(b, k.ID, nil)
		}
		codes := make([]int, len(ring))
		var wg sync.WaitGroup
		for i := range ring {
			wg.Add(1)
			go func() {
				defer wg.Done()
				rec := httptest.NewRecorder()
				body := strings.NewReader(fmt.Sprintf(`{"parent_id": %q}`, ring[(i+1)%len(ring)].ID))
				o.h.ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, cardsPath(b)+"/"+ring[i].ID, body))
				codes[i] = rec.Code
			}()
		}
		wg.Wait()
		ok := 0
		for _, c := range codes {
			if c == http.StatusOK {
				ok++
			}
		}
		if ok != len(ring)-1 {
			t.Fatalf("round %d: %d of %d links landed (%v), want all but one", round, ok, len(ring), codes)
		}
	}
}

func TestSubtasksListInTheOrderTheyWereMade(t *testing.T) {
	o, _ := newOwner(t)
	b := o.create("Order")
	top := o.createCard(b, b.Columns[0], "Internship")
	first := o.subtask(b, top.ID, "CTP")
	o.subtask(b, top.ID, "MOA")
	under := o.subtask(b, first.ID, "Sign")
	o.subtask(b, first.ID, "Email Tim")
	// Moving the first ones to a later column leaves them first.
	o.mustMove(b, card{ID: first.ID}, b.Columns[1], 0)
	o.mustMove(b, card{ID: under.ID}, b.Columns[2], 0)
	got := o.family(b, top.ID)
	if titles := got.subtaskTitles(); len(titles) != 2 || titles[0] != "CTP:in_progress" || titles[1] != "MOA:todo" {
		t.Fatalf("subtasks = %v, want CTP then MOA", titles)
	}
	if titles := o.family(b, first.ID).subtaskTitles(); len(titles) != 2 || titles[0] != "Sign:done" || titles[1] != "Email Tim:todo" {
		t.Errorf("CTP's subtasks = %v, want Sign then Email Tim", titles)
	}
}
