package note_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/testharness"
)

// search runs one search and answers the notes found, as a page.
func (o owner) search(body map[string]any) page {
	o.t.Helper()
	rec := o.do(http.MethodPost, "/api/coreban/notes/search", body)
	if rec.Code != http.StatusOK {
		o.t.Fatalf("search %v: status = %d, body %s", body, rec.Code, rec.Body)
	}
	return decode[page](o.t, rec)
}

// found lists the ids a search for q finds, in order.
func (o owner) found(q string) []string {
	o.t.Helper()
	return ids(o.search(map[string]any{"q": q}).Notes)
}

func ids(ns []note) []string {
	out := make([]string, 0, len(ns))
	for _, n := range ns {
		out = append(out, n.ID)
	}
	return out
}

// newest is the id of the note at the end of the feed.
func (o owner) newest() string {
	o.t.Helper()
	ns := o.feed("").Notes
	if len(ns) == 0 {
		o.t.Fatal("the feed is empty")
	}
	return ns[len(ns)-1].ID
}

func (o owner) must(method, path string, body any, want int) {
	o.t.Helper()
	if rec := o.do(method, path, body); rec.Code != want {
		o.t.Fatalf("%s %s: status = %d, want %d (body %s)", method, path, rec.Code, want, rec.Body)
	}
}

func wantFound(t *testing.T, o owner, q string, want ...string) {
	t.Helper()
	if got := o.found(q); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("search %q found %v, want %v", q, got, want)
	}
}

func TestSearchFindsPlainNotesByEveryWordWhateverTheCase(t *testing.T) {
	o, _ := newOwner(t)
	a := o.post("Buy MILK\nand eggs").ID
	b := o.post("milk the cows").ID
	o.post("eggplant")

	wantFound(t, o, "milk", a, b)
	wantFound(t, o, "  eggs   buy ", a)
	wantFound(t, o, "ILK", a, b)
	wantFound(t, o, "milk tractor")
}

func TestSearchTakesWildcardCharactersLiterally(t *testing.T) {
	o, _ := newOwner(t)
	pct := o.post("50% off").ID
	under := o.post("snake_case").ID
	back := o.post(`C:\temp`).ID
	o.post("500 snakeXcase")

	wantFound(t, o, "50%", pct)
	wantFound(t, o, "%", pct)
	wantFound(t, o, "e_c", under)
	wantFound(t, o, `:\t`, back)
}

func TestSearchFindsRemindersAndCardsByWhatTheyShowLiveOrDeleted(t *testing.T) {
	o, _ := newOwner(t)
	r := o.newReminder("call dentist", "new")
	rNote := o.newest()
	b := o.newBoard("Homelab")
	c := o.newCard(b, "fix NAS backup", "new").ID
	cNote := o.newest()

	live := func() {
		t.Helper()
		wantFound(t, o, "DENTIST", rNote)
		wantFound(t, o, "nas", cNote)
		wantFound(t, o, "homelab backup", cNote)
		wantFound(t, o, b.Columns[0].Name+" nas", cNote)
	}
	live()

	// An edit is what search sees from then on.
	o.must(http.MethodPatch, "/api/coreban/reminders/"+r.ID, map[string]string{"message": "call the vet"}, http.StatusOK)
	wantFound(t, o, "dentist")
	wantFound(t, o, "vet", rNote)
	o.must(http.MethodPatch, "/api/coreban/reminders/"+r.ID, map[string]string{"message": "call dentist"}, http.StatusOK)

	// Deleted records are found by the same fields, and never by an id.
	o.must(http.MethodDelete, "/api/coreban/reminders/"+r.ID, nil, http.StatusNoContent)
	o.must(http.MethodDelete, "/api/coreban/boards/"+b.ID+"/cards/"+c, nil, http.StatusNoContent)
	live()
	wantFound(t, o, r.ID)
	wantFound(t, o, c)
	wantFound(t, o, b.ID)
}

func TestSearchFindsDeletedBudgetRecordsByTheirSnapshot(t *testing.T) {
	o, _ := newOwner(t)
	id, category := uuid.NewString(), uuid.NewString()
	n := o.newBudgetNote("expense", id).ID
	wantFound(t, o, "lunch")
	o.must(http.MethodPatch, "/api/coreban/notes/"+n, map[string]any{"snapshot": map[string]any{
		"id": id, "category_id": category, "amount": 1250.5, "currency": "PHP",
		"description": "Team Lunch", "notes": "with the [backfill:rule-9:2026-11-01] crew",
	}}, http.StatusOK)
	// An amount may be text, and a snapshot's amount may be anything.
	m := o.newBudgetNote("income", uuid.NewString()).ID
	o.must(http.MethodPatch, "/api/coreban/notes/"+m, map[string]any{"snapshot": map[string]any{
		"amount": "300.00", "description": "Lunch refund",
	}}, http.StatusOK)
	odd := o.newBudgetNote("income", uuid.NewString()).ID
	o.must(http.MethodPatch, "/api/coreban/notes/"+odd, map[string]any{"snapshot": map[string]any{
		"amount": map[string]int{"x": 7}, "description": "odd",
	}}, http.StatusOK)

	wantFound(t, o, "lunch", n, m)
	wantFound(t, o, "crew team", n)
	wantFound(t, o, "1,250.50", n)
	wantFound(t, o, "₱1250", n)
	wantFound(t, o, "lunch 300", m)
	wantFound(t, o, "300.00", m)
	wantFound(t, o, "odd", odd)
	for _, q := range []string{id, category, "backfill", "PHP", ",", "₱", "."} {
		wantFound(t, o, q)
	}
}

