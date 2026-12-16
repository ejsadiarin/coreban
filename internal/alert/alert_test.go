package alert_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ejsadiarin/coreban/internal/alert"
	"github.com/ejsadiarin/coreban/internal/testharness"
)

func clock(t *testing.T, s string) alert.Clock {
	t.Helper()
	var c alert.Clock
	if err := c.UnmarshalText([]byte(s)); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestQuietHoursLowerTheLevelInsideTheirWindowOnly(t *testing.T) {
	night := alert.Quiet{On: true, Start: clock(t, "23:00"), End: clock(t, "07:00")}
	nap := alert.Quiet{On: true, Start: clock(t, "13:00"), End: clock(t, "14:30")}
	off := night
	off.On = false
	for _, c := range []struct {
		name  string
		quiet alert.Quiet
		at    string
		late  bool
		want  alert.Level
	}{
		{"before the night", night, "22:59", false, alert.Emergency},
		{"as it starts", night, "23:00", false, alert.Normal},
		{"past midnight", night, "00:30", false, alert.Normal},
		{"its last minute", night, "06:59", false, alert.Normal},
		{"as it ends", night, "07:00", false, alert.Emergency},
		{"a window within a day", nap, "14:00", false, alert.Normal},
		{"outside a window within a day", nap, "23:30", false, alert.Emergency},
		{"turned off", off, "02:00", false, alert.Emergency},
		{"a late one is only ever Normal", off, "12:00", true, alert.Normal},
	} {
		at, _ := time.Parse("15:04", c.at)
		s := alert.Settings{Reminders: alert.Emergency, Quiet: c.quiet}
		if got := s.LevelAt(s.Reminders, at, c.late); got != c.want {
			t.Errorf("%s (%s): level = %s, want %s", c.name, c.at, got, c.want)
		}
	}
	// Quiet hours lower a level; they never raise one.
	noon, _ := time.Parse("15:04", "12:00")
	if got := (alert.Settings{Reminders: alert.Normal, Quiet: off}).LevelAt(alert.Normal, noon, false); got != alert.Normal {
		t.Errorf("a Normal reminder went out at %s", got)
	}
}

type owner struct {
	t *testing.T
	h http.Handler
}

func newOwner(t *testing.T) owner {
	return owner{t, testharness.Router(t, testharness.Identity{
		Owner: uuid.New(), Scopes: []string{"coreban:read", "coreban:write"}, Timezone: "Asia/Manila",
	})}
}

func (o owner) do(method string, body any) (int, map[string]any) {
	o.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			o.t.Fatal(err)
		}
	}
	rec := httptest.NewRecorder()
	o.h.ServeHTTP(rec, httptest.NewRequest(method, "/api/coreban/alerts", &buf))
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		o.t.Fatalf("decode %q: %v", rec.Body, err)
	}
	return rec.Code, out
}

func body(level string, on bool, start, end string) map[string]any {
	return map[string]any{"reminders": level, "quiet_hours": map[string]any{"on": on, "start": start, "end": end}}
}

func TestAlertsAreEmergencyWithQuietHoursOffUntilSaved(t *testing.T) {
	o := newOwner(t)
	_, got := o.do(http.MethodGet, nil)
	quiet := got["quiet_hours"].(map[string]any)
	if got["reminders"] != "emergency" || quiet["on"] != false || quiet["start"] != "23:00" || quiet["end"] != "07:00" || got["core_url"] != nil {
		t.Errorf("defaults = %v", got)
	}

	want := body("high", true, "22:15", "06:45")
	want["core_url"] = "https://core.example.com/"
	code, got := o.do(http.MethodPut, want)
	if code != http.StatusOK {
		t.Fatalf("put = %d %v", code, got)
	}
	_, got = o.do(http.MethodGet, nil)
	quiet = got["quiet_hours"].(map[string]any)
	if got["reminders"] != "high" || quiet["on"] != true || quiet["start"] != "22:15" || quiet["end"] != "06:45" || got["core_url"] != "https://core.example.com" {
		t.Errorf("saved = %v", got)
	}

	// Saving without an address, as from localhost, keeps the one stored.
	if _, got = o.do(http.MethodPut, body("normal", false, "23:00", "07:00")); got["core_url"] != "https://core.example.com" {
		t.Errorf("core_url = %v after a save without one, want it kept", got["core_url"])
	}
	if _, got = newOwner(t).do(http.MethodGet, nil); got["reminders"] != "emergency" {
		t.Errorf("another owner sees %v, want their own defaults", got)
	}
}

func TestBadAlertSettingsAreRefused(t *testing.T) {
	o := newOwner(t)
	for name, b := range map[string]map[string]any{
		"an unknown level":    body("loudest", false, "23:00", "07:00"),
		"no level":            body("", false, "23:00", "07:00"),
		"an empty window":     body("high", true, "07:00", "07:00"),
		"a time past the day": body("high", true, "24:30", "07:00"),
		"a time not HH:MM":    body("high", true, "7:00", "08:00"),
	} {
		if code, got := o.do(http.MethodPut, b); code != http.StatusBadRequest {
			t.Errorf("%s: %d %v, want 400", name, code, got)
		}
	}
	for _, u := range []string{"javascript:alert(1)", "core.example.com", "https://u:p@core.example.com", "https://core.example.com/evil", "https://core.example.com?x=1"} {
		b := body("high", false, "23:00", "07:00")
		b["core_url"] = u
		if code, got := o.do(http.MethodPut, b); code != http.StatusBadRequest {
			t.Errorf("core_url %q: %d %v, want 400", u, code, got)
		}
	}
}

func TestWithoutItsTableYetAlertsAreTheDefaults(t *testing.T) {
	cfg := testharness.Postgres(t).Config().Copy()
	cfg.ConnConfig.RuntimeParams["search_path"] = "pg_catalog" // where alert_settings isn't
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	got, err := (&alert.Store{Pool: pool}).Get(context.Background(), uuid.New())
	if err != nil || got != alert.Default() {
		t.Errorf("settings = %+v, %v; want the defaults, so reminders keep sending", got, err)
	}
}
