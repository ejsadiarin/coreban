package vault

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestAFileReadsBackAsItWasWritten(t *testing.T) {
	id := uuid.New()
	b := render(id, time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC), "# Trip\nDay one", []string{"tags: [travel]"},
		[]string{"![](attachments/a.webp)"})
	d := parse(b)
	if d.id != id || strings.TrimSpace(d.text) != "# Trip\nDay one" {
		t.Fatalf("parse(render) = %+v", d)
	}
	if !slices.Equal(d.extra, []string{"tags: [travel]"}) {
		t.Fatalf("the owner's front matter wasn't kept: %q", d.extra)
	}
	if !strings.Contains(string(b), "created: 2026-12-08T09:00:00Z") {
		t.Fatalf("no created date:\n%s", b)
	}
}

func TestAFileWithoutFrontMatterIsAllText(t *testing.T) {
	d := parse([]byte("\ufeffJust text\r\nsecond line\r\n"))
	if d.id != uuid.Nil || d.text != "Just text\nsecond line\n" {
		t.Fatalf("parse = %+v", d)
	}
	if d := parse([]byte("---\nnot closed\n")); d.text != "---\nnot closed\n" {
		t.Fatalf("unclosed front matter = %+v", d)
	}
}

func TestCoresFooterIsNeverText(t *testing.T) {
	d := parse([]byte("Hello\n\n" + footerMarker + "\n![](attachments/x.png)\n"))
	if strings.TrimSpace(d.text) != "Hello" {
		t.Fatalf("text = %q", d.text)
	}
}

func TestATitleMakesAFileName(t *testing.T) {
	for in, want := range map[string]string{
		"# Trip: Japan / Korea?": "Trip Japan Korea",
		"...":                    "Untitled",
		".hidden":                "hidden",
		"[[link]] #tag ^block":   "link tag block",
		strings.Repeat("a", 100): strings.Repeat("a", 80),
	} {
		if got := fileName(title(in)); got != want {
			t.Errorf("fileName(title(%q)) = %q, want %q", in, got, want)
		}
	}
}

func TestReferencesAreLocalFilesOnly(t *testing.T) {
	text := "![](attachments/My%20photo.png) [doc](<../files/a b.pdf>) ![x](https://e.com/y.png)" +
		" [mail](mailto:a@b.c) [h](#top) ![[clip.mp4|300]] [[Other page]] ![t](pic.jpg \"title\")"
	var got []string
	for _, r := range references(text) {
		got = append(got, r.target)
	}
	want := []string{"attachments/My photo.png", "../files/a b.pdf", "pic.jpg", "clip.mp4", "Other page"}
	if !slices.Equal(got, want) {
		t.Fatalf("references = %q, want %q", got, want)
	}
}

func TestALinkIsRelativeToItsPage(t *testing.T) {
	if got := linkTo("Trip.md", "attachments/a b.png"); got != "attachments/a%20b.png" {
		t.Fatalf("got %q", got)
	}
	if got := linkTo("projects/2026/Trip.md", "attachments/a.png"); got != "../../attachments/a.png" {
		t.Fatalf("got %q", got)
	}
}
