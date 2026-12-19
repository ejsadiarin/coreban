package quest_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/export"
	"github.com/ejsadiarin/coreban/internal/quest"
	"github.com/ejsadiarin/coreban/internal/testharness"
)

// owner is one account in Manila whose clock a test moves.
type owner struct {
	t   *testing.T
	h   http.Handler
	now *time.Time
}

// Thursday 17 December 2026, 08:00 in Manila.
var thursday = time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)

func newOwner(t *testing.T) owner {
	now := thursday
	s := testharness.Server(t, testharness.Identity{
		Owner: uuid.New(), Scopes: []string{"coreban:read", "coreban:write"}, Timezone: "Asia/Manila",
	})
	s.Quests.Now = func() time.Time { return now }
	return owner{t, s.Routes(), &now}
}

func (o owner) do(method, path string, body any) *httptest.ResponseRecorder {
	o.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			o.t.Fatal(err)
		}
	}
	rec := httptest.NewRecorder()
	o.h.ServeHTTP(rec, httptest.NewRequest(method, "/api/coreban/quests"+path, &buf))
	return rec
}

func into[T any](t *testing.T, rec *httptest.ResponseRecorder, status int) T {
	t.Helper()
	var v T
	if rec.Code != status {
		t.Fatalf("status = %d, body %s; want %d", rec.Code, rec.Body, status)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	return v
}

type m = map[string]any

var everyDay = []int{1, 2, 3, 4, 5, 6, 7}

func (o owner) add(title string, more m) quest.Quest {
	o.t.Helper()
	body := m{"title": title, "area": "body", "days": everyDay}
	for k, v := range more {
		body[k] = v
	}
	return into[quest.Quest](o.t, o.do(http.MethodPost, "", body), http.StatusCreated)
}

func (o owner) tick(q quest.Quest, date string, progress int) {
	o.t.Helper()
	into[quest.Quest](o.t, o.do(http.MethodPut, "/"+q.ID.String()+"/days/"+date, m{"progress": progress}), http.StatusOK)
}

func (o owner) edit(q quest.Quest, body m) quest.Quest {
	o.t.Helper()
	return into[quest.Quest](o.t, o.do(http.MethodPatch, "/"+q.ID.String(), body), http.StatusOK)
}

func (o owner) summary(days int) quest.Summary {
	o.t.Helper()
	return into[quest.Summary](o.t, o.do(http.MethodGet, fmt.Sprintf("/summary?days=%d", days), nil), http.StatusOK)
}

// counts is each day as "cleared/scheduled", oldest first.
func counts(s quest.Summary) string {
	out := ""
	for _, d := range s.Days {
		out += fmt.Sprintf("%d/%d ", d.Cleared, d.Scheduled)
	}
	return out
}

func TestAQuestIsDoneOrNotUnlessItHasAnAmount(t *testing.T) {
	o := newOwner(t)
	q := o.add("  Move  ", nil)
	if q.Title != "Move" || q.Goal != 1 || q.Step != 1 || q.Kind != "plain" || q.StartsOn != "2026-12-17" || q.Position != 1 {
		t.Errorf("quest = %+v", q)
	}
	learn := o.add("Learn", m{"area": "craft", "goal": 20, "unit": "min", "step": 5})
	if learn.Goal != 20 || learn.Unit != "min" || learn.Position != 2 {
		t.Errorf("quest = %+v", learn)
	}
	o.tick(learn, "2026-12-17", 10)
	list := into[[]quest.Quest](t, o.do(http.MethodGet, "", nil), http.StatusOK)
	if len(list) != 2 || len(list[1].Recent) != 1 || !reflect.DeepEqual(list[1].Recent[0], quest.Day{Date: "2026-12-17", Progress: 10, Goal: 20}) {
		t.Errorf("list = %+v", list)
	}
}

func TestAQuestThatMakesNoSenseIsRefused(t *testing.T) {
	o := newOwner(t)
	for name, change := range map[string]m{
		"no title":             {"title": " "},
		"unknown area":         {"area": "order"},
		"unknown kind":         {"kind": "juggle"},
		"no days":              {"days": []int{}},
		"an eighth day":        {"days": []int{8}},
		"a step over its goal": {"goal": 5, "step": 10},
	} {
		body := m{"title": "x", "area": "body", "days": everyDay}
		for k, v := range change {
			body[k] = v
		}
		if rec := o.do(http.MethodPost, "", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", name, rec.Code)
		}
	}
}

func TestACreateSentAgainChangesNothing(t *testing.T) {
	o := newOwner(t)
	id := uuid.New()
	q := o.add("Move", m{"id": id})
	o.edit(q, m{"title": "Walk"})
	again := into[quest.Quest](t, o.do(http.MethodPost, "", m{"id": id, "title": "Move", "area": "body", "days": everyDay}), http.StatusOK)
	if again.Title != "Walk" {
		t.Errorf("a resend changed the quest: %+v", again)
	}
	if rec := newOwner(t).do(http.MethodPost, "", m{"id": id, "title": "Move", "area": "body", "days": everyDay}); rec.Code != http.StatusConflict {
		t.Errorf("another owner's id: status = %d, want 409", rec.Code)
	}
}

func TestATickMadeOfflineCountsForTheDayItWasMade(t *testing.T) {
	o := newOwner(t)
	q := o.add("Move", nil)
	// Ticked at 23:50 on the 17th, sent the next morning.
	*o.now = thursday.AddDate(0, 0, 1)
	rec := o.do(http.MethodPut, "/"+q.ID.String()+"/days/2026-12-17", m{"progress": 1, "edited_at": "2026-12-17T23:50:00+08:00"})
	into[quest.Quest](t, rec, http.StatusOK)
	if got := counts(o.summary(2)); got != "1/1 0/1 " {
		t.Errorf("days = %s", got)
	}
}

func TestTheLatestTickOfADayWins(t *testing.T) {
	o := newOwner(t)
	q := o.add("Move", nil)
	path := "/" + q.ID.String() + "/days/2026-12-17"
	*o.now = thursday.Add(3 * time.Hour)
	o.do(http.MethodPut, path, m{"progress": 1, "edited_at": "2026-12-17T10:00:00+08:00"})
	// An older change, sent late by another device.
	o.do(http.MethodPut, path, m{"progress": 0, "edited_at": "2026-12-17T09:00:00+08:00"})
	if got := counts(o.summary(1)); got != "1/1 " {
		t.Errorf("after an older change: %s", got)
	}
	o.do(http.MethodPut, path, m{"progress": 0, "edited_at": "2026-12-17T10:30:00+08:00"})
	if got := counts(o.summary(1)); got != "0/1 " {
		t.Errorf("after undoing it: %s", got)
	}
}

func TestOnlyTodayAndTheLast30DaysCanBeWritten(t *testing.T) {
	o := newOwner(t)
	q := o.add("Move", nil)
	for date, want := range map[string]int{
		"2026-12-17": 200, "2026-11-17": 200, "2026-12-18": 400, "2026-11-16": 400, "yesterday": 400,
	} {
		if rec := o.do(http.MethodPut, "/"+q.ID.String()+"/days/"+date, m{"progress": 1}); rec.Code != want {
			t.Errorf("%s: status = %d, want %d", date, rec.Code, want)
		}
	}
	// A phone a few minutes ahead, just past its own midnight.
	*o.now = time.Date(2026, 12, 17, 15, 55, 0, 0, time.UTC)
	if rec := o.do(http.MethodPut, "/"+q.ID.String()+"/days/2026-12-18", m{"progress": 1}); rec.Code != http.StatusOK {
		t.Errorf("five minutes early: status = %d, want 200", rec.Code)
	}
}

func TestChangingAQuestNeverRewritesItsHistory(t *testing.T) {
	o := newOwner(t)
	q := o.add("Learn", m{"goal": 20, "unit": "min", "step": 5})
	o.tick(q, "2026-12-17", 20)
	*o.now = thursday.AddDate(0, 0, 2) // Saturday; Friday was missed
	q = o.edit(q, m{"goal": 60, "unit": "min", "step": 10, "days": []int{6, 7}})
	if got := counts(o.summary(3)); got != "1/1 0/1 0/1 " {
		t.Errorf("after the change: %s; want Thursday cleared at 20 and Friday still missed", got)
	}
	*o.now = thursday.AddDate(0, 0, 4) // Monday, no longer one of its days
	if got := counts(o.summary(5)); got != "1/1 0/1 0/1 0/1 0/0 " {
		t.Errorf("on Monday: %s", got)
	}
}

func TestRaisingTheGoalTodayCountsToday(t *testing.T) {
	o := newOwner(t)
	q := o.add("Learn", m{"goal": 20, "step": 5})
	o.tick(q, "2026-12-17", 20)
	o.edit(q, m{"goal": 30, "step": 5})
	if got := counts(o.summary(1)); got != "0/1 " {
		t.Errorf("today = %s, want 20 of 30 to be not cleared", got)
	}
}

func TestArchivedDaysDontCountAndHistoryStays(t *testing.T) {
	o := newOwner(t)
	q := o.add("Move", nil)
	o.tick(q, "2026-12-17", 1)
	*o.now = thursday.AddDate(0, 0, 1)
	o.edit(q, m{"archived": true})
	if list := into[[]quest.Quest](t, o.do(http.MethodGet, "", nil), http.StatusOK); len(list) != 0 {
		t.Errorf("archived quest listed: %+v", list)
	}
	*o.now = thursday.AddDate(0, 0, 3)
	o.edit(q, m{"archived": false})
	if got := counts(o.summary(4)); got != "1/1 0/0 0/0 0/1 " {
		t.Errorf("days = %s", got)
	}
}

func TestAStreakSkipsDaysOffAndTodayNeverBreaksIt(t *testing.T) {
	o := newOwner(t)
	q := o.add("Move", m{"days": []int{1, 4, 5}}) // Monday, Thursday, Friday
	o.tick(q, "2026-12-17", 1)
	o.tick(q, "2026-12-17", 1)
	*o.now = thursday.AddDate(0, 0, 1)
	o.tick(q, "2026-12-18", 1)
	*o.now = thursday.AddDate(0, 0, 4) // Monday, not done yet
	if s := o.summary(30).Streaks; len(s) != 1 || s[0].Days != 2 {
		t.Errorf("streaks = %+v, want 2 over the weekend off", s)
	}
	*o.now = thursday.AddDate(0, 0, 5) // Tuesday; Monday was missed
	if s := o.summary(30).Streaks; s[0].Days != 0 {
		t.Errorf("streak = %d after a missed Monday, want 0", s[0].Days)
	}
}

func TestTodayCountsForAnAreaOnlyOnceCleared(t *testing.T) {
	o := newOwner(t)
	move := o.add("Move", nil)
	o.add("Talk", m{"area": "voice", "kind": "speak"})
	if got := o.summary(30).Areas; len(got) != 0 {
		t.Errorf("areas before anything is done = %+v", got)
	}
	o.tick(move, "2026-12-17", 1)
	got := o.summary(30).Areas
	if len(got) != 1 || got[0] != (quest.AreaCount{Area: "body", Scheduled: 1, Cleared: 1}) {
		t.Errorf("areas = %+v", got)
	}
}

func TestAnotherOwnersQuestCantBeSeenOrChanged(t *testing.T) {
	q := newOwner(t).add("Move", nil)
	other := newOwner(t)
	for _, req := range []struct{ method, path string }{
		{http.MethodPatch, "/" + q.ID.String()}, {http.MethodDelete, "/" + q.ID.String()},
		{http.MethodPut, "/" + q.ID.String() + "/days/2026-12-17"},
	} {
		if rec := other.do(req.method, req.path, m{"progress": 1}); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s: status = %d, want 404", req.method, req.path, rec.Code)
		}
	}
}

