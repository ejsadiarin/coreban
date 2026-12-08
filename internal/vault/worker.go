package vault

import (
	"bytes"
	"context"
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
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ejsadiarin/coreban/internal/attachment"
	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/note"
)

// AttachmentsDir is the folder, at the top of the vault, that the worker
// writes attachments to. Markdown files in it aren't pages.
const AttachmentsDir = "attachments"

// Worker keeps the vault: every Every it reads what changed in the folder
// into Core, then writes what changed in Core to the folder. Only one runs
// at a time, whatever the replicas (a Postgres advisory lock).
type Worker struct {
	Pool        *pgxpool.Pool
	Notes       *note.Store
	Attachments *attachment.Store
	// Bucket holds attachment files; nil leaves attachments out.
	Bucket *attachment.Bucket
	// Dir is the vault folder.
	Dir   string
	Every time.Duration
	Now   func() time.Time

	owner    uuid.UUID
	cache    map[string]seen
	lastSeen time.Time
}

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

// Run keeps the vault until ctx ends.
func (w *Worker) Run(ctx context.Context) error {
	if w.Every <= 0 {
		w.Every = 5 * time.Second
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
// vault for as long as its connection lives.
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
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock(hashtextextended($1, 0))", lockKey)
	}()
	slog.Info("vault: keeping the vault", "dir", w.Dir)
	t := time.NewTicker(w.Every)
	defer t.Stop()
	for {
		if err := w.Pass(ctx); err != nil && ctx.Err() == nil {
			slog.Error("vault: pass failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		if err := conn.Ping(ctx); err != nil {
			return err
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
// stop the rest; the pass records them for Settings to show.
func (w *Worker) Pass(ctx context.Context) error {
	if w.Now == nil {
		w.Now = time.Now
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
	p := &pass{w: w, q: q, owner: owner}
	err = p.run(ctx)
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
	if !last.Valid && !v.LastError.Valid {
		return err
	}
	if last.Valid && v.LastError.Valid && last.String == v.LastError.String {
		return err
	}
	return errors.Join(err, q.RecordVaultError(ctx, dbgen.RecordVaultErrorParams{LastError: last, OwnerID: owner}))
}

// pass is one sync of the vault for its owner.
type pass struct {
	w        *Worker
	q        *dbgen.Queries
	owner    uuid.UUID
	problems []string

	// files is every file found on disk, by its path in the vault (with
	// forward slashes); byName the paths of each file name.
	files  map[string]fs.FileInfo
	byName map[string][]string
	// taken is every path in use, lower-cased, so a new name never
	// collides even on a disk that ignores case.
	taken map[string]bool
	// attachmentAt is the attachment the vault keeps at a path.
	attachmentAt map[string]dbgen.VaultAttachment
}

func (p *pass) problem(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	slog.Warn("vault: " + msg)
	p.problems = append(p.problems, msg)
}

func (p *pass) run(ctx context.Context) error {
	info, err := os.Stat(p.w.Dir)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("the vault folder %s isn't there", p.w.Dir)
	}
	if err := p.scan(); err != nil {
		return err
	}
	atts, err := p.q.ListVaultAttachments(ctx, p.owner)
	if err != nil {
		return err
	}
	p.attachmentAt = map[string]dbgen.VaultAttachment{}
	for _, a := range atts {
		p.attachmentAt[a.Path] = a
		p.taken[strings.ToLower(a.Path)] = true
	}
	if err := p.inbound(ctx); err != nil {
		return err
	}
	return p.outbound(ctx)
}

// skipped is whether the walk leaves a file or folder out: hidden ones
// (.obsidian, .stversions, .trash, Syncthing's and the worker's temporary
// files), editors' backups, and Syncthing's conflict copies.
func skipped(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "~") || strings.HasSuffix(name, "~") ||
		strings.Contains(name, ".sync-conflict-") || strings.HasSuffix(name, ".tmp")
}

// scan lists the vault's files. Links are never followed.
func (p *pass) scan() error {
	p.files, p.byName, p.taken = map[string]fs.FileInfo{}, map[string][]string{}, map[string]bool{}
	return filepath.WalkDir(p.w.Dir, func(full string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if full == p.w.Dir {
			return nil
		}
		if skipped(d.Name()) {
			if d.IsDir() {
				return filepath.SkipDir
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
		rel, err := filepath.Rel(p.w.Dir, full)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		p.files[rel] = info
		p.byName[path.Base(rel)] = append(p.byName[path.Base(rel)], rel)
		p.taken[strings.ToLower(rel)] = true
		return nil
	})
}

// isPage is whether a path in the vault is a page's file: Markdown, and
// not among the attachments.
func isPage(rel string) bool {
	return strings.EqualFold(path.Ext(rel), ".md") && !strings.HasPrefix(rel, AttachmentsDir+"/")
}

func (p *pass) full(rel string) string { return filepath.Join(p.w.Dir, filepath.FromSlash(rel)) }

func hashOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// read reads a file the scan found, and remembers what it saw.
func (p *pass) read(rel string) ([]byte, string, error) {
	info := p.files[rel]
	if info.Size() > maxPageFile {
		return nil, "", fmt.Errorf("%s is larger than a page can be", rel)
	}
	b, err := os.ReadFile(p.full(rel))
	if err != nil {
		return nil, "", err
	}
	h := hashOf(b)
	p.w.cache[rel] = seen{size: info.Size(), mtime: info.ModTime(), hash: h}
	return b, h, nil
}

// unchanged is whether a file is as a pass last saw it, hashing to hash.
func (p *pass) unchanged(rel, hash string) bool {
	info := p.files[rel]
	s, ok := p.w.cache[rel]
	return ok && s.hash == hash && s.size == info.Size() && s.mtime.Equal(info.ModTime())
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
// edits its page, a new one becomes a page, a moved one keeps its page,
// and a page whose file is gone is archived.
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
	var pages []string
	for rel := range p.files {
		if isPage(rel) {
			pages = append(pages, rel)
		}
	}
	slices.Sort(pages)
	for _, rel := range pages {
		if row, ok := byPath[rel]; ok {
			found[row.NoteID] = true
			if p.unchanged(rel, row.Hash) {
				continue
			}
			b, h, err := p.read(rel)
			if err != nil {
				p.problem("%v", err)
				continue
			}
			if h != row.Hash {
				p.edit(ctx, row, rel, b, h, false)
			}
			continue
		}
		if s, ok := p.w.cache[rel]; ok && s.size == p.files[rel].Size() && s.mtime.Equal(p.files[rel].ModTime()) {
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
					p.create(ctx, rel, doc)
					continue
				}
				// Moved or renamed in the vault: the page follows.
				found[row.NoteID] = true
				old := row.Path
				row.Path = rel
				if err := p.save(ctx, row); err != nil {
					return err
				}
				delete(byPath, old)
				byPath[rel] = row
				if h != row.Hash {
					p.edit(ctx, row, rel, b, h, false)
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
				p.edit(ctx, dbgen.VaultPage{NoteID: doc.id, OwnerID: p.owner, Path: rel}, rel, b, h, true)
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
	for _, r := range rows {
		if !found[r.NoteID] {
			if _, there := p.files[r.Path]; !there {
				missing = append(missing, r)
			}
		}
	}
	// A folder that lost most of its files at once was more likely
	// unmounted or wiped than tidied: write them again instead.
	if len(missing) > 3 && len(missing)*2 > len(rows) {
		p.problem("%d of %d pages' files went missing from the vault at once; they were written again, not archived", len(missing), len(rows))
		return nil
	}
	for _, r := range missing {
		yes := true
		_, err := p.w.Notes.Edit(ctx, p.owner, r.NoteID, note.Edit{Archived: &yes, EditedAt: p.w.Now()})
		if err != nil && !errors.Is(err, note.ErrNotFound) {
			p.problem("archiving the page of %s, whose file is gone: %v", r.Path, err)
			continue
		}
		if err := p.q.DeleteVaultPage(ctx, dbgen.DeleteVaultPageParams{NoteID: r.NoteID, OwnerID: p.owner}); err != nil {
			return err
		}
		slog.Info("vault: archived a page whose file is gone", "path", r.Path)
	}
	return nil
}

func (p *pass) save(ctx context.Context, row dbgen.VaultPage) error {
	row.OwnerID = p.owner
	return p.q.SaveVaultPage(ctx, dbgen.SaveVaultPageParams(row))
}

// edit applies a changed file to its page: its text, made a page again
// and restored if it had stopped being one (restore, for a file the vault
// didn't hold). The text applies by the file's time, so a later edit in
// Core wins and is written back.
func (p *pass) edit(ctx context.Context, row dbgen.VaultPage, rel string, b []byte, h string, restore bool) {
	doc := parse(b)
	text, err := note.CleanPageText(doc.text)
	if err != nil {
		p.problem("%s: %v", rel, err)
		return
	}
	n, err := p.w.Notes.Get(ctx, p.owner, row.NoteID)
	if errors.Is(err, note.ErrNotFound) {
		p.create(ctx, rel, doc)
		return
	}
	if err != nil {
		p.problem("%s: %v", rel, err)
		return
	}
	if restore || n.PageMadeAt == nil {
		yes, no := true, false
		e := note.Edit{Page: &yes, EditedAt: p.w.Now()}
		if n.ArchivedAt != nil {
			e.Archived = &no
		}
		if n, err = p.w.Notes.Edit(ctx, p.owner, row.NoteID, e); err != nil {
			p.problem("%s: %v", rel, err)
			return
		}
	}
	if n.Text != text {
		n, err = p.w.Notes.Edit(ctx, p.owner, row.NoteID, note.Edit{Text: &text, EditedAt: p.editedAt(rel)})
		if err != nil {
			p.problem("%s: %v", rel, err)
			return
		}
	}
	if row.NamedFor == "" {
		row.NamedFor = title(n.Text)
	}
	row.Hash = h
	if n.Text == text {
		row.NoteUpdatedAt = ts(n.UpdatedAt)
		if at := p.attach(ctx, row.NoteID, rel, text); at != nil {
			row.NoteUpdatedAt = ts(*at)
		}
	}
	// Otherwise Core's text is newer: the old updated_at has outbound
	// write it back over the file.
	if err := p.save(ctx, row); err != nil {
		p.problem("%s: %v", rel, err)
	}
}

// create makes a new file a page, and writes its id into the file.
func (p *pass) create(ctx context.Context, rel string, doc document) {
	text, err := note.CleanPageText(doc.text)
	if err != nil {
		// An empty new file: it becomes a page once it has text.
		return
	}
	n, err := p.w.Notes.PostPage(ctx, p.owner, text)
	if err != nil {
		p.problem("%s: %v", rel, err)
		return
	}
	row := dbgen.VaultPage{NoteID: n.ID, Path: rel, NamedFor: title(n.Text), NoteUpdatedAt: ts(n.UpdatedAt)}
	if at := p.attach(ctx, n.ID, rel, text); at != nil {
		row.NoteUpdatedAt = ts(*at)
	}
	b := render(n.ID, n.PostedAt, n.Text, doc.extra, nil)
	if err := p.write(rel, b); err != nil {
		p.problem("%s: %v", rel, err)
		return
	}
	row.Hash = hashOf(b)
	if err := p.save(ctx, row); err != nil {
		p.problem("%s: %v", rel, err)
	}
	slog.Info("vault: a new file became a page", "path", rel)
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
// keep yet one of the page's attachments, and reports the page's new
// updated_at if it gave it any.
func (p *pass) attach(ctx context.Context, id uuid.UUID, rel, text string) *time.Time {
	var uploads []uuid.UUID
	var kept []dbgen.SaveVaultAttachmentParams
	done := map[string]bool{}
	for _, r := range references(text) {
		file := p.resolve(rel, r)
		if file == "" || done[file] || isPage(file) {
			continue
		}
		done[file] = true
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
		a, h, err := p.upload(ctx, file, kind, contentType)
		if err != nil {
			p.problem("%s: attaching %s: %v", rel, file, err)
			continue
		}
		uploads = append(uploads, a)
		kept = append(kept, dbgen.SaveVaultAttachmentParams{AttachmentID: a, OwnerID: p.owner, NoteID: id, Path: file, Hash: h})
	}
	if len(uploads) == 0 {
		return nil
	}
	n, err := p.w.Notes.AddAttachments(ctx, p.owner, id, uploads)
	if err != nil {
		p.problem("%s: attaching its files: %v", rel, err)
		return nil
	}
	for _, k := range kept {
		if err := p.q.SaveVaultAttachment(ctx, k); err != nil {
			p.problem("%s: %v", rel, err)
			continue
		}
		p.attachmentAt[k.Path] = dbgen.VaultAttachment(k)
	}
	slog.Info("vault: attached files from the vault", "path", rel, "files", len(uploads))
	return &n.UpdatedAt
}

// upload reserves an attachment for a vault file, under the file's name,
// and puts the file in the bucket.
func (p *pass) upload(ctx context.Context, file, kind, contentType string) (uuid.UUID, string, error) {
	b, err := os.ReadFile(p.full(file))
	if err != nil {
		return uuid.Nil, "", err
	}
	name := path.Base(file)
	// An image or video keeps its name too, so the page's text embeds it
	// by that name in the web as in the vault.
	r := attachment.Request{Kind: kind, ContentType: contentType, Size: int64(len(b)), Name: &name}
	if refusal := r.CheckKept(); refusal != nil {
		return uuid.Nil, "", refusal
	}
	if kind == attachment.KindImage {
		if c, _, err := image.DecodeConfig(bytes.NewReader(b)); err == nil && c.Width > 0 && c.Height > 0 {
			wd, ht := int32(c.Width), int32(c.Height)
			r.Width, r.Height = &wd, &ht
		}
	}
	id := uuid.New()
	if _, _, err := p.w.Attachments.Reserve(ctx, p.owner, id, r, 0); err != nil {
		return uuid.Nil, "", err
	}
	if err := p.w.Bucket.Put(ctx, attachment.Key(p.owner, id), contentType, bytes.NewReader(b), int64(len(b))); err != nil {
		return uuid.Nil, "", err
	}
	return id, hashOf(b), nil
}

// outbound writes to the vault what changed in Core: each live page whose
// file is missing or older than the page, renamed when its title changed,
// with its attachments; and removes the files of pages that stopped being
// live.
func (p *pass) outbound(ctx context.Context) error {
	notes, err := p.q.ListVaultPageNotes(ctx, p.owner)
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
	for _, n := range notes {
		live[n.ID] = true
		row, has := byNote[n.ID]
		if has && row.NoteUpdatedAt.Time.Equal(n.UpdatedAt.Time) && p.exists(row.Path) {
			p.ensureAttachments(ctx, n.ID)
			continue
		}
		if err := p.writePage(ctx, n, row, has); err != nil {
			p.problem("writing the page %q: %v", title(n.Body.String), err)
		}
	}
	for _, r := range rows {
		if !live[r.NoteID] {
			p.removePage(ctx, r)
		}
	}
	atts, err := p.q.ListVaultAttachments(ctx, p.owner)
	if err != nil {
		return err
	}
	for _, a := range atts {
		if !live[a.NoteID] {
			p.remove(a.Path, a.Hash)
			if err := p.q.DeleteVaultAttachment(ctx, dbgen.DeleteVaultAttachmentParams{AttachmentID: a.AttachmentID, OwnerID: p.owner}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *pass) exists(rel string) bool {
	_, err := os.Stat(p.full(rel))
	return err == nil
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

// writePage writes one page's file, its attachments first.
func (p *pass) writePage(ctx context.Context, n dbgen.ListVaultPageNotesRow, row dbgen.VaultPage, has bool) error {
	t := title(n.Body.String)
	rel := row.Path
	switch {
	case !has:
		rel = p.unique("", fileName(t), ".md", "")
	case row.NamedFor != t:
		dir := path.Dir(row.Path)
		if dir == "." {
			dir = ""
		}
		rel = p.unique(dir, fileName(t), ".md", row.Path)
	}
	var extra []string
	if has {
		if b, err := os.ReadFile(p.full(row.Path)); err == nil {
			extra = parse(b).extra
		}
	}
	files := p.ensureAttachments(ctx, n.ID)
	linked := map[string]bool{}
	for _, r := range references(n.Body.String) {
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
	b := render(n.ID, n.PostedAt.Time, n.Body.String, extra, footer)
	if err := p.write(rel, b); err != nil {
		return err
	}
	if has && rel != row.Path {
		p.remove(row.Path, "")
	}
	return p.save(ctx, dbgen.VaultPage{
		NoteID: n.ID, Path: rel, Hash: hashOf(b), NoteUpdatedAt: n.UpdatedAt, NamedFor: t,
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
// written again: an attachment leaves a page only with it.
func (p *pass) ensureAttachments(ctx context.Context, id uuid.UUID) []kept {
	rows, err := p.q.ListNoteAttachments(ctx, dbgen.ListNoteAttachmentsParams{OwnerID: p.owner, NoteIds: []uuid.UUID{id}})
	if err != nil {
		p.problem("listing a page's attachments: %v", err)
		return nil
	}
	views, err := attachment.Render(ctx, nil, rows, false)
	if err != nil {
		p.problem("listing a page's attachments: %v", err)
		return nil
	}
	byID := map[uuid.UUID]dbgen.VaultAttachment{}
	for _, a := range p.attachmentAt {
		byID[a.AttachmentID] = a
	}
	var out []kept
	for i, a := range rows {
		v, ok := byID[a.ID]
		if ok && p.exists(v.Path) {
			out = append(out, kept{path: v.Path, kind: a.Kind})
			continue
		}
		if p.w.Bucket == nil {
			continue
		}
		rel := v.Path
		if !ok {
			name := views[i].Filename
			ext := path.Ext(name)
			rel = p.unique(AttachmentsDir, strings.TrimSuffix(name, ext), ext, "")
		}
		h, err := p.fetch(ctx, a, rel)
		if err != nil {
			p.problem("writing the attachment %s: %v", rel, err)
			continue
		}
		v = dbgen.VaultAttachment{AttachmentID: a.ID, OwnerID: p.owner, NoteID: id, Path: rel, Hash: h}
		if err := p.q.SaveVaultAttachment(ctx, dbgen.SaveVaultAttachmentParams(v)); err != nil {
			p.problem("%v", err)
			continue
		}
		p.attachmentAt[rel] = v
		out = append(out, kept{path: rel, kind: a.Kind})
	}
	return out
}

// fetch writes an attachment's file from the bucket to rel.
func (p *pass) fetch(ctx context.Context, a dbgen.Attachment, rel string) (string, error) {
	body, _, _, ok, err := p.w.Bucket.Open(ctx, attachment.Key(a.OwnerID, a.ID))
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errors.New("its file isn't in storage")
	}
	defer body.Close()
	b, err := io.ReadAll(io.LimitReader(body, attachment.MaxFileBytes+1))
	if err != nil {
		return "", err
	}
	return hashOf(b), p.write(rel, b)
}

// removePage removes the file of a page that stopped being live and
// forgets it.
func (p *pass) removePage(ctx context.Context, r dbgen.VaultPage) {
	p.remove(r.Path, r.Hash)
	if err := p.q.DeleteVaultPage(ctx, dbgen.DeleteVaultPageParams{NoteID: r.NoteID, OwnerID: p.owner}); err != nil {
		p.problem("%v", err)
	}
}

// remove deletes a file the vault keeps, unless it changed since (hash,
// when given, is what the worker last wrote or read there).
func (p *pass) remove(rel, hash string) {
	full := p.full(rel)
	if hash != "" {
		b, err := os.ReadFile(full)
		if errors.Is(err, fs.ErrNotExist) {
			return
		}
		if err != nil || hashOf(b) != hash {
			p.problem("%s changed since Core last wrote it, so it was kept", rel)
			return
		}
	}
	if err := os.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
		p.problem("removing %s: %v", rel, err)
	}
	delete(p.w.cache, rel)
}

// write puts b at rel whole: into a hidden file beside it first, then
// renamed over it, so an editor or Syncthing never sees half of it.
func (p *pass) write(rel string, b []byte) error {
	full := p.full(rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(full), ".core-*.tmp")
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Chmod(0o644)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), full)
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return err
	}
	if info, err := os.Stat(full); err == nil {
		p.w.cache[rel] = seen{size: info.Size(), mtime: info.ModTime(), hash: hashOf(b)}
	}
	return nil
}

func ts(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }
