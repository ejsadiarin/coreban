package vault

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // DecodeConfig reads a GIF's size
	_ "image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ejsadiarin/coreban/internal/attachment"
	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/note"
)

// Folders at the top of the vault with a meaning of their own.
const (
	// AttachmentsDir is where the worker writes attachments. Markdown
	// files in it aren't pages.
	AttachmentsDir = "attachments"
	// ArchiveDir holds archived pages: a page archived in Core moves its
	// file here, a file moved here archives its page, and one moved out
	// restores it. Edits to a file here wait until it moves out.
	ArchiveDir = "archive"
)

// DefaultEvery is how often the worker syncs the vault: a pass reads only
// files that changed and the pages' change stamps, so a quiet vault costs
// a directory walk and a few small queries.
const DefaultEvery = 5 * time.Second

// Limits on what the vault may upload, since anything that can write to
// the folder (every device Syncthing shares it with) can add files, and an
// admin has no attachment quota.
const (
	// MaxUploadPerPass is the most attachment bytes one pass uploads from
	// the vault; the rest wait for the next pass.
	MaxUploadPerPass = 256 << 20
	// MaxVaultStorage is the most attachment bytes the holder may store
	// (from anywhere) before the vault stops uploading more.
	MaxVaultStorage = 10 << 30
)

// Worker keeps the vault: every Every it reads what changed in the folder
// into Core, then writes what changed in Core to the folder. Only one runs
// at a time, whatever the replicas (a Postgres advisory lock).
type Worker struct {
	Pool        *pgxpool.Pool
	Notes       *note.Store
	Attachments *attachment.Store
	// Bucket holds attachment files; nil leaves attachments out.
	Bucket *attachment.Bucket
	// Dir is the vault folder. Every file operation stays inside it
	// (os.Root): a link in the folder can't lead the worker out.
	Dir   string
	Every time.Duration
	Now   func() time.Time
	// UploadPerPass and StorageLimit are MaxUploadPerPass and
	// MaxVaultStorage unless set (tests set them small).
	UploadPerPass, StorageLimit int64
	// SeenEvery is how often a worker holding the lock says it is there,
	// however long its pass takes; BucketWait how long the bucket may take
	// to answer before the pass goes on without attachments. A minute and
	// ten seconds unless set (tests set them small).
	SeenEvery, BucketWait time.Duration

	owner    uuid.UUID
	cache    map[string]seen
	lastSeen time.Time
	// noBucketUntil is when to try the bucket again after it didn't answer.
	noBucketUntil time.Time
	// tidied is whether the files a killed worker left were removed.
	tidied bool
}

// bucketRest is how long passes leave attachments alone after the bucket
// didn't answer, so pages aren't held up by asking it every pass.
const bucketRest = time.Minute

// seen is what a pass last found in a file: its size and time, and its
// hash, so a file nobody touched isn't read again.
type seen struct {
	size  int64
	mtime time.Time
	hash  string
}

// maxPageFile is the largest page file the worker reads: a page's 100,000
// characters, at up to four bytes each, and room for front matter.
const maxPageFile = 512 << 10

// lockKey names the advisory lock the one running worker holds.
const lockKey = "coreban.vault-worker"

// lockCheck is how often a running worker makes sure it still holds the
// lock; a pass stops as soon as it doesn't.
const lockCheck = 5 * time.Second

// Run keeps the vault until ctx ends.
func (w *Worker) Run(ctx context.Context) error {
	if w.Every <= 0 {
		w.Every = DefaultEvery
	}
	if w.Now == nil {
		w.Now = time.Now
	}
	for ctx.Err() == nil {
		if err := w.hold(ctx); err != nil && ctx.Err() == nil {
			slog.Error("vault: lost the worker lock", "error", err)
		}
		sleep(ctx, 30*time.Second)
	}
	return ctx.Err()
}

// hold takes the worker lock, if no other worker has it, and keeps the
// vault for as long as its connection lives. The lock is the connection's:
// if the connection goes, so does the lock, and the pass under way stops.
func (w *Worker) hold(ctx context.Context) error {
	conn, err := w.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	var locked bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended($1, 0))", lockKey).Scan(&locked); err != nil {
		return err
	}
	if !locked {
		slog.Info("vault: another worker keeps the vault; waiting")
		return nil
	}
	held, stop := context.WithCancel(ctx)
	var lost error
	var wg sync.WaitGroup
	wg.Go(func() {
		t := time.NewTicker(lockCheck)
		defer t.Stop()
		for {
			select {
			case <-held.Done():
				return
			case <-t.C:
				if err := conn.Ping(held); err != nil && held.Err() == nil {
					lost = err
					stop()
					return
				}
			}
		}
	})
	// On its own timer, not once per pass: a pass can take many minutes, and
	// Settings would say the worker had stopped (coregateway#249).
	wg.Go(func() {
		every := w.SeenEvery
		if every <= 0 {
			every = time.Minute
		}
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-held.Done():
				return
			case <-t.C:
				if err := dbgen.New(w.Pool).MarkVaultSeen(held); err != nil && held.Err() == nil {
					slog.Warn("vault: couldn't mark the worker as seen", "error", err)
				}
			}
		}
	})
	defer func() {
		stop()
		wg.Wait()
		if lost != nil {
			// Never hand a connection whose session may be broken back.
			_ = conn.Conn().Close(context.WithoutCancel(ctx))
			return
		}
		_, _ = conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock(hashtextextended($1, 0))", lockKey)
	}()
	slog.Info("vault: keeping the vault", "dir", w.Dir, "every", w.Every)
	t := time.NewTicker(w.Every)
	defer t.Stop()
	for {
		if err := w.Pass(held); err != nil && held.Err() == nil {
			slog.Error("vault: pass failed", "error", err)
		}
		select {
		case <-held.Done():
			return lost
		case <-t.C:
		}
	}
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// Pass syncs the vault once: what changed on disk goes into Core first,
// then what changed in Core goes to disk. A problem with one file doesn't
// stop the rest; the pass records them for Settings to show. Passes are
// idempotent: one over an unchanged vault changes nothing, and one cut
// short is finished by the next.
func (w *Worker) Pass(ctx context.Context) error {
	if w.Now == nil {
		w.Now = time.Now
	}
	if w.UploadPerPass <= 0 {
		w.UploadPerPass = MaxUploadPerPass
	}
	if w.StorageLimit <= 0 {
		w.StorageLimit = MaxVaultStorage
	}
	q := dbgen.New(w.Pool)
	if w.Now().Sub(w.lastSeen) >= time.Minute {
		if err := q.MarkVaultSeen(ctx); err != nil {
			return err
		}
		w.lastSeen = w.Now()
	}
	v, err := q.GetVault(ctx)
	if err != nil {
		return err
	}
	if !v.OwnerID.Valid {
		w.owner, w.cache = uuid.Nil, nil
		return nil
	}
	owner := uuid.UUID(v.OwnerID.Bytes)
	if owner != w.owner || w.cache == nil {
		w.owner, w.cache = owner, map[string]seen{}
	}
	p := &pass{w: w, q: q, owner: owner, usage: -1}
	err = p.run(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		p.problem("%v", err)
	}
	var last pgtype.Text
	if len(p.problems) > 0 {
		msg := strings.Join(p.problems[:min(len(p.problems), 5)], "\n")
		if n := len(p.problems) - 5; n > 0 {
			msg += fmt.Sprintf("\n…and %d more", n)
		}
		last = pgtype.Text{String: msg, Valid: true}
	}
	if last.Valid == v.LastError.Valid && last.String == v.LastError.String {
		return err
	}
	return errors.Join(err, q.RecordVaultError(ctx, dbgen.RecordVaultErrorParams{LastError: last, OwnerID: owner}))
}

