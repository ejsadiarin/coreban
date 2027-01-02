package export_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ejsadiarin/coreban/internal/attachment"
	"github.com/ejsadiarin/coreban/internal/export"
	"github.com/ejsadiarin/coreban/internal/testharness"
	"github.com/ejsadiarin/coreban/internal/weeks"
)

var photoBytes = []byte{1, 2, 3, 4} // the seeded photo's 4 bytes

func put(t *testing.T, b *attachment.Bucket, key string, body []byte, contentType string) {
	t.Helper()
	if err := b.Put(context.Background(), key, contentType, bytes.NewReader(body), int64(len(body))); err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
}

func read(t *testing.T, b *attachment.Bucket, key string) ([]byte, bool) {
	t.Helper()
	f, _, _, ok, err := b.Open(context.Background(), key)
	if err != nil || !ok {
		return nil, false
	}
	defer f.Close()
	body, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return body, true
}

// withMedia is a multipart import: the part, then files by their names.
func withMedia(t *testing.T, part []byte, files map[string][]byte) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	f, _ := mw.CreateFormField("part")
	f.Write(part)
	for name, body := range files {
		w, _ := mw.CreateFormFile(name, name)
		w.Write(body)
	}
	mw.Close()
	return buf.Bytes(), mw.FormDataContentType()
}

func importMultipart(t *testing.T, h http.Handler, body []byte, contentType, query string) (int, export.Result) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, "/api/coreban/import"+query, bytes.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	rec := newRecorder()
	h.ServeHTTP(rec, req)
	var res export.Result
	if rec.Code == http.StatusOK || rec.Code == http.StatusUnprocessableEntity {
		decode(t, rec.Body.Bytes(), &res)
	}
	return rec.Code, res
}

func routerQuota(t *testing.T, owner uuid.UUID, b *attachment.Bucket, quota int64, scopes ...string) http.Handler {
	t.Helper()
	s := testharness.Server(t, testharness.Identity{Owner: owner, Scopes: scopes, Timezone: "Asia/Manila"})
	s.UseAttachments(b, quota)
	return s.Routes()
}

func queued(t *testing.T, pool *pgxpool.Pool, key string) bool {
	t.Helper()
	var n int
	_ = pool.QueryRow(context.Background(), `SELECT count(*) FROM attachment_deletions WHERE key = $1`, key).Scan(&n)
	return n > 0
}

func TestKanbanMediaEndpoint(t *testing.T) {
	pool := testharness.Postgres(t)
	b := testharness.Bucket(t)
	owner := uuid.New()
	s := seed(t, pool, owner)
	put(t, b, attachment.Key(owner, s.photo), photoBytes, "image/webp")
	h := router(t, owner, b)

	rec := call(t, h, http.MethodGet, "/api/coreban/export/media/"+s.photo.String(), nil)
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), photoBytes) || rec.Header().Get("Content-Type") != "image/webp" {
		t.Fatalf("status %d, type %q, body %v", rec.Code, rec.Header().Get("Content-Type"), rec.Body.Bytes())
	}
	for path, want := range map[string]int{
		"/api/coreban/export/media/" + uuid.NewString():                                http.StatusNotFound,
		"/api/coreban/export/media/" + s.photo.String() + "?poster=true":               http.StatusNotFound,
		"/api/coreban/export/media/" + s.photo.String() + "?user_id=" + owner.String(): http.StatusForbidden,
	} {
		if rec := call(t, h, http.MethodGet, path, nil); rec.Code != want {
			t.Errorf("%s: status %d, want %d", path, rec.Code, want)
		}
	}
	// Another owner can't read it.
	if rec := call(t, router(t, uuid.New(), b), http.MethodGet, "/api/coreban/export/media/"+s.photo.String(), nil); rec.Code != http.StatusNotFound {
		t.Errorf("another owner: status %d", rec.Code)
	}
}

