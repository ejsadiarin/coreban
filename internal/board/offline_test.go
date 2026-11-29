package board_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/testharness"
)

// Kanban through the web's Outbox queue (ADR-0007): creates take the
// web's id, so a resend creates nothing, and edits apply field by field by
// the device's edit time.

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

type offlineCard struct {
	card
	ArchivedAt *string `json:"archived_at"`
	Due        *struct {
		Date string `json:"date"`
	} `json:"due"`
	ColumnGone bool `json:"column_gone"`
}

type positioned struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Status   string  `json:"status"`
	Position float64 `json:"position"`
}

func (o owner) must(method, path string, body any, want int) *httptest.ResponseRecorder {
	o.t.Helper()
	rec := o.do(method, path, body)
	if rec.Code != want {
		o.t.Fatalf("%s %s %v: status = %d, want %d, body %s", method, path, body, rec.Code, want, rec.Body)
	}
	return rec
}

// createRequests are each kind of create, for b, as a body that names id.
func createRequests(b board) map[string]struct {
	path string
	body func(id string) map[string]any
} {
	return map[string]struct {
		path string
		body func(id string) map[string]any
	}{
		"board":  {"/api/coreban/boards", func(id string) map[string]any { return map[string]any{"id": id, "name": "Errands"} }},
		"column": {columnsPath(b), func(id string) map[string]any { return map[string]any{"id": id, "name": "Later", "status": "todo"} }},
		"card": {cardsPath(b), func(id string) map[string]any {
			return map[string]any{"id": id, "column_id": b.Columns[0].ID, "title": "Buy stamps"}
		}},
	}
}

func TestKanbanCreatesWithTheWebsIdHappenOnce(t *testing.T) {
	o, _ := newOwner(t)
	b := o.create("Home")
	for kind, c := range createRequests(b) {
		id := uuid.NewString()
		rec := o.do(http.MethodPost, c.path, c.body(id))
		if rec.Code != http.StatusCreated || decode[positioned](t, rec).ID != id {
			t.Fatalf("%s: status = %d, body %s; want 201 with the web's id", kind, rec.Code, rec.Body)
		}
		resend := c.body(id)
		for _, f := range []string{"name", "title"} {
			if _, ok := resend[f]; ok {
				resend[f] = "resent differently"
			}
		}
		rec = o.do(http.MethodPost, c.path, resend)
		if rec.Code != http.StatusOK || decode[positioned](t, rec).ID != id || strings.Contains(rec.Body.String(), "resent") {
			t.Errorf("%s resend: status = %d, body %s; want 200 with the record unchanged", kind, rec.Code, rec.Body)
		}
	}
	got := o.get(b)
	if len(got.Columns) != 4 || len(got.Columns[0].Cards) != 1 {
		t.Errorf("board = %+v, want one column and one card added", got)
	}
	if n := len(o.list()); n != 2 {
		t.Errorf("boards = %d, want 2", n)
	}
}

func TestKanbanIdsMustBeUUIDsAndNotAnotherOwners(t *testing.T) {
	o, _ := newOwner(t)
	other, _ := newOwner(t)
	b := o.create("Mine")
	theirs := other.create("Their secret plans")
	theirCard := other.createCard(theirs, theirs.Columns[0], "Their secret card")
	taken := map[string]string{"board": theirs.ID, "column": theirs.Columns[0].ID, "card": theirCard.ID}

	for kind, c := range createRequests(b) {
		for _, bad := range []string{"nope", "", uuid.Nil.String()} {
			if rec := o.do(http.MethodPost, c.path, c.body(bad)); rec.Code != http.StatusBadRequest {
				t.Errorf("%s id %q: status = %d, want 400", kind, bad, rec.Code)
			}
		}
		rec := o.do(http.MethodPost, c.path, c.body(taken[kind]))
		if rec.Code != http.StatusConflict || strings.Contains(rec.Body.String(), "secret") {
			t.Errorf("%s with another owner's id: status = %d, body %s; want a plain 409", kind, rec.Code, rec.Body)
		}
	}
	if got := o.get(b); len(got.Columns) != 3 || len(got.Columns[0].Cards) != 0 {
		t.Errorf("board = %+v, want nothing added", got)
	}
	if got := other.get(theirs); got.Name != "Their secret plans" || len(got.Columns[0].Cards) != 1 {
		t.Errorf("their board = %+v, want it untouched", got)
	}
}

