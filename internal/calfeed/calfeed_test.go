package calfeed_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/calfeed"
	"github.com/ejsadiarin/coreban/internal/testharness"
)

type feed struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Color       *string `json:"color"`
	Shown       bool    `json:"shown"`
	AddressHint string  `json:"address_hint"`
	LastSynced  *string `json:"last_synced_at"`
	LastError   *string `json:"last_error"`
	Events      int     `json:"events"`
}

type event struct {
	FeedID   string `json:"feed_id"`
	Title    string `json:"title"`
	Location string `json:"location"`
	AllDay   bool   `json:"all_day"`
	Start    string `json:"start"`
	End      string `json:"end"`
}

// calendarServer serves an iCal body that tests can change, counting the
// fetches.
type calendarServer struct {
	*httptest.Server
	body    atomic.Value
	status  atomic.Int32
	fetches atomic.Int32
}

func newCalendarServer(t *testing.T, body string) *calendarServer {
	cs := &calendarServer{}
	cs.body.Store(body)
	cs.status.Store(http.StatusOK)
	cs.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cs.fetches.Add(1)
		w.WriteHeader(int(cs.status.Load()))
		w.Write([]byte(cs.body.Load().(string)))
	}))
	t.Cleanup(cs.Close)
	return cs
}

type owner struct {
	t     *testing.T
	h     http.Handler
	store *calfeed.Store
}

func newOwner(t *testing.T, cs *calendarServer, tz string) owner {
	s := testharness.Server(t, testharness.Identity{Owner: uuid.New(), Scopes: []string{"coreban:read", "coreban:write"}, Timezone: tz})
	s.Calendars.Store.Fetcher = &calfeed.Fetcher{Client: cs.Client()}
	s.Calendars.Store.Now = func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) }
	return owner{t: t, h: s.Routes(), store: s.Calendars.Store}
}

func (o owner) do(method, path string, body any) *httptest.ResponseRecorder {
	o.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		json.NewEncoder(&buf).Encode(body)
	}
	rec := httptest.NewRecorder()
	o.h.ServeHTTP(rec, httptest.NewRequest(method, "/api/coreban/calendars"+path, &buf))
	return rec
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return v
}

func ics(events ...string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:test\r\nX-WR-CALNAME:Personal\r\n" + strings.Join(events, "") + "END:VCALENDAR\r\n"
}

func vevent(uid, summary, start, end string) string {
	return "BEGIN:VEVENT\r\nUID:" + uid + "\r\nSUMMARY:" + summary + "\r\nDTSTART" + start + "\r\nDTEND" + end + "\r\nEND:VEVENT\r\n"
}

var (
	dinner  = vevent("dinner", "Dinner", ":20261210T110000Z", ":20261210T130000Z")
	holiday = vevent("hol", "Holiday", ";VALUE=DATE:20261224", ";VALUE=DATE:20261226")
	// 23:30 Manila on the 31st is still the 31st there, though 15:30 UTC.
	lateCall = vevent("late", "Late call", ":20261231T153000Z", ":20261231T155900Z")
)