// What a full export will leave out: the seeded photo, until its file is in
// storage at the size its row gives.
func TestKanbanMissingFiles(t *testing.T) {
	pool := testharness.Postgres(t)
	b := testharness.Bucket(t)
	owner := uuid.New()
	s := seed(t, pool, owner)
	h := router(t, owner, b)
	missing := func(h http.Handler) []export.MissingFile {
		t.Helper()
		rec := call(t, h, http.MethodGet, "/api/coreban/export/missing", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d, body %s", rec.Code, rec.Body)
		}
		var res struct {
			Missing []export.MissingFile `json:"missing"`
		}
		decode(t, rec.Body.Bytes(), &res)
		return res.Missing
	}
	if got := missing(h); len(got) != 1 || got[0].ID != s.photo || got[0].Kind != "image" || got[0].NoteDate.IsZero() {
		t.Errorf("nothing in storage: missing = %+v, want the photo", got)
	}
	put(t, b, attachment.Key(owner, s.photo), photoBytes[:2], "image/webp")
	if got := missing(h); len(got) != 1 {
		t.Errorf("stored at another size: missing = %+v, want the photo", got)
	}
	put(t, b, attachment.Key(owner, s.photo), photoBytes, "image/webp")
	if got := missing(h); len(got) != 0 {
		t.Errorf("stored whole: missing = %+v, want none", got)
	}
	if got := missing(router(t, uuid.New(), b)); len(got) != 0 {
		t.Errorf("another owner: missing = %+v, want none", got)
	}
	if rec := call(t, h, http.MethodGet, "/api/coreban/export/missing?user_id="+owner.String(), nil); rec.Code != http.StatusForbidden {
		t.Errorf("with user_id: status %d, want 403", rec.Code)
	}
}

// A copy into another account with the files brings the photo note back
// with its file under the copied attachment's id; again, nothing new.
func TestKanbanImportCopiesMedia(t *testing.T) {
	pool := testharness.Postgres(t)
	b := testharness.Bucket(t)
	source, target := uuid.New(), uuid.New()
	s := seed(t, pool, source)
	part := exportOf(t, router(t, source, nil))
	body, ct := withMedia(t, part, map[string][]byte{"media/" + s.photo.String(): photoBytes})
	h := router(t, target, b, "coreban:write")

	code, dry := importMultipart(t, h, body, ct, "?dry_run=true")
	if code != http.StatusOK || dry.Counts["attachments"].Created != 1 {
		t.Fatalf("dry run: status %d, result %+v", code, dry)
	}
	key := attachment.Key(target, export.DeriveID(target, s.photo))
	if _, ok := read(t, b, key); ok {
		t.Fatal("a dry run uploaded the file")
	}

	code, res := importMultipart(t, h, body, ct, "")
	if code != http.StatusOK || *res.Counts["attachments"] != (export.Count{Created: 1}) ||
		*res.Counts["notes"] != (export.Count{Created: 5}) || len(res.Warnings) != 0 {
		t.Fatalf("status %d, result %+v", code, res)
	}
	if got, ok := read(t, b, key); !ok || !bytes.Equal(got, photoBytes) {
		t.Fatalf("copied file = %v (%v)", got, ok)
	}
	if queued(t, pool, key) {
		t.Error("the committed upload is still queued for deletion")
	}

	code, again := importMultipart(t, h, body, ct, "")
	if code != http.StatusOK || again.Counts["attachments"].Created != 0 {
		t.Fatalf("again: status %d, result %+v", code, again)
	}
}

// A restore whose file is still in the bucket uploads nothing; one queued
// for deletion is uploaded again and taken off the queue.
func TestKanbanImportRestoresMedia(t *testing.T) {
	pool := testharness.Postgres(t)
	b := testharness.Bucket(t)
	owner := uuid.New()
	s := seed(t, pool, owner)
	key := attachment.Key(owner, s.photo)
	put(t, b, key, photoBytes, "image/webp")
	h := router(t, owner, b, "coreban:write")
	part := exportOf(t, h)

	// Deleting the notes queues the file; the bucket still holds it.
	clear(t, pool, owner)
	if !queued(t, pool, key) {
		t.Fatal("deleting the note didn't queue its file")
	}
	// Without the file in the import, a queued one isn't kept.
	if _, res := importInto(t, h, part, "?dry_run=true"); res.Counts["attachments"].Created != 0 {
		t.Fatalf("kept a file queued for deletion: %+v", res)
	}
	body, ct := withMedia(t, part, map[string][]byte{"media/" + s.photo.String(): photoBytes})
	code, res := importMultipart(t, h, body, ct, "")
	if code != http.StatusOK || res.Counts["attachments"].Created != 1 {
		t.Fatalf("status %d, result %+v", code, res)
	}
	if queued(t, pool, key) {
		t.Error("the restored file is still queued for deletion")
	}

	// With the file in the bucket, a restore leaves it there.
	clear(t, pool, owner)
	exec(t, pool, `DELETE FROM attachment_deletions WHERE key = $1`, key)
	if code, res := importInto(t, h, part, ""); code != http.StatusOK || res.Counts["attachments"].Created != 1 {
		t.Fatalf("restore from the bucket: status %d, result %+v", code, res)
	}
}

