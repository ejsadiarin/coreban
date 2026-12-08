package vault_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/server"
	"github.com/ejsadiarin/coreban/internal/testharness"
	"github.com/ejsadiarin/coreban/internal/vault"
)

// The page vault (coreban#60): these tests run the worker against a
// folder of their own, the test Postgres and the test S3. The vault is one
// row shared by every account, so they don't run in parallel.

type client struct {
	t *testing.T
	h http.Handler
}

func (c client) do(method, path string, body any) (int, []byte) {
	c.t.Helper()
	var r *http.Request
	if body == nil {
		r = httptest.NewRequest(method, "/api/coreban"+path, nil)
	} else {
		b, _ := json.Marshal(body)
		r = httptest.NewRequest(method, "/api/coreban"+path, bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	return w.Code, w.Body.Bytes()
}

func (c client) ok(method, path string, body any, out any) {
	c.t.Helper()
	code, b := c.do(method, path, body)
	if code/100 != 2 {
		c.t.Fatalf("%s %s = %d %s", method, path, code, b)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			c.t.Fatalf("decode %s: %v", b, err)
		}
	}
}

type noteView struct {
	ID          string     `json:"id"`
	Text        string     `json:"text"`
	ArchivedAt  *time.Time `json:"archived_at"`
	PageMadeAt  *time.Time `json:"page_made_at"`
	Attachments []struct {
		Kind     string `json:"kind"`
		Filename string `json:"filename"`
		Width    int    `json:"width"`
	} `json:"attachments"`
}

type rig struct {
	t      *testing.T
	admin  client
	owner  uuid.UUID
	worker *vault.Worker
	dir    string
	srv    *server.Server
}

// newRig is an admin who mirrors their pages to a fresh vault folder.
func newRig(t *testing.T) *rig {
	t.Helper()
	owner := uuid.New()
	s := testharness.Server(t, testharness.Identity{Owner: owner, Scopes: []string{"admin"}})
	bucket := testharness.Bucket(t)
	s.UseAttachments(bucket, 0)
	r := &rig{t: t, admin: client{t, s.Routes()}, owner: owner, dir: t.TempDir(), srv: s}
	r.worker = &vault.Worker{Pool: s.Pool, Notes: s.Notes.Store, Attachments: s.Attachments.Store, Bucket: bucket, Dir: r.dir}
	r.admin.ok("PUT", "/vault", map[string]any{"mirror": true}, nil)
	t.Cleanup(func() { r.admin.do("PUT", "/vault", map[string]any{"mirror": false}) })
	return r
}

func (r *rig) pass() {
	r.t.Helper()
	if err := r.worker.Pass(context.Background()); err != nil {
		r.t.Fatalf("pass: %v", err)
	}
}

func (r *rig) page(text string) noteView {
	r.t.Helper()
	var n noteView
	r.admin.ok("POST", "/notes", map[string]any{"text": text}, &n)
	r.admin.ok("PATCH", "/notes/"+n.ID, map[string]any{"page": true}, &n)
	return n
}

func (r *rig) note(id string) noteView {
	r.t.Helper()
	var n noteView
	r.admin.ok("GET", "/notes/"+id, nil, &n)
	return n
}

func (r *rig) read(rel string) string {
	r.t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, rel))
	if err != nil {
		r.t.Fatalf("read %s: %v", rel, err)
	}
	return string(b)
}

// write changes a file as an editor would, a moment later than anything
// Core did so far.
func (r *rig) write(rel, s string) {
	r.t.Helper()
	full := filepath.Join(r.dir, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(s), 0o644); err != nil {
		r.t.Fatal(err)
	}
	later := time.Now().Add(time.Second)
	if err := os.Chtimes(full, later, later); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) exists(rel string) bool {
	_, err := os.Stat(filepath.Join(r.dir, rel))
	return err == nil
}

func (r *rig) status() vault.Status {
	r.t.Helper()
	var s vault.Status
	r.admin.ok("GET", "/vault", nil, &s)
	return s
}

func pngBytes(t *testing.T) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 3, 2))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestPagesGoBothWaysBetweenCoreAndTheVault(t *testing.T) {
	r := newRig(t)
	trip := r.page("# Trip plan\nDay one: Kyoto")
	r.page("Not a page yet")
	var plain noteView
	r.admin.ok("POST", "/notes", map[string]any{"text": "just a note"}, &plain)

	// Core to the vault: each live page is a file, named by its title.
	r.pass()
	got := r.read("Trip plan.md")
	if !strings.Contains(got, "core_id: "+trip.ID) || !strings.Contains(got, "# Trip plan\nDay one: Kyoto\n") {
		t.Fatalf("Trip plan.md =\n%s", got)
	}
	if !r.exists("Not a page yet.md") || r.exists("just a note.md") {
		t.Fatal("the vault should hold the pages and only them")
	}
	if s := r.status(); !s.Mirroring || s.Pages != 2 || !s.WorkerRunning || s.LastError != nil {
		t.Fatalf("status = %+v", s)
	}

	// The vault to Core: an edit in the editor, embedding an image saved
	// beside the pages, edits the page and attaches the image.
	r.write("attachments/Pasted image 1.png", string(pngBytes(t)))
	edited := strings.Replace(got, "Day one: Kyoto", "Day one: Kyoto\nDay two: Nara\n![[Pasted image 1.png]]", 1)
	r.write("Trip plan.md", edited)
	r.pass()
	n := r.note(trip.ID)
	if n.Text != "# Trip plan\nDay one: Kyoto\nDay two: Nara\n![[Pasted image 1.png]]" {
		t.Fatalf("text = %q", n.Text)
	}
	if len(n.Attachments) != 1 || n.Attachments[0].Filename != "Pasted image 1.png" || n.Attachments[0].Kind != "image" || n.Attachments[0].Width != 3 {
		t.Fatalf("attachments = %+v", n.Attachments)
	}
	// Nothing comes back over the file the owner just wrote.
	r.pass()
	if r.read("Trip plan.md") != edited {
		t.Fatalf("the file was rewritten:\n%s", r.read("Trip plan.md"))
	}

	// An edit in Core is written back, its attachment linked below the
	// text now the text no longer embeds it; a new title renames the file.
	r.admin.ok("PATCH", "/notes/"+trip.ID, map[string]any{"text": "# Trip notes\nAll of it"}, nil)
	r.pass()
	if r.exists("Trip plan.md") {
		t.Fatal("the old name stayed")
	}
	got = r.read("Trip notes.md")
	if !strings.Contains(got, "# Trip notes\nAll of it\n\n<!-- core:attachments -->\n![](attachments/Pasted%20image%201.png)\n") {
		t.Fatalf("Trip notes.md =\n%s", got)
	}

	// A new file is a new page, and learns its id.
	r.write("Ideas.md", "Ideas\n- a vault")
	r.pass()
	got = r.read("Ideas.md")
	var ideas string
	for _, l := range strings.Split(got, "\n") {
		if v, ok := strings.CutPrefix(l, "core_id: "); ok {
			ideas = v
		}
	}
	if ideas == "" {
		t.Fatalf("Ideas.md has no id:\n%s", got)
	}
	if n := r.note(ideas); n.PageMadeAt == nil || n.Text != "Ideas\n- a vault" {
		t.Fatalf("the new page = %+v", n)
	}

	// Moved into a folder, it is the same page.
	if err := os.MkdirAll(filepath.Join(r.dir, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(r.dir, "Ideas.md"), filepath.Join(r.dir, "projects", "Ideas.md")); err != nil {
		t.Fatal(err)
	}
	r.pass()
	if s := r.status(); s.Pages != 3 {
		t.Fatalf("after a move the vault holds %d pages", s.Pages)
	}
	if n := r.note(ideas); n.ArchivedAt != nil {
		t.Fatal("a moved file archived its page")
	}

	// Deleted in the vault, its page is archived, not deleted.
	if err := os.Remove(filepath.Join(r.dir, "projects", "Ideas.md")); err != nil {
		t.Fatal(err)
	}
	r.pass()
	if n := r.note(ideas); n.ArchivedAt == nil {
		t.Fatal("the page of a deleted file is still live")
	}

	// Archived in Core, a page's file goes, and its attachments' with it.
	r.admin.ok("PATCH", "/notes/"+trip.ID, map[string]any{"archived": true}, nil)
	r.pass()
	if r.exists("Trip notes.md") || r.exists("attachments/Pasted image 1.png") {
		t.Fatal("the archived page's files stayed")
	}
	// Restored, it comes back, its image fetched from storage.
	r.admin.ok("PATCH", "/notes/"+trip.ID, map[string]any{"archived": false}, nil)
	r.pass()
	if !r.exists("Trip notes.md") || r.read("attachments/Pasted image 1.png") != string(pngBytes(t)) {
		t.Fatal("the restored page's files didn't come back")
	}
}

func TestAVaultThatLostMostOfItsFilesIsWrittenAgain(t *testing.T) {
	r := newRig(t)
	for _, title := range []string{"One", "Two", "Three", "Four", "Five"} {
		r.page(title)
	}
	r.pass()
	entries, _ := os.ReadDir(r.dir)
	for _, e := range entries {
		_ = os.Remove(filepath.Join(r.dir, e.Name()))
	}
	r.pass()
	if !r.exists("One.md") || !r.exists("Five.md") {
		t.Fatal("the files weren't written again")
	}
	if s := r.status(); s.LastError == nil || !strings.Contains(*s.LastError, "went missing") {
		t.Fatalf("status = %+v", s)
	}
}

func TestOnlyAnAdminMirrorsAndOnlyOneAtATime(t *testing.T) {
	r := newRig(t)
	user := client{t, testharness.Router(t, testharness.Identity{Owner: uuid.New()})}
	if code, _ := user.do("GET", "/vault", nil); code != http.StatusForbidden {
		t.Fatalf("a user's GET /vault = %d", code)
	}
	if code, _ := user.do("PUT", "/vault", map[string]any{"mirror": true}); code != http.StatusForbidden {
		t.Fatalf("a user's PUT /vault = %d", code)
	}
	other := client{t, testharness.Router(t, testharness.Identity{Owner: uuid.New(), Scopes: []string{"admin"}})}
	if code, b := other.do("PUT", "/vault", map[string]any{"mirror": true}); code != http.StatusConflict {
		t.Fatalf("a second admin's claim = %d %s", code, b)
	}
	var s vault.Status
	other.ok("GET", "/vault", nil, &s)
	if !s.HeldElsewhere || s.Mirroring {
		t.Fatalf("the second admin sees %+v", s)
	}
	r.admin.ok("PUT", "/vault", map[string]any{"mirror": false}, nil)
	other.ok("PUT", "/vault", map[string]any{"mirror": true}, &s)
	if !s.Mirroring {
		t.Fatalf("after the first let go: %+v", s)
	}
	other.ok("PUT", "/vault", map[string]any{"mirror": false}, nil)
}

func TestAFileNamingAnotherAccountsPageIsLeftAlone(t *testing.T) {
	r := newRig(t)
	stranger := client{t, testharness.Router(t, testharness.Identity{Owner: uuid.New()})}
	var theirs noteView
	stranger.ok("POST", "/notes", map[string]any{"text": "Their page"}, &theirs)
	r.write("Theirs.md", "---\ncore_id: "+theirs.ID+"\n---\n\nTheir page, edited")
	r.pass()
	var mine noteView
	stranger.ok("GET", "/notes/"+theirs.ID, nil, &mine)
	if mine.Text != "Their page" {
		t.Fatalf("another account's note changed: %q", mine.Text)
	}
	if s := r.status(); s.Pages != 0 || s.LastError == nil || !strings.Contains(*s.LastError, "another account") {
		t.Fatalf("status = %+v", s)
	}
}

func TestOnlyAnAdminsPageTakesMoreAttachments(t *testing.T) {
	user := client{t, testharness.Router(t, testharness.Identity{Owner: uuid.New()})}
	var n noteView
	user.ok("POST", "/notes", map[string]any{"text": "Mine"}, &n)
	if code, _ := user.do("POST", "/notes/"+n.ID+"/attachments", map[string]any{"attachments": []string{uuid.NewString()}}); code != http.StatusForbidden {
		t.Fatalf("a user adding attachments = %d", code)
	}
	r := newRig(t)
	plain := noteView{}
	r.admin.ok("POST", "/notes", map[string]any{"text": "Not a page"}, &plain)
	var up struct {
		ID string `json:"id"`
	}
	r.admin.ok("POST", "/attachments", map[string]any{"kind": "image", "content_type": "image/webp", "size": 10}, &up)
	if code, b := r.admin.do("POST", "/notes/"+plain.ID+"/attachments", map[string]any{"attachments": []string{up.ID}}); code != http.StatusConflict {
		t.Fatalf("adding to a note that isn't a page = %d %s", code, b)
	}
}