func TestQuestsAndTheirHistoryComeBackFromAnExport(t *testing.T) {
	o := newOwner(t)
	q := o.add("Learn", m{"goal": 20, "unit": "min", "step": 5, "area": "craft"})
	o.tick(q, "2026-12-17", 20)
	rec := httptest.NewRecorder()
	o.h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/coreban/export", nil))
	var part export.Part
	if err := json.Unmarshal(rec.Body.Bytes(), &part); err != nil || len(part.Data.Quests) != 1 {
		t.Fatalf("export = %s (%v)", rec.Body, err)
	}
	file := rec.Body.Bytes()

	// Into another account: a copy, with ids of its own.
	other := newOwner(t)
	rec = httptest.NewRecorder()
	other.h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/coreban/import", bytes.NewReader(file)))
	if rec.Code != http.StatusOK {
		t.Fatalf("import: %d %s", rec.Code, rec.Body)
	}
	list := into[[]quest.Quest](t, other.do(http.MethodGet, "", nil), http.StatusOK)
	if len(list) != 1 || list[0].ID == q.ID || list[0].Title != "Learn" || list[0].Goal != 20 {
		t.Errorf("imported = %+v", list)
	}
	if got := counts(other.summary(1)); got != "1/1 " {
		t.Errorf("imported day = %s", got)
	}
}

