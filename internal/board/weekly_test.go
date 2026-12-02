package board_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
)

// weeklyBoard is a board read with its cadence and, when weekly, the week
// its columns show.
type weeklyBoard struct {
	ID      string   `json:"id"`
	Cadence string   `json:"cadence"`
	Week    *string  `json:"week"`
	Columns []column `json:"columns"`
}

// boardPath is the path of board b.
func boardPath(b board) string { return "/api/coreban/boards/" + b.ID }

func (o owner) setCadence(b board, cadence string) weeklyBoard {
	o.t.Helper()
	rec := o.do(http.MethodPatch, boardPath(b), map[string]any{"cadence": cadence})
	if rec.Code != http.StatusOK {
		o.t.Fatalf("set cadence %q: status = %d, body %s", cadence, rec.Code, rec.Body)
	}
	return decode[weeklyBoard](o.t, rec)
}

func (o owner) weekly(b board, query string) weeklyBoard {
	o.t.Helper()
	rec := o.do(http.MethodGet, boardPath(b)+query, nil)
	if rec.Code != http.StatusOK {
		o.t.Fatalf("get %s: status = %d, body %s", query, rec.Code, rec.Body)
	}
	return decode[weeklyBoard](o.t, rec)
}

// mondayOf is the Monday of t's week in loc, written as a date: worked
// out independently of coreban's own week arithmetic.
func mondayOf(t time.Time, loc *time.Location) string {
	d := t.In(loc)
	back := (int(d.Weekday()) + 6) % 7 // Monday 0 … Sunday 6
	return d.AddDate(0, 0, -back).Format(time.DateOnly)
}

// thisWeek is the current week's Monday in UTC, the zone of an owner who
// has set none.
func thisWeek() string { return mondayOf(time.Now(), time.UTC) }

// weekAfter is the Monday n weeks after week.
func weekAfter(week string, n int) string {
	d, _ := time.Parse(time.DateOnly, week)
	return d.AddDate(0, 0, 7*n).Format(time.DateOnly)
}

func TestABoardStartsContinuousAndSwitchesToWeekly(t *testing.T) {
	o, _ := newOwner(t)
	b := o.create("Work")

	if got := o.weekly(b, ""); got.Cadence != "continuous" || got.Week != nil {
		t.Fatalf("new board cadence = %q week = %v, want continuous with no week", got.Cadence, got.Week)
	}
	got := o.setCadence(b, "weekly")
	if got.Cadence != "weekly" {
		t.Fatalf("cadence = %q, want weekly", got.Cadence)
	}
	if read := o.weekly(b, ""); read.Cadence != "weekly" || read.Week == nil || *read.Week != thisWeek() {
		t.Errorf("weekly board read = cadence %q week %v, want weekly showing %s", read.Cadence, read.Week, thisWeek())
	}
	if rec := o.do(http.MethodPatch, boardPath(b), map[string]any{"cadence": "monthly"}); rec.Code != http.StatusBadRequest {
		t.Errorf("cadence monthly: status = %d, want 400", rec.Code)
	}
}

// plannedCard is a card read with where it stands on a weekly board.
type plannedCard struct {
	ID       string          `json:"id"`
	Title    string          `json:"title"`
	ColumnID string          `json:"column_id"`
	Week     json.RawMessage `json:"week"`
	Weeks    []string        `json:"weeks"`
}

// plannedWeek is the card's week, "backlog" for null, "" when absent.
func (c plannedCard) plannedWeek() string {
	switch string(c.Week) {
	case "":
		return ""
	case "null":
		return "backlog"
	}
	var w string
	_ = json.Unmarshal(c.Week, &w)
	return w
}

func (o owner) newCard(b weeklyBoard, body map[string]any) plannedCard {
	o.t.Helper()
	body["column_id"] = b.Columns[0].ID
	rec := o.do(http.MethodPost, cardsPath(board{ID: b.ID}), body)
	if rec.Code != http.StatusCreated {
		o.t.Fatalf("create card %v: status = %d, body %s", body, rec.Code, rec.Body)
	}
	return decode[plannedCard](o.t, rec)
}