// pass is one sync of the vault for its owner.
type pass struct {
	w        *Worker
	q        *dbgen.Queries
	owner    uuid.UUID
	root     *os.Root
	problems []string

	// files is every regular file on disk, by its path in the vault (with
	// forward slashes), kept current as the pass writes and removes;
	// byName the paths of each file name.
	files  map[string]fs.FileInfo
	byName map[string][]string
	// taken is every path in use, lower-cased, so a new name never
	// collides even on a disk that ignores case.
	taken map[string]bool
	// The attachments the vault keeps, by path and by attachment.
	attachmentAt map[string]dbgen.VaultAttachment
	attachmentOf map[uuid.UUID]dbgen.VaultAttachment
	// attached is the attachments of the pages outbound looks at, by page.
	attached map[uuid.UUID][]dbgen.Attachment
	// uploaded is how many bytes this pass uploaded from the vault; usage
	// the owner's attachment bytes before it (-1: not read yet).
	uploaded int64
	usage    int64
	// bucketOK is whether the bucket answered in this pass; bucketDown
	// whether the pass already said that it didn't.
	bucketOK, bucketDown bool
}

// storage is whether the bucket answers, asked once a pass. When it
// doesn't, attachments wait for a later pass and the pages carry on.
func (p *pass) storage(ctx context.Context) bool {
	if p.bucketOK {
		return true
	}
	if !p.bucketDown && !p.w.Now().Before(p.w.noBucketUntil) {
		wait := p.w.BucketWait
		if wait <= 0 {
			wait = 10 * time.Second
		}
		c, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		err := p.w.Bucket.Reachable(c)
		if err == nil {
			p.bucketOK = true
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		slog.Warn("vault: the attachment storage doesn't answer", "error", err)
		p.w.noBucketUntil = p.w.Now().Add(bucketRest)
	}
	p.noBucket()
	return false
}

// noBucket records, once a pass, that attachments wait for the bucket.
func (p *pass) noBucket() {
	p.bucketOK = false
	if !p.bucketDown {
		p.bucketDown = true
		p.problems = append(p.problems, "the attachment storage can't be reached, so attachments wait; pages still sync")
	}
}

// transferred takes the error of a file going to or from the bucket: one
// that is the connection's leaves the other attachments for a later pass.
func (p *pass) transferred(ctx context.Context, err error) {
	if err != nil && ctx.Err() == nil && attachment.Unreachable(err) {
		p.w.noBucketUntil = p.w.Now().Add(bucketRest)
		p.noBucket()
	}
}

// transferTime is how long a file of size bytes may take to or from the
// bucket: a minute, and the time it takes at 64 KB a second.
func transferTime(size int64) time.Duration {
	return time.Minute + time.Duration(size/(64<<10))*time.Second
}

// tmpFile matches the files writeFrom writes before it renames them.
var tmpFile = regexp.MustCompile(`^\.core-[0-9a-f]{16}\.tmp$`)

// tidy removes the temporary files a killed worker left, once they are a
// day old. Syncthing syncs them and the backups keep them otherwise.
func (p *pass) tidy() error {
	return fs.WalkDir(p.root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if rel != "." && skipped(d.Name(), true) {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !tmpFile.MatchString(d.Name()) {
			return nil
		}
		if info, err := d.Info(); err != nil || p.w.Now().Sub(info.ModTime()) < 24*time.Hour {
			return nil
		}
		return p.root.Remove(rel)
	})
}

func (p *pass) problem(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	slog.Warn("vault: " + msg)
	p.problems = append(p.problems, msg)
}

func (p *pass) run(ctx context.Context) error {
	root, err := os.OpenRoot(p.w.Dir)
	if err != nil {
		return fmt.Errorf("the vault folder %s isn't there", p.w.Dir)
	}
	defer root.Close()
	p.root = root
	if !p.w.tidied {
		p.w.tidied = true
		if err := p.tidy(); err != nil {
			slog.Warn("vault: removing old temporary files", "error", err)
		}
	}
	if err := p.scan(); err != nil {
		return err
	}
	atts, err := p.q.ListVaultAttachments(ctx, p.owner)
	if err != nil {
		return err
	}
	p.attachmentAt, p.attachmentOf = map[string]dbgen.VaultAttachment{}, map[uuid.UUID]dbgen.VaultAttachment{}
	for _, a := range atts {
		p.attachmentAt[a.Path], p.attachmentOf[a.AttachmentID] = a, a
		p.taken[strings.ToLower(a.Path)] = true
	}
	if err := p.inbound(ctx); err != nil {
		return err
	}
	return p.outbound(ctx)
}

// skipped is whether the walk leaves a file or folder out: hidden ones
// (.obsidian, .stversions, .trash, Syncthing's and the worker's temporary
// files), editors' backups, and Syncthing's conflict copies of anything
// but a page's file (syncConflict).
func skipped(name string, dir bool) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "~") || strings.HasSuffix(name, "~") ||
		strings.HasSuffix(name, ".tmp") ||
		strings.Contains(name, ".sync-conflict-") && (dir || !strings.EqualFold(path.Ext(name), ".md"))
}

// syncConflict is whether a path is a conflict copy Syncthing made of a
// page's file: it becomes a conflict copy of the page (coreban#61).
func syncConflict(rel string) bool {
	return strings.Contains(path.Base(rel), ".sync-conflict-") && strings.EqualFold(path.Ext(rel), ".md") &&
		!strings.HasPrefix(rel, AttachmentsDir+"/")
}

// scan lists the vault's regular files. Links are never followed.
func (p *pass) scan() error {
	p.files, p.byName, p.taken = map[string]fs.FileInfo{}, map[string][]string{}, map[string]bool{}
	return fs.WalkDir(p.root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if skipped(d.Name(), d.IsDir()) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		p.files[rel] = info
		p.byName[path.Base(rel)] = append(p.byName[path.Base(rel)], rel)
		p.taken[strings.ToLower(rel)] = true
		return nil
	})
}

// isPage is whether a path in the vault is a page's file: Markdown, and
// not among the attachments.
func isPage(rel string) bool {
	return strings.EqualFold(path.Ext(rel), ".md") && !strings.HasPrefix(rel, AttachmentsDir+"/") && !syncConflict(rel)
}

// inArchive is whether a path is in the archive folder.
func inArchive(rel string) bool { return strings.HasPrefix(rel, ArchiveDir+"/") }

func hashOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// read reads a page file the scan found, and remembers what it saw.
func (p *pass) read(rel string) ([]byte, string, error) {
	info := p.files[rel]
	if info.Size() > maxPageFile {
		return nil, "", fmt.Errorf("%s is larger than a page can be", rel)
	}
	f, err := p.root.Open(rel)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxPageFile+1))
	if err != nil {
		return nil, "", err
	}
	if len(b) > maxPageFile {
		return nil, "", fmt.Errorf("%s is larger than a page can be", rel)
	}
	h := hashOf(b)
	p.w.cache[rel] = seen{size: info.Size(), mtime: info.ModTime(), hash: h}
	return b, h, nil
}

// asSeen is whether a file is the same size and time as the pass that
// last read it found.
func (p *pass) asSeen(rel string) bool {
	info := p.files[rel]
	s, ok := p.w.cache[rel]
	return ok && s.size == info.Size() && s.mtime.Equal(info.ModTime())
}

// unchanged is whether a file is as a pass last saw it, hashing to hash.
func (p *pass) unchanged(rel, hash string) bool {
	return p.asSeen(rel) && p.w.cache[rel].hash == hash
}

// editedAt is when a file was last changed, no later than now: the edit
// time its change applies by (ADR-0007).
func (p *pass) editedAt(rel string) time.Time {
	t := p.files[rel].ModTime()
	if now := p.w.Now(); t.After(now) {
		return now
	}
	return t
}

// inbound reads into Core what changed in the vault: an edited file
// edits its page, a new one becomes a page, a moved one keeps its page
// (archived in the archive folder, restored out of it), and a page whose
// file is gone is archived.
func (p *pass) inbound(ctx context.Context) error {
	rows, err := p.q.ListVaultPages(ctx, p.owner)
	if err != nil {
		return err
	}
	byPath := map[string]dbgen.VaultPage{}
	byNote := map[uuid.UUID]dbgen.VaultPage{}
	for _, r := range rows {
		byPath[r.Path], byNote[r.NoteID] = r, r
		p.taken[strings.ToLower(r.Path)] = true
	}
	found := map[uuid.UUID]bool{}
	var pages, conflicts []string
	for rel := range p.files {
		switch {
		case isPage(rel):
			pages = append(pages, rel)
		case syncConflict(rel):
			conflicts = append(conflicts, rel)
		}
	}
	slices.Sort(pages)
	slices.Sort(conflicts)
	for _, rel := range conflicts {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		p.keepSyncConflict(ctx, rel)
	}
	for _, rel := range pages {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if row, ok := byPath[rel]; ok {
			found[row.NoteID] = true
			// An archived page's edits wait until its file moves out.
			if p.unchanged(rel, row.Hash) || inArchive(rel) && p.asSeen(rel) {
				continue
			}
			b, h, err := p.read(rel)
			if err != nil {
				p.problem("%v", err)
				continue
			}
			switch {
			case h == row.Hash || inArchive(rel):
			case p.older(row, rel):
				p.keepStale(ctx, row, rel, b, h)
			default:
				p.edit(ctx, row, rel, b, h, p.editedAt(rel))
			}
			continue
		}
		if p.asSeen(rel) {
			// A file this pass already left alone, as it was then.
			continue
		}
		b, h, err := p.read(rel)
		if err != nil {
			p.problem("%v", err)
			continue
		}
		doc := parse(b)
		if doc.id != uuid.Nil {
			if row, ok := byNote[doc.id]; ok {
				if _, there := p.files[row.Path]; there && row.Path != rel {
					// A copy of a page's file: a page of its own.
					doc.id = uuid.Nil
					p.create(ctx, rel, doc)
					continue
				}
				// Moved or renamed in the vault: the page follows, archived
				// or restored if it crossed the archive folder's edge.
				found[row.NoteID] = true
				old := row.Path
				row.Path = rel
				if err := p.save(ctx, row); err != nil {
					return err
				}
				delete(byPath, old)
				byPath[rel] = row
				if h != row.Hash || inArchive(old) != inArchive(rel) {
					p.edit(ctx, row, rel, b, h, p.w.Now())
				}
				continue
			}
			holder, err := p.q.NoteOwner(ctx, doc.id)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				// Its page is gone for good: the file starts a new one.
				doc.id = uuid.Nil
			case err != nil:
				return err
			case holder != p.owner:
				p.problem("%s names another account's page; left alone", rel)
				continue
			default:
				// One of the owner's pages the vault didn't hold: a file
				// brought back, or kept from before the vault was turned off.
				found[doc.id] = true
				p.edit(ctx, dbgen.VaultPage{NoteID: doc.id, OwnerID: p.owner, Path: rel}, rel, b, h, p.w.Now())
				continue
			}
		}
		if strings.EqualFold(rel, "README.md") {
			// The vault's own readme, unless it was a page already.
			continue
		}
		p.create(ctx, rel, doc)
	}
	var missing []dbgen.VaultPage
	var kept, lost int
	for _, r := range rows {
		_, there := p.files[r.Path]
		if !inArchive(r.Path) {
			kept++
		}
		if !found[r.NoteID] && !there {
			if _, saw := p.w.cache[r.Path]; !saw && !inArchive(r.Path) {
				// This process never saw the file, so it can't tell a file
				// deleted from one a stale or partial folder never had
				// (coreban#66): outbound writes it again rather than
				// archiving its page. One deleted while no worker ran comes
				// back once; delete it again, or archive the page in Core.
				continue
			}
			missing = append(missing, r)
			if !inArchive(r.Path) {
				lost++
			}
		}
	}
	// A folder that lost most of its files at once was more likely
	// unmounted or wiped than tidied: write them again instead.
	if lost > 3 && lost*2 > kept {
		p.problem("%d of %d pages' files went missing from the vault at once; they were written again, not archived", lost, kept)
		return nil
	}
	for _, r := range missing {
		if !inArchive(r.Path) {
			yes := true
			_, err := p.w.Notes.Edit(ctx, p.owner, r.NoteID, note.Edit{Archived: &yes, EditedAt: p.w.Now()})
			if err != nil && !errors.Is(err, note.ErrNotFound) {
				p.problem("archiving the page of %s, whose file is gone: %v", r.Path, err)
				continue
			}
			slog.Info("vault: archived a page whose file is gone", "path", r.Path)
		}
		// An archived page's file deleted from the archive folder: the page
		// stays archived in Core, and the vault stops keeping it.
		if err := p.q.DeleteVaultPage(ctx, dbgen.DeleteVaultPageParams{NoteID: r.NoteID, OwnerID: p.owner}); err != nil {
			return err
		}
	}
	return nil
}

