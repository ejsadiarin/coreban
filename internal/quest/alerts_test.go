package quest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/alert"
	"github.com/ejsadiarin/coreban/internal/message"
	"github.com/ejsadiarin/coreban/internal/quest"
	"github.com/ejsadiarin/coreban/internal/reminder"
	"github.com/ejsadiarin/coreban/internal/testharness"
)

// hunter is one owner whose clock the test sets. Tests share a database, so
// each looks only at what is sent to its own owner.
type hunter struct {
	t    *testing.T
	id   uuid.UUID
	tz   string
	now  time.Time
	mu   sync.Mutex
	sent []reminder.Notification
}

func newHunter(t *testing.T, now string) *hunter {
	return &hunter{t: t, id: uuid.New(), tz: "Asia/Manila", now: at(t, "Asia/Manila", now)}
}

func at(t *testing.T, tz, when string) time.Time {
	t.Helper()
	loc, err := time.LoadLocation(tz)
	if err != nil {
		t.Fatal(err)
	}
	v, err := time.ParseInLocation("2006-01-02 15:04", when, loc)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (h *hunter) Notify(_ context.Context, n reminder.Notification) error {
	if n.Owner == h.id {
		h.mu.Lock()
		h.sent = append(h.sent, n)
		h.mu.Unlock()
	}
	return nil
}

func (h *hunter) do(method, path, body string) map[string]any {
	h.t.Helper()
	s := testharness.Server(h.t, testharness.Identity{Owner: h.id, Scopes: []string{"coreban:read", "coreban:write"}, Timezone: h.tz})
	s.Quests.Now = func() time.Time { return h.now }
	s.Messages.Now = s.Quests.Now
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, httptest.NewRequest(method, "/api/coreban"+path, strings.NewReader(body)))
	if rec.Code/100 != 2 {
		h.t.Fatalf("%s %s = %d %s", method, path, rec.Code, rec.Body)
	}
	var out map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			h.t.Fatal(err)
		}
	}
	return out
}

// add makes a daily quest, as if the day before the test's clock.
func (h *hunter) add(title string) string {
	h.t.Helper()
	made := h.now.AddDate(0, 0, -1)
	q := h.do(http.MethodPost, "/quests", fmt.Sprintf(`{"title":%q,"area":"mind","days":[1,2,3,4,5,6,7],"edited_at":%q}`, title, made.Format(time.RFC3339)))
	id := q["id"].(string)
	if _, err := testharness.Postgres(h.t).Exec(context.Background(), `UPDATE quests SET created_at = $2 WHERE id = $1`, id, made); err != nil {
		h.t.Fatal(err)
	}
	return id
}

func (h *hunter) clear(id string) {
	h.t.Helper()
	h.do(http.MethodPut, "/quests/"+id+"/days/"+h.now.Format(time.DateOnly), `{"progress":1}`)
}

func (h *hunter) dispatcher() *reminder.Dispatcher {
	pool := testharness.Postgres(h.t)
	d := reminder.NewDispatcher(pool, h, func() time.Time { return h.now })
	d.Source = &quest.Alerts{Store: &quest.Store{Pool: pool}}
	return d
}

func (h *hunter) tick(when string) {
	h.t.Helper()
	h.now = at(h.t, h.tz, when)
	if err := h.dispatcher().Tick(context.Background()); err != nil {
		h.t.Fatal(err)
	}
}

