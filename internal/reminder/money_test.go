package reminder_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/alert"
	"github.com/ejsadiarin/coreban/internal/reminder"
	"github.com/ejsadiarin/coreban/internal/testharness"
)

// A nudge about money is kept and pushed once per occasion, whichever device
// tells of it, at the owner's own level only when urgent (coregateway#242).
func TestAMoneyNudgeIsKeptAndPushedOnce(t *testing.T) {
	id := uuid.New()
	s := testharness.Server(t, testharness.Identity{Owner: id, Scopes: []string{"coreban:read", "coreban:write"}, Timezone: "Asia/Manila"})
	h := s.Routes()
	do := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec
	}
	f, ntfy := ntfyServer(t)
	s.Reminders.Notifier = reminder.Targets{{Name: "ntfy", Notifier: ntfy}}
	tell := func(key, title string, urgent string, status int) {
		t.Helper()
		if rec := do(http.MethodPost, "/api/coreban/messages/money", `{"key":"`+key+`","title":"`+title+`","body":"Why.","urgent":`+urgent+`}`); rec.Code != status {
			t.Fatalf("%s = %d %s, want %d", key, rec.Code, rec.Body, status)
		}
	}

	tell("early", "No target yet", "true", http.StatusNoContent) // kept all the same
	topic := "coreban-" + uuid.NewString()[:12]
	do(http.MethodPut, "/api/coreban/settings", `{"ntfy_topic":"`+topic+`"}`)
	tell("trip-over:1", "La Union is over its budget", "true", http.StatusNoContent)
	tell("trip-over:1", "La Union is over its budget", "true", http.StatusNoContent)
	tell("owed:1", "2 people owe you", "false", http.StatusNoContent)
	saveAlerts(t, id, alert.Settings{Reminders: alert.Silent, Quests: alert.Default().Quests, Quiet: alert.Default().Quiet})
	tell("silent", "Kept only", "true", http.StatusNoContent)
	tell("", "No key", "true", http.StatusBadRequest)
	tell("k", strings.Repeat("x", 121), "true", http.StatusBadRequest)

	if len(f.got) != 2 {
		t.Fatalf("pushed %d, want 2", len(f.got))
	}
	if a, b := f.got[0].Header, f.got[1].Header; a.Get("Priority") != "max" || b.Get("Priority") != "default" || a.Get("Tags") != "moneybag" || a.Get("Title") != "La Union is over its budget" {
		t.Errorf("sent %v then %v", a, b)
	}
	list := do(http.MethodGet, "/api/coreban/messages", "").Body.String()
	if n := strings.Count(list, `"kind":"money"`); n != 4 {
		t.Errorf("kept %d, want 4: %s", n, list)
	}
}