// save records what the vault holds for a page. The file's time, if it is
// later than the one recorded, becomes the time a change must come after
// to be read as an edit (older).
func (p *pass) save(ctx context.Context, row dbgen.VaultPage) error {
	row.OwnerID = p.owner
	if info, ok := p.files[row.Path]; ok && (!row.FileMtime.Valid || info.ModTime().After(row.FileMtime.Time)) {
		row.FileMtime = ts(info.ModTime())
	}
	return p.q.SaveVaultPage(ctx, dbgen.SaveVaultPageParams(row))
}

// older is whether a page's file, found changed, is older than the file
// the worker last wrote or read there: a copy from before Core's last
// write (a worker started on a folder that is out of date, coreban#66),
// not an edit. Syncthing keeps a file's time, so an edit made on another
// device after the worker's write is newer and passes.
func (p *pass) older(row dbgen.VaultPage, rel string) bool {
	return row.FileMtime.Valid && p.files[rel].ModTime().Before(row.FileMtime.Time)
}

// keepStale handles a page's file that changed but is older than what the
// worker last saw there. Its text could be an old version (which would
// revert the page, since the merge base is Core's current text) or an
// edit from a device whose clock is behind, so it is neither applied nor
// lost: it becomes a conflict copy of the page, and outbound writes the
// page's text back over the file.
func (p *pass) keepStale(ctx context.Context, row dbgen.VaultPage, rel string, b []byte, h string) {
	if text, err := note.CleanPageText(parse(b).text); err == nil {
		n, err := p.w.Notes.Get(ctx, p.owner, row.NoteID)
		switch {
		case errors.Is(err, note.ErrNotFound):
			// Gone from Core: outbound removes the file's row.
		case err != nil:
			p.problem("%s: %v", rel, err)
			return
		case n.Text != text:
			id := uuid.NewSHA1(conflictCopies, []byte(rel+"\x00"+h))
			if err := p.w.Notes.KeepConflict(ctx, p.owner, row.NoteID, id, text, p.editedAt(rel)); err != nil {
				p.problem("%s: %v", rel, err)
				return
			}
			p.problem("%s was older than the file Core last wrote there, so it was kept as a conflict copy and the page's text written back", rel)
		}
	}
	// A stamp that matches no page has outbound write the page again.
	row.NoteUpdatedAt = ts(time.Unix(0, 0))
	if err := p.save(ctx, row); err != nil {
		p.problem("%s: %v", rel, err)
	}
}

// edit applies a file to its page. Where the file is decides whether the
// page is archived (in the archive folder) or not, as of at: now for a
// move, the file's time for an edit. Then, out of the archive, the file's
// text, as of the file's time, so a later edit in Core wins and is
// written back.
func (p *pass) edit(ctx context.Context, row dbgen.VaultPage, rel string, b []byte, h string, at time.Time) {
	doc := parse(b)
	n, err := p.w.Notes.Get(ctx, p.owner, row.NoteID)
	if errors.Is(err, note.ErrNotFound) {
		doc.id = uuid.Nil
		p.create(ctx, rel, doc)
		return
	}
	if err != nil {
		p.problem("%s: %v", rel, err)
		return
	}
	archived := inArchive(rel)
	if n.PageMadeAt == nil || (n.ArchivedAt != nil) != archived {
		e := note.Edit{EditedAt: at}
		if n.PageMadeAt == nil {
			yes := true
			e.Page = &yes
		}
		if (n.ArchivedAt != nil) != archived {
			e.Archived = &archived
		}
		if n, err = p.w.Notes.Edit(ctx, p.owner, row.NoteID, e); err != nil {
			p.problem("%s: %v", rel, err)
			return
		}
	}
	if row.NamedFor == "" {
		row.NamedFor = title(n.Text)
	}
	row.Hash = h
	if archived {
		row.NoteUpdatedAt = ts(n.UpdatedAt)
		if err := p.save(ctx, row); err != nil {
			p.problem("%s: %v", rel, err)
		}
		return
	}
	text, err := note.CleanPageText(doc.text)
	if err != nil {
		p.problem("%s: %v", rel, err)
		return
	}
	front, err := note.CleanFront(strings.Join(doc.extra, "\n"))
	if err != nil {
		p.problem("%s: %v", rel, err)
		return
	}
	e := note.Edit{EditedAt: p.editedAt(rel), Admin: true}
	if n.Text != text {
		// The text the file was last in step with: an edit made over a
		// newer one in Core is merged with it, or kept as a conflict copy
		// (coreban#61).
		e.Text = &text
		if row.Base.Valid {
			e.Base = &row.Base.String
		}
	}
	// Front matter counts as edited in the file only where it isn't what
	// the file was last in step with. A file from before Core kept it
	// (coreban#78) gives its own to a page that has none.
	if n.Front != front && (row.BaseFront.Valid && row.BaseFront.String != front || !row.BaseFront.Valid && n.Front == "") {
		e.Front = &front
	}
	if e.Text != nil || e.Front != nil {
		edited, err := p.w.Notes.Edit(ctx, p.owner, row.NoteID, e)
		switch {
		case errors.Is(err, note.ErrArchived):
			// Archived in Core after the file last changed: Core's archive
			// wins, and outbound moves the file to the archive folder.
		case err != nil:
			p.problem("%s: %v", rel, err)
			return
		default:
			n = edited
		}
	}
	if n.ArchivedAt == nil && n.Text == text && n.Front == front {
		row.NoteUpdatedAt = ts(n.UpdatedAt)
		row.Base = pgtype.Text{String: text, Valid: true}
		row.BaseFront = pgtype.Text{String: front, Valid: true}
		at, done := p.attach(ctx, row.NoteID, rel, text)
		if at != nil {
			row.NoteUpdatedAt = ts(*at)
		}
		if !done {
			// Files still to attach: read the file again next pass.
			row.Hash = ""
		}
	}
	// Otherwise Core is newer: the old stamp has outbound write it back.
	if err := p.save(ctx, row); err != nil {
		p.problem("%s: %v", rel, err)
	}
}

// create makes a new file a page. The page's id goes into the file before
// the page is made, so a pass cut short between the two never makes the
// same file a page twice: the next finds the id and the page, or no page
// and starts again.
func (p *pass) create(ctx context.Context, rel string, doc document) {
	text, err := note.CleanPageText(doc.text)
	if err != nil {
		// An empty new file: it becomes a page once it has text.
		return
	}
	id := uuid.New()
	b := render(id, p.w.Now(), text, doc.extra, nil)
	if err := p.write(rel, b); err != nil {
		p.problem("%s: %v", rel, err)
		return
	}
	n, err := p.w.Notes.PostPage(ctx, p.owner, id, text)
	if err != nil {
		p.problem("%s: %v", rel, err)
		return
	}
	front, err := note.CleanFront(strings.Join(doc.extra, "\n"))
	if err != nil {
		p.problem("%s: %v", rel, err)
	} else if front != "" {
		if with, err := p.w.Notes.Edit(ctx, p.owner, n.ID, note.Edit{Front: &front, EditedAt: p.w.Now()}); err != nil {
			p.problem("%s: %v", rel, err)
		} else {
			n = with
		}
	}
	row := dbgen.VaultPage{
		NoteID: n.ID, Path: rel, NamedFor: title(n.Text), NoteUpdatedAt: ts(n.UpdatedAt), Hash: hashOf(b),
		Base: pgtype.Text{String: n.Text, Valid: true}, BaseFront: pgtype.Text{String: n.Front, Valid: n.Front == front},
	}
	if inArchive(rel) {
		// A new file dropped into the archive folder: an archived page.
		yes := true
		if n, err = p.w.Notes.Edit(ctx, p.owner, n.ID, note.Edit{Archived: &yes, EditedAt: p.w.Now()}); err != nil {
			p.problem("%s: %v", rel, err)
			return
		}
		row.NoteUpdatedAt = ts(n.UpdatedAt)
	} else {
		at, done := p.attach(ctx, n.ID, rel, text)
		if at != nil {
			row.NoteUpdatedAt = ts(*at)
		}
		if !done {
			row.Hash = ""
		}
	}
	if err := p.save(ctx, row); err != nil {
		p.problem("%s: %v", rel, err)
	}
	slog.Info("vault: a new file became a page", "path", rel)
}

// conflictCopies names the conflict copy a Syncthing conflict file
// becomes by the file's path and bytes, so a pass cut short before the file
// is removed doesn't make it twice.
var conflictCopies = uuid.MustParse("6f1d3c2a-6a43-4f6e-9a55-0d6c1b0e6a61")

// keepSyncConflict makes a conflict copy Syncthing made of a page's file
// (Title.sync-conflict-<date>-<device>.md) a conflict copy of the page in
// Core, which outbound writes as a page of its own, then removes the
// Syncthing file. One that holds the page's text, or nothing, is removed.
func (p *pass) keepSyncConflict(ctx context.Context, rel string) {
	b, h, err := p.read(rel)
	if err != nil {
		p.problem("%v", err)
		return
	}
	doc := parse(b)
	text, err := note.CleanPageText(doc.text)
	if err != nil {
		p.remove(rel, h)
		return
	}
	at := p.editedAt(rel)
	id := uuid.NewSHA1(conflictCopies, []byte(rel+"\x00"+h))
	of := doc.id
	if of != uuid.Nil {
		n, err := p.w.Notes.Get(ctx, p.owner, of)
		switch {
		case errors.Is(err, note.ErrNotFound):
			// Not a page of the holder's (gone, or another account's).
			of = uuid.Nil
		case err != nil:
			p.problem("%s: %v", rel, err)
			return
		case n.Text == text:
			p.remove(rel, h)
			return
		}
	}
	if of != uuid.Nil {
		err = p.w.Notes.KeepConflict(ctx, p.owner, of, id, text, at)
	} else {
		_, err = p.w.Notes.PostPage(ctx, p.owner, id, note.ConflictTitle(text, at))
	}
	if err != nil {
		p.problem("%s: %v", rel, err)
		return
	}
	p.remove(rel, h)
	slog.Info("vault: a Syncthing conflict file became a conflict copy", "path", rel)
}

// resolve finds the vault file a reference in the page at rel names, as
// Obsidian would: a Markdown link relative to the page (or the vault, with
// a leading slash), a wiki link by its path, or else by its name, looking
// in the attachments folder first.
func (p *pass) resolve(rel string, r reference) string {
	inVault := func(c string) string {
		c = path.Clean(c)
		if c == "." || c == ".." || strings.HasPrefix(c, "../") || strings.HasPrefix(c, "/") {
			return ""
		}
		if _, ok := p.files[c]; ok {
			return c
		}
		return ""
	}
	if !r.wiki {
		if t, ok := strings.CutPrefix(r.target, "/"); ok {
			return inVault(t)
		}
		return inVault(path.Join(path.Dir(rel), r.target))
	}
	if strings.Contains(r.target, "/") {
		if c := inVault(r.target); c != "" {
			return c
		}
		return inVault(path.Join(path.Dir(rel), r.target))
	}
	for _, c := range []string{AttachmentsDir + "/" + r.target, path.Join(path.Dir(rel), r.target)} {
		if c := inVault(c); c != "" {
			return c
		}
	}
	if found := p.byName[r.target]; len(found) > 0 {
		return slices.Min(found)
	}
	return ""
}

// attach makes each file the page's text links that the vault doesn't
// keep yet one of the page's attachments. It reports the page's new
// updated_at if it gave it any, and done false if some must wait: for the
// next pass (MaxUploadPerPass), or for room (MaxVaultStorage).
func (p *pass) attach(ctx context.Context, id uuid.UUID, rel, text string) (*time.Time, bool) {
	var uploads []uuid.UUID
	var kept []dbgen.SaveVaultAttachmentParams
	todo := map[string]bool{}
	done := true
	for _, r := range references(text) {
		file := p.resolve(rel, r)
		if file == "" || todo[file] || isPage(file) {
			continue
		}
		todo[file] = true
		if _, ok := p.attachmentAt[file]; ok {
			continue
		}
		kind, contentType, ok := kindOf(file)
		if !ok {
			continue
		}
		if p.w.Bucket == nil {
			p.problem("%s links %s, but attachments aren't set up on this server", rel, file)
			continue
		}
		name := path.Base(file)
		size := p.files[file].Size()
		// Checked by the file's size before a byte of it is read; only an
		// admin keeps a vault.
		req := attachment.Request{Kind: kind, ContentType: contentType, Size: size, Name: &name}
		if refusal := req.CheckKept(true); refusal != nil {
			p.problem("%s: attaching %s: %v", rel, file, refusal)
			continue
		}
		if p.uploaded+size > p.w.UploadPerPass {
			done = false
			continue
		}
		if p.usage < 0 {
			used, err := p.q.AttachmentUsage(ctx, p.owner)
			if err != nil {
				p.problem("%v", err)
				return nil, false
			}
			p.usage = used
		}
		if p.usage+p.uploaded+size > p.w.StorageLimit {
			p.problem("%s: %s wasn't attached: the vault stops uploading once your attachments reach %s", rel, file, sizeText(p.w.StorageLimit))
			done = false
			continue
		}
		if !p.storage(ctx) {
			done = false
			continue
		}
		a, h, attached, err := p.upload(ctx, id, file, req)
		if err != nil {
			p.problem("%s: attaching %s: %v", rel, file, err)
			p.transferred(ctx, err)
			done = false
			continue
		}
		if !attached {
			p.uploaded += size
			uploads = append(uploads, a)
		}
		kept = append(kept, dbgen.SaveVaultAttachmentParams{AttachmentID: a, OwnerID: p.owner, NoteID: id, Path: file, Hash: h})
	}
	if len(kept) == 0 {
		return nil, done
	}
	n, err := p.w.Notes.AddAttachments(ctx, p.owner, id, uploads)
	if err != nil {
		// The uploads stay reserved until the cleaner sweeps them.
		p.problem("%s: attaching its files: %v", rel, err)
		return nil, false
	}
	for _, k := range kept {
		if err := p.q.SaveVaultAttachment(ctx, k); err != nil {
			p.problem("%s: %v", rel, err)
			done = false
		}
		// Known to this pass either way, so outbound doesn't write it again.
		v := dbgen.VaultAttachment(k)
		p.attachmentAt[k.Path], p.attachmentOf[k.AttachmentID] = v, v
	}
	slog.Info("vault: attached files from the vault", "path", rel, "files", len(uploads))
	return &n.UpdatedAt, done
}

// vaultUploads names the ids of attachments that came from the vault.
var vaultUploads = uuid.MustParse("5b0c3f0e-7c55-4b0e-9a53-0f6f1d6f2a47")

// uploadID is the id a page's file is attached under: always the same for
// one page, path and content, so a pass cut short after attaching it finds
// it attached instead of attaching it twice. A file queued for deletion
// under that id would be deleted again once uploaded, so then it is new.
func (p *pass) uploadID(ctx context.Context, page uuid.UUID, file, hash string) (uuid.UUID, error) {
	id := uuid.NewSHA1(vaultUploads, []byte(page.String()+"\x00"+file+"\x00"+hash))
	queued, err := p.q.PartQueuedKeys(ctx, []string{attachment.Key(p.owner, id)})
	if err != nil {
		return uuid.Nil, err
	}
	if len(queued) > 0 {
		return uuid.New(), nil
	}
	return id, nil
}

// upload reserves an attachment for a file page links, under the file's
// name, and streams the file to the bucket: one may be 100 MB. r was
// checked by the file's size, and no more than that is read. attached is
// true, and nothing is uploaded, if the page has it already.
func (p *pass) upload(ctx context.Context, page uuid.UUID, file string, r attachment.Request) (id uuid.UUID, hash string, attached bool, err error) {
	fail := func(err error) (uuid.UUID, string, bool, error) { return uuid.Nil, "", false, err }
	hash, err = p.hashFile(file)
	if err != nil {
		return fail(err)
	}
	if id, err = p.uploadID(ctx, page, file, hash); err != nil {
		return fail(err)
	}
	f, err := p.root.Open(file)
	if err != nil {
		return fail(err)
	}
	defer f.Close()
	changed := errors.New("it changed while being read; trying again next pass")
	if info, err := f.Stat(); err != nil {
		return fail(err)
	} else if info.Size() != r.Size {
		return fail(changed)
	}
	if r.Kind == attachment.KindImage {
		if c, _, err := image.DecodeConfig(f); err == nil && c.Width > 0 && c.Height > 0 {
			wd, ht := int32(c.Width), int32(c.Height)
			r.Width, r.Height = &wd, &ht
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return fail(err)
		}
	}
	row, _, err := p.w.Attachments.Reserve(ctx, p.owner, id, r, 0)
	if err != nil {
		return fail(err)
	}
	if row.NoteID.Valid {
		return id, hash, true, nil
	}
	c, cancel := context.WithTimeout(ctx, transferTime(r.Size))
	defer cancel()
	h := sha256.New()
	if err := p.w.Bucket.Put(c, attachment.Key(p.owner, id), r.ContentType, io.TeeReader(io.LimitReader(f, r.Size), h), r.Size); err != nil {
		return fail(err)
	}
	if info, err := f.Stat(); err != nil || info.Size() != r.Size || hex.EncodeToString(h.Sum(nil)) != hash {
		return fail(changed)
	}
	return id, hash, false, nil
}