func TestBoardAndColumnEditsApplyFieldByFieldByEditTime(t *testing.T) {
	o, _ := newOwner(t)
	t0 := time.Now().Add(-time.Hour)
	// Created at t0: a create's fields carry its edit time too.
	b := decode[board](t, o.must(http.MethodPost, "/api/coreban/boards", map[string]any{"name": "v1", "edited_at": stamp(t0)}, http.StatusCreated))
	path := "/api/coreban/boards/" + b.ID

	o.must(http.MethodPatch, path, map[string]any{"name": "v3", "edited_at": stamp(t0.Add(3 * time.Minute))}, http.StatusOK)
	if got := decode[board](t, o.do(http.MethodPatch, path, map[string]any{"name": "v2", "edited_at": stamp(t0.Add(2 * time.Minute))})); got.Name != "v3" {
		t.Errorf("board name = %q, want the later edit v3", got.Name)
	}

	col := decode[column](t, o.must(http.MethodPost, columnsPath(b), map[string]any{"name": "Later", "status": "todo", "edited_at": stamp(t0)}, http.StatusCreated))
	o.must(http.MethodPatch, columnPath(b, column{ID: col.ID}), map[string]any{"name": "Someday", "edited_at": stamp(t0.Add(2 * time.Minute))}, http.StatusOK)
	o.must(http.MethodPatch, columnPath(b, column{ID: col.ID}), map[string]any{"status": "done", "edited_at": stamp(t0.Add(time.Minute))}, http.StatusOK)
	got := decode[column](t, o.do(http.MethodPatch, columnPath(b, column{ID: col.ID}),
		map[string]any{"name": "Older", "edited_at": stamp(t0.Add(time.Minute))}))
	if got.Name != "Someday" || got.Status != "done" {
		t.Errorf("column = %+v, want Someday:done (both edits, the older rename ignored)", got)
	}

	// A future edit time is capped at now, so a later real edit wins.
	o.must(http.MethodPatch, path, map[string]any{"name": "fast clock", "edited_at": stamp(time.Now().Add(24 * time.Hour))}, http.StatusOK)
	time.Sleep(5 * time.Millisecond)
	if got := decode[board](t, o.do(http.MethodPatch, path, map[string]any{"name": "real clock"})); got.Name != "real clock" {
		t.Errorf("board name = %q, want the later edit to beat the capped one", got.Name)
	}

	if rec := o.do(http.MethodPatch, path, map[string]any{"name": "x", "edited_at": "soon"}); rec.Code != http.StatusBadRequest {
		t.Errorf("bad edited_at: status = %d, want 400", rec.Code)
	}
	o.must(http.MethodDelete, path, nil, http.StatusNoContent)
	if rec := o.do(http.MethodPatch, path, map[string]any{"name": "x", "edited_at": stamp(time.Now())}); rec.Code != http.StatusNotFound {
		t.Errorf("rename of a deleted board: status = %d, want 404", rec.Code)
	}
}

func TestColumnsMoveToMidpointsAndTheLaterMoveWins(t *testing.T) {
	o, _ := newOwner(t)
	t0 := time.Now().Add(-time.Hour)
	// Todo, Doing, Done at 0, 1, 2, made before the moves below.
	b := decode[board](t, o.must(http.MethodPost, "/api/coreban/boards",
		map[string]any{"id": uuid.NewString(), "name": "Home", "edited_at": stamp(t0)}, http.StatusCreated))
	done := b.Columns[2]
	move := func(c column, index int, at time.Time) positioned {
		return decode[positioned](t, o.do(http.MethodPost, columnPath(b, c)+"/move", map[string]any{"index": index, "edited_at": stamp(at)}))
	}

	if got := move(done, 1, t0.Add(2*time.Minute)); got.Position != 0.5 {
		t.Errorf("position = %v, want the midpoint 0.5", got.Position)
	}
	move(done, 0, t0.Add(time.Minute)) // older: ignored
	if got := o.columnNames(b); !slices.Equal(got, []string{"Todo:todo", "Done:done", "Doing:in_progress"}) {
		t.Errorf("columns = %v, want Done second", got)
	}
	// Many moves into the same gap renumber the board rather than collide.
	for i := range 60 {
		move(b.Columns[0], 1, t0.Add(time.Duration(3+i)*time.Minute))
		move(b.Columns[1], 1, t0.Add(time.Duration(3+i)*time.Minute))
	}
	if got := o.columnNames(b); len(got) != 3 {
		t.Errorf("columns = %v", got)
	}
}

