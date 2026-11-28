package note_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// The web's Outbox queue resends a create until coreban confirms it, so a
// note or upload may carry the id the web picked (ADR-0007).

type postedNote struct {
	ID       string    `json:"id"`
	Text     string    `json:"text"`
	PostedAt time.Time `json:"posted_at"`
	ReplyTo  *quote    `json:"reply_to"`
}

func TestANoteCreatedWithTheWebsIdIsCreatedOnceHoweverOftenItIsSent(t *testing.T) {
	o, _ := newOwner(t)
	id := uuid.NewString()

	rec := o.do(http.MethodPost, "/api/coreban/notes", map[string]string{"id": id, "text": "first try"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("post: status = %d, body %s", rec.Code, rec.Body)
	}
	if got := decode[postedNote](t, rec); got.ID != id {
		t.Fatalf("id = %s, want the web's %s", got.ID, id)
	}

	rec = o.do(http.MethodPost, "/api/coreban/notes", map[string]string{"id": id, "text": "resent differently"})
	if rec.Code != http.StatusOK {
		t.Fatalf("resend: status = %d, want 200, body %s", rec.Code, rec.Body)
	}
	if got := decode[postedNote](t, rec); got.ID != id || got.Text != "first try" {
		t.Errorf("resend = %+v, want the note as it was", got)
	}
	if got := o.feed(""); len(got.Notes) != 1 {
		t.Errorf("feed = %+v, want one note", got.Notes)
	}
}

func TestANoteIdMustBeAUUIDOtherThanNil(t *testing.T) {
	o, _ := newOwner(t)
	for _, id := range []string{"nope", "", uuid.Nil.String()} {
		rec := o.do(http.MethodPost, "/api/coreban/notes", map[string]string{"id": id, "text": "hi"})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("id %q: status = %d, want 400", id, rec.Code)
		}
	}
	if got := o.feed(""); len(got.Notes) != 0 {
		t.Errorf("feed = %+v, want nothing posted", got.Notes)
	}
}

func TestANoteIdAnotherOwnerHoldsIsAPlainConflict(t *testing.T) {
	o, _ := newOwner(t)
	other, _ := newOwner(t)
	theirs := other.post("their secret")

	for name, body := range map[string]any{
		"plain":  map[string]string{"id": theirs.ID, "text": "mine"},
		"linked": map[string]any{"id": theirs.ID, "link": map[string]string{"kind": "expense", "id": uuid.NewString()}},
	} {
		rec := o.do(http.MethodPost, "/api/coreban/notes", body)
		if rec.Code != http.StatusConflict || strings.Contains(rec.Body.String(), "secret") {
			t.Errorf("%s: status = %d, body %s; want a plain 409", name, rec.Code, rec.Body)
		}
	}
	if got := other.feed(""); len(got.Notes) != 1 || got.Notes[0].Text != "their secret" {
		t.Errorf("their feed = %+v, want their note untouched", got.Notes)
	}
	if got := o.feed(""); len(got.Notes) != 0 {
		t.Errorf("feed = %+v, want nothing posted", got.Notes)
	}
}

func TestABudgetNoteResentWithItsIdIsCreatedOnce(t *testing.T) {
	o, _ := newOwner(t)
	id, recordID := uuid.NewString(), uuid.NewString()
	body := map[string]any{"id": id, "link": map[string]string{"kind": "income", "id": recordID}}
	if rec := o.do(http.MethodPost, "/api/coreban/notes", body); rec.Code != http.StatusCreated {
		t.Fatalf("post: status = %d, body %s", rec.Code, rec.Body)
	}
	rec := o.do(http.MethodPost, "/api/coreban/notes", body)
	if rec.Code != http.StatusOK || decode[postedNote](t, rec).ID != id {
		t.Errorf("resend: status = %d, body %s; want 200 with the note", rec.Code, rec.Body)
	}
}

func TestANoteWrittenOfflineSitsWhereItWasWritten(t *testing.T) {
	o, _ := newOwner(t)
	written := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	rec := o.do(http.MethodPost, "/api/coreban/notes",
		map[string]string{"text": "on the train", "posted_at": written.Format(time.RFC3339)})
	if rec.Code != http.StatusCreated {
		t.Fatalf("post: status = %d, body %s", rec.Code, rec.Body)
	}
	if got := decode[postedNote](t, rec).PostedAt; !got.Equal(written) {
		t.Errorf("posted_at = %s, want %s", got, written)
	}
	o.post("just now")
	if got := texts(o.feed("").Notes); len(got) != 2 || got[0] != "on the train" {
		t.Errorf("feed = %q, want the offline note first", got)
	}

	before := time.Now()
	rec = o.do(http.MethodPost, "/api/coreban/notes",
		map[string]string{"text": "fast clock", "posted_at": time.Now().Add(48 * time.Hour).Format(time.RFC3339)})
	if rec.Code != http.StatusCreated {
		t.Fatalf("post: status = %d, body %s", rec.Code, rec.Body)
	}
	if got := decode[postedNote](t, rec).PostedAt; got.After(time.Now()) || got.Before(before.Add(-time.Second)) {
		t.Errorf("posted_at = %s, want it capped at now", got)
	}

	if rec := o.do(http.MethodPost, "/api/coreban/notes",
		map[string]string{"text": "bad", "posted_at": "yesterday"}); rec.Code != http.StatusBadRequest {
		t.Errorf("bad posted_at: status = %d, want 400", rec.Code)
	}
}

