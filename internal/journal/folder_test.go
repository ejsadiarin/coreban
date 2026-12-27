package journal

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func folder(t *testing.T) *Folder {
	t.Helper()
	d := t.TempDir()
	f := &Folder{Dir: filepath.Join(d, "Journal"), Assets: filepath.Join(d, "assets"), Now: func() time.Time {
		return time.Date(2026, 12, 12, 1, 2, 3, 456e6, time.UTC)
	}}
	for _, p := range []string{f.Dir, f.Assets} {
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func put(t *testing.T, dir, name, text string, mod time.Time) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	if !mod.IsZero() {
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
}

func ptr(s string) *string { return &s }

func TestListReadsFrontMatterAndSortsNewestFirst(t *testing.T) {
	f := folder(t)
	put(t, f.Dir, "20240101 New year.md", "---\ndate: 2024-01-01T9:05\ntags: [life, \"#goals\"]\n---\n\nFirst line\n![[20240101 New year-1.png]]\nSecond\n", time.Time{})
	put(t, f.Dir, "20240101 Later that day.md", "---\ndate: 2024-01-01T21:30\ntags:\n  - night\n---\nText", time.Time{})
	put(t, f.Dir, "20231231 No front matter.md", "Just text", time.Time{})
	put(t, f.Dir, "Loose note.md", "loose", time.Date(2025, 5, 5, 0, 0, 0, 0, time.UTC))
	put(t, f.Dir, ".hidden.md", "x", time.Time{})
	put(t, f.Dir, "Board.base", "x", time.Time{})
	if err := os.Mkdir(filepath.Join(f.Dir, "sub.md"), 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := f.List(nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range got {
		names = append(names, e.Name)
	}
	want := []string{"Loose note", "20240101 Later that day", "20240101 New year", "20231231 No front matter"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("order = %q, want %q", names, want)
	}
	ny := got[2]
	if ny.Title != "New year" || ny.Date != "2024-01-01T09:05" || !reflect.DeepEqual(ny.Tags, []string{"life", "goals"}) {
		t.Errorf("entry = %+v", ny)
	}
	if ny.Preview != "First line\nSecond" {
		t.Errorf("preview = %q", ny.Preview)
	}
	if got[1].Tags[0] != "night" || got[3].Date != "2023-12-31T00:00" {
		t.Errorf("list tags/date: %+v %+v", got[1], got[3])
	}
	if n, _ := f.Count(); n != 4 {
		t.Errorf("count = %d", n)
	}

	found, _ := f.List([]string{"SECOND", "first"})
	if len(found) != 1 || found[0].Name != "20240101 New year" {
		t.Errorf("search = %+v", found)
	}
}

func TestWriteMakesAnEntryOnceAndRefusesAClash(t *testing.T) {
	f := folder(t)
	text := "---\ndate: 2026-12-12T9:05\ntags: []\n---\n\n"
	w, err := f.Write(t.Context(), "20261212 Today", text, nil)
	if err != nil || !w.Created || w.Entry.Text != text {
		t.Fatalf("create = %+v, %v", w, err)
	}
	// The queue sending it again changes nothing.
	if w, err = f.Write(t.Context(), "20261212 Today", text, nil); err != nil || w.Created {
		t.Fatalf("repeat = %+v, %v", w, err)
	}
	if _, err = f.Write(t.Context(), "20261212 Today", "other", nil); !errors.Is(err, ErrExists) {
		t.Fatalf("clash = %v", err)
	}
	if _, err = f.Write(t.Context(), "20261212 today", "other", nil); !errors.Is(err, ErrExists) {
		t.Fatalf("clash by case = %v", err)
	}
	if left, _ := os.ReadDir(f.Dir); len(left) != 1 {
		t.Errorf("folder holds %d files; a temporary file was left", len(left))
	}
}

func TestWriteEditsMergesOrKeepsAConflictCopy(t *testing.T) {
	f := folder(t)
	base := "a\nb\nc\n"
	put(t, f.Dir, "20261212 E.md", base, time.Time{})

	if w, err := f.Write(t.Context(), "20261212 E", "A\nb\nc\n", ptr(base)); err != nil || w.Merged || w.Entry.Text != "A\nb\nc\n" {
		t.Fatalf("plain edit = %+v, %v", w, err)
	}
	// Edited in Obsidian meanwhile, on another line: both stay.
	w, err := f.Write(t.Context(), "20261212 E", "a\nb\nC\n", ptr(base))
	if err != nil || !w.Merged || w.Entry.Text != "A\nb\nC\n" {
		t.Fatalf("merge = %+v, %v", w, err)
	}
	// The same line both ways: the file keeps its text, the edit is a copy.
	w, err = f.Write(t.Context(), "20261212 E", "Z\nb\nc\n", ptr(base))
	if err != nil || w.ConflictCopy != "20261212 E (conflict copy 20261212-010203)" || w.Entry.Text != "A\nb\nC\n" {
		t.Fatalf("clash = %+v, %v", w, err)
	}
	if b, _ := os.ReadFile(filepath.Join(f.Dir, w.ConflictCopy+".md")); string(b) != "Z\nb\nc\n" {
		t.Errorf("conflict copy = %q", b)
	}
	if _, err := f.Write(t.Context(), "20261212 Gone", "x", ptr("y")); !errors.Is(err, ErrNotFound) {
		t.Errorf("edit of a missing entry = %v", err)
	}
}

func TestRenameMovesTheFileAndRepeatsQuietly(t *testing.T) {
	f := folder(t)
	put(t, f.Dir, "20261212 Old.md", "x", time.Time{})
	put(t, f.Dir, "20261211 Other.md", "y", time.Time{})
	full, err := f.Rename(t.Context(), "20261212 Old", "20261212 New")
	if err != nil || full.Name != "20261212 New" || full.Text != "x" {
		t.Fatalf("rename = %+v, %v", full, err)
	}
	if _, err := f.Rename(t.Context(), "20261212 Old", "20261212 New"); err != nil {
		t.Errorf("repeat = %v", err)
	}
	if _, err := f.Rename(t.Context(), "20261212 New", "20261211 other"); !errors.Is(err, ErrExists) {
		t.Errorf("onto another = %v", err)
	}
	if _, err := f.Rename(t.Context(), "20261212 New", "../escape"); !errors.Is(err, ErrBadName) {
		t.Errorf("bad name = %v", err)
	}
}

func TestNamesStayInsideTheFolder(t *testing.T) {
	for _, n := range []string{"", ".hidden", "a/b", `a\b`, "..", "x#y", "x[y]", "x|y", " pad", "dot."} {
		if ValidName(n) {
			t.Errorf("ValidName(%q) = true", n)
		}
	}
	if !ValidName("20261212 A day, at last (really) – ok") {
		t.Error("an ordinary name was refused")
	}
	f := folder(t)
	if err := os.Symlink("/etc/passwd", filepath.Join(f.Assets, "link.png")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.OpenAsset("link.png"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a link was served: %v", err)
	}
	if _, _, err := f.OpenAsset("../Journal/x.md"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a path was served: %v", err)
	}
}

func TestAddAssetNamesItAfterTheEntry(t *testing.T) {
	f := folder(t)
	manila, _ := time.LoadLocation("Asia/Manila")
	name, err := f.AddAsset(t.Context(), "20261212 Today", ".PNG", manila, strings.NewReader("png"))
	if err != nil || name != "20261212 Today-20261212090203456.png" {
		t.Fatalf("add = %q, %v", name, err)
	}
	again, _ := f.AddAsset(t.Context(), "20261212 Today", ".png", manila, strings.NewReader("png"))
	if again != "20261212 Today-20261212090203457.png" {
		t.Errorf("second = %q", again)
	}
	fh, info, err := f.OpenAsset(name)
	if err != nil || info.Size() != 3 {
		t.Fatalf("open = %v", err)
	}
	fh.Close()
	if _, err := f.AddAsset(t.Context(), "20261212 Today", ".exe", nil, strings.NewReader("x")); !errors.Is(err, ErrBadName) {
		t.Errorf("exe = %v", err)
	}
}

func TestMissingFolderIsUnavailable(t *testing.T) {
	f := &Folder{Dir: filepath.Join(t.TempDir(), "nope")}
	if f.Available() {
		t.Error("available")
	}
	if _, err := f.List(nil); !errors.Is(err, ErrUnavailable) {
		t.Errorf("list = %v", err)
	}
}

func TestSplit(t *testing.T) {
	front, body := Split("---\r\ndate: x\r\n---\r\nbody")
	if front != "date: x\r\n" || body != "body" {
		t.Errorf("crlf: %q %q", front, body)
	}
	if front, body := Split("no front\n---\n"); front != "" || body != "no front\n---\n" {
		t.Errorf("none: %q %q", front, body)
	}
	if front, body := Split("---\nunclosed"); front != "" || body != "---\nunclosed" {
		t.Errorf("unclosed: %q %q", front, body)
	}
}

func TestAnEditFollowsAnEntryRenamedInTheFolder(t *testing.T) {
	f := folder(t)
	base := "---\ntags: []\n---\n\nfirst\n"
	put(t, f.Dir, "20261212 New name.md", base, time.Time{})
	put(t, f.Dir, "20261211 Other.md", "other\n", time.Time{})

	// Renamed in Obsidian while the edit waited: it lands on the new name.
	w, err := f.Write(t.Context(), "20261212 Old name", base+"second\n", ptr(base))
	if err != nil || w.MovedFrom != "20261212 Old name" || w.Entry.Name != "20261212 New name" || w.Entry.Text != base+"second\n" {
		t.Fatalf("moved edit = %+v, %v", w, err)
	}
	// A second edit queued behind it, from the first's text, follows too.
	w, err = f.Write(t.Context(), "20261212 Old name", base+"second\nthird\n", ptr(base+"second\n"))
	if err != nil || w.Entry.Name != "20261212 New name" || w.Entry.Text != base+"second\nthird\n" {
		t.Fatalf("second moved edit = %+v, %v", w, err)
	}
	if left, _ := os.ReadDir(f.Dir); len(left) != 2 {
		t.Errorf("folder holds %d files", len(left))
	}

	// Renamed and edited there too: no file holds the edit's start, so it
	// is refused as gone, and stays in the queue to copy from.
	if _, err := f.Write(t.Context(), "20261212 Old name", "x", ptr(base)); !errors.Is(err, ErrNotFound) {
		t.Errorf("renamed and edited = %v", err)
	}
	// Two files holding the start: which one is meant can't be told.
	put(t, f.Dir, "20261210 Copy a.md", "same\n", time.Time{})
	put(t, f.Dir, "20261210 Copy b.md", "same\n", time.Time{})
	if _, err := f.Write(t.Context(), "20261210 Gone", "changed\n", ptr("same\n")); !errors.Is(err, ErrNotFound) {
		t.Errorf("ambiguous = %v", err)
	}
}

func TestTrashMovesAnEntryAsideAndRepeatsQuietly(t *testing.T) {
	f := folder(t)
	put(t, f.Dir, "20261212 Gone.md", "first", time.Time{})
	if err := f.Trash(t.Context(), "20261212 Gone"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(f.Dir, ".trash", "20261212 Gone.md")); string(b) != "first" {
		t.Fatalf("trashed = %q", b)
	}
	if err := f.Trash(t.Context(), "20261212 Gone"); err != nil {
		t.Errorf("repeat = %v", err)
	}
	// The same name deleted again keeps both.
	put(t, f.Dir, "20261212 Gone.md", "second", time.Time{})
	if err := f.Trash(t.Context(), "20261212 Gone"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(f.Dir, ".trash", "20261212 Gone (deleted 20261212-010203).md")); string(b) != "second" {
		t.Errorf("second trashed = %q", b)
	}
	if got, _ := f.List(nil); len(got) != 0 {
		t.Errorf("trash listed: %+v", got)
	}
	if err := f.Trash(t.Context(), "../x"); !errors.Is(err, ErrBadName) {
		t.Errorf("bad name = %v", err)
	}
}

// A video is saved up to MaxAssetBytes (coregateway#258), through a file
// Syncthing leaves alone; one too large or cut short leaves nothing behind.
func TestAddAssetTakesALargeVideo(t *testing.T) {
	f := folder(t)
	const size = MaxAssetBytes
	name, err := f.AddAsset(t.Context(), "20261212 Today", ".mp4", nil, io.LimitReader(zeros{}, size))
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(f.Assets, name)); err != nil || info.Size() != size {
		t.Fatalf("saved = %v %v", info, err)
	}
	if _, err := f.AddAsset(t.Context(), "20261212 Today", ".mp4", nil, io.LimitReader(zeros{}, size+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("too large = %v", err)
	}
	cut := io.MultiReader(strings.NewReader("half"), iotest.ErrReader(io.ErrUnexpectedEOF))
	if _, err := f.AddAsset(t.Context(), "20261212 Today", ".mp4", nil, cut); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("cut short = %v", err)
	}
	if left, _ := os.ReadDir(f.Assets); len(left) != 1 {
		t.Fatalf("left in assets: %v", left)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }
