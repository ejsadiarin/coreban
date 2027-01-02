package vault_test

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ejsadiarin/coreban/internal/attachment"
	"github.com/ejsadiarin/coreban/internal/vault"
)

// again is the rig's worker started anew, as after a deploy.
func (r *rig) again() {
	w := r.worker
	r.worker = &vault.Worker{Pool: w.Pool, Notes: w.Notes, Attachments: w.Attachments, Bucket: w.Bucket, Dir: w.Dir}
}

// cutShort runs a pass and ends it, once reached, as it waits to record a
// finished attachment: as if the worker died just before writing it.
func (r *rig) cutShort(reached func() bool) {
	r.t.Helper()
	// The owner role of testharness.Postgres: the runtime role can't make one.
	ctx := context.Background()
	cfg := r.worker.Pool.Config().ConnConfig.Copy()
	cfg.User, cfg.Password = "neondb_owner", "owner"
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	defer conn.Close(ctx)
	exec := func(sql string) {
		r.t.Helper()
		if _, err := conn.Exec(ctx, sql); err != nil {
			r.t.Fatal(err)
		}
	}
	exec(`SET search_path = coreban`)
	exec(`CREATE OR REPLACE FUNCTION cut_short() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(20); RETURN NEW; END $$`)
	exec(fmt.Sprintf(`CREATE TRIGGER cut_short BEFORE INSERT OR UPDATE ON vault_attachments FOR EACH ROW
		WHEN (NEW.owner_id = '%s' AND NEW.hash <> '') EXECUTE FUNCTION cut_short()`, r.owner))
	defer exec(`DROP TRIGGER cut_short ON vault_attachments`)
	pass, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- r.worker.Pass(pass) }()
	for end := time.Now().Add(10 * time.Second); !reached() && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err == nil {
		r.t.Fatal("the pass wasn't cut short")
	}
}

// A page's file linking an image, in a pass that attached it and was then
// cut short, has it once after the next pass (coregateway#283, H7).
func TestAnImageAttachedByAPassCutShortIsAttachedOnce(t *testing.T) {
	r := newRig(t)
	n := r.page("# Plan")
	r.pass()
	r.write("attachments/plan.png", string(pngBytes(t)))
	r.write("Plan.md", strings.Replace(r.read("Plan.md"), "# Plan", "# Plan\n![](attachments/plan.png)", 1))
	r.cutShort(func() bool { return len(r.note(n.ID).Attachments) == 1 })
	// The page's own record wasn't written either.
	if _, err := r.worker.Pool.Exec(context.Background(), `UPDATE vault_pages SET hash = '' WHERE note_id = $1`, n.ID); err != nil {
		t.Fatal(err)
	}
	r.again()
	r.pass()
	r.pass()
	if a := r.note(n.ID).Attachments; len(a) != 1 {
		t.Fatalf("after the next pass: %d attachments, want 1", len(a))
	}
	if r.exists("attachments/plan 2.png") {
		t.Fatal("the image was written to the vault a second time")
	}
}

// The other way: a file written by a pass cut short before recording it.
func TestAnAttachmentWrittenByAPassCutShortIsWrittenOnce(t *testing.T) {
	r := newRig(t)
	n := r.page("# Plan")
	r.attachAsTheWeb(n.ID, map[string]any{"kind": "image", "content_type": "image/webp", "name": "plan.webp"}, pngBytes(t))
	r.cutShort(func() bool { return r.exists("attachments/plan.webp") })
	if !r.exists("attachments/plan.webp") {
		t.Fatal("the pass cut short didn't write the file")
	}
	r.again()
	r.pass()
	if r.exists("attachments/plan 2.webp") {
		t.Fatal("the file was written again under another name")
	}
	if got := r.read("Plan.md"); !strings.Contains(got, "attachments/plan.webp") {
		t.Fatalf("the page doesn't link its attachment:\n%s", got)
	}
}

