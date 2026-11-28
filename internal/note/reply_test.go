package note_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

// quote is the note a reply answers, as the reply carries it.
type quote struct {
	Deleted bool `json:"deleted"`
	Note    *struct {
		ID         string      `json:"id"`
		Text       string      `json:"text"`
		ArchivedAt *string     `json:"archived_at"`
		Link       *budgetLink `json:"link"`
		ReplyTo    *quote      `json:"reply_to"`
	} `json:"note"`
}

type reply struct {
	ID      string `json:"id"`
	Text    string `json:"text"`
	ReplyTo *quote `json:"reply_to"`
}

func (o owner) reply(to, text string) reply {
	o.t.Helper()
	rec := o.do(http.MethodPost, "/api/coreban/notes", map[string]string{"text": text, "reply_to": to})
	if rec.Code != http.StatusCreated {
		o.t.Fatalf("reply to %s: status = %d, body %s", to, rec.Code, rec.Body)
	}
	return decode[reply](o.t, rec)
}

// replies reads the Feed (with archived notes when asked) as replies.
func (o owner) replies(query string) []reply {
	o.t.Helper()
	rec := o.do(http.MethodGet, "/api/coreban/notes"+query, nil)
	if rec.Code != http.StatusOK {
		o.t.Fatalf("feed: status = %d, body %s", rec.Code, rec.Body)
	}
	return decode[struct {
		Notes []reply `json:"notes"`
	}](o.t, rec).Notes
}

func TestAReplyQuotesTheNoteItAnswersAsItIsNow(t *testing.T) {
	o, _ := newOwner(t)
	first := o.post("dinner at 7?")

	r := o.reply(first.ID, "make it 8")
	if r.Text != "make it 8" || r.ReplyTo == nil || r.ReplyTo.Deleted || r.ReplyTo.Note == nil ||
		r.ReplyTo.Note.ID != first.ID || r.ReplyTo.Note.Text != "dinner at 7?" {
		t.Fatalf("reply = %+v, want it quoting %q", r, first.Text)
	}

	o.patch(first.ID, map[string]string{"text": "dinner at 7:30?"})
	feed := o.replies("")
	if len(feed) != 2 || feed[0].ReplyTo != nil {
		t.Fatalf("feed = %+v, want the first note, not a reply, then the reply", feed)
	}
	if q := feed[1].ReplyTo; q == nil || q.Note == nil || q.Note.Text != "dinner at 7:30?" {
		t.Errorf("quote after edit = %+v, want the edited text", q)
	}
}

func TestARepliesQuoteOfAReplyDoesNotNest(t *testing.T) {
	o, _ := newOwner(t)
	first := o.post("one")
	second := o.reply(first.ID, "two")
	third := o.reply(second.ID, "three")
	if q := third.ReplyTo; q == nil || q.Note == nil || q.Note.ID != second.ID || q.Note.ReplyTo != nil {
		t.Errorf("quote = %+v, want the second note without its own quote", q)
	}
}

func TestReplyToMustBeOneOfYourNotesInTheFeed(t *testing.T) {
	o, _ := newOwner(t)
	other, _ := newOwner(t)
	theirs := other.post("not yours")
	archived := o.post("put away")
	o.patch(archived.ID, map[string]bool{"archived": true})

	for name, to := range map[string]string{
		"archived":  archived.ID,
		"not an id": "nope",
	} {
		rec := o.do(http.MethodPost, "/api/coreban/notes", map[string]string{"text": "hi", "reply_to": to})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400, body %s", name, rec.Code, rec.Body)
		}
	}
	// A note the owner doesn't hold may have been permanently deleted
	// while the reply waited offline: the reply posts as a plain note
	// (ADR-0007), and says nothing of another owner's note.
	for name, to := range map[string]string{
		"another owner's": theirs.ID,
		"missing":         uuid.NewString(),
	} {
		rec := o.do(http.MethodPost, "/api/coreban/notes", map[string]string{"text": name, "reply_to": to})
		if got := decode[reply](t, rec); rec.Code != http.StatusCreated || got.ReplyTo != nil {
			t.Errorf("%s: status = %d, body %s; want a plain note", name, rec.Code, rec.Body)
		}
	}
	if rec := o.do(http.MethodPost, "/api/coreban/notes", map[string]any{
		"link": map[string]string{"kind": "expense", "id": uuid.NewString()}, "reply_to": theirs.ID,
	}); rec.Code != http.StatusBadRequest {
		t.Errorf("linked reply: status = %d, want 400", rec.Code)
	}
	if got := o.replies("?archived=include"); len(got) != 3 {
		t.Errorf("feed = %+v, want only the two plain notes posted", got)
	}
}

func TestAnArchivedQuotedNoteIsStillQuoted(t *testing.T) {
	o, _ := newOwner(t)
	first := o.post("old thought")
	o.reply(first.ID, "follow-up")
	o.patch(first.ID, map[string]bool{"archived": true})

	feed := o.replies("")
	if len(feed) != 1 {
		t.Fatalf("feed = %+v, want only the reply", feed)
	}
	q := feed[0].ReplyTo
	if q == nil || q.Deleted || q.Note == nil || q.Note.Text != "old thought" || q.Note.ArchivedAt == nil {
		t.Errorf("quote = %+v, want the archived note's content with archived_at", q)
	}
}

func TestAPermanentlyDeletedQuotedNoteLeavesTheReplyQuotingNothing(t *testing.T) {
	o, _ := newOwner(t)
	first := o.post("gone soon")
	o.reply(first.ID, "still here")
	if rec := o.do(http.MethodDelete, "/api/coreban/notes/"+first.ID, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: status = %d", rec.Code)
	}
	feed := o.replies("")
	if len(feed) != 1 {
		t.Fatalf("feed = %+v", feed)
	}
	if q := feed[0].ReplyTo; q == nil || !q.Deleted || q.Note != nil {
		t.Errorf("quote = %+v, want a reply quoting a deleted note", q)
	}
}

func TestAQuotedBudgetNoteNamesItsRecord(t *testing.T) {
	o, _ := newOwner(t)
	recordID := uuid.NewString()
	rec := o.do(http.MethodPost, "/api/coreban/notes",
		map[string]any{"link": map[string]string{"kind": "expense", "id": recordID}})
	if rec.Code != http.StatusCreated {
		t.Fatalf("post expense note: status = %d, body %s", rec.Code, rec.Body)
	}
	expense := decode[note](t, rec)

	q := o.reply(expense.ID, "why so much?").ReplyTo
	if q == nil || q.Note == nil || q.Note.Link == nil || q.Note.Link.Kind != "expense" ||
		q.Note.Link.RecordID != recordID {
		t.Errorf("quote = %+v, want the expense's kind and record id", q)
	}
}