// outbound writes to the vault what changed in Core: each live page whose
// file is missing or older than the page (moved out of the archive folder
// if it was restored, renamed if its title changed), with its attachments.
// A page archived in Core moves its file into the archive folder; one
// deleted or made a plain note loses its file.
func (p *pass) outbound(ctx context.Context) error {
	stamps, err := p.q.ListVaultPageStamps(ctx, p.owner)
	if err != nil {
		return err
	}
	rows, err := p.q.ListVaultPages(ctx, p.owner)
	if err != nil {
		return err
	}
	byNote := map[uuid.UUID]dbgen.VaultPage{}
	for _, r := range rows {
		byNote[r.NoteID] = r
		p.taken[strings.ToLower(r.Path)] = true
	}
	live := map[uuid.UUID]bool{}
	stale := map[uuid.UUID]bool{}
	var ids, want []uuid.UUID
	for _, s := range stamps {
		live[s.ID] = true
		ids = append(ids, s.ID)
		row, has := byNote[s.ID]
		if has && row.NoteUpdatedAt.Time.Equal(s.UpdatedAt.Time) && !inArchive(row.Path) && p.exists(row.Path) {
			continue
		}
		stale[s.ID] = true
		want = append(want, s.ID)
	}
	var gone []dbgen.VaultPage
	for _, r := range rows {
		if !live[r.NoteID] {
			gone = append(gone, r)
			ids = append(ids, r.NoteID)
			want = append(want, r.NoteID)
		}
	}
	// Every page's attachments in one query, not one per page.
	atts, err := p.q.ListNoteAttachments(ctx, dbgen.ListNoteAttachmentsParams{OwnerID: p.owner, NoteIds: ids})
	if err != nil {
		return err
	}
	p.attached = map[uuid.UUID][]dbgen.Attachment{}
	for _, a := range atts {
		p.attached[a.NoteID.Bytes] = append(p.attached[a.NoteID.Bytes], a)
	}
	// A page that didn't change still gets back an attachment's file
	// deleted from the vault.
	for _, s := range stamps {
		if stale[s.ID] {
			continue
		}
		// One written only now (the bucket was away) has no link in the
		// page's file yet.
		if _, wrote := p.ensureAttachments(ctx, s.ID); wrote {
			stale[s.ID] = true
			want = append(want, s.ID)
		}
	}
	states := map[uuid.UUID]dbgen.VaultNoteStatesRow{}
	if len(want) > 0 {
		list, err := p.q.VaultNoteStates(ctx, dbgen.VaultNoteStatesParams{OwnerID: p.owner, Ids: want})
		if err != nil {
			return err
		}
		for _, s := range list {
			states[s.ID] = s
		}
	}
	for _, s := range stamps {
		if !stale[s.ID] {
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		st, ok := states[s.ID]
		if !ok {
			continue
		}
		row, has := byNote[s.ID]
		if err := p.writePage(ctx, st, row, has, false); err != nil {
			p.problem("writing the page %q: %v", title(st.Body.String), err)
		}
	}
	archived := map[uuid.UUID]bool{}
	for _, r := range gone {
		st, ok := states[r.NoteID]
		if ok && st.Archived && st.Page {
			archived[r.NoteID] = true
			if !inArchive(r.Path) {
				if err := p.writePage(ctx, st, r, true, true); err != nil {
					p.problem("moving the page %q to the archive: %v", title(st.Body.String), err)
				}
			}
			continue
		}
		p.removePage(ctx, r)
	}
	for _, a := range p.attachmentOf {
		if !live[a.NoteID] && !archived[a.NoteID] {
			// Without a hash the worker can't tell that the file is its own.
			if a.Hash != "" {
				p.remove(a.Path, a.Hash)
			}
			if err := p.q.DeleteVaultAttachment(ctx, dbgen.DeleteVaultAttachmentParams{AttachmentID: a.AttachmentID, OwnerID: p.owner}); err != nil {
				return err
			}
			delete(p.attachmentAt, a.Path)
			delete(p.attachmentOf, a.AttachmentID)
		}
	}
	return nil
}

// exists is whether the pass knows a file at rel: found by the scan, or
// written since.
func (p *pass) exists(rel string) bool {
	_, ok := p.files[rel]
	return ok
}

// unique is a free path in dir for name+ext: name itself, or name with a
// number after it. self is a path the caller already holds, free to keep.
func (p *pass) unique(dir, name, ext, self string) string {
	for i := 1; ; i++ {
		n := name
		if i > 1 {
			n = fmt.Sprintf("%s %d", name, i)
		}
		c := path.Join(dir, n+ext)
		if strings.EqualFold(c, self) || !p.taken[strings.ToLower(c)] {
			p.taken[strings.ToLower(c)] = true
			return c
		}
	}
}

// writePage writes one page's file, its attachments first: archived into
// the archive folder, or else where it is, renamed if its title changed,
// or at the top of the vault if it is new or was just restored. An
// existing file is renamed before it is rewritten, so a pass cut short
// leaves the file where the next pass finds it as moved.
func (p *pass) writePage(ctx context.Context, st dbgen.VaultNoteStatesRow, row dbgen.VaultPage, has, archived bool) error {
	t := title(st.Body.String)
	rel := row.Path
	switch {
	case archived:
		rel = p.unique(ArchiveDir, FileName(t), ".md", "")
	case !has, inArchive(row.Path):
		rel = p.unique("", FileName(t), ".md", "")
	case row.NamedFor != t:
		dir := path.Dir(row.Path)
		if dir == "." {
			dir = ""
		}
		rel = p.unique(dir, FileName(t), ".md", row.Path)
	}
	baseFront := pgtype.Text{String: st.Front, Valid: true}
	if has && p.exists(row.Path) {
		if b, err := p.root.ReadFile(row.Path); err == nil && !row.BaseFront.Valid {
			// The file is from before Core kept front matter (coreban#78):
			// what the owner put in it goes into the page, not away.
			own, err := note.CleanFront(strings.Join(parse(b).extra, "\n"))
			if both := note.MergeFront(st.Front, own); err == nil && both != st.Front {
				st.Front = both
				if n, err := p.w.Notes.Edit(ctx, p.owner, st.ID, note.Edit{Front: &both, EditedAt: p.w.Now()}); err == nil {
					st.UpdatedAt, st.PostedAt, baseFront = ts(n.UpdatedAt), ts(n.PostedAt), pgtype.Text{String: both, Valid: true}
				} else {
					// Archived, say: kept in the file, and taken in later.
					baseFront = pgtype.Text{}
				}
			}
		}
		if rel != row.Path {
			if err := p.rename(row.Path, rel); err != nil {
				return err
			}
		}
	}
	files, _ := p.ensureAttachments(ctx, st.ID)
	linked := map[string]bool{}
	for _, r := range references(st.Body.String) {
		linked[path.Base(r.target)] = true
	}
	var footer []string
	for _, f := range files {
		if linked[path.Base(f.path)] {
			continue
		}
		link := linkTo(rel, f.path)
		if f.kind == attachment.KindFile {
			footer = append(footer, fmt.Sprintf("[%s](%s)", path.Base(f.path), link))
		} else {
			footer = append(footer, fmt.Sprintf("![](%s)", link))
		}
	}
	b := render(st.ID, st.PostedAt.Time, st.Body.String, frontLines(st.Front), footer)
	if err := p.write(rel, b); err != nil {
		return err
	}
	return p.save(ctx, dbgen.VaultPage{
		NoteID: st.ID, Path: rel, Hash: hashOf(b), NoteUpdatedAt: st.UpdatedAt, NamedFor: t, Base: st.Body,
		BaseFront: baseFront,
	})
}

// kept is one of a page's attachments as the vault keeps it.
type kept struct {
	path string
	kind string
}

// ensureAttachments makes sure each of a page's attachments is a file in
// the vault, fetching from the bucket any that isn't, and lists them in
// album order. An attachment's file the owner deleted from the vault is
// written again: an attachment leaves a page only with it. wrote is
// whether any had to be.
func (p *pass) ensureAttachments(ctx context.Context, id uuid.UUID) (out []kept, wrote bool) {
	rows := p.attached[id]
	views, err := attachment.Render(ctx, nil, rows, false)
	if err != nil {
		p.problem("listing a page's attachments: %v", err)
		return nil, false
	}
	for i, a := range rows {
		v, ok := p.attachmentOf[a.ID]
		if ok && v.Hash == "" && p.exists(v.Path) {
			// A pass was cut short between writing the file and recording it.
			// One of another size is someone else's: this one gets a new name.
			if h, err := p.hashFile(v.Path); err == nil && p.files[v.Path].Size() == a.SizeBytes {
				v.Hash = h
				if err := p.keepAttachment(ctx, v); err != nil {
					p.problem("%v", err)
				} else {
					wrote = true
				}
			} else {
				delete(p.attachmentAt, v.Path)
				ok = false
			}
		}
		if ok && p.exists(v.Path) {
			out = append(out, kept{path: v.Path, kind: a.Kind})
			continue
		}
		if p.w.Bucket == nil || !p.storage(ctx) {
			continue
		}
		rel := v.Path
		if !ok {
			name := views[i].Filename
			ext := path.Ext(name)
			rel = p.unique(AttachmentsDir, strings.TrimSuffix(name, ext), ext, "")
			// Its name is recorded before the file is written, with no hash
			// yet, so a pass cut short doesn't write it again as "name 2".
			v = dbgen.VaultAttachment{AttachmentID: a.ID, OwnerID: p.owner, NoteID: id, Path: rel}
			if err := p.keepAttachment(ctx, v); err != nil {
				p.problem("%v", err)
				continue
			}
		}
		h, err := p.fetch(ctx, a, rel)
		if err != nil {
			p.problem("writing the attachment %s: %v", rel, err)
			p.transferred(ctx, err)
			continue
		}
		v.Hash = h
		if err := p.keepAttachment(ctx, v); err != nil {
			p.problem("%v", err)
			continue
		}
		wrote = true
		out = append(out, kept{path: rel, kind: a.Kind})
	}
	return out, wrote
}

// keepAttachment records where the vault keeps an attachment.
func (p *pass) keepAttachment(ctx context.Context, v dbgen.VaultAttachment) error {
	if err := p.q.SaveVaultAttachment(ctx, dbgen.SaveVaultAttachmentParams(v)); err != nil {
		return err
	}
	p.attachmentAt[v.Path], p.attachmentOf[v.AttachmentID] = v, v
	return nil
}

// fetch streams an attachment's file from the bucket to rel.
func (p *pass) fetch(ctx context.Context, a dbgen.Attachment, rel string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, transferTime(a.SizeBytes))
	defer cancel()
	body, _, _, ok, err := p.w.Bucket.Open(ctx, attachment.Key(a.OwnerID, a.ID))
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errors.New("its file isn't in storage")
	}
	defer body.Close()
	return p.writeFrom(rel, io.LimitReader(body, a.SizeBytes+1))
}