func (o owner) plan(b weeklyBoard, k plannedCard, week any) *httptest.ResponseRecorder {
	o.t.Helper()
	return o.do(http.MethodPatch, cardsPath(board{ID: b.ID})+"/"+k.ID, map[string]any{"week": week})
}

func titlesIn(b weeklyBoard) []string {
	var out []string
	for _, c := range b.Columns {
		for _, k := range c.Cards {
			out = append(out, k.Title)
		}
	}
	return out
}

func TestCardsArePlannedIntoThisWeekOrAFutureOneOrTheBacklog(t *testing.T) {
	o, _ := newOwner(t)
	created := o.create("Work")
	b := o.setCadence(created, "weekly")
	now, next := thisWeek(), weekAfter(thisWeek(), 1)

	ship := o.newCard(b, map[string]any{"title": "Ship v1"})
	if ship.plannedWeek() != now || !slices.Equal(ship.Weeks, []string{now}) {
		t.Errorf("new card week = %s weeks %v, want this week %s", ship.plannedWeek(), ship.Weeks, now)
	}
	idea := o.newCard(b, map[string]any{"title": "Someday idea", "week": nil})
	if idea.plannedWeek() != "backlog" || len(idea.Weeks) != 0 {
		t.Errorf("card created into the backlog: week = %s weeks %v", idea.plannedWeek(), idea.Weeks)
	}
	later := o.newCard(b, map[string]any{"title": "Write docs", "week": next})
	if later.plannedWeek() != next {
		t.Errorf("card created into next week: week = %s, want %s", later.plannedWeek(), next)
	}

	// Plan the idea into next week, then change mind to this week: next week
	// hadn't started, so it leaves no trace.
	if rec := o.plan(b, idea, next); rec.Code != http.StatusOK {
		t.Fatalf("plan into next week: status = %d, body %s", rec.Code, rec.Body)
	}
	rec := o.plan(b, idea, now)
	if rec.Code != http.StatusOK {
		t.Fatalf("plan into this week: status = %d, body %s", rec.Code, rec.Body)
	}
	if got := decode[plannedCard](t, rec); got.plannedWeek() != now || !slices.Equal(got.Weeks, []string{now}) {
		t.Errorf("replanned card: week = %s weeks %v, want %s with history [%s]", got.plannedWeek(), got.Weeks, now, now)
	}
	if rec := o.plan(b, later, nil); rec.Code != http.StatusOK || decode[plannedCard](t, rec).plannedWeek() != "backlog" {
		t.Errorf("back to the backlog: status = %d, body %s", rec.Code, rec.Body)
	}

	if got := titlesIn(o.weekly(created, "")); !slices.Equal(got, []string{"Ship v1", "Someday idea"}) {
		t.Errorf("this week's board = %v, want [Ship v1 Someday idea]", got)
	}
	if got := titlesIn(o.weekly(created, "?week="+next)); len(got) != 0 {
		t.Errorf("next week's board = %v, want empty", got)
	}
	rec = o.do(http.MethodGet, "/api/coreban/boards/"+b.ID+"/cards?backlog=true", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("backlog: status = %d, body %s", rec.Code, rec.Body)
	}
	var backlog []string
	for _, k := range decode[[]plannedCard](t, rec) {
		backlog = append(backlog, k.Title)
	}
	if !slices.Equal(backlog, []string{"Write docs"}) {
		t.Errorf("backlog = %v, want [Write docs]", backlog)
	}
}

