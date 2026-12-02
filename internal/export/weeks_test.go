package export_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/ejsadiarin/coreban/internal/export"
	"github.com/ejsadiarin/coreban/internal/testharness"
)

// thisMonday is the current week's Monday in Manila, the test owners' zone.
func thisMonday() string {
	loc, _ := time.LoadLocation("Asia/Manila")
	d := time.Now().In(loc)
	return d.AddDate(0, 0, -((int(d.Weekday()) + 6) % 7)).Format(time.DateOnly)
}

func mondayAfter(week string, n int) string {
	d, _ := time.Parse(time.DateOnly, week)
	return d.AddDate(0, 0, 7*n).Format(time.DateOnly)
}

// api calls h with a JSON body, failing unless the status is want.
func api(t *testing.T, h http.Handler, method, path string, body any, want int) []byte {
	t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	rec := call(t, h, method, path, raw)
	if rec.Code != want {
		t.Fatalf("%s %s: status = %d, want %d, body %s", method, path, rec.Code, want, rec.Body)
	}
	return rec.Body.Bytes()
}

type apiBoard struct {
	ID      string `json:"id"`
	Columns []struct {
		ID string `json:"id"`
	} `json:"columns"`
}

type apiCard struct {
	ID      string          `json:"id"`
	Title   string          `json:"title"`
	Week    json.RawMessage `json:"week"`
	Weeks   []string        `json:"weeks"`
	Slipped []string        `json:"slipped"`
}

type review struct {
	Goal      *string   `json:"goal"`
	Retro     *string   `json:"retro"`
	Completed []apiCard `json:"completed"`
	Remaining []apiCard `json:"remaining"`
}

// weeklyOwner gives owner a weekly board with a goal and retro this week,
// cards this week, next week and in the Backlog, and a continuous board
// with a card never planned. It returns the weekly board's id.
func weeklyOwner(t *testing.T, h http.Handler) string {
	t.Helper()
	var b apiBoard
	_ = json.Unmarshal(api(t, h, http.MethodPost, "/api/coreban/boards", map[string]any{"name": "Work"}, http.StatusCreated), &b)
	api(t, h, http.MethodPatch, "/api/coreban/boards/"+b.ID, map[string]any{"cadence": "weekly"}, http.StatusOK)
	cards := "/api/coreban/boards/" + b.ID + "/cards"
	var done apiCard
	_ = json.Unmarshal(api(t, h, http.MethodPost, cards, map[string]any{"title": "Ship v1", "column_id": b.Columns[0].ID}, http.StatusCreated), &done)
	api(t, h, http.MethodPost, cards+"/"+done.ID+"/move", map[string]any{"column_id": b.Columns[2].ID, "index": 0}, http.StatusOK)
	api(t, h, http.MethodPost, cards, map[string]any{"title": "Write docs", "column_id": b.Columns[0].ID}, http.StatusCreated)
	api(t, h, http.MethodPost, cards, map[string]any{"title": "Next", "column_id": b.Columns[0].ID, "week": mondayAfter(thisMonday(), 1)}, http.StatusCreated)
	api(t, h, http.MethodPost, cards, map[string]any{"title": "Someday", "column_id": b.Columns[0].ID, "week": nil}, http.StatusCreated)
	api(t, h, http.MethodPatch, "/api/coreban/boards/"+b.ID+"/weeks/"+thisMonday(),
		map[string]any{"goal": "Ship v1", "retro": "Went well."}, http.StatusOK)

	var home apiBoard
	_ = json.Unmarshal(api(t, h, http.MethodPost, "/api/coreban/boards", map[string]any{"name": "Home"}, http.StatusCreated), &home)
	api(t, h, http.MethodPost, "/api/coreban/boards/"+home.ID+"/cards", map[string]any{"title": "Mow", "column_id": home.Columns[0].ID}, http.StatusCreated)
	return b.ID
}

func readReview(t *testing.T, h http.Handler, boardID, week string) review {
	t.Helper()
	var r review
	_ = json.Unmarshal(api(t, h, http.MethodGet, "/api/coreban/boards/"+boardID+"/weeks/"+week+"/review", nil, http.StatusOK), &r)
	return r
}

func titles(ks []apiCard) []string {
	out := []string{}
	for _, k := range ks {
		out = append(out, k.Title)
	}
	return out
}

