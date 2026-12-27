package vault_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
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

	// Archived in Core, a page's file moves to the archive folder, its
	// attachments staying where its links find them.
	r.admin.ok("PATCH", "/notes/"+trip.ID, map[string]any{"archived": true}, nil)
	r.pass()
	if r.exists("Trip notes.md") || !r.exists("archive/Trip notes.md") || !r.exists("attachments/Pasted image 1.png") {
		t.Fatal("the archived page's file didn't move to the archive")
	}
	if got := r.read("archive/Trip notes.md"); !strings.Contains(got, "![](../attachments/Pasted%20image%201.png)") {
		t.Fatalf("archive/Trip notes.md links its image wrongly:\n%s", got)
	}
	// Restored in Core, it comes back out.
	r.admin.ok("PATCH", "/notes/"+trip.ID, map[string]any{"archived": false}, nil)
	r.pass()
	if !r.exists("Trip notes.md") || r.exists("archive/Trip notes.md") {
		t.Fatal("the restored page's file didn't come back out")
	}
	// Deleted for good in Core, its files go.
	r.admin.ok("DELETE", "/notes/"+trip.ID, nil, nil)
	r.pass()
	if r.exists("Trip notes.md") || r.exists("attachments/Pasted image 1.png") {
		t.Fatal("the deleted page's files stayed")
	}
}