func TestTemporaryFilesAKilledWorkerLeftAreRemoved(t *testing.T) {
	r := newRig(t)
	old := time.Now().Add(-25 * time.Hour)
	for name, at := range map[string]time.Time{
		".core-0123456789abcdef.tmp": old, "attachments/.core-0123456789abcdef.tmp": old,
		".core-fedcba9876543210.tmp": time.Now(), ".core-mine.tmp": old, "notes.tmp": old,
	} {
		r.write(name, "x")
		if err := os.Chtimes(filepath.Join(r.dir, name), at, at); err != nil {
			t.Fatal(err)
		}
	}
	r.pass()
	for name, want := range map[string]bool{
		".core-0123456789abcdef.tmp": false, "attachments/.core-0123456789abcdef.tmp": false,
		".core-fedcba9876543210.tmp": true, ".core-mine.tmp": true, "notes.tmp": true,
	} {
		if r.exists(name) != want {
			t.Errorf("%s exists = %v, want %v", name, !want, want)
		}
	}
}

// silentBucket is a bucket that takes connections and never answers.
func silentBucket(t *testing.T) *attachment.Bucket {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { c.Close() })
		}
	}()
	b, err := attachment.NewBucket(attachment.BucketConfig{Endpoint: "http://" + l.Addr().String(), Bucket: "silent",
		AccessKeyID: "k", SecretKey: "s", Region: "r"})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// coregateway#249.
func TestAnUnreachableBucketHoldsUpNeitherThePagesNorTheHeartbeat(t *testing.T) {
	r := newRig(t)
	n := r.page("# Trip")
	r.attachAsTheWeb(n.ID, map[string]any{"kind": "image", "content_type": "image/webp", "name": "a.webp"}, pngBytes(t))
	bucket := r.worker.Bucket
	r.worker.Bucket, r.worker.BucketWait = silentBucket(t), 100*time.Millisecond
	start := time.Now()
	r.pass()
	r.page("# Another")
	r.pass()
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("two passes took %v", d)
	}
	if !r.exists("Trip.md") || !r.exists("Another.md") {
		t.Fatal("the pages weren't mirrored")
	}
	if s := r.status(); s.LastError == nil || !strings.Contains(*s.LastError, "can't be reached") {
		t.Fatalf("status = %+v", s)
	}
	// A file added to the vault meanwhile waits for the bucket too.
	r.write("attachments/b.png", string(pngBytes(t)))
	r.write("Another.md", strings.Replace(r.read("Another.md"), "# Another", "# Another\n![](attachments/b.png)", 1))
	r.pass()

	r.again()
	r.worker.Bucket = bucket
	r.pass()
	r.pass()
	if !r.exists("attachments/a.webp") || !strings.Contains(r.read("Trip.md"), "attachments/a.webp") {
		t.Fatal("the attachment wasn't written once the bucket was back")
	}
	if s := r.status(); s.LastError != nil {
		t.Fatalf("still says %q", *s.LastError)
	}
	var b int
	if err := r.worker.Pool.QueryRow(context.Background(),
		`SELECT count(*) FROM vault_attachments WHERE owner_id = $1 AND path = 'attachments/b.png'`, r.owner).Scan(&b); err != nil || b != 1 {
		t.Fatalf("the vault's file was attached %d times (%v), want 1", b, err)
	}
}

func TestTheWorkerIsSeenDuringALongPass(t *testing.T) {
	r := newRig(t)
	n := r.page("# Trip")
	r.attachAsTheWeb(n.ID, map[string]any{"kind": "image", "content_type": "image/webp", "name": "a.webp"}, pngBytes(t))
	r.worker.Bucket, r.worker.BucketWait, r.worker.SeenEvery = silentBucket(t), time.Minute, 20*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = r.worker.Run(ctx) }()
	defer func() { cancel(); <-done }()
	seen := func() (at time.Time) {
		if err := r.worker.Pool.QueryRow(ctx, `SELECT COALESCE(worker_seen_at, 'epoch') FROM vault`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	time.Sleep(500 * time.Millisecond) // well into the first pass, which the bucket holds
	first := seen()
	time.Sleep(200 * time.Millisecond)
	if !seen().After(first) {
		t.Fatal("the worker wasn't seen while its pass waited for the bucket")
	}
}