func TestPlanningRefusesPastWeeksNonMondaysAndContinuousBoards(t *testing.T) {
	o, _ := newOwner(t)
	created := o.create("Work")
	plain := o.weekly(created, "")
	k := o.newCard(plain, map[string]any{"title": "Fix the NAS"})
	if k.plannedWeek() != "" {
		t.Errorf("card on a continuous board shows week %s, want none", k.plannedWeek())
	}
	if rec := o.plan(plain, k, thisWeek()); rec.Code != http.StatusConflict {
		t.Errorf("plan on a continuous board: status = %d, want 409", rec.Code)
	}
	if rec := o.do(http.MethodPost, cardsPath(board{ID: plain.ID}),
		map[string]any{"title": "x", "column_id": plain.Columns[0].ID, "week": thisWeek()}); rec.Code != http.StatusConflict {
		t.Errorf("create with a week on a continuous board: status = %d, want 409", rec.Code)
	}

	b := o.setCadence(created, "weekly")
	k = o.newCard(b, map[string]any{"title": "Ship v1"})
	if rec := o.plan(b, k, weekAfter(thisWeek(), -1)); rec.Code != http.StatusBadRequest {
		t.Errorf("plan into last week: status = %d, want 400", rec.Code)
	}
	thisMonday, _ := time.Parse(time.DateOnly, thisWeek())
	if rec := o.plan(b, k, thisMonday.AddDate(0, 0, 1).Format(time.DateOnly)); rec.Code != http.StatusBadRequest {
		t.Errorf("plan into a Tuesday: status = %d, want 400", rec.Code)
	}
	if rec := o.do(http.MethodGet, boardPath(created)+"?week=tomorrow", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("read week=tomorrow: status = %d, want 400", rec.Code)
	}
}

func (o owner) cardIn(b board, title string) plannedCard {
	o.t.Helper()
	rec := o.do(http.MethodGet, cardsPath(b), nil)
	for _, k := range decode[[]plannedCard](o.t, rec) {
		if k.Title == title {
			return k
		}
	}
	o.t.Fatalf("no card %q on the board", title)
	return plannedCard{}
}

func TestSwitchingCadenceKeepsTheBoardLookingTheSame(t *testing.T) {
	o, _ := newOwner(t)
	created := o.create("Work")
	plain := o.weekly(created, "")
	o.newCard(plain, map[string]any{"title": "Fix the NAS"})
	done := o.newCard(plain, map[string]any{"title": "Old win"})
	o.mustMove(created, card{ID: done.ID}, plain.Columns[2], 0)
	gone := o.newCard(plain, map[string]any{"title": "Shelved"})
	o.patchCard(created, card{ID: gone.ID}, map[string]any{"archived": true})

	// Continuous → weekly: unfinished cards are this week's; the completed
	// one and the archived one stay out of it.
	b := o.setCadence(created, "weekly")
	if got := titlesIn(b); !slices.Equal(got, []string{"Fix the NAS"}) {
		t.Errorf("first week after switching = %v, want [Fix the NAS]", got)
	}
	if k := o.cardIn(created, "Old win"); k.plannedWeek() != "backlog" {
		t.Errorf("completed card week = %s, want backlog", k.plannedWeek())
	}
	idea := o.newCard(b, map[string]any{"title": "Someday idea", "week": nil})

	// Weekly → continuous: every card shows again, without weeks.
	plain = o.setCadence(created, "continuous")
	if got := titlesIn(plain); !slices.Equal(got, []string{"Fix the NAS", "Someday idea", "Old win"}) {
		t.Errorf("continuous again = %v, want every unarchived card", got)
	}
	if k := o.cardIn(created, "Fix the NAS"); k.plannedWeek() != "" || k.Weeks != nil {
		t.Errorf("continuous card shows week %s weeks %v, want neither", k.plannedWeek(), k.Weeks)
	}
	o.newCard(plain, map[string]any{"title": "Made while continuous"})

	// Weekly again: plans come back as they were; a card made in between
	// goes into this week, the Backlog card stays there.
	b = o.setCadence(created, "weekly")
	if got := titlesIn(b); !slices.Equal(got, []string{"Fix the NAS", "Made while continuous"}) {
		t.Errorf("weekly again = %v, want [Fix the NAS Made while continuous]", got)
	}
	if k := o.cardIn(created, idea.Title); k.plannedWeek() != "backlog" {
		t.Errorf("backlog card after switching back = %s, want backlog", k.plannedWeek())
	}
}