func TestTheArchiveFolderArchivesAndRestores(t *testing.T) {
	r := newRig(t)
	n := r.page("Someday\nmaybe")
	r.pass()
	if err := os.MkdirAll(filepath.Join(r.dir, "archive"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(r.dir, "Someday.md"), filepath.Join(r.dir, "archive", "Someday.md")); err != nil {
		t.Fatal(err)
	}
	r.pass()
	if got := r.note(n.ID); got.ArchivedAt == nil {
		t.Fatal("moving the file into the archive didn't archive the page")
	}
	// An edit in the archive waits; moved out, the page is restored with it.
	r.write("archive/Someday.md", strings.Replace(r.read("archive/Someday.md"), "maybe", "now", 1))
	r.pass()
	if got := r.note(n.ID); got.Text != "Someday\nmaybe" || got.ArchivedAt == nil {
		t.Fatalf("an edit in the archive applied: %+v", got)
	}
	if err := os.Rename(filepath.Join(r.dir, "archive", "Someday.md"), filepath.Join(r.dir, "Someday.md")); err != nil {
		t.Fatal(err)
	}
	r.pass()
	if got := r.note(n.ID); got.ArchivedAt != nil || got.Text != "Someday\nnow" {
		t.Fatalf("moved out of the archive: %+v", got)
	}
	// A file deleted from the archive leaves its page archived in Core.
	r.admin.ok("PATCH", "/notes/"+n.ID, map[string]any{"archived": true}, nil)
	r.pass()
	if err := os.Remove(filepath.Join(r.dir, "archive", "Someday.md")); err != nil {
		t.Fatal(err)
	}
	r.pass()
	if got := r.note(n.ID); got.ArchivedAt == nil {
		t.Fatal("the page came back")
	}
	if r.exists("archive/Someday.md") || r.exists("Someday.md") {
		t.Fatal("the deleted archive file was written again")
	}
	// Passes over an unchanged vault change nothing.
	before := r.status().Pages
	r.pass()
	r.pass()
	if r.status().Pages != before {
		t.Fatal("an idle pass changed the vault")
	}
}

func TestTheVaultUploadsWithinItsLimits(t *testing.T) {
	r := newRig(t)
	img := pngBytes(t)
	size := int64(len(img))
	// Room for two images a pass, and three in all.
	r.worker.UploadPerPass, r.worker.StorageLimit = 2*size, 3*size
	for _, name := range []string{"a.png", "b.png", "c.png", "d.png"} {
		r.write("attachments/"+name, string(img))
	}
	r.write("Album.md", "Album\n![[a.png]] ![[b.png]] ![[c.png]] ![[d.png]]")
	r.pass()
	var id string
	for _, l := range strings.Split(r.read("Album.md"), "\n") {
		if v, ok := strings.CutPrefix(l, "core_id: "); ok {
			id = v
		}
	}
	if n := r.note(id); len(n.Attachments) != 2 {
		t.Fatalf("after one pass: %d attachments, want 2", len(n.Attachments))
	}
	r.pass()
	if n := r.note(id); len(n.Attachments) != 3 {
		t.Fatalf("after two passes: %d attachments, want 3", len(n.Attachments))
	}
	if s := r.status(); s.LastError == nil || !strings.Contains(*s.LastError, "stops uploading") {
		t.Fatalf("status = %+v", s)
	}
}

func TestAnOversizedFileIsRefusedUnread(t *testing.T) {
	r := newRig(t)
	// A sparse 6 GB "image": refused by its size, never read.
	f, err := os.Create(filepath.Join(r.dir, "huge.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(6 << 30); err != nil {
		t.Fatal(err)
	}
	f.Close()
	r.write("Big.md", "Big\n![[huge.png]]")
	r.pass()
	if s := r.status(); s.LastError == nil || !strings.Contains(*s.LastError, "at most 100 MB") {
		t.Fatalf("status = %+v", s)
	}
}

func TestALinkOutOfTheVaultLeadsNowhere(t *testing.T) {
	r := newRig(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.png"), pngBytes(t), 0o644); err != nil {
		t.Fatal(err)
	}
	// A page with an image of its own, kept in the vault.
	r.write("attachments/mine.png", string(pngBytes(t)))
	r.write("Leak.md", "Leak\n![[mine.png]]")
	r.pass()
	var id string
	for _, l := range strings.Split(r.read("Leak.md"), "\n") {
		if v, ok := strings.CutPrefix(l, "core_id: "); ok {
			id = v
		}
	}
	if n := r.note(id); len(n.Attachments) != 1 {
		t.Fatalf("attachments = %+v", n.Attachments)
	}
	// The attachments folder becomes a link out of the vault, and the page
	// links a file only reachable through it.
	if err := os.RemoveAll(filepath.Join(r.dir, "attachments")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(r.dir, "attachments")); err != nil {
		t.Fatal(err)
	}
	r.write("Leak.md", strings.Replace(r.read("Leak.md"), "![[mine.png]]", "![[mine.png]]\n![](attachments/secret.png)", 1))
	r.admin.ok("PATCH", "/notes/"+id, map[string]any{"text": "Leak\n![[mine.png]]\nedited in Core"}, nil)
	r.pass()
	r.pass()
	// Nothing was read from it, and nothing written into it.
	if n := r.note(id); len(n.Attachments) != 1 {
		t.Fatalf("a file outside the vault was attached: %+v", n.Attachments)
	}
	entries, _ := os.ReadDir(outside)
	if len(entries) != 1 {
		t.Fatalf("the worker wrote outside the vault: %v", entries)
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
	// Anyone may turn their own off: what the gateway does for an admin
	// who stops being one. It leaves another holder's vault alone.
	if code, b := user.do("PUT", "/vault", map[string]any{"mirror": false}); code != http.StatusNoContent {
		t.Fatalf("a user turning theirs off = %d %s", code, b)
	}
	if s := r.status(); !s.Mirroring {
		t.Fatal("another account's release let go of the holder's vault")
	}
	demoted := client{t, testharness.Router(t, testharness.Identity{Owner: r.owner})}
	if code, b := demoted.do("PUT", "/vault", map[string]any{"mirror": false}); code != http.StatusNoContent {
		t.Fatalf("the holder, no longer an admin, turning it off = %d %s", code, b)
	}
	if s := r.status(); s.Mirroring {
		t.Fatal("the holder's release didn't let go")
	}
	r.admin.ok("PUT", "/vault", map[string]any{"mirror": true}, nil)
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

// attachAsTheWeb adds a file to a page as the web does when one is pasted
// into it (coreban#64): reserved under the name the page gives it, put in
// the bucket through its link, then added to the page.
func (r *rig) attachAsTheWeb(id string, body map[string]any, data []byte) {
	r.t.Helper()
	body["size"] = len(data)
	var up struct {
		ID     string `json:"id"`
		Upload struct {
			URL     string            `json:"url"`
			Method  string            `json:"method"`
			Headers map[string]string `json:"headers"`
		} `json:"upload"`
	}
	r.admin.ok("POST", "/attachments", body, &up)
	req, err := http.NewRequest(up.Upload.Method, up.Upload.URL, bytes.NewReader(data))
	if err != nil {
		r.t.Fatal(err)
	}
	for k, v := range up.Upload.Headers {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode/100 != 2 {
		r.t.Fatalf("upload = %d", res.StatusCode)
	}
	r.admin.ok("POST", "/notes/"+id+"/attachments", map[string]any{"attachments": []string{up.ID}}, nil)
}

func (r *rig) freeName(name string) string {
	r.t.Helper()
	var got struct {
		Name string `json:"name"`
	}
	r.admin.ok("GET", "/vault/free-name?name="+url.QueryEscape(name), nil, &got)
	return got.Name
}

func TestAnAttachmentAPageLinksByNameStaysWhereTheTextPutsIt(t *testing.T) {
	r := newRig(t)
	n := r.page("# Trip plan\nDay one\nDay two")
	name := "Trip plan 20261210-101500.webp"
	if got := r.freeName(name); got != name {
		t.Fatalf("free name = %q, want %q", got, name)
	}
	r.attachAsTheWeb(n.ID, map[string]any{"kind": "image", "content_type": "image/webp", "name": name}, pngBytes(t))
	text := "# Trip plan\nDay one\n![](attachments/Trip%20plan%2020261210-101500.webp)\nDay two"
	r.admin.ok("PATCH", "/notes/"+n.ID, map[string]any{"text": text}, nil)
	r.pass()

	if !r.exists("attachments/" + name) {
		t.Fatalf("the attachment isn't in the vault under its name")
	}
	got := r.read("Trip plan.md")
	if !strings.Contains(got, "\n"+text+"\n") || strings.Contains(got, "core:attachments") {
		t.Fatalf("the link should stay in place, with no footer:\n%s", got)
	}
	// Read back, the file changes nothing: no second upload, the same text.
	r.pass()
	if a := r.note(n.ID); len(a.Attachments) != 1 || a.Attachments[0].Filename != name || a.Text != text {
		t.Fatalf("after a second pass: %+v", a)
	}
	if got := r.freeName(name); got != "Trip plan 20261210-101500 2.webp" {
		t.Fatalf("free name once taken = %q", got)
	}
}

func TestAFreeNameIsNumberedPastTheVaultsAttachments(t *testing.T) {
	r := newRig(t)
	n := r.page("# Bills")
	r.pass()
	// A reserved upload holds its name, so two pasted at once don't clash.
	r.admin.ok("POST", "/attachments", map[string]any{"kind": "file", "content_type": "application/pdf", "size": 10, "name": "invoice.pdf"}, nil)
	if got := r.freeName("Invoice.pdf"); got != "Invoice 2.pdf" {
		t.Fatalf("free name past a reserved upload = %q", got)
	}
	// A file the vault keeps holds its name too.
	r.write("attachments/invoice 2.pdf", "%PDF-1.4")
	r.write("Bills.md", strings.Replace(r.read("Bills.md"), "# Bills", "# Bills\n[invoice 2.pdf](attachments/invoice%202.pdf)", 1))
	r.pass()
	if a := r.note(n.ID); len(a.Attachments) != 1 {
		t.Fatalf("the vault's file wasn't attached: %+v", a)
	}
	if got := r.freeName("invoice.pdf"); got != "invoice 3.pdf" {
		t.Fatalf("free name past the vault's file = %q", got)
	}
	if got := r.freeName("report.pdf"); got != "report.pdf" {
		t.Fatalf("a free name = %q", got)
	}
	for _, bad := range []string{"", "../x.pdf", "a/b.pdf"} {
		if code, _ := r.admin.do("GET", "/vault/free-name?name="+url.QueryEscape(bad), nil); code != http.StatusBadRequest {
			t.Errorf("free name of %q = %d", bad, code)
		}
	}
	user := client{t, testharness.Router(t, testharness.Identity{Owner: uuid.New()})}
	if code, _ := user.do("GET", "/vault/free-name?name=x.pdf", nil); code != http.StatusForbidden {
		t.Errorf("a user's free name = %d", code)
	}
}