// moveParts is the Move quest of coregateway#223: a tick and three counts.
var moveParts = []m{
	{"name": "Workout or 20-minute walk", "goal": 1, "step": 1},
	{"name": "Push-ups", "goal": 100, "unit": "reps", "step": 10},
	{"name": "V-crunches", "goal": 100, "unit": "reps", "step": 10},
	{"name": "Squats", "goal": 100, "unit": "reps", "step": 10},
}

func (o owner) tickParts(q quest.Quest, date string, counts []int) quest.Quest {
	o.t.Helper()
	return into[quest.Quest](o.t, o.do(http.MethodPut, "/"+q.ID.String()+"/days/"+date, m{"parts": counts}), http.StatusOK)
}

func TestAQuestWithPartsClearsWhenEveryPartReachesItsGoal(t *testing.T) {
	o := newOwner(t)
	q := o.add("Move", m{"goal": 50, "unit": "min", "step": 5, "parts": moveParts})
	if q.Goal != 4 || q.Unit != "" || q.Step != 1 || len(q.Parts) != 4 || q.Parts[1] != (quest.Part{Name: "Push-ups", Goal: 100, Unit: "reps", Step: 10}) {
		t.Fatalf("quest = %+v", q)
	}

	// A count past a part's goal is kept (140 push-ups were done), one below
	// 0 is 0, a missing one is 0 and an extra one is dropped.
	q = o.tickParts(q, "2026-12-17", []int{1, 140, -5})
	if d := q.Recent[0]; d.Progress != 2 || d.Goal != 4 || !reflect.DeepEqual(d.Parts, []int32{1, 140, 0, 0}) {
		t.Errorf("day = %+v", d)
	}
	if got := counts(o.summary(1)); got != "0/1 " {
		t.Errorf("summary = %q", got)
	}
	q = o.tickParts(q, "2026-12-17", []int{1, 100, 100, 100, 7})
	if d := q.Recent[0]; d.Progress != 4 || !reflect.DeepEqual(d.Parts, []int32{1, 100, 100, 100}) {
		t.Errorf("day = %+v", d)
	}
	if got := counts(o.summary(1)); got != "1/1 " {
		t.Errorf("summary = %q", got)
	}

	// A plain total is refused: it can't say which part moved.
	rec := o.do(http.MethodPut, "/"+q.ID.String()+"/days/2026-12-17", m{"progress": 4})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("progress only: status %d, %s", rec.Code, rec.Body)
	}
}

