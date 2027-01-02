package journal_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/testharness"
)

type client struct {
	t *testing.T
	h http.Handler
}

func (c client) do(method, path, body string) *httptest.ResponseRecorder {
	c.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	return rec
}

func (c client) want(method, path, body string, status int) map[string]any {
	c.t.Helper()
	rec := c.do(method, path, body)
	if rec.Code != status {
		c.t.Fatalf("%s %s = %d %s, want %d", method, path, rec.Code, rec.Body, status)
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

func TestOnlyTheHolderReadsAndWritesTheJournal(t *testing.T) {
	dir := t.TempDir()
	journalDir, assets := filepath.Join(dir, "Journal"), filepath.Join(dir, "assets")
	for _, p := range []string{journalDir, assets} {
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	serve := func(id testharness.Identity) client {
		s := testharness.Server(t, id)
		s.UseJournal(journalDir, assets)
		return client{t, s.Routes()}
	}
	a, b := uuid.New(), uuid.New()
	admin := []string{"admin"}
	alice := serve(testharness.Identity{Owner: a, Scopes: admin, Timezone: "Asia/Manila"})
	bob := serve(testharness.Identity{Owner: b, Scopes: admin})
	member := serve(testharness.Identity{Owner: uuid.New()})
	actingAs := serve(testharness.Identity{Owner: a, Scopes: admin, ActAs: b})

	const base = "/api/coreban/journal"
	member.want("GET", base, "", http.StatusForbidden)
	member.want("PUT", base, `{"on":true}`, http.StatusForbidden)
	if s := alice.want("PUT", base, `{"on":true}`, http.StatusOK); s["on"] != true || s["available"] != true {
		t.Fatalf("on = %v", s)
	}
	if s := bob.want("GET", base, "", http.StatusOK); s["held_elsewhere"] != true || s["on"] != false {
		t.Fatalf("bob's status = %v", s)
	}
	bob.want("PUT", base, `{"on":true}`, http.StatusConflict)
	bob.want("GET", base+"/entries", "", http.StatusForbidden)
	actingAs.want("GET", base+"/entries", "", http.StatusForbidden)

	// A name with escapes Go wouldn't write itself still names the entry.
	name := "20261212 Rain, then sun"
	path := base + "/entries/" + url.PathEscape(name)
	path = strings.ReplaceAll(path, ",", "%2C")
	text := "---\ndate: 2026-12-12T9:05\ntags: []\n---\n\nHello\n"
	body, _ := json.Marshal(map[string]any{"text": text})
	alice.want("PUT", path, string(body), http.StatusCreated)
	if b, _ := os.ReadFile(filepath.Join(journalDir, name+".md")); string(b) != text {
		t.Fatalf("file = %q", b)
	}
	if got := alice.want("GET", path, "", http.StatusOK); got["text"] != text || got["title"] != "Rain, then sun" {
		t.Fatalf("read = %v", got)
	}
	edit, _ := json.Marshal(map[string]any{"text": text + "More\n", "base": text})
	alice.want("PUT", path, string(edit), http.StatusOK)
	list := alice.want("GET", base+"/entries?q=more", "", http.StatusOK)
	if entries := list["entries"].([]any); len(entries) != 1 {
		t.Fatalf("list = %v", list)
	}
	alice.want("PUT", path+"/name", `{"to":"20261212 Sun"}`, http.StatusOK)
	alice.want("GET", path, "", http.StatusNotFound)
	alice.want("PUT", base+"/entries/x%2Fy", string(body), http.StatusBadRequest)

	up := alice.want("POST", base+"/assets?entry="+url.QueryEscape("20261212 Sun")+"&ext=png", "\x89PNG", http.StatusCreated)
	asset, _ := up["name"].(string)
	if !strings.HasPrefix(asset, "20261212 Sun-"+time.Now().Format("2006")) {
		t.Fatalf("asset = %q", asset)
	}
	rec := alice.do("GET", base+"/assets/"+url.PathEscape(asset), "")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" || rec.Body.String() != "\x89PNG" {
		t.Fatalf("asset read = %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	alice.want("GET", base+"/assets/nope.png", "", http.StatusNotFound)
	bob.want("GET", base+"/assets/"+url.PathEscape(asset), "", http.StatusForbidden)

	bob.want("DELETE", base+"/entries/"+url.PathEscape("20261212 Sun"), "", http.StatusForbidden)
	if rec := alice.do("DELETE", base+"/entries/"+url.PathEscape("20261212 Sun"), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(filepath.Join(journalDir, ".trash", "20261212 Sun.md")); err != nil {
		t.Fatalf("not in the trash: %v", err)
	}

	// Turned off, nobody reads it; bob may take it then.
	alice.want("PUT", base, `{"on":false}`, http.StatusOK)
	alice.want("GET", base+"/entries", "", http.StatusForbidden)
	bob.want("PUT", base, `{"on":true}`, http.StatusOK)
	bob.want("PUT", base, `{"on":false}`, http.StatusOK)
}