func checkWorkWeek(t *testing.T, h http.Handler, boardID string) {
	t.Helper()
	r := readReview(t, h, boardID, thisMonday())
	if r.Goal == nil || *r.Goal != "Ship v1" || r.Retro == nil || *r.Retro != "Went well." {
		t.Errorf("review goal %v retro %v", r.Goal, r.Retro)
	}
	if !slices.Equal(titles(r.Completed), []string{"Ship v1"}) || !slices.Equal(titles(r.Remaining), []string{"Write docs"}) {
		t.Errorf("review completed %v remaining %v", titles(r.Completed), titles(r.Remaining))
	}
	if next := readReview(t, h, boardID, mondayAfter(thisMonday(), 1)); !slices.Equal(titles(next.Remaining), []string{"Next"}) {
		t.Errorf("next week remaining %v, want [Next]", titles(next.Remaining))
	}
	var backlog []apiCard
	_ = json.Unmarshal(api(t, h, http.MethodGet, "/api/coreban/boards/"+boardID+"/cards?backlog=true", nil, http.StatusOK), &backlog)
	if !slices.Equal(titles(backlog), []string{"Someday"}) {
		t.Errorf("backlog %v, want [Someday]", titles(backlog))
	}
}

// Weeks travel: the same ids, weeks and reviews come back in an empty
// owner, and the part still validates and re-exports the same.
func TestWeeksTravelInTheKanbanPart(t *testing.T) {
	pool := testharness.Postgres(t)
	source, target := uuid.New(), uuid.New()
	src := router(t, source, nil, "coreban:read", "coreban:write")
	boardID := weeklyOwner(t, src)
	file := exportOf(t, src)
	for _, want := range []string{`"cadence":"weekly"`, `"goal":"Ship v1"`, `"week":null`} {
		if !bytes.Contains(file, []byte(want)) {
			t.Errorf("export lacks %s: %s", want, file)
		}
	}
	inst, _ := jsonschema.UnmarshalJSON(bytes.NewReader(file))
	if err := partSchema(t).Validate(inst); err != nil {
		t.Errorf("a weekly export does not validate: %v", err)
	}
	clear(t, pool, source)

	dst := router(t, target, nil, "coreban:read", "coreban:write")
	code, res := importInto(t, dst, file, "")
	if code != http.StatusOK || res.Status != export.StatusImported || res.Counts["weeks"].Created != 1 {
		t.Fatalf("status %d, result %+v weeks %+v", code, res, res.Counts["weeks"])
	}
	checkWorkWeek(t, dst, boardID)
	if again := exportOf(t, dst); !sameData(t, file, again) {
		t.Errorf("re-export differs:\n%s\n%s", file, again)
	}
	// A card never planned stays so: switching its board to weekly plans it.
	var boards []apiBoard
	_ = json.Unmarshal(api(t, dst, http.MethodGet, "/api/coreban/boards", nil, http.StatusOK), &boards)
	var home struct {
		Columns []struct {
			Cards []apiCard `json:"cards"`
		} `json:"columns"`
	}
	_ = json.Unmarshal(api(t, dst, http.MethodPatch, "/api/coreban/boards/"+boards[1].ID, map[string]any{"cadence": "weekly"}, http.StatusOK), &home)
	if len(home.Columns[0].Cards) != 1 {
		t.Errorf("the never-planned card isn't in this week after switching: %+v", home.Columns)
	}

	if code, res := importInto(t, dst, file, ""); code != http.StatusOK || res.Counts["weeks"].Created != 0 || res.Counts["weeks"].Skipped != 1 {
		t.Errorf("reimport: status %d weeks %+v, want the week skipped", code, res.Counts["weeks"])
	}
}

// Another account's part comes in under derived ids, weeks and all.
func TestAnotherAccountsWeeksComeInUnderDerivedIDs(t *testing.T) {
	testharness.Postgres(t)
	source, target := uuid.New(), uuid.New()
	src := router(t, source, nil, "coreban:read", "coreban:write")
	boardID := weeklyOwner(t, src)
	file := exportOf(t, src)

	dst := router(t, target, nil, "coreban:read", "coreban:write")
	if code, res := importInto(t, dst, file, ""); code != http.StatusOK || res.Status != export.StatusImported {
		t.Fatalf("status %d, result %+v", code, res)
	}
	checkWorkWeek(t, dst, export.DeriveID(target, uuid.MustParse(boardID)).String())
}