func TestEqualPositionsOrderById(t *testing.T) {
	o, _ := newOwner(t)
	b := o.create("Home")
	for _, title := range []string{"a", "b", "c", "d"} {
		o.createCard(b, b.Columns[0], title)
	}
	pool := testharness.Postgres(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE columns SET position = 7 WHERE board_id = $1`, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE cards SET position = 7 WHERE board_id = $1`, b.ID); err != nil {
		t.Fatal(err)
	}
	got := o.get(b)
	var cols, want []string
	for _, c := range got.Columns {
		cols = append(cols, c.ID)
	}
	want = slices.Clone(cols)
	sort.Strings(want)
	if !slices.Equal(cols, want) {
		t.Errorf("columns = %v, want them by id", cols)
	}
	for _, c := range got.Columns {
		if len(c.Cards) == 0 {
			continue
		}
		var ids []string
		for _, k := range c.Cards {
			ids = append(ids, k.ID)
		}
		if !sort.StringsAreSorted(ids) {
			t.Errorf("cards = %v, want them by id", ids)
		}
	}
}

func TestCardEditsApplyFieldByFieldByEditTime(t *testing.T) {
	o, _ := newOwner(t)
	t0 := time.Now().Add(-time.Hour)
	b := o.create("Home")
	path := cardsPath(b) + "/"

	// Created offline at t0+1m: an edit made before that loses.
	k := decode[offlineCard](t, o.do(http.MethodPost, cardsPath(b),
		map[string]any{"column_id": b.Columns[0].ID, "title": "v1", "edited_at": stamp(t0.Add(time.Minute))}))
	path += k.ID
	if got := decode[offlineCard](t, o.do(http.MethodPatch, path, map[string]any{"title": "v0", "edited_at": stamp(t0)})); got.Title != "v1" {
		t.Errorf("title = %q, want the create's v1 to beat an older edit", got.Title)
	}

	o.must(http.MethodPatch, path, map[string]any{"title": "v3", "edited_at": stamp(t0.Add(3 * time.Minute))}, http.StatusOK)
	o.must(http.MethodPatch, path, map[string]any{"description": "notes", "due": map[string]string{"date": "2026-12-01"},
		"title": "v2", "edited_at": stamp(t0.Add(2 * time.Minute))}, http.StatusOK)
	got := decode[offlineCard](t, o.do(http.MethodGet, path, nil))
	if got.Title != "v3" || got.Description != "notes" || got.Due == nil || got.Due.Date != "2026-12-01" {
		t.Errorf("card = %+v, want title v3 kept, description and due applied", got)
	}

	// Archived is a field: an older restore loses to a later archive, and
	// a move made before the archive still applies.
	o.must(http.MethodPatch, path, map[string]any{"archived": true, "edited_at": stamp(t0.Add(5 * time.Minute))}, http.StatusOK)
	if got := decode[offlineCard](t, o.do(http.MethodPatch, path, map[string]any{"archived": false, "edited_at": stamp(t0.Add(4 * time.Minute))})); got.ArchivedAt == nil {
		t.Errorf("card = %+v, want it still archived", got)
	}
	rec := o.do(http.MethodPost, path+"/move", map[string]any{"column_id": b.Columns[2].ID, "index": 0, "edited_at": stamp(t0.Add(4 * time.Minute))})
	if got := decode[offlineCard](t, rec); rec.Code != http.StatusOK || got.ColumnID != b.Columns[2].ID || got.ArchivedAt == nil {
		t.Errorf("move made before the archive: status = %d, body %s; want it moved and still archived", rec.Code, rec.Body)
	}
	if rec := o.do(http.MethodPost, path+"/move", map[string]any{"column_id": b.Columns[1].ID, "index": 0}); rec.Code != http.StatusConflict {
		t.Errorf("move made after the archive: status = %d, want 409", rec.Code)
	}

	o.must(http.MethodDelete, path, nil, http.StatusNoContent)
	if rec := o.do(http.MethodPatch, path, map[string]any{"title": "x"}); rec.Code != http.StatusNotFound {
		t.Errorf("edit of a deleted card: status = %d, want 404", rec.Code)
	}
}

