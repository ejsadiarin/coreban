package note_test

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// A note made a page is read and edited on its own screen in the web; it
// keeps its place in the Feed and carries when it became one
// (coreban#51). One note is read on its own with GET /notes/{id}.

type paged struct {
	ID         string  `json:"id"`
	Text       string  `json:"text"`
	PageMadeAt *string `json:"page_made_at"`
	ArchivedAt *string `json:"archived_at"`
}

func (o owner) makePage(id string, on bool, at time.Time) paged {
	o.t.Helper()
	rec := o.patch(id, map[string]any{"page": on, "edited_at": stamp(at)})
	if rec.Code != http.StatusOK {
		o.t.Fatalf("page %v: status = %d, body %s", on, rec.Code, rec.Body)
	}
	return decode[paged](o.t, rec)
}

func (o owner) one(id string) paged {
	o.t.Helper()
	rec := o.do(http.MethodGet, "/api/coreban/notes/"+id, nil)
	if rec.Code != http.StatusOK {
		o.t.Fatalf("get %s: status = %d, body %s", id, rec.Code, rec.Body)
	}
	return decode[paged](o.t, rec)
}

func TestANoteIsMadeAPageAndBackThroughItsEdit(t *testing.T) {
	o, _ := newOwner(t)
	n := o.post("Lean Six Sigma\n\nDefine, Measure, Analyze")
	if got := o.one(n.ID); got.PageMadeAt != nil {
		t.Fatalf("new note = %+v, want no page", got)
	}
	if got := o.makePage(n.ID, true, time.Now()); got.PageMadeAt == nil || got.Text != "Lean Six Sigma\n\nDefine, Measure, Analyze" {
		t.Fatalf("paged note = %+v, want page_made_at set and its text kept", got)
	}
	if got := o.one(n.ID); got.PageMadeAt == nil {
		t.Errorf("read back = %+v, want it a page", got)
	}
	if got := o.makePage(n.ID, false, time.Now()); got.PageMadeAt != nil {
		t.Errorf("note = %+v, want page_made_at null", got)
	}
}

func TestAnOlderPageEditDoesNotUndoANewerOne(t *testing.T) {
	o, _ := newOwner(t)
	t0 := time.Now().Add(-time.Hour)
	n := o.post("v1")
	o.makePage(n.ID, true, t0.Add(2*time.Minute))
	if got := o.makePage(n.ID, false, t0.Add(time.Minute)); got.PageMadeAt == nil {
		t.Errorf("note = %+v, want it still a page", got)
	}
	first := o.makePage(n.ID, true, t0.Add(3*time.Minute)).PageMadeAt
	if again := o.makePage(n.ID, true, t0.Add(4*time.Minute)).PageMadeAt; *again != *first {
		t.Errorf("page_made_at = %s, want it kept at %s", *again, *first)
	}
}

func TestALinkedNoteCannotBeAPage(t *testing.T) {
	o, _ := newOwner(t)
	o.newCard(o.newBoard("Homelab"), "fix NAS backup", "new")
	id := o.linkedFeed()[0].ID
	if rec := o.patch(id, map[string]any{"page": true}); rec.Code != http.StatusConflict {
		t.Errorf("page on a linked note: status = %d, want 409", rec.Code)
	}
}

func TestANoteWithoutTextCannotBeAPage(t *testing.T) {
	o, _ := bucketOwner(t, 0)
	id, _ := o.uploadImage(1)
	rec := o.postAttached("", id)
	if rec.Code != http.StatusCreated {
		t.Fatalf("post photo: status = %d, body %s", rec.Code, rec.Body)
	}
	n := decode[paged](t, rec)
	if rec := o.patch(n.ID, map[string]any{"page": true}); rec.Code != http.StatusBadRequest {
		t.Errorf("page on a photo with no caption: status = %d, want 400", rec.Code)
	}
}

func TestOneNoteIsReadOnItsOwnArchivedOrNot(t *testing.T) {
	o, _ := newOwner(t)
	n := o.post("read me alone")
	o.edit(n.ID, map[string]any{"archived": true})
	if got := o.one(n.ID); got.Text != "read me alone" || got.ArchivedAt == nil {
		t.Errorf("archived note = %+v, want its text and archived_at", got)
	}
	other, _ := newOwner(t)
	if rec := other.do(http.MethodGet, "/api/coreban/notes/"+n.ID, nil); rec.Code != http.StatusNotFound {
		t.Errorf("another owner's note: status = %d, want 404", rec.Code)
	}
	if rec := o.do(http.MethodGet, "/api/coreban/notes/not-an-id", nil); rec.Code != http.StatusNotFound {
		t.Errorf("malformed id: status = %d, want 404", rec.Code)
	}
}

func TestTheFeedNarrowsToPagesInFeedOrder(t *testing.T) {
	o, _ := newOwner(t)
	now := time.Now()
	a := o.post("first page")
	o.post("a plain note")
	b := o.post("second page")
	c := o.post("archived page")
	o.makePage(b.ID, true, now)
	o.makePage(a.ID, true, now)
	o.makePage(c.ID, true, now)
	o.edit(c.ID, map[string]any{"archived": true})

	if got := joined(o.feed("?page=only").Notes); got != "first page,second page" {
		t.Errorf("pages = %s, want first page,second page", got)
	}
	if got := joined(o.feed("?page=only&archived=include").Notes); got != "first page,second page,archived page" {
		t.Errorf("pages with archived = %s", got)
	}
	if got := texts(o.search(map[string]any{"q": "page", "page": "only"}).Notes); len(got) != 2 {
		t.Errorf("searched pages = %v, want the two live pages", got)
	}
	if rec := o.do(http.MethodGet, "/api/coreban/notes?page=yes", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("page=yes: status = %d, want 400", rec.Code)
	}
}

func TestAPageHoldsMoreTextThanANote(t *testing.T) {
	o, _ := newOwner(t)
	n := o.post("Long read")
	long := "Long read\n" + strings.Repeat("a", 20000)

	// As a plain note, the text is too long.
	if rec := o.patch(n.ID, map[string]any{"text": long}); rec.Code != http.StatusBadRequest {
		t.Fatalf("long text on a note: status = %d, want 400", rec.Code)
	}
	// Made a page in the same edit, it fits.
	rec := o.patch(n.ID, map[string]any{"page": true, "text": long})
	if rec.Code != http.StatusOK {
		t.Fatalf("long text on a page: status = %d, body %s", rec.Code, rec.Body)
	}
	if got := o.one(n.ID); len(got.Text) != len(long) || got.PageMadeAt == nil {
		t.Errorf("page = %d chars (page %v), want %d", len(got.Text), got.PageMadeAt, len(long))
	}
	// A long page can't become a plain note again.
	if rec := o.patch(n.ID, map[string]any{"page": false}); rec.Code != http.StatusBadRequest {
		t.Errorf("long page to a note: status = %d, want 400", rec.Code)
	}
	// Past the page cap, it is refused too.
	if rec := o.patch(n.ID, map[string]any{"text": strings.Repeat("b", 100001)}); rec.Code != http.StatusBadRequest {
		t.Errorf("text past the page cap: status = %d, want 400", rec.Code)
	}
	// Posting a new note keeps the note cap.
	if rec := o.do(http.MethodPost, "/api/coreban/notes", map[string]string{"text": long}); rec.Code != http.StatusBadRequest {
		t.Errorf("posting long text: status = %d, want 400", rec.Code)
	}
}