func TestAFeedIsAddedFetchedAndItsEventsReadByDay(t *testing.T) {
	cs := newCalendarServer(t, ics(dinner, holiday, lateCall))
	o := newOwner(t, cs, "Asia/Manila")
	address := cs.URL + "/calendar/ical/me%40gmail.com/private-s3cret/basic.ics"

	rec := o.do(http.MethodPost, "/", map[string]any{"address": address, "color": "blue"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "s3cret") {
		t.Fatalf("create answered with the secret: %s", rec.Body)
	}
	f := decode[feed](t, rec)
	// Unnamed, it takes the calendar's own name.
	if f.Name != "Personal" || f.Events != 3 || f.LastSynced == nil || f.LastError != nil || !f.Shown || *f.Color != "blue" {
		t.Errorf("created = %+v", f)
	}

	evs := decode[[]event](t, o.do(http.MethodGet, "/events?from=2026-12-01&to=2026-12-31", nil))
	if len(evs) != 3 {
		t.Fatalf("events = %+v, want 3", evs)
	}
	if evs[0].Title != "Dinner" || evs[0].Start != "2026-12-10T19:00:00+08:00" || evs[0].FeedID != f.ID {
		t.Errorf("dinner = %+v, want it in Manila time", evs[0])
	}
	if evs[1].Title != "Holiday" || !evs[1].AllDay || evs[1].Start != "2026-12-24" || evs[1].End != "2026-12-26" {
		t.Errorf("holiday = %+v", evs[1])
	}
	// The days are the owner's: the late call is the 31st in Manila, so
	// January's read leaves it out.
	if evs := decode[[]event](t, o.do(http.MethodGet, "/events?from=2027-01-01&to=2027-01-31", nil)); len(evs) != 0 {
		t.Errorf("January = %+v, want none", evs)
	}
	// An all-day event shows on each day it covers, and not after.
	if evs := decode[[]event](t, o.do(http.MethodGet, "/events?from=2026-12-25&to=2026-12-25", nil)); len(evs) != 1 || evs[0].Title != "Holiday" {
		t.Errorf("the 25th = %+v", evs)
	}
	if evs := decode[[]event](t, o.do(http.MethodGet, "/events?from=2026-12-26&to=2026-12-30", nil)); len(evs) != 0 {
		t.Errorf("26th–30th = %+v, want none", evs)
	}

	// Hidden, its events leave the calendar.
	o.do(http.MethodPatch, "/"+f.ID, map[string]any{"shown": false})
	if evs := decode[[]event](t, o.do(http.MethodGet, "/events?from=2026-12-01&to=2026-12-31", nil)); len(evs) != 0 {
		t.Errorf("hidden = %+v, want none", evs)
	}
	list := decode[[]feed](t, o.do(http.MethodGet, "/", nil))
	if len(list) != 1 || list[0].Shown || list[0].AddressHint != "127.0.0.1" {
		t.Errorf("list = %+v", list)
	}

	if rec := o.do(http.MethodDelete, "/"+f.ID, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d", rec.Code)
	}
	if rec := o.do(http.MethodDelete, "/"+f.ID, nil); rec.Code != http.StatusNotFound {
		t.Errorf("delete again: %d", rec.Code)
	}
}

func TestAFailedFetchKeepsTheLastGoodEventsAndSaysWhy(t *testing.T) {
	cs := newCalendarServer(t, ics(dinner))
	o := newOwner(t, cs, "UTC")
	f := decode[feed](t, o.do(http.MethodPost, "/", map[string]any{"address": cs.URL + "/a.ics", "name": " Work "}))
	if f.Name != "Work" || f.Events != 1 {
		t.Fatalf("created = %+v", f)
	}

	cs.status.Store(http.StatusNotFound)
	f = decode[feed](t, o.do(http.MethodPost, "/"+f.ID+"/sync", nil))
	if f.LastError == nil || !strings.Contains(*f.LastError, "404") || f.Events != 1 {
		t.Errorf("after a 404: %+v, want the error and the last event kept", f)
	}

	// The next good fetch replaces the events in full and clears it.
	cs.status.Store(http.StatusOK)
	cs.body.Store(ics(holiday, lateCall))
	f = decode[feed](t, o.do(http.MethodPost, "/"+f.ID+"/sync", nil))
	if f.LastError != nil || f.Events != 2 || f.Name != "Work" {
		t.Errorf("after recovery: %+v", f)
	}
}

func TestANewAddressDropsTheOldEventsAndFetchesTheNewOne(t *testing.T) {
	cs := newCalendarServer(t, ics(dinner))
	other := newCalendarServer(t, ics(holiday, lateCall))
	o := newOwner(t, cs, "UTC")
	f := decode[feed](t, o.do(http.MethodPost, "/", map[string]any{"address": cs.URL + "/a.ics", "name": "Work"}))

	// The old events go with the old address; the new one is fetched.
	f = decode[feed](t, o.do(http.MethodPatch, "/"+f.ID, map[string]any{"address": other.URL + "/b.ics"}))
	if f.Events != 2 || f.LastError != nil || f.LastSynced == nil {
		t.Errorf("after the address change = %+v", f)
	}
	evs := decode[[]event](t, o.do(http.MethodGet, "/events?from=2026-12-01&to=2026-12-31", nil))
	if len(evs) != 2 || evs[0].Title != "Holiday" {
		t.Errorf("events = %+v, want only the new address's", evs)
	}
}

func TestTheSyncerFetchesFeedsAsTheyComeDue(t *testing.T) {
	cs := newCalendarServer(t, ics(dinner))
	o := newOwner(t, cs, "UTC")
	f := decode[feed](t, o.do(http.MethodPost, "/", map[string]any{"address": cs.URL + "/a.ics", "name": "Work"}))
	before := cs.fetches.Load()

	// Not yet due: the syncer leaves it.
	y := calfeed.NewSyncer(o.store)
	if err := y.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if cs.fetches.Load() != before {
		t.Fatalf("fetched before it was due")
	}
	// Fifteen minutes on it is due again.
	cs.body.Store(ics(dinner, holiday))
	o.store.Now = func() time.Time { return time.Date(2026, 12, 8, 12, 16, 0, 0, time.UTC) }
	if err := y.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if cs.fetches.Load() <= before {
		t.Fatalf("not fetched when due")
	}
	list := decode[[]feed](t, o.do(http.MethodGet, "/", nil))
	if len(list) != 1 || list[0].ID != f.ID || list[0].Events != 2 {
		t.Errorf("after the syncer = %+v", list)
	}
}

func TestFeedsAreTheOwnersAndTheirRequestsAreChecked(t *testing.T) {
	cs := newCalendarServer(t, ics(dinner))
	o, other := newOwner(t, cs, "UTC"), newOwner(t, cs, "UTC")
	f := decode[feed](t, o.do(http.MethodPost, "/", map[string]any{"address": cs.URL + "/a.ics"}))

	for _, rec := range []*httptest.ResponseRecorder{
		other.do(http.MethodPatch, "/"+f.ID, map[string]any{"name": "Mine"}),
		other.do(http.MethodPost, "/"+f.ID+"/sync", nil),
		other.do(http.MethodDelete, "/"+f.ID, nil),
	} {
		if rec.Code != http.StatusNotFound {
			t.Errorf("another owner: %d %s", rec.Code, rec.Body)
		}
	}
	if evs := decode[[]event](t, other.do(http.MethodGet, "/events?from=2026-12-01&to=2026-12-31", nil)); len(evs) != 0 {
		t.Errorf("another owner's events = %+v", evs)
	}

	bad := map[string]map[string]any{
		"address is required":          {"name": "x"},
		"address must be a full https": {"address": "http://example.com/a.ics"},
		"color must be null or one of": {"address": cs.URL, "color": "magenta"},
		"name must not be blank":       {"address": cs.URL, "name": "  "},
	}
	for want, body := range bad {
		rec := o.do(http.MethodPost, "/", body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%v: %d %s, want 400 %q", body, rec.Code, rec.Body, want)
		}
	}
	for _, q := range []string{"", "?from=2026-12-01", "?from=2026-12-31&to=2026-12-01", "?from=2026-01-01&to=2027-12-31"} {
		if rec := o.do(http.MethodGet, "/events"+q, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("events%s: %d", q, rec.Code)
		}
	}
}

// A create resent with the same id (a cut request, the web's outbox, two
// replicas) adds one feed; another owner's id is refused.
func TestACreateResentWithItsIDAddsOneFeed(t *testing.T) {
	cs := newCalendarServer(t, ics(dinner))
	o, other := newOwner(t, cs, "UTC"), newOwner(t, cs, "UTC")
	id := uuid.NewString()
	body := map[string]any{"id": id, "address": cs.URL + "/a.ics"}

	if rec := o.do(http.MethodPost, "/", body); rec.Code != http.StatusCreated || decode[feed](t, rec).ID != id {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	fetches := cs.fetches.Load()
	rec := o.do(http.MethodPost, "/", body)
	if rec.Code != http.StatusOK || decode[feed](t, rec).ID != id {
		t.Fatalf("resend: %d %s, want 200 and the same feed", rec.Code, rec.Body)
	}
	if cs.fetches.Load() != fetches {
		t.Errorf("a resend fetched the feed again")
	}
	if list := decode[[]feed](t, o.do(http.MethodGet, "/", nil)); len(list) != 1 {
		t.Errorf("feeds = %d, want 1", len(list))
	}
	if rec := other.do(http.MethodPost, "/", body); rec.Code != http.StatusConflict {
		t.Errorf("another owner's id: %d %s, want 409", rec.Code, rec.Body)
	}
	if rec := o.do(http.MethodPost, "/", map[string]any{"id": "nope", "address": cs.URL}); rec.Code != http.StatusBadRequest {
		t.Errorf("bad id: %d, want 400", rec.Code)
	}
}