// removePage removes the file of a page deleted or made a plain note,
// and forgets it.
func (p *pass) removePage(ctx context.Context, r dbgen.VaultPage) {
	p.remove(r.Path, r.Hash)
	if err := p.q.DeleteVaultPage(ctx, dbgen.DeleteVaultPageParams{NoteID: r.NoteID, OwnerID: p.owner}); err != nil {
		p.problem("%v", err)
	}
}

// remove deletes a file the vault keeps, unless it changed since (hash,
// when given, is what the worker last wrote or read there).
func (p *pass) remove(rel, hash string) {
	if hash != "" {
		h, err := p.hashFile(rel)
		if errors.Is(err, fs.ErrNotExist) {
			delete(p.files, rel)
			return
		}
		if err != nil || h != hash {
			p.problem("%s changed since Core last wrote it, so it was kept", rel)
			return
		}
	}
	if err := p.root.Remove(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
		p.problem("removing %s: %v", rel, err)
		return
	}
	delete(p.files, rel)
	delete(p.w.cache, rel)
}

// rename moves a file within the vault.
func (p *pass) rename(from, to string) error {
	if err := p.root.MkdirAll(path.Dir(to), 0o755); err != nil {
		return err
	}
	if err := p.root.Rename(from, to); err != nil {
		return err
	}
	p.files[to] = p.files[from]
	delete(p.files, from)
	delete(p.w.cache, from)
	return nil
}

// hashFile is the hash of rel as it is on disk, read a piece at a time.
func (p *pass) hashFile(rel string) (string, error) {
	f, err := p.root.Open(rel)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// write puts b at rel whole.
func (p *pass) write(rel string, b []byte) error {
	_, err := p.writeFrom(rel, bytes.NewReader(b))
	return err
}

// writeFrom puts what src holds at rel whole, and answers its hash: into a
// hidden file beside it first, then renamed over it, so an editor or
// Syncthing never sees half of it.
func (p *pass) writeFrom(rel string, src io.Reader) (string, error) {
	dir := path.Dir(rel)
	if err := p.root.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	var suffix [8]byte
	_, _ = rand.Read(suffix[:])
	tmp := path.Join(dir, ".core-"+hex.EncodeToString(suffix[:])+".tmp")
	f, err := p.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), src)
	if err == nil {
		// On the disk before the rename, or a power cut can leave the file
		// empty under its own name.
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = p.root.Rename(tmp, rel)
	}
	if err != nil {
		_ = p.root.Remove(tmp)
		return "", err
	}
	hash := hex.EncodeToString(h.Sum(nil))
	if info, err := p.root.Stat(rel); err == nil {
		p.files[rel] = info
		p.w.cache[rel] = seen{size: info.Size(), mtime: info.ModTime(), hash: hash}
	}
	return hash, nil
}

// sizeText writes a byte count as people read it: 10 GB, 256 MB.
func sizeText(n int64) string {
	switch {
	case n >= 1<<30 && n%(1<<30) == 0:
		return fmt.Sprintf("%d GB", n>>30)
	case n >= 1<<20:
		return fmt.Sprintf("%d MB", n>>20)
	default:
		return fmt.Sprintf("%d bytes", n)
	}
}

func ts(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }
