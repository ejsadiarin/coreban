package vault_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ejsadiarin/coreban/internal/vault"
)

// A worker that takes over on a folder that is out of date (coreban#66):
// a copy left on another machine, a rollback onto the wrong node. These
// stand it in with a fresh Worker, which has seen nothing yet, on the
// rig's folder.

func (r *rig) restart() {
	w := r.worker
	r.worker = &vault.Worker{Pool: w.Pool, Notes: w.Notes, Attachments: w.Attachments, Bucket: w.Bucket, Dir: w.Dir}
}

// putOld puts s at rel as an old copy would be: with a time well before
// anything the worker wrote.
func (r *rig) putOld(rel, s string) {
	r.t.Helper()
	full := filepath.Join(r.dir, rel)
	if err := os.WriteFile(full, []byte(s), 0o644); err != nil {
		r.t.Fatal(err)
	}
	old := time.Now().Add(-24 * time.Hour)
	if err := os.Chtimes(full, old, old); err != nil {
		r.t.Fatal(err)
	}
}

func TestAnOlderCopyOfAPageDoesNotRevertCore(t *testing.T) {
	r := newRig(t)
	base := "Plan\nold"
	p := r.page(base)
	r.pass()
	stale := r.read("Plan.md")

	r.admin.ok("PATCH", "/notes/"+p.ID, map[string]any{"text": "Plan\nnew", "base": base}, nil)
	r.pass()
	if !strings.Contains(r.read("Plan.md"), "Plan\nnew") {
		t.Fatalf("Plan.md =\n%s", r.read("Plan.md"))
	}

	// A worker starts on a folder still holding the file from before.
	r.restart()
	r.putOld("Plan.md", stale)
	r.pass()
	if got := r.note(p.ID).Text; got != "Plan\nnew" {
		t.Fatalf("text = %q, want Core's text kept", got)
	}
	if got := r.read("Plan.md"); !strings.Contains(got, "Plan\nnew") {
		t.Fatalf("Plan.md =\n%s\nwant Core's text written back", got)
	}
	// Nothing is lost: the old file's text is a conflict copy.
	c := r.conflicts()
	if len(c) != 1 || c[0].OfID != p.ID {
		t.Fatalf("conflicts = %+v, want one of the page", c)
	}
	// And it settles: the next pass changes nothing more.
	r.pass()
	if c := r.conflicts(); len(c) != 1 {
		t.Fatalf("conflicts after another pass = %+v", c)
	}

	// An edit made after the worker's write still goes in.
	r.write("Plan.md", strings.Replace(r.read("Plan.md"), "Plan\nnew", "Plan\nnewer", 1))
	r.pass()
	if got := r.note(p.ID).Text; got != "Plan\nnewer" {
		t.Fatalf("text = %q, want the later edit", got)
	}
}

func TestAWorkerArchivesOnlyAFileItSawGo(t *testing.T) {
	r := newRig(t)
	p := r.page("Keep")
	r.pass()

	// A worker that never saw Keep.md finds it missing: the folder may
	// be stale or partial, so it writes the file again.
	if err := os.Remove(filepath.Join(r.dir, "Keep.md")); err != nil {
		t.Fatal(err)
	}
	r.restart()
	r.pass()
	if !r.exists("Keep.md") || r.note(p.ID).ArchivedAt != nil {
		t.Fatal("a file this worker never saw should be written again, its page left live")
	}

	// Once it has seen the file, deleting it archives the page as before.
	if err := os.Remove(filepath.Join(r.dir, "Keep.md")); err != nil {
		t.Fatal(err)
	}
	r.pass()
	if r.note(p.ID).ArchivedAt == nil {
		t.Fatal("deleting a file the worker saw should archive its page")
	}
}
