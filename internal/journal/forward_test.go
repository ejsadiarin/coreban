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

	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/testharness"
)

// coreban#71: coreban-api with JOURNAL_URL holds no folder and forwards the
// journal's routes, unchanged, to the journal service, which alone reads
// and writes the (made-up) folder.
func TestTheAPIForwardsTheJournalToTheJournalService(t *testing.T) {
	dir := t.TempDir()
	journalDir, assets := filepath.Join(dir, "Journal"), filepath.Join(dir, "assets")
	for _, p := range []string{journalDir, assets} {
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	id := testharness.Identity{Owner: uuid.New(), Scopes: []string{"admin"}}

	service := testharness.Server(t, id)
	service.UseJournal(journalDir, assets)
	upstream := httptest.NewServer(service.JournalRoutes())
	defer upstream.Close()
	target, _ := url.Parse(upstream.URL)

	api := testharness.Server(t, id)
	api.ForwardJournal(target) // and no folder of its own
	alice := client{t, api.Routes()}

	const base = "/api/coreban/journal"
	if s := alice.want("PUT", base, `{"on":true}`, http.StatusOK); s["on"] != true || s["available"] != true {
		t.Fatalf("on = %v", s)
	}
	// The journal is one holder for the whole database: let go of it even
	// if the test fails, through the service, which outlives the outage.
	t.Cleanup(func() { client{t, service.Routes()}.do("PUT", base, `{"on":false}`) })

	// A name with escapes Go wouldn't write itself still reaches the
	// service as the same name.
	name := "20261212 Rain, then sun"
	path := strings.ReplaceAll(base+"/entries/"+url.PathEscape(name), ",", "%2C")
	text := "---\ndate: 2026-12-12T9:05\ntags: []\n---\n\nHello\n"
	body, _ := json.Marshal(map[string]any{"text": text})
	alice.want("PUT", path, string(body), http.StatusCreated)
	if b, _ := os.ReadFile(filepath.Join(journalDir, name+".md")); string(b) != text {
		t.Fatalf("file = %q", b)
	}
	if got := alice.want("GET", path, "", http.StatusOK); got["text"] != text {
		t.Fatalf("read = %v", got)
	}

	up := alice.want("POST", base+"/assets?entry="+url.QueryEscape(name)+"&ext=png", "\x89PNG", http.StatusCreated)
	asset, _ := up["name"].(string)
	rec := alice.do("GET", base+"/assets/"+url.PathEscape(asset), "")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" || rec.Body.String() != "\x89PNG" {
		t.Fatalf("asset read = %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}

	// The service down: the journal says so, and the rest of the API is
	// unaffected.
	upstream.Close()
	if got := alice.want("GET", path, "", http.StatusServiceUnavailable); !strings.Contains(got["error"].(string), "isn't reachable") {
		t.Fatalf("down = %v", got)
	}
	alice.want("GET", "/api/coreban/health", "", http.StatusOK)
}