func TestKanbanImportMediaRefusals(t *testing.T) {
	pool := testharness.Postgres(t)
	b := testharness.Bucket(t)

	t.Run("a file of another size fails the part", func(t *testing.T) {
		source, target := uuid.New(), uuid.New()
		s := seed(t, pool, source)
		body, ct := withMedia(t, exportOf(t, router(t, source, nil)), map[string][]byte{"media/" + s.photo.String(): {1, 2, 3}})
		code, res := importMultipart(t, router(t, target, b, "coreban:write"), body, ct, "")
		if code != http.StatusUnprocessableEntity || res.Errors[0].Entity != "attachment" {
			t.Fatalf("status %d, result %+v", code, res)
		}
	})

	t.Run("going over the quota fails the part and uploads nothing", func(t *testing.T) {
		source, target := uuid.New(), uuid.New()
		s := seed(t, pool, source)
		body, ct := withMedia(t, exportOf(t, router(t, source, nil)), map[string][]byte{"media/" + s.photo.String(): photoBytes})
		code, res := importMultipart(t, routerQuota(t, target, b, 3, "coreban:write"), body, ct, "")
		if code != http.StatusUnprocessableEntity || res.Errors[0].Entity != "attachment" {
			t.Fatalf("status %d, result %+v", code, res)
		}
		if _, ok := read(t, b, attachment.Key(target, export.DeriveID(target, s.photo))); ok {
			t.Error("a refused import left its file")
		}
		// An admin has no quota.
		if code, _ := importMultipart(t, routerQuota(t, target, b, 3, "coreban:write", "admin"), body, ct, ""); code != http.StatusOK {
			t.Errorf("admin: status %d", code)
		}
	})

	t.Run("files adding up past the quota are a 413", func(t *testing.T) {
		source, target := uuid.New(), uuid.New()
		s := seed(t, pool, source)
		// Files it doesn't need still count toward what one request may send.
		body, ct := withMedia(t, exportOf(t, router(t, source, nil)), map[string][]byte{
			"media/" + uuid.NewString(): bytes.Repeat([]byte{1}, 64), "media/" + s.photo.String(): photoBytes})
		code, _ := importMultipart(t, routerQuota(t, target, b, 16, "coreban:write"), body, ct, "")
		if code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status %d", code)
		}
		var n int
		_ = pool.QueryRow(context.Background(), `SELECT count(*) FROM notes WHERE owner_id = $1`, target).Scan(&n)
		if n != 0 {
			t.Errorf("%d notes written", n)
		}
	})

	t.Run("a stray field is a 400", func(t *testing.T) {
		owner := uuid.New()
		body, ct := withMedia(t, []byte(`{"format":"coregateway.kanban","version":1,"data":{}}`), map[string][]byte{"photo.webp": {1}})
		if code, _ := importMultipart(t, router(t, owner, b, "coreban:write"), body, ct, ""); code != http.StatusBadRequest {
			t.Errorf("status %d", code)
		}
	})
}

// brokenFiles sends its files, then breaks off as a dropped request would.
type brokenFiles struct {
	names  []string
	bodies [][]byte
}

func (b *brokenFiles) Next() (string, io.Reader, error) {
	if len(b.names) == 0 {
		return "", nil, errors.New("connection reset")
	}
	name, body := b.names[0], b.bodies[0]
	b.names, b.bodies = b.names[1:], b.bodies[1:]
	return name, bytes.NewReader(body), nil
}