func TestCadenceAndPlansApplyByEditTime(t *testing.T) {
	o, _ := newOwner(t)
	created := o.create("Work")
	now := time.Now()
	o.must(http.MethodPatch, boardPath(created), map[string]any{"cadence": "weekly", "edited_at": stamp(now)}, http.StatusOK)
	got := decode[weeklyBoard](t, o.must(http.MethodPatch, boardPath(created),
		map[string]any{"cadence": "continuous", "edited_at": stamp(now.Add(-time.Minute))}, http.StatusOK))
	if got.Cadence != "weekly" {
		t.Fatalf("an older cadence edit applied: cadence = %s", got.Cadence)
	}

	b := o.weekly(created, "")
	k := o.newCard(b, map[string]any{"title": "Ship v1"})
	path := "/api/coreban/boards/" + b.ID + "/cards/" + k.ID
	o.must(http.MethodPatch, path, map[string]any{"week": nil, "edited_at": stamp(now.Add(time.Second))}, http.StatusOK)
	older := decode[plannedCard](t, o.must(http.MethodPatch, path,
		map[string]any{"week": weekAfter(thisWeek(), 1), "edited_at": stamp(now.Add(-time.Minute))}, http.StatusOK))
	if older.plannedWeek() != "backlog" {
		t.Errorf("an older plan applied: week = %s, want backlog", older.plannedWeek())
	}
}

func TestAPlanQueuedInAWeekThatHasSinceEndedLandsInThisWeek(t *testing.T) {
	o, _ := newOwner(t)
	created := o.create("Work")
	b := o.setCadence(created, "weekly")
	last := weekAfter(thisWeek(), -1)
	made := stamp(time.Now().Add(-7 * 24 * time.Hour))

	k := decode[plannedCard](t, o.must(http.MethodPost, cardsPath(created), map[string]any{
		"id": uuid.NewString(), "title": "Made offline", "column_id": b.Columns[0].ID, "week": last, "edited_at": made,
	}, http.StatusCreated))
	if k.plannedWeek() != thisWeek() {
		t.Errorf("queued create into last week: week = %s, want this week %s", k.plannedWeek(), thisWeek())
	}
	o.must(http.MethodPatch, cardsPath(created)+"/"+k.ID, map[string]any{"week": nil}, http.StatusOK)
	got := decode[plannedCard](t, o.must(http.MethodPatch, cardsPath(created)+"/"+k.ID,
		map[string]any{"week": last, "edited_at": stamp(time.Now())}, http.StatusOK))
	if got.plannedWeek() != thisWeek() {
		t.Errorf("queued plan into last week: week = %s, want this week %s", got.plannedWeek(), thisWeek())
	}
}

func TestTheBacklogIsOnlyAWeeklyBoards(t *testing.T) {
	o, _ := newOwner(t)
	b := o.create("Work")
	if rec := o.do(http.MethodGet, cardsPath(b)+"?backlog=true", nil); rec.Code != http.StatusConflict {
		t.Errorf("backlog of a continuous board: status = %d, want 409", rec.Code)
	}
	o.setCadence(b, "weekly")
	if rec := o.do(http.MethodGet, cardsPath(b)+"?backlog=true&archived=true", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("archived backlog: status = %d, want 400", rec.Code)
	}
}

func TestAnotherOwnerCantSeeOrPlanABoardsWeeks(t *testing.T) {
	o, _ := newOwner(t)
	created := o.create("Work")
	b := o.setCadence(created, "weekly")
	k := o.newCard(b, map[string]any{"title": "Ship v1"})

	them, _ := newOwner(t)
	for _, rec := range []*httptest.ResponseRecorder{
		them.do(http.MethodPatch, boardPath(created), map[string]any{"cadence": "continuous"}),
		them.do(http.MethodGet, boardPath(created)+"?week="+thisWeek(), nil),
		them.do(http.MethodGet, cardsPath(created)+"?backlog=true", nil),
		them.plan(b, k, nil),
	} {
		if rec.Code != http.StatusNotFound {
			t.Errorf("another owner: status = %d, want 404, body %s", rec.Code, rec.Body)
		}
	}
	if got := o.cardIn(created, "Ship v1"); got.plannedWeek() != thisWeek() {
		t.Errorf("card after another owner's attempts: week = %s, want %s", got.plannedWeek(), thisWeek())
	}
}
