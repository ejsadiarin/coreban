package reminder_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/alert"
	"github.com/ejsadiarin/coreban/internal/reminder"
	"github.com/ejsadiarin/coreban/internal/testharness"
)

func saveAlerts(t *testing.T, id uuid.UUID, s alert.Settings) {
	t.Helper()
	if err := (&alert.Store{Pool: testharness.Postgres(t)}).Put(context.Background(), id, s); err != nil {
		t.Fatal(err)
	}
}

func TestNtfyPriorityFollowsTheLevelAndATapOpensCore(t *testing.T) {
	card := &reminder.CardRef{ID: uuid.New(), BoardID: uuid.New()}
	for _, c := range []struct {
		n               reminder.Notification
		priority, click string
	}{
		{reminder.Notification{Level: alert.Normal, CoreURL: "https://core.example.com"}, "default", "https://core.example.com/dashboard/kanban/reminders"},
		{reminder.Notification{Level: alert.High}, "high", ""},
		{reminder.Notification{Level: alert.Emergency, CoreURL: "https://core.example.com", Card: card}, "max",
			"https://core.example.com/dashboard/kanban/" + card.BoardID.String() + "?card=" + card.ID.String()},
	} {
		f, n := ntfyServer(t)
		c.n.Topic, c.n.Message = "coreban-ej", "renew the cert"
		if err := n.Notify(context.Background(), c.n); err != nil {
			t.Fatal(err)
		}
		h := f.got[0].Header
		if h.Get("Priority") != c.priority || h.Get("Click") != c.click {
			t.Errorf("%s: priority %q click %q, want %q %q", c.n.Level, h.Get("Priority"), h.Get("Click"), c.priority, c.click)
		}
	}
}

// A reminder goes out at the owner's level, lowered by their own clock's
// quiet hours: 02:00 in Manila, though it is 18:00 UTC.
func TestAReminderGoesOutAtItsOwnersLevel(t *testing.T) {
	manila, _ := time.LoadLocation("Asia/Manila")
	quiet := alert.Quiet{On: true, Start: 23 * 60, End: 7 * 60}
	day := future(manila, 48*time.Hour)
	at := func(hour int) time.Time { return time.Date(day.Year(), day.Month(), day.Day(), hour, 0, 0, 0, manila) }
	for _, c := range []struct {
		name  string
		saved *alert.Settings
		at    time.Time
		after time.Duration
		want  alert.Level
	}{
		{"nothing saved", nil, at(2), 0, alert.Emergency},
		{"saved as High", &alert.Settings{Reminders: alert.High, Quiet: alert.Quiet{Start: 1, End: 2}}, at(2), 0, alert.High},
		{"in quiet hours", &alert.Settings{Reminders: alert.Emergency, Quiet: quiet}, at(2), 0, alert.Normal},
		{"outside quiet hours", &alert.Settings{Reminders: alert.Emergency, Quiet: quiet}, at(18), 0, alert.Emergency},
		{"sent late", nil, at(2), 3 * time.Hour, alert.Normal},
	} {
		t.Run(c.name, func(t *testing.T) {
			id := uuid.New()
			h := testharness.Router(t, testharness.Identity{Owner: id, Scopes: []string{"coreban:read", "coreban:write"}, Timezone: "Asia/Manila"})
			send := func(method, path, body string) {
				t.Helper()
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
				if rec.Code/100 != 2 {
					t.Fatalf("%s %s = %d %s", method, path, rec.Code, rec.Body)
				}
			}
			topic := "coreban-" + uuid.NewString()[:12]
			send(http.MethodPut, "/api/coreban/settings", `{"ntfy_topic":"`+topic+`"}`)
			send(http.MethodPost, "/api/coreban/reminders", `{"message":"stretch","schedule":{"kind":"once","at":"`+c.at.Format("2006-01-02T15:04")+`"}}`)
			if c.saved != nil {
				saveAlerts(t, id, *c.saved)
			}
			n := &inbox{}
			tickAt(t, context.Background(), n, c.at.Add(c.after))
			got := n.to(topic)
			if len(got) != 1 || got[0].Level != c.want {
				t.Errorf("sent %+v, want one at %s", got, c.want)
			}
		})
	}
}

func TestATestAlertGoesToTheCallersTargetsAtTheLevelAsked(t *testing.T) {
	id := uuid.New()
	s := testharness.Server(t, testharness.Identity{Owner: id, Scopes: []string{"coreban:read", "coreban:write"}, Timezone: "UTC"})
	h := s.Routes()
	do := func(method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		_ = json.NewEncoder(&buf).Encode(body)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, &buf))
		return rec
	}
	const path = "/api/coreban/reminders/test"
	want := func(status int, level string) {
		t.Helper()
		if rec := do(http.MethodPost, path, map[string]string{"level": level}); rec.Code != status {
			t.Fatalf("test at %q = %d %s, want %d", level, rec.Code, rec.Body, status)
		}
	}

	want(http.StatusServiceUnavailable, "emergency") // nothing here sends

	f, ntfy := ntfyServer(t)
	s.Reminders.Notifier = reminder.Targets{{Name: "ntfy", Notifier: ntfy}}
	want(http.StatusBadRequest, "loudest")
	want(http.StatusConflict, "emergency") // no target yet

	topic := "coreban-" + uuid.NewString()[:12]
	do(http.MethodPut, "/api/coreban/settings", map[string]string{"ntfy_topic": topic})
	// Even in quiet hours: they asked to feel this level.
	saveAlerts(t, id, alert.Settings{Reminders: alert.Normal, Quiet: alert.Quiet{On: true, Start: 0, End: 1439}})
	want(http.StatusNoContent, "emergency")
	if len(f.got) != 1 || f.got[0].URL.Path != "/"+topic || f.got[0].Header.Get("Priority") != "max" || f.got[0].Header.Get("Title") != "Test alert" {
		t.Errorf("ntfy got %d requests, first %+v", len(f.got), f.got)
	}
	var list []any
	if err := json.Unmarshal(do(http.MethodGet, "/api/coreban/reminders", nil).Body.Bytes(), &list); err != nil || len(list) != 0 {
		t.Errorf("a test left reminders behind: %v %v", list, err)
	}
}