func TestTheLaterMoveOfACardWins(t *testing.T) {
	o, _ := newOwner(t)
	t0 := time.Now().Add(-time.Hour)
	b := o.create("Home")
	k := decode[card](t, o.must(http.MethodPost, cardsPath(b), map[string]any{"column_id": b.Columns[0].ID, "title": "Fix the NAS", "edited_at": stamp(t0)}, http.StatusCreated))
	path := cardsPath(b) + "/" + k.ID + "/move"
	o.must(http.MethodPost, path, map[string]any{"column_id": b.Columns[2].ID, "index": 0, "edited_at": stamp(t0.Add(2 * time.Minute))}, http.StatusOK)
	got := decode[offlineCard](t, o.do(http.MethodPost, path, map[string]any{"column_id": b.Columns[1].ID, "index": 0, "edited_at": stamp(t0.Add(time.Minute))}))
	if got.ColumnID != b.Columns[2].ID || got.Status != "done" {
		t.Errorf("card = %+v, want it left in Done by the later move", got)
	}
}

func TestACardForAColumnThatIsGoneLandsInTheFirstColumn(t *testing.T) {
	o, _ := newOwner(t)
	b := o.create("Home")
	gone := o.addColumn(b, "Soon gone", "todo")
	o.must(http.MethodDelete, columnPath(b, gone), nil, http.StatusNoContent)

	rec := o.do(http.MethodPost, cardsPath(b), map[string]any{"id": uuid.NewString(), "column_id": gone.ID, "title": "written offline"})
	got := decode[offlineCard](t, rec)
	if rec.Code != http.StatusCreated || got.ColumnID != b.Columns[0].ID || !got.ColumnGone {
		t.Errorf("status = %d, body %s; want 201 in the first column, saying its column is gone", rec.Code, rec.Body)
	}
	if fresh := decode[offlineCard](t, o.do(http.MethodPost, cardsPath(b), map[string]any{"id": uuid.NewString(), "column_id": b.Columns[1].ID, "title": "normal"})); fresh.ColumnGone {
		t.Errorf("card = %+v, want column_gone only when it was", fresh)
	}
	// Without the web's id it is a wrong column, as before.
	if rec := o.do(http.MethodPost, cardsPath(b), map[string]any{"column_id": gone.ID, "title": "x"}); rec.Code != http.StatusBadRequest {
		t.Errorf("card without an id for a gone column: status = %d, want 400", rec.Code)
	}

	o.must(http.MethodDelete, "/api/coreban/boards/"+b.ID, nil, http.StatusNoContent)
	if rec := o.do(http.MethodPost, cardsPath(b), map[string]any{"column_id": b.Columns[0].ID, "title": "x"}); rec.Code != http.StatusNotFound {
		t.Errorf("card for a deleted board: status = %d, want 404", rec.Code)
	}
}

func TestABoardCreateTakesItsDefaultColumnIDs(t *testing.T) {
	o, _ := newOwner(t)
	other, _ := newOwner(t)
	t0 := time.Now().Add(-time.Hour)
	boardID := uuid.NewString()
	ids := []string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	rec := o.do(http.MethodPost, "/api/coreban/boards", map[string]any{
		"id": boardID, "name": "Home", "column_ids": ids, "edited_at": stamp(t0),
	})
	b := decode[board](t, rec)
	if rec.Code != http.StatusCreated || b.ID != boardID {
		t.Fatalf("status = %d, body %s; want 201 with the web's board id", rec.Code, rec.Body)
	}
	got := []string{}
	for _, c := range b.Columns {
		got = append(got, c.ID)
	}
	if !slices.Equal(got, ids) {
		t.Errorf("columns = %v, want the web's ids %v", got, ids)
	}
	if names := []string{b.Columns[0].Name, b.Columns[1].Name, b.Columns[2].Name}; !slices.Equal(names, []string{"Todo", "Doing", "Done"}) {
		t.Errorf("columns = %v, want Todo, Doing, Done", names)
	}
	for i, c := range b.Columns {
		if c.Position != float64(i) {
			t.Errorf("column %d position = %v, want %d", i, c.Position, i)
		}
		var raw []byte
		if err := testharness.Postgres(t).QueryRow(context.Background(),
			`SELECT field_edited_at FROM columns WHERE id = $1`, c.ID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var times map[string]string
		if err := json.Unmarshal(raw, &times); err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{"name", "status", "position"} {
			if times[field] != stamp(t0) {
				t.Errorf("column %d %s time = %q, want %s", i, field, times[field], stamp(t0))
			}
		}
	}

	// A resend returns the board with those columns as they are.
	rec = o.do(http.MethodPost, "/api/coreban/boards", map[string]any{
		"id": boardID, "name": "Renamed", "column_ids": ids,
	})
	if again := decode[board](t, rec); rec.Code != http.StatusOK || len(again.Columns) != 3 || again.Columns[0].ID != ids[0] {
		t.Errorf("resend: status = %d, body %s", rec.Code, rec.Body)
	}

	// A column id another board holds is refused and writes no board.
	second := decode[board](t, o.must(http.MethodPost, "/api/coreban/boards", map[string]string{"name": "Second"}, http.StatusCreated))
	for _, taken := range []string{second.Columns[0].ID, other.create("Theirs").Columns[0].ID} {
		rec = o.do(http.MethodPost, "/api/coreban/boards", map[string]any{
			"id": uuid.NewString(), "name": "Mine",
			"column_ids": []string{uuid.NewString(), taken, uuid.NewString()},
		})
		if rec.Code != http.StatusConflict {
			t.Errorf("column id %s already on another board: status = %d, want 409", taken, rec.Code)
		}
	}
	if got := o.list(); len(got) != 2 {
		t.Errorf("boards = %v, want only the first two", names(got))
	}

	// Without column_ids coreban still picks the three ids.
	b = decode[board](t, o.must(http.MethodPost, "/api/coreban/boards", map[string]string{"name": "Picked"}, http.StatusCreated))
	if len(b.Columns) != 3 || b.Columns[0].ID == "" || b.Columns[0].ID == b.Columns[1].ID {
		t.Errorf("columns = %+v, want three distinct picked ids", b.Columns)
	}

	for _, bad := range [][]string{
		{},
		{ids[0], ids[1]},
		{ids[0], ids[1], ids[2], uuid.NewString()},
		{ids[0], ids[1], "nope"},
		{ids[0], ids[1], uuid.Nil.String()},
		{ids[0], ids[0], ids[2]},
	} {
		rec := o.do(http.MethodPost, "/api/coreban/boards", map[string]any{
			"id": uuid.NewString(), "name": "Bad", "column_ids": bad,
		})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("column_ids %v: status = %d, want 400", bad, rec.Code)
		}
	}
}

func TestLabelCreatesWithTheWebsIdHappenOnce(t *testing.T) {
	o, _ := newOwner(t)
	other, _ := newOwner(t)
	b := o.create("Home")
	id := uuid.NewString()
	rec := o.do(http.MethodPost, labelsPath(b), map[string]any{"id": id, "name": "Urgent"})
	if rec.Code != http.StatusCreated || decode[label](t, rec).ID != id {
		t.Fatalf("status = %d, body %s; want 201 with the web's id", rec.Code, rec.Body)
	}
	rec = o.do(http.MethodPost, labelsPath(b), map[string]any{"id": id, "name": "resent differently"})
	if got := decode[label](t, rec); rec.Code != http.StatusOK || got.ID != id || got.Name != "Urgent" {
		t.Errorf("resend: status = %d, body %s; want 200 with the label unchanged", rec.Code, rec.Body)
	}

	for _, bad := range []string{"nope", "", uuid.Nil.String()} {
		if rec := o.do(http.MethodPost, labelsPath(b), map[string]any{"id": bad, "name": "x"}); rec.Code != http.StatusBadRequest {
			t.Errorf("id %q: status = %d, want 400", bad, rec.Code)
		}
	}
	theirs := other.addLabel(other.create("Theirs"), "Their secret label")
	rec = o.do(http.MethodPost, labelsPath(b), map[string]any{"id": theirs.ID, "name": "Mine"})
	if rec.Code != http.StatusConflict || strings.Contains(rec.Body.String(), "secret") {
		t.Errorf("another owner's id: status = %d, body %s; want a plain 409", rec.Code, rec.Body)
	}
	if got := o.labelNames(b); !slices.Equal(got, []string{"Urgent"}) {
		t.Errorf("labels = %v, want only Urgent", got)
	}
}