// An import that breaks off after uploading leaves its files queued, so
// the cleaner deletes them, and writes no rows.
func TestKanbanImportFailedUploadsAreQueued(t *testing.T) {
	pool := testharness.Postgres(t)
	b := testharness.Bucket(t)
	source, target := uuid.New(), uuid.New()
	s := seed(t, pool, source)
	data, version, err := export.ReadPart(exportOf(t, router(t, source, nil)))
	if err != nil {
		t.Fatal(err)
	}
	store := &export.Store{Pool: pool, Bucket: b}
	files := &brokenFiles{names: []string{s.photo.String()}, bodies: [][]byte{photoBytes}}
	_, err = store.Import(context.Background(), target, data, version, false, export.ImportOptions{Files: files})
	var broke *export.StreamError
	if !errors.As(err, &broke) {
		t.Fatalf("err = %v, want a StreamError", err)
	}
	key := attachment.Key(target, export.DeriveID(target, s.photo))
	if _, ok := read(t, b, key); !ok {
		t.Fatal("the file wasn't uploaded before the break")
	}
	if !queued(t, pool, key) {
		t.Errorf("%s isn't queued for the cleaner", key)
	}
	var n int
	_ = pool.QueryRow(context.Background(), `SELECT count(*) FROM notes WHERE owner_id = $1`, target).Scan(&n)
	if n != 0 {
		t.Errorf("%d notes written", n)
	}
}

// takenFiles sends its files, and before saying there are no more, has the
// cleaner take one off the queue, as it does once its lease has run out.
type takenFiles struct {
	brokenFiles
	take func()
}

func (f *takenFiles) Next() (string, io.Reader, error) {
	name, body, err := f.brokenFiles.Next()
	if err != nil {
		f.take()
		return "", nil, io.EOF
	}
	return name, body, nil
}

type utc struct{}

func (utc) Zone(context.Context, uuid.UUID) (*time.Location, error) { return time.UTC, nil }

// An import whose uploads the cleaner took before it finished fails,
// rather than writing rows with no file (coregateway#283, H6).
func TestKanbanImportFailsWhenItsUploadsWereCleanedUp(t *testing.T) {
	pool := testharness.Postgres(t)
	b := testharness.Bucket(t)
	source, target := uuid.New(), uuid.New()
	s := seed(t, pool, source)
	data, version, err := export.ReadPart(exportOf(t, router(t, source, nil)))
	if err != nil {
		t.Fatal(err)
	}
	key := attachment.Key(target, export.DeriveID(target, s.photo))
	now := time.Now().Add(-12 * time.Hour)
	store := &export.Store{Pool: pool, Bucket: b, Now: func() time.Time { return now }, Weeks: &weeks.Clock{Now: time.Now, Zones: utc{}}}
	files := &takenFiles{brokenFiles{names: []string{s.photo.String()}, bodies: [][]byte{photoBytes}}, func() {
		// The gateway lets an import run for twelve hours.
		var leased bool
		if err := pool.QueryRow(context.Background(), `SELECT next_attempt_at > now() FROM attachment_deletions WHERE key = $1`, key).Scan(&leased); err != nil || !leased {
			t.Errorf("twelve hours on, the upload is no longer leased (%v)", err)
		}
		if _, err := pool.Exec(context.Background(), `DELETE FROM attachment_deletions WHERE key = $1`, key); err != nil {
			t.Fatal(err)
		}
	}}
	res, err := store.Import(context.Background(), target, data, version, false, export.ImportOptions{Files: files})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != export.StatusFailed || len(res.Errors) != 1 {
		t.Fatalf("result = %+v, want failed", res)
	}
	var n int
	_ = pool.QueryRow(context.Background(), `SELECT count(*) FROM notes WHERE owner_id = $1`, target).Scan(&n)
	if n != 0 {
		t.Errorf("%d notes written", n)
	}
}

func newRecorder() *httptest.ResponseRecorder { return httptest.NewRecorder() }

func decode(t *testing.T, body []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(body, v); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
}