func TestAReplyToAPermanentlyDeletedNotePostsAsAPlainNote(t *testing.T) {
	o, _ := newOwner(t)
	gone := o.post("gone before the reply synced")
	if rec := o.do(http.MethodDelete, "/api/coreban/notes/"+gone.ID, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: status = %d", rec.Code)
	}
	rec := o.do(http.MethodPost, "/api/coreban/notes", map[string]string{"text": "written offline", "reply_to": gone.ID})
	if rec.Code != http.StatusCreated {
		t.Fatalf("reply: status = %d, body %s", rec.Code, rec.Body)
	}
	if got := decode[postedNote](t, rec); got.Text != "written offline" || got.ReplyTo != nil {
		t.Errorf("note = %+v, want a plain note", got)
	}
}

func TestANoteWithAttachmentsResentIsTheSameNote(t *testing.T) {
	o, _ := bucketOwner(t, 0)
	upload, _ := o.uploadImage(64)
	id := uuid.NewString()
	body := map[string]any{"id": id, "text": "album", "attachments": []string{upload}}
	if rec := o.do(http.MethodPost, "/api/coreban/notes", body); rec.Code != http.StatusCreated {
		t.Fatalf("post: status = %d, body %s", rec.Code, rec.Body)
	}
	rec := o.do(http.MethodPost, "/api/coreban/notes", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("resend: status = %d, want 200, body %s", rec.Code, rec.Body)
	}
	if got := decode[attachedNote](t, rec); got.ID != id || len(got.Attachments) != 1 || got.Attachments[0].ID != upload {
		t.Errorf("resend = %+v, want the note with its attachment", got)
	}
}

func TestAnUploadReservedWithTheWebsIdIsReservedOnce(t *testing.T) {
	o, _ := bucketOwner(t, 1500)
	id := uuid.NewString()
	body := image(1000)
	body["id"] = id

	rec := o.do(http.MethodPost, "/api/coreban/attachments", body)
	if rec.Code != http.StatusCreated || decode[upload](t, rec).ID != id {
		t.Fatalf("reserve: status = %d, body %s; want 201 with the web's id", rec.Code, rec.Body)
	}
	// A second 1000 bytes would be over the quota: the resend counts once.
	rec = o.do(http.MethodPost, "/api/coreban/attachments", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("resend: status = %d, want 200, body %s", rec.Code, rec.Body)
	}
	u := decode[upload](t, rec)
	if u.ID != id || u.Upload.URL == "" {
		t.Errorf("resend = %+v, want the same reservation with its upload link", u)
	}
	if res := put(t, u.Upload, make([]byte, 1000)); res.StatusCode != http.StatusOK {
		t.Errorf("upload through the resent link: status = %d", res.StatusCode)
	}

	if rec := o.do(http.MethodPost, "/api/coreban/attachments", image(600)); rec.Code != http.StatusConflict {
		t.Errorf("another upload over quota: status = %d, want 409", rec.Code)
	}
}

func TestAnUploadIdMustBeAUUIDAndYours(t *testing.T) {
	o, _ := bucketOwner(t, 0)
	other, _ := bucketOwner(t, 0)
	theirs := other.reserve(image(10))

	for name, tc := range map[string]struct {
		id   string
		want int
	}{
		"not a uuid":      {"nope", http.StatusBadRequest},
		"nil":             {uuid.Nil.String(), http.StatusBadRequest},
		"another owner's": {theirs.ID, http.StatusConflict},
	} {
		body := image(10)
		body["id"] = tc.id
		rec := o.do(http.MethodPost, "/api/coreban/attachments", body)
		if rec.Code != tc.want || strings.Contains(rec.Body.String(), "http") {
			t.Errorf("%s: status = %d, body %s; want %d", name, rec.Code, rec.Body, tc.want)
		}
	}
}

func TestAResentUploadAlreadyPostedGetsNoNewLinks(t *testing.T) {
	o, _ := bucketOwner(t, 0)
	id := uuid.NewString()
	body := image(64)
	body["id"] = id
	u := decode[upload](t, o.do(http.MethodPost, "/api/coreban/attachments", body))
	if res := put(t, u.Upload, make([]byte, 64)); res.StatusCode != http.StatusOK {
		t.Fatalf("upload: status = %d", res.StatusCode)
	}
	if rec := o.postAttached("album", id); rec.Code != http.StatusCreated {
		t.Fatalf("post: status = %d, body %s", rec.Code, rec.Body)
	}
	rec := o.do(http.MethodPost, "/api/coreban/attachments", body)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "url") || !strings.Contains(rec.Body.String(), `"posted":true`) {
		t.Errorf("resend: status = %d, body %s; want 200, posted, with no upload link", rec.Code, rec.Body)
	}
}

func TestAnUploadIdAnotherOwnerHoldsIsTakenEvenNearTheQuota(t *testing.T) {
	o, _ := bucketOwner(t, 100)
	other, _ := bucketOwner(t, 0)
	theirs := other.reserve(image(10))
	o.reserve(image(95))
	body := image(10)
	body["id"] = theirs.ID
	rec := o.do(http.MethodPost, "/api/coreban/attachments", body)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "already in use") {
		t.Errorf("status = %d, body %s; want the id-taken 409, not the quota", rec.Code, rec.Body)
	}
}