func TestEditingPartsKeepsTodaysCountsByName(t *testing.T) {
	o := newOwner(t)
	q := o.add("Move", m{"parts": moveParts})
	o.tickParts(q, "2026-12-17", []int{1, 60, 100, 30})

	// Squats move first, V-crunches go, Plank comes: today's counts follow
	// their names.
	q = o.edit(q, m{"edited_at": thursday.Add(time.Hour).Format(time.RFC3339), "parts": []m{
		{"name": "Squats", "goal": 100, "unit": "reps", "step": 10},
		{"name": "Workout or 20-minute walk", "goal": 1, "step": 1},
		{"name": "Push-ups", "goal": 50, "unit": "reps", "step": 10},
		{"name": "Plank", "goal": 3, "unit": "min", "step": 1},
	}})
	if d := q.Recent[0]; d.Goal != 4 || d.Progress != 2 || !reflect.DeepEqual(d.Parts, []int32{30, 1, 60, 0}) {
		t.Errorf("day after edit = %+v", d)
	}

	// Taking the parts away starts the day again as one counter.
	q = o.edit(q, m{"edited_at": thursday.Add(2 * time.Hour).Format(time.RFC3339), "parts": []m{}, "goal": 1, "step": 1})
	if len(q.Parts) != 0 || q.Goal != 1 || q.Recent[0].Progress != 0 || q.Recent[0].Parts != nil {
		t.Errorf("quest after = %+v", q)
	}
}

func TestPartsAreChecked(t *testing.T) {
	o := newOwner(t)
	for _, parts := range [][]m{
		{{"name": " ", "goal": 1, "step": 1}},
		{{"name": "Push-ups", "goal": 100, "step": 200}},
		{{"name": "a", "goal": 1, "step": 1}, {"name": "b", "goal": 1, "step": 1}, {"name": "c", "goal": 1, "step": 1},
			{"name": "d", "goal": 1, "step": 1}, {"name": "e", "goal": 1, "step": 1}, {"name": "f", "goal": 1, "step": 1},
			{"name": "g", "goal": 1, "step": 1}},
	} {
		body := m{"title": "Move", "area": "body", "days": everyDay, "parts": parts}
		if rec := o.do(http.MethodPost, "", body); rec.Code != http.StatusBadRequest {
			t.Errorf("parts %v: status %d, %s", parts, rec.Code, rec.Body)
		}
	}
}

func TestPartsAndTheirCountsComeBackFromAnExport(t *testing.T) {
	o := newOwner(t)
	q := o.add("Move", m{"parts": moveParts})
	o.tickParts(q, "2026-12-17", []int{1, 100, 40, 100})
	rec := httptest.NewRecorder()
	o.h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/coreban/export", nil))
	other := newOwner(t)
	in := httptest.NewRecorder()
	other.h.ServeHTTP(in, httptest.NewRequest(http.MethodPost, "/api/coreban/import", bytes.NewReader(rec.Body.Bytes())))
	if in.Code != http.StatusOK {
		t.Fatalf("import: %d %s", in.Code, in.Body)
	}
	list := into[[]quest.Quest](t, other.do(http.MethodGet, "", nil), http.StatusOK)
	if len(list) != 1 || len(list[0].Parts) != 4 || list[0].Parts[3].Name != "Squats" || len(list[0].Recent) != 1 ||
		!reflect.DeepEqual(list[0].Recent[0].Parts, []int32{1, 100, 40, 100}) || list[0].Recent[0].Progress != 3 {
		t.Errorf("imported = %+v", list)
	}
}