func TestALabelCreatedWithANameAlreadyOnTheBoardBecomesThatLabel(t *testing.T) {
	o, _ := newOwner(t)
	b := o.create("Home")
	urgent := o.addLabel(b, "Urgent")

	type created struct {
		label
		Matched bool `json:"matched"`
	}
	rec := o.do(http.MethodPost, labelsPath(b), map[string]any{"id": uuid.NewString(), "name": "urgent"})
	got := decode[created](t, rec)
	if rec.Code != http.StatusOK || got.ID != urgent.ID || got.Name != "Urgent" || !got.Matched {
		t.Errorf("status = %d, body %s; want 200 with the board's Urgent, matched", rec.Code, rec.Body)
	}
	if got := o.labelNames(b); !slices.Equal(got, []string{"Urgent"}) {
		t.Errorf("labels = %v, want only Urgent", got)
	}
	// Without the web's id a taken name is still a 409, as before.
	if rec := o.do(http.MethodPost, labelsPath(b), map[string]string{"name": "URGENT"}); rec.Code != http.StatusConflict {
		t.Errorf("without an id: status = %d, want 409", rec.Code)
	}
	// A normal create doesn't claim a match.
	rec = o.do(http.MethodPost, labelsPath(b), map[string]any{"id": uuid.NewString(), "name": "Later"})
	if rec.Code != http.StatusCreated || strings.Contains(rec.Body.String(), "matched") {
		t.Errorf("status = %d, body %s; want 201 without matched", rec.Code, rec.Body)
	}
}

func TestLabelRenamesApplyByEditTime(t *testing.T) {
	o, _ := newOwner(t)
	t0 := time.Now().Add(-time.Hour)
	b := o.create("Home")
	l := decode[label](t, o.must(http.MethodPost, labelsPath(b), map[string]any{"name": "v1", "edited_at": stamp(t0.Add(time.Minute))}, http.StatusCreated))
	path := labelsPath(b) + "/" + l.ID
	rename := func(name string, at time.Time) label {
		return decode[label](t, o.must(http.MethodPatch, path, map[string]any{"name": name, "edited_at": stamp(at)}, http.StatusOK))
	}

	if got := rename("v0", t0); got.Name != "v1" {
		t.Errorf("name = %q, want the create's v1 to beat an older rename", got.Name)
	}
	rename("v3", t0.Add(3*time.Minute))
	if got := rename("v2", t0.Add(2*time.Minute)); got.Name != "v3" {
		t.Errorf("name = %q, want the later rename v3", got.Name)
	}
	if got := rename("v3 again", t0.Add(3*time.Minute)); got.Name != "v3 again" {
		t.Errorf("name = %q, want a tie to go to the rename that arrives last", got.Name)
	}
	// A rename that loses changes nothing, so it can't clash with a name.
	o.addLabel(b, "Taken")
	if got := rename("taken", t0); got.Name != "v3 again" {
		t.Errorf("name = %q, want an older rename ignored, not refused", got.Name)
	}

	if rec := o.do(http.MethodPatch, path, map[string]any{"name": "x", "edited_at": "soon"}); rec.Code != http.StatusBadRequest {
		t.Errorf("bad edited_at: status = %d, want 400", rec.Code)
	}
	o.must(http.MethodDelete, path, nil, http.StatusNoContent)
	if rec := o.do(http.MethodPatch, path, map[string]any{"name": "x", "edited_at": stamp(time.Now())}); rec.Code != http.StatusNotFound {
		t.Errorf("rename of a deleted label: status = %d, want 404", rec.Code)
	}
}

// labelChange is the answer to applying or removing a label on a card.
type labelChange struct {
	card
	Applied bool `json:"applied"`
}

func labelNameList(ls []label) []string {
	out := []string{}
	for _, l := range ls {
		out = append(out, l.Name)
	}
	return out
}

func TestEachLabelOnACardKeepsItsOwnEditTime(t *testing.T) {
	o, _ := newOwner(t)
	t0 := time.Now().Add(-time.Hour)
	b := o.create("Home")
	k := decode[card](t, o.must(http.MethodPost, cardsPath(b), map[string]any{"column_id": b.Columns[0].ID, "title": "v1", "edited_at": stamp(t0)}, http.StatusCreated))
	urgent, later, soon := o.addLabel(b, "Urgent"), o.addLabel(b, "Later"), o.addLabel(b, "Soon")
	set := func(method string, l label, at time.Time) labelChange {
		t.Helper()
		return decode[labelChange](t, o.must(method, cardLabelPath(b, k, l), map[string]any{"edited_at": stamp(at)}, http.StatusOK))
	}

	// The title changed on one device and a label added on another, which
	// syncs later with an older edit time: both apply.
	o.must(http.MethodPatch, cardPath(b, k), map[string]any{"title": "v2", "edited_at": stamp(t0.Add(2 * time.Minute))}, http.StatusOK)
	got := set(http.MethodPut, urgent, t0.Add(time.Minute))
	if !got.Applied || got.Title != "v2" || !slices.Equal(labelNameList(got.Labels), []string{"Urgent"}) {
		t.Errorf("answer = %+v, want applied, title v2 and label Urgent", got)
	}

	// Two devices add different labels offline: both apply, whichever
	// arrives first.
	set(http.MethodPut, later, t0.Add(4*time.Minute))
	if got := set(http.MethodPut, soon, t0.Add(3*time.Minute)); !got.Applied {
		t.Errorf("answer = %+v, want the older add of another label applied", got)
	}
	if got := o.cardLabels(b, k); !slices.Equal(got, []string{"Later", "Soon", "Urgent"}) {
		t.Errorf("labels = %v, want all three", got)
	}

	// An add and a remove of one label resolve by edit time.
	got = set(http.MethodDelete, urgent, t0.Add(30*time.Second))
	if got.Applied || !slices.Contains(labelNameList(got.Labels), "Urgent") {
		t.Errorf("answer = %+v, want an older removal not applied, the card as coreban has it", got)
	}
	if got := set(http.MethodDelete, urgent, t0.Add(time.Minute)); !got.Applied || slices.Contains(labelNameList(got.Labels), "Urgent") {
		t.Errorf("answer = %+v, want a tie to go to the removal that arrives last", got)
	}
	if got := set(http.MethodPut, urgent, t0.Add(30*time.Second)); got.Applied {
		t.Errorf("answer = %+v, want an add older than the removal not applied", got)
	}
	// Without a body, a change is made now, as before.
	if got := decode[labelChange](t, o.must(http.MethodPut, cardLabelPath(b, k, urgent), nil, http.StatusOK)); !got.Applied {
		t.Errorf("answer = %+v, want applied", got)
	}
	if rec := o.do(http.MethodPut, cardLabelPath(b, k, urgent), map[string]any{"edited_at": "soon"}); rec.Code != http.StatusBadRequest {
		t.Errorf("bad edited_at: status = %d, want 400", rec.Code)
	}

	// Gone on another device: 404.
	o.must(http.MethodDelete, labelsPath(b)+"/"+later.ID, nil, http.StatusNoContent)
	if rec := o.do(http.MethodPut, cardLabelPath(b, k, later), map[string]any{"edited_at": stamp(time.Now())}); rec.Code != http.StatusNotFound {
		t.Errorf("apply a deleted label: status = %d, want 404", rec.Code)
	}
	o.must(http.MethodDelete, cardPath(b, k), nil, http.StatusNoContent)
	if rec := o.do(http.MethodDelete, cardLabelPath(b, k, urgent), map[string]any{"edited_at": stamp(time.Now())}); rec.Code != http.StatusNotFound {
		t.Errorf("label change on a deleted card: status = %d, want 404", rec.Code)
	}
}

func TestACardsOldWholeSetLabelTimeHoldsForLabelsWithoutTheirOwn(t *testing.T) {
	o, _ := newOwner(t)
	t0 := time.Now().Add(-time.Hour)
	b := o.create("Home")
	k := o.createCard(b, b.Columns[0], "Fix the NAS")
	urgent := o.addLabel(b, "Urgent")
	// A card whose labels last changed under #39, which kept one time for
	// the whole set.
	if _, err := testharness.Postgres(t).Exec(context.Background(),
		`UPDATE cards SET field_edited_at = field_edited_at || jsonb_build_object('labels', $2::text) WHERE id = $1`,
		k.ID, stamp(t0.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	if got := decode[labelChange](t, o.must(http.MethodPut, cardLabelPath(b, k, urgent), map[string]any{"edited_at": stamp(t0)}, http.StatusOK)); got.Applied {
		t.Errorf("answer = %+v, want a change older than the whole set's time not applied", got)
	}
	if got := decode[labelChange](t, o.must(http.MethodPut, cardLabelPath(b, k, urgent), map[string]any{"edited_at": stamp(t0.Add(2 * time.Minute))}, http.StatusOK)); !got.Applied {
		t.Errorf("answer = %+v, want a newer change applied", got)
	}
}

func TestACardMovedToAColumnThatIsGoneLandsInTheFirstColumn(t *testing.T) {
	o, _ := newOwner(t)
	t0 := time.Now().Add(-time.Hour)
	b := o.create("Home")
	k := decode[card](t, o.must(http.MethodPost, cardsPath(b), map[string]any{"column_id": b.Columns[1].ID, "title": "Fix the NAS", "edited_at": stamp(t0)}, http.StatusCreated))
	path := cardPath(b, k) + "/move"
	gone := o.addColumn(b, "Soon gone", "todo")
	o.must(http.MethodDelete, columnPath(b, gone), nil, http.StatusNoContent)

	// A move older than the card's last one changes nothing, and doesn't fail.
	o.must(http.MethodPost, path, map[string]any{"column_id": b.Columns[2].ID, "index": 0, "edited_at": stamp(t0.Add(2 * time.Minute))}, http.StatusOK)
	rec := o.do(http.MethodPost, path, map[string]any{"column_id": gone.ID, "index": 0, "edited_at": stamp(t0.Add(time.Minute))})
	if got := decode[offlineCard](t, rec); rec.Code != http.StatusOK || got.ColumnID != b.Columns[2].ID || got.ColumnGone {
		t.Errorf("older move to a gone column: status = %d, body %s; want 200 with the card left in Done", rec.Code, rec.Body)
	}

	o.createCard(b, b.Columns[0], "already first")
	rec = o.do(http.MethodPost, path, map[string]any{"column_id": gone.ID, "index": 0, "edited_at": stamp(t0.Add(3 * time.Minute))})
	if got := decode[offlineCard](t, rec); rec.Code != http.StatusOK || got.ColumnID != b.Columns[0].ID || got.Status != "todo" || !got.ColumnGone {
		t.Errorf("move to a gone column: status = %d, body %s; want 200 in the first column, saying its column is gone", rec.Code, rec.Body)
	}
	// Its index was among the gone column's cards: it goes to the bottom.
	if first := o.get(b).Columns[0].Cards; len(first) != 2 || first[1].ID != k.ID {
		t.Errorf("first column = %+v, want the moved card at the bottom", first)
	}
	if got := decode[offlineCard](t, o.do(http.MethodPost, path, map[string]any{"column_id": b.Columns[1].ID, "index": 0, "edited_at": stamp(t0.Add(4 * time.Minute))})); got.ColumnGone || got.ColumnID != b.Columns[1].ID {
		t.Errorf("card = %+v, want column_gone only when it was", got)
	}

	// Without edited_at it is a wrong column, as before; so is a column on
	// another of the owner's boards.
	if rec := o.do(http.MethodPost, path, map[string]any{"column_id": gone.ID, "index": 0}); rec.Code != http.StatusBadRequest {
		t.Errorf("move without edited_at to a gone column: status = %d, want 400", rec.Code)
	}
	elsewhere := o.create("Elsewhere")
	if rec := o.do(http.MethodPost, path, map[string]any{"column_id": elsewhere.Columns[0].ID, "index": 0, "edited_at": stamp(time.Now())}); rec.Code != http.StatusBadRequest {
		t.Errorf("move to another board's column: status = %d, want 400", rec.Code)
	}

	o.must(http.MethodDelete, "/api/coreban/boards/"+b.ID, nil, http.StatusNoContent)
	if rec := o.do(http.MethodPost, path, map[string]any{"column_id": gone.ID, "index": 0, "edited_at": stamp(time.Now())}); rec.Code != http.StatusNotFound {
		t.Errorf("move on a deleted board: status = %d, want 404", rec.Code)
	}
}
