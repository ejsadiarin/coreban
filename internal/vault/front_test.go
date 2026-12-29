package vault_test

import (
	"context"
	"strings"
	"testing"
)

func (r *rig) front(id string) string {
	r.t.Helper()
	var n struct {
		Front string `json:"front"`
	}
	r.admin.ok("GET", "/notes/"+id, nil, &n)
	return n.Front
}

// A page's front matter goes both ways (coreban#78).
func TestFrontMatterGoesBothWays(t *testing.T) {
	r := newRig(t)
	n := r.page("Trip\n\nPack")
	r.admin.ok("PATCH", "/notes/"+n.ID, map[string]any{"front": "tags:\n  - Travel"}, nil)
	r.pass()
	file := r.read("Trip.md")
	if !strings.Contains(file, "\ntags:\n  - Travel\n---\n\nTrip\n\nPack") {
		t.Fatalf("file = %q, want its tags in the front matter", file)
	}
	r.write("Trip.md", strings.Replace(file, "  - Travel", "  - Travel\n  - Beach\nmood: good", 1))
	r.pass()
	if got := r.front(n.ID); got != "tags:\n  - Travel\n  - Beach\nmood: good" {
		t.Errorf("front = %q, want the file's", got)
	}
	if got := r.note(n.ID).Text; got != "Trip\n\nPack" {
		t.Errorf("text = %q, want it untouched", got)
	}
	settled := r.read("Trip.md")
	r.pass()
	if r.read("Trip.md") != settled {
		t.Error("a quiet pass rewrote the file")
	}
}

// Keys the owner put in a file before Core kept front matter join the
// page's when Core next writes it, rather than going away.
func TestAnOldFilesOwnKeysAreTakenIn(t *testing.T) {
	r := newRig(t)
	n := r.page("Old page\n\nText")
	r.pass()
	r.write("Old page.md", strings.Replace(r.read("Old page.md"), "\n---\n\n", "\naliases:\n  - OP\ntags:\n  - file\n---\n\n", 1))
	r.pass()
	// As before the migration: the page has none, the file does.
	ctx := context.Background()
	if _, err := r.srv.Pool.Exec(ctx, `UPDATE notes SET front = '' WHERE id = $1`, n.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.srv.Pool.Exec(ctx, `UPDATE vault_pages SET base_front = NULL WHERE note_id = $1`, n.ID); err != nil {
		t.Fatal(err)
	}
	r.admin.ok("PATCH", "/notes/"+n.ID, map[string]any{"front": "tags:\n  - core"}, nil)
	r.pass()
	want := "tags:\n  - core\naliases:\n  - OP"
	if got := r.front(n.ID); got != want {
		t.Errorf("front = %q, want %q", got, want)
	}
	if !strings.Contains(r.read("Old page.md"), want) {
		t.Errorf("file = %q, want both", r.read("Old page.md"))
	}
}

// A new file's tags come with it.
func TestANewFilesFrontMatterComesWithIt(t *testing.T) {
	r := newRig(t)
	r.write("New.md", "---\ntags:\n  - Fresh\n---\n\nNew\n\nHello\n")
	r.pass()
	var feed struct {
		Notes []struct{ Front string } `json:"notes"`
	}
	r.admin.ok("GET", "/notes?page=only", nil, &feed)
	if len(feed.Notes) != 1 || feed.Notes[0].Front != "tags:\n  - Fresh" {
		t.Errorf("pages = %+v, want one tagged Fresh", feed.Notes)
	}
}
