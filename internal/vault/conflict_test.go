package vault_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A page edited in Core and in the vault from the same text (coreban#61):
// edits of different lines both stay; edits of the same lines keep the
// one that loses as a conflict copy, a page with a file of its own.

type conflictCopy struct {
	CopyID    string `json:"copy_id"`
	OfID      string `json:"of_id"`
	FirstLine string `json:"first_line"`
}

func (r *rig) conflicts() []conflictCopy {
	r.t.Helper()
	var c []conflictCopy
	r.admin.ok("GET", "/notes/conflicts", nil, &c)
	return c
}

// copyFile is the one conflict copy's file at the top of the vault.
func (r *rig) copyFile() string {
	r.t.Helper()
	found, _ := filepath.Glob(filepath.Join(r.dir, "Plan (conflict copy*.md"))
	if len(found) != 1 {
		r.t.Fatalf("conflict copy files = %v, want one", found)
	}
	return filepath.Base(found[0])
}

func TestEditsInCoreAndTheVaultOfDifferentLinesBothStay(t *testing.T) {
	r := newRig(t)
	base := "Plan\none\nmiddle\ntwo"
	p := r.page(base)
	r.pass()
	file := r.read("Plan.md")

	// Lines next to each other count as the same stretch, as in Git.
	// Edited in Core, then in the vault before the worker wrote Core's
	// edit to the file: the file's edit started from the old text.
	r.admin.ok("PATCH", "/notes/"+p.ID, map[string]any{"text": "Plan\nONE\nmiddle\ntwo", "base": base}, nil)
	r.write("Plan.md", strings.Replace(file, "two", "TWO", 1))
	r.pass()
	if got := r.note(p.ID).Text; got != "Plan\nONE\nmiddle\nTWO" {
		t.Fatalf("text = %q, want both edits", got)
	}
	if got := r.read("Plan.md"); !strings.Contains(got, "Plan\nONE\nmiddle\nTWO\n") {
		t.Fatalf("Plan.md =\n%s", got)
	}
	if c := r.conflicts(); len(c) != 0 {
		t.Fatalf("conflicts = %+v", c)
	}
}

func TestEditsInCoreAndTheVaultOfTheSameLinesKeepAConflictCopy(t *testing.T) {
	r := newRig(t)
	base := "Plan\ndraft"
	p := r.page(base)
	r.pass()
	file := r.read("Plan.md")

	// The queued Core edit lands first; the file's, made later, wins, and
	// Core's is kept.
	r.admin.ok("PATCH", "/notes/"+p.ID, map[string]any{
		"text": "Plan\nfrom Core", "base": base, "edited_at": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano),
	}, nil)
	r.write("Plan.md", strings.Replace(file, "draft", "from the vault", 1))
	r.pass()
	if got := r.note(p.ID).Text; got != "Plan\nfrom the vault" {
		t.Fatalf("text = %q, want the vault's later edit", got)
	}
	c := r.conflicts()
	if len(c) != 1 || c[0].OfID != p.ID || !strings.HasPrefix(c[0].FirstLine, "Plan (conflict copy, ") {
		t.Fatalf("conflicts = %+v", c)
	}
	if got := r.note(c[0].CopyID).Text; !strings.HasSuffix(got, "\nfrom Core") {
		t.Fatalf("copy = %q", got)
	}
	// The copy is a page: it has a file of its own.
	if got := r.read(r.copyFile()); !strings.Contains(got, "core_id: "+c[0].CopyID) {
		t.Fatalf("copy's file =\n%s", got)
	}

	// The vault's edit is the base now: a later Core edit from it is no
	// conflict.
	r.admin.ok("PATCH", "/notes/"+p.ID, map[string]any{"text": "Plan\nsettled", "base": "Plan\nfrom the vault"}, nil)
	r.pass()
	if got := r.read("Plan.md"); !strings.Contains(got, "Plan\nsettled\n") {
		t.Fatalf("Plan.md =\n%s", got)
	}
	if len(r.conflicts()) != 1 {
		t.Fatal("a later edit made another conflict copy")
	}
}

func TestASyncthingConflictFileBecomesAConflictCopy(t *testing.T) {
	r := newRig(t)
	p := r.page("Plan\ndraft")
	r.pass()
	file := r.read("Plan.md")
	other := "Plan.sync-conflict-20261208-100000-ABCDEFG.md"
	r.write(other, strings.Replace(file, "draft", "from the laptop", 1))
	same := "Plan.sync-conflict-20261208-100001-ABCDEFG.md"
	r.write(same, file)

	r.pass()
	if r.exists(other) || r.exists(same) {
		t.Fatal("the Syncthing conflict files are still there")
	}
	c := r.conflicts()
	if len(c) != 1 || c[0].OfID != p.ID {
		t.Fatalf("conflicts = %+v, want one (the copy holding the page's own text makes none)", c)
	}
	if got := r.read(r.copyFile()); !strings.Contains(got, "from the laptop") {
		t.Fatalf("copy's file =\n%s", got)
	}
	if r.note(p.ID).Text != "Plan\ndraft" {
		t.Fatal("the page changed")
	}
	// Once only.
	r.pass()
	if len(r.conflicts()) != 1 {
		t.Fatal("a second pass made another copy")
	}
}