// A card planned into a week that has passed since the export lands where
// carry-over would have put it, slipping out of each week it passed.
func TestAnImportedCardInAPastWeekCarriesOver(t *testing.T) {
	pool := testharness.Postgres(t)
	source, target := uuid.New(), uuid.New()
	src := router(t, source, nil, "coreban:read", "coreban:write")
	boardID := weeklyOwner(t, src)
	file := exportOf(t, src)
	clear(t, pool, source)

	now, then := thisMonday(), mondayAfter(thisMonday(), -2)
	var part map[string]any
	_ = json.Unmarshal(file, &part)
	for _, b := range part["data"].(map[string]any)["boards"].([]any) {
		for _, k := range b.(map[string]any)["cards"].([]any) {
			if k := k.(map[string]any); k["title"] == "Write docs" {
				k["week"], k["weeks"] = then, []string{then}
			}
		}
	}
	file, _ = json.Marshal(part)

	dst := router(t, target, nil, "coreban:read", "coreban:write")
	if code, res := importInto(t, dst, file, ""); code != http.StatusOK || res.Status != export.StatusImported {
		t.Fatalf("status %d, result %+v", code, res)
	}
	var cards []apiCard
	_ = json.Unmarshal(api(t, dst, http.MethodGet, "/api/coreban/boards/"+boardID+"/cards", nil, http.StatusOK), &cards)
	for _, k := range cards {
		if k.Title != "Write docs" {
			continue
		}
		if string(k.Week) != `"`+now+`"` || !slices.Equal(k.Weeks, []string{then, mondayAfter(then, 1), now}) ||
			!slices.Equal(k.Slipped, []string{then, mondayAfter(then, 1)}) {
			t.Errorf("week %s weeks %v slipped %v, want %s carried over from %s", k.Week, k.Weeks, k.Slipped, now, then)
		}
		return
	}
	t.Fatal("no Write docs card")
}

func TestAPartWithABadWeekIsRefused(t *testing.T) {
	testharness.Postgres(t)
	owner := uuid.New()
	h := router(t, owner, nil, "coreban:read", "coreban:write")
	weeklyOwner(t, h)
	file := exportOf(t, h)
	for _, bad := range []string{`"week":"2026-12-01"`, `"cadence":"monthly"`} {
		var mangled []byte
		switch bad {
		case `"cadence":"monthly"`:
			mangled = bytes.Replace(file, []byte(`"cadence":"weekly"`), []byte(bad), 1)
		default:
			mangled = bytes.Replace(file, []byte(`"week":null`), []byte(bad), 1)
		}
		if code, res := importInto(t, router(t, uuid.New(), nil, "coreban:write"), mangled, ""); code != http.StatusUnprocessableEntity || res.Status != export.StatusFailed {
			t.Errorf("%s: status %d result %+v, want refused", bad, code, res)
		}
	}
}

// A continuous board's cards that join the owner's weekly board are what
// switching their board to weekly would make them: a card never planned
// comes into this week, and one left in an ended week slips out of that
// week only.
func TestContinuousCardsJoiningAWeeklyBoardAreSwitchedWithIt(t *testing.T) {
	testharness.Postgres(t)
	owner := uuid.New()
	h := router(t, owner, nil, "coreban:read", "coreban:write")
	boardID := weeklyOwner(t, h)
	file := exportOf(t, h)

	now, then := thisMonday(), mondayAfter(thisMonday(), -3)
	var part map[string]any
	_ = json.Unmarshal(file, &part)
	for _, b := range part["data"].(map[string]any)["boards"].([]any) {
		b := b.(map[string]any)
		if b["id"] != boardID {
			continue
		}
		b["cadence"] = "continuous"
		column := b["columns"].([]any)[0].(map[string]any)["id"]
		b["cards"] = append(b["cards"].([]any),
			map[string]any{"id": uuid.NewString(), "column_id": column, "title": "Never planned", "description": "", "position": 9, "labels": []any{}},
			map[string]any{"id": uuid.NewString(), "column_id": column, "title": "Left", "description": "", "position": 10, "labels": []any{},
				"week": then, "weeks": []string{then}, "slipped": []string{}})
	}
	file, _ = json.Marshal(part)
	if code, res := importInto(t, h, file, ""); code != http.StatusOK || res.Counts["cards"].Created != 2 {
		t.Fatalf("status %d, result %+v", code, res)
	}

	var cards []apiCard
	_ = json.Unmarshal(api(t, h, http.MethodGet, "/api/coreban/boards/"+boardID+"/cards", nil, http.StatusOK), &cards)
	got := map[string]apiCard{}
	for _, k := range cards {
		got[k.Title] = k
	}
	if k := got["Never planned"]; string(k.Week) != `"`+now+`"` || !slices.Equal(k.Weeks, []string{now}) {
		t.Errorf("never planned: week %s weeks %v, want %s", k.Week, k.Weeks, now)
	}
	if k := got["Left"]; string(k.Week) != `"`+now+`"` || !slices.Equal(k.Slipped, []string{then}) {
		t.Errorf("left in %s: week %s slipped %v, want %s and only %s slipped", then, k.Week, k.Slipped, now, then)
	}
	if k := got["Write docs"]; string(k.Week) != `"`+now+`"` || len(k.Slipped) != 0 {
		t.Errorf("the owner's own card changed: week %s slipped %v", k.Week, k.Slipped)
	}
}