func TestSearchFindsTheLiveBudgetRecordsItNames(t *testing.T) {
	o, _ := newOwner(t)
	plain := o.post("lunch ideas").ID
	expense, income, other := uuid.NewString(), uuid.NewString(), uuid.NewString()
	e := o.newBudgetNote("expense", expense).ID
	i := o.newBudgetNote("income", income).ID
	o.newBudgetNote("expense", other)

	got := o.search(map[string]any{"q": "lunch", "records": []map[string]string{
		{"kind": "expense", "id": expense}, {"kind": "income", "id": income},
		// The other expense's id, as an income: no such note.
		{"kind": "income", "id": other}, {"kind": "expense", "id": uuid.NewString()},
	}})
	if want := []string{plain, e, i}; fmt.Sprint(ids(got.Notes)) != fmt.Sprint(want) {
		t.Errorf("found %v, want %v in Feed order", ids(got.Notes), want)
	}
}

func TestSearchKeepsToTheFilterAndLeavesArchivedNotesOut(t *testing.T) {
	o, _ := newOwner(t)
	plain := o.post("rent reminder").ID
	gone := o.post("old rent").ID
	o.must(http.MethodPatch, "/api/coreban/notes/"+gone, map[string]any{"archived": true}, http.StatusOK)
	rec := uuid.NewString()
	budget := o.newBudgetNote("expense", rec).ID
	named := []map[string]string{{"kind": "expense", "id": rec}}

	for _, c := range []struct {
		only, archived string
		want           []string
	}{
		{"", "", []string{plain, budget}},
		{"notes", "", []string{plain}},
		{"budget", "", []string{budget}},
		{"", "include", []string{plain, gone, budget}},
		{"notes", "include", []string{plain, gone}},
	} {
		got := o.search(map[string]any{"q": "rent", "records": named, "only": c.only, "archived": c.archived})
		if fmt.Sprint(ids(got.Notes)) != fmt.Sprint(c.want) {
			t.Errorf("only %q archived %q found %v, want %v", c.only, c.archived, ids(got.Notes), c.want)
		}
	}
}

func TestSearchPagesBackWithoutSkippingOrRepeating(t *testing.T) {
	o, _ := newOwner(t)
	var want []string
	for i := range 7 {
		want = append(want, o.post(fmt.Sprintf("match %d", i)).ID)
		o.post("something else")
	}
	var got []string
	body := map[string]any{"q": "match", "limit": 3}
	for pages := 1; ; pages++ {
		p := o.search(body)
		if len(p.Notes) > 3 {
			t.Fatalf("a page of %d notes, want at most 3", len(p.Notes))
		}
		got = append(ids(p.Notes), got...)
		if p.Older == nil {
			if pages != 3 {
				t.Errorf("took %d pages, want 3", pages)
			}
			break
		}
		body["before"] = *p.Older
		// A match posted meanwhile never lands in the older pages.
		o.post("match later")
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("paged %v, want %v", got, want)
	}
}

func TestSearchNeverReturnsAnotherOwnersNotes(t *testing.T) {
	theirs, _ := newOwner(t)
	theirs.post("secret plan")
	rec := uuid.NewString()
	theirs.newBudgetNote("expense", rec)
	theirs.newReminder("secret call", "new")

	mine, me := newOwner(t)
	named := map[string]any{"q": "secret", "records": []map[string]string{{"kind": "expense", "id": rec}}}
	if got := mine.search(named).Notes; len(got) != 0 {
		t.Errorf("found %v of another owner's notes", ids(got))
	}

	// Not even an admin's targeted read: search is the caller's own.
	_, them := newOwner(t)
	admin := as(t, testharness.Identity{Owner: me, ActAs: them, Scopes: []string{"coreban:read", "coreban:write", "coreban:admin"}})
	if rec := admin.do(http.MethodPost, "/api/coreban/notes/search", named); rec.Code == http.StatusOK && len(decode[page](t, rec).Notes) != 0 {
		t.Errorf("a targeted search answered %s", rec.Body)
	}
}

func TestSearchRefusesWhatItCannotRun(t *testing.T) {
	o, _ := newOwner(t)
	tooMany := make([]map[string]string, 1001)
	for i := range tooMany {
		tooMany[i] = map[string]string{"kind": "expense", "id": uuid.NewString()}
	}
	for name, body := range map[string]any{
		"no q":         map[string]any{},
		"blank q":      map[string]any{"q": " \n "},
		"long q":       map[string]any{"q": strings.Repeat("é", 201)},
		"bad kind":     map[string]any{"q": "x", "records": []map[string]string{{"kind": "card", "id": uuid.NewString()}}},
		"bad id":       map[string]any{"q": "x", "records": []map[string]string{{"kind": "expense", "id": "7"}}},
		"many records": map[string]any{"q": "x", "records": tooMany},
		"bad only":     map[string]any{"q": "x", "only": "cards"},
		"bad archived": map[string]any{"q": "x", "archived": "yes"},
		"bad cursor":   map[string]any{"q": "x", "before": "nope"},
		"bad limit":    map[string]any{"q": "x", "limit": -1},
		"nul in q":     map[string]any{"q": "a\x00b"},
		"not json":     nil,
	} {
		t.Run(name, func(t *testing.T) {
			if rec := o.do(http.MethodPost, "/api/coreban/notes/search", body); rec.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want 400 (body %s)", rec.Code, rec.Body)
			}
		})
	}
	o.search(map[string]any{"q": strings.Repeat("é", 200), "records": tooMany[:1000]})
}