func (h *hunter) got(want ...string) {
	h.t.Helper()
	var got []string
	for _, n := range h.sent {
		got = append(got, n.Title()+" / "+n.Message+" / "+string(n.Level))
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		h.t.Errorf("sent:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func (h *hunter) kinds() string {
	h.t.Helper()
	var kinds []string
	for _, m := range h.do(http.MethodGet, "/messages", "")["messages"].([]any) {
		kinds = append(kinds, m.(map[string]any)["kind"].(string))
	}
	return strings.Join(kinds, " ")
}

func TestQuestsArriveInTheMorningAndWhatIsOpenComesInTheEvening(t *testing.T) {
	h := newHunter(t, "2031-03-04 06:00")
	move, _ := h.add("Move"), h.add("Reflect")
	h.tick("2031-03-04 06:59")
	h.got()
	h.tick("2031-03-04 07:00")
	h.tick("2031-03-04 07:05")
	h.clear(move)
	h.tick("2031-03-04 20:00")
	h.tick("2031-03-04 23:00")
	h.got("Your daily quests have arrived / 2 today: Move and Reflect. / emergency",
		"1 quest left today / Reflect is still open. / emergency")
	h.tick("2031-03-05 07:00")
	if len(h.sent) != 3 {
		t.Errorf("sent %d by the next morning, want 3", len(h.sent))
	}
	if got := h.kinds(); got != "quests_morning quests_evening quests_morning" {
		t.Errorf("messages = %s", got)
	}
}

func TestClearingThemAllIsKeptOnceAndSilencesTheEvening(t *testing.T) {
	h := newHunter(t, "2031-03-04 06:00")
	move, reflect := h.add("Move"), h.add("Reflect")
	h.tick("2031-03-04 07:00")
	h.clear(move)
	if got := h.kinds(); got != "quests_morning" {
		t.Errorf("messages with one open = %s", got)
	}
	h.now = h.now.Add(time.Minute)
	h.clear(reflect)
	h.clear(reflect)
	h.tick("2031-03-04 20:00")
	if got := h.kinds(); got != "quests_cleared quests_morning" {
		t.Errorf("messages = %s", got)
	}
	if len(h.sent) != 1 {
		t.Errorf("sent %d, want the morning's alone", len(h.sent))
	}
}

func TestTwoDispatchersSendAQuestMessageOnce(t *testing.T) {
	h := newHunter(t, "2031-03-04 06:00")
	h.add("Move")
	h.now = at(t, h.tz, "2031-03-04 07:00")
	var both sync.WaitGroup
	for range 6 {
		d := h.dispatcher()
		both.Go(func() {
			if err := d.Tick(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
	both.Wait()
	if len(h.sent) != 1 {
		t.Errorf("sent %d, want 1", len(h.sent))
	}
}

func TestMovingTimezoneNeitherRepeatsNorSkipsADay(t *testing.T) {
	h := newHunter(t, "2031-03-04 06:00")
	h.add("Move")
	h.tick("2031-03-04 07:00")
	// West: 07:00 on the 4th comes round again in London, 15 hours later.
	h.tz = "Europe/London"
	h.do(http.MethodGet, "/settings", "")
	h.tick("2031-03-04 07:00")
	if len(h.sent) != 1 {
		t.Fatalf("sent %d after moving west, want still 1", len(h.sent))
	}
	h.tick("2031-03-04 20:00")
	h.tick("2031-03-05 06:00")
	// East, past the morning's time: it still comes, as an ordinary one.
	h.now = at(t, "Europe/London", "2031-03-05 06:00")
	h.tz = "Asia/Manila" // 14:00 there
	h.do(http.MethodGet, "/settings", "")
	h.tick("2031-03-05 14:00")
	if len(h.sent) != 3 || h.sent[2].Kind != message.QuestsMorning || h.sent[2].Level != alert.Normal {
		t.Errorf("sent %+v, want the 5th's morning, at Normal", h.sent)
	}
}

func TestQuestMessagesFollowTheirOwnLevelAndTimes(t *testing.T) {
	h := newHunter(t, "2031-03-04 06:00")
	h.add("Move")
	h.do(http.MethodPut, "/alerts", `{"quests":{"level":"silent","morning":"06:30","evening":"21:15"}}`)
	// Times are dated by the database's clock; put that on the test's.
	if _, err := testharness.Postgres(t).Exec(context.Background(), `UPDATE quest_alerts SET times_set_at = $2 WHERE owner_id = $1`, h.id, h.now); err != nil {
		t.Fatal(err)
	}
	h.tick("2031-03-04 06:30")
	h.tick("2031-03-04 20:00")
	if got := h.kinds(); got != "quests_morning" || len(h.sent) != 0 {
		t.Errorf("messages = %s, sent %d; want the morning's kept and nothing pushed", got, len(h.sent))
	}
	h.do(http.MethodPut, "/alerts", `{"quests":{"level":"high"}}`)
	h.tick("2031-03-04 21:15")
	h.got("1 quest left today / Move is still open. / high")
}

func TestATimeMovedIntoThePastWaitsForTomorrow(t *testing.T) {
	h := newHunter(t, "2031-03-04 06:00")
	h.add("Move")
	h.do(http.MethodPut, "/alerts", `{"quests":{"morning":"09:00"}}`)
	if _, err := testharness.Postgres(t).Exec(context.Background(), `UPDATE quest_alerts SET times_set_at = $2 WHERE owner_id = $1`, h.id, at(t, h.tz, "2031-03-04 10:00")); err != nil {
		t.Fatal(err)
	}
	h.tick("2031-03-04 10:00")
	h.got()
	h.tick("2031-03-05 09:00")
	if len(h.sent) != 1 {
		t.Errorf("sent %d the next day, want 1", len(h.sent))
	}
}

// The dispatcher sleeps until the next quest message, and never finds one it
// has already decided still waiting, which would make it spin.
func TestNextIsTheNextUndecidedMessage(t *testing.T) {
	h := newHunter(t, "2031-03-04 06:00")
	h.add("Move")
	if _, err := testharness.Postgres(t).Exec(context.Background(), `DELETE FROM quests WHERE owner_id <> $1`, h.id); err != nil {
		t.Fatal(err)
	}
	a := &quest.Alerts{Store: &quest.Store{Pool: testharness.Postgres(t)}}
	next := func() string {
		at, err := a.Next(context.Background(), h.now)
		if err != nil {
			t.Fatal(err)
		}
		return at.Format("2006-01-02 15:04")
	}
	if got := next(); got != "2031-03-04 07:00" {
		t.Errorf("before the morning: %s", got)
	}
	h.tick("2031-03-04 07:00")
	if got := next(); got != "2031-03-04 20:00" {
		t.Errorf("after the morning: %s", got)
	}
	h.tick("2031-03-04 23:00")
	if got := next(); got != "2031-03-05 07:00" {
		t.Errorf("after a late evening: %s", got)
	}
}

func TestReadIsSharedAndOnesOwn(t *testing.T) {
	h, other := newHunter(t, "2031-03-04 06:00"), newHunter(t, "2031-03-04 07:30")
	h.add("Move")
	h.tick("2031-03-04 07:00")
	list := h.do(http.MethodGet, "/messages", "")
	if list["unread"] != 1.0 {
		t.Fatalf("unread = %v", list["unread"])
	}
	id := list["messages"].([]any)[0].(map[string]any)["id"].(string)
	other.do(http.MethodPost, "/messages/read", `{"ids":["`+id+`"]}`)
	if got := h.do(http.MethodGet, "/messages", "")["unread"]; got != 1.0 {
		t.Errorf("another owner read it: unread = %v", got)
	}
	h.do(http.MethodPost, "/messages/read", `{"ids":["`+id+`"]}`)
	if got := h.do(http.MethodGet, "/messages", "")["unread"]; got != 0.0 {
		t.Errorf("unread = %v after reading", got)
	}
	h.now = h.now.Add(message.Keep + time.Hour)
	if got := h.kinds(); got != "" {
		t.Errorf("after 90 days = %s, want none", got)
	}
}
