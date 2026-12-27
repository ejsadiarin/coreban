// Package journal serves one admin's Obsidian journal straight from its
// folder on the homelab's disk (coregateway#177): each entry a Markdown
// file named `YYYYMMDD Title.md`, its images in a shared assets folder.
// Nothing is synced or copied into the database; every read and write goes
// to the files themselves, so Obsidian and Core always show the same thing.
package journal

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ejsadiarin/coreban/internal/merge"
)

// MaxEntryBytes caps one entry's file, read or written.
const MaxEntryBytes = 1 << 20

// MaxAssetBytes caps one attachment saved from Core (coregateway#258).
const MaxAssetBytes = 100 << 20

var (
	// ErrUnavailable: the folder isn't there (not mounted).
	ErrUnavailable = errors.New("the journal folder isn't mounted")
	ErrNotFound    = errors.New("no such entry")
	ErrExists      = errors.New("an entry by that name already exists")
	ErrBadName     = errors.New("not a valid entry name")
	ErrTooLarge    = errors.New("the entry is too large")
)

// Folder is the journal on disk: entries in Dir, attachments in Assets.
// Every file operation goes through os.Root, so a link inside either
// folder can't lead outside it.
type Folder struct {
	Dir    string
	Assets string
	Now    func() time.Time
	// Pool, when set, makes every write wait for any other coreban-api
	// process writing the same journal (coreban#65), so two replicas on
	// the node that holds the folder can't both compare against the same
	// file and lose an edit. Reads never wait: a write renames a whole
	// file into place, so a reader sees the old file or the new one.
	Pool *pgxpool.Pool

	mu sync.Mutex // one write at a time in this process
}

// writeLock names the Postgres advisory lock that one journal write at a
// time holds, across every process on the database.
const writeLock = "coreban.journal"

// lock waits until this call is the journal's only writer, in this process
// and (with Pool) in every other, and returns what ends that. The database
// lock is a transaction's (pg_advisory_xact_lock), so it works through a
// transaction-mode pooler and goes if the connection does; the transaction
// writes nothing and is rolled back.
func (f *Folder) lock(ctx context.Context) (unlock func(), err error) {
	f.mu.Lock()
	if f.Pool == nil {
		return f.mu.Unlock, nil
	}
	tx, err := f.Pool.Begin(ctx)
	if err != nil {
		f.mu.Unlock()
		return nil, fmt.Errorf("journal: lock: %w", err)
	}
	end := func() {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		f.mu.Unlock()
	}
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", writeLock); err != nil {
		end()
		return nil, fmt.Errorf("journal: lock: %w", err)
	}
	return end, nil
}

// Entry is one journal entry as the list shows it.
type Entry struct {
	// Name is the file's name without `.md`: the entry's identity.
	Name string `json:"name"`
	// Title is the name without its leading `YYYYMMDD `.
	Title string `json:"title"`
	// Date is the front matter's date as `YYYY-MM-DDTHH:mm` (local time,
	// as Templater wrote it), or the name's day at midnight, or "".
	Date     string    `json:"date"`
	Tags     []string  `json:"tags"`
	Preview  string    `json:"preview"`
	Modified time.Time `json:"modified"`
	Size     int64     `json:"size"`
}

// Full is an entry with its text: the whole file, front matter included.
type Full struct {
	Entry
	Text string `json:"text"`
	// Version is the SHA-256 of the file's bytes.
	Version string `json:"version"`
}

func (f *Folder) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

func openRoot(dir string) (*os.Root, error) {
	if dir == "" {
		return nil, ErrUnavailable
	}
	r, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		return nil, ErrUnavailable
	}
	return r, err
}

// Available reports whether the journal folder is there.
func (f *Folder) Available() bool {
	r, err := openRoot(f.Dir)
	if err != nil {
		return false
	}
	r.Close()
	return true
}

// ValidName reports whether n can name an entry: one file in the folder,
// not hidden, without characters Obsidian can't link or a path can't hold.
func ValidName(n string) bool {
	if n == "" || len(n) > 200 || !utf8.ValidString(n) || strings.HasPrefix(n, ".") || n != strings.TrimSpace(n) || strings.HasSuffix(n, ".") {
		return false
	}
	if strings.ContainsAny(n, `/\:*?"<>|#^[]`) || strings.IndexFunc(n, unicode.IsControl) >= 0 {
		return false
	}
	return true
}

// validAsset reports whether n can name a file in the assets folder.
func validAsset(n string) bool {
	return n != "" && len(n) <= 255 && utf8.ValidString(n) && !strings.HasPrefix(n, ".") &&
		!strings.ContainsAny(n, `/\`) && strings.IndexFunc(n, unicode.IsControl) < 0
}

var dayPrefix = regexp.MustCompile(`^(\d{4})(\d{2})(\d{2}) (.+)$`)

// TitleOf is a name without its leading day.
func TitleOf(name string) string {
	if m := dayPrefix.FindStringSubmatch(name); m != nil {
		return m[4]
	}
	return name
}

// List answers every entry, newest first. With words, only entries whose
// name or text holds all of them, case aside.
func (f *Folder) List(words []string) ([]Entry, error) {
	root, err := openRoot(f.Dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	des, err := dir.ReadDir(-1)
	dir.Close()
	if err != nil {
		return nil, err
	}
	for i, w := range words {
		words[i] = strings.ToLower(w)
	}
	out := []Entry{}
	keys := map[string]string{}
	for _, de := range des {
		name, ok := entryFile(de)
		if !ok {
			continue
		}
		info, err := de.Info()
		if err != nil || info.Size() > MaxEntryBytes {
			continue
		}
		b, err := root.ReadFile(de.Name())
		if err != nil {
			continue
		}
		if len(words) > 0 && !holdsAll(strings.ToLower(name+"\n"+string(b)), words) {
			continue
		}
		e := describe(name, b, info)
		out = append(out, e)
		keys[name] = sortKey(e)
	}
	sort.SliceStable(out, func(i, j int) bool {
		ki, kj := keys[out[i].Name], keys[out[j].Name]
		if ki != kj {
			return ki > kj
		}
		return out[i].Name > out[j].Name
	})
	return out, nil
}

// Count answers how many entries the folder holds.
func (f *Folder) Count() (int, error) {
	root, err := openRoot(f.Dir)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return 0, err
	}
	defer dir.Close()
	des, err := dir.ReadDir(-1)
	n := 0
	for _, de := range des {
		if _, ok := entryFile(de); ok {
			n++
		}
	}
	return n, err
}

// entryFile answers the entry a directory entry is, if it is one: a
// plain `*.md` file that isn't hidden or one of Core's own.
func entryFile(de fs.DirEntry) (string, bool) {
	n := de.Name()
	if !de.Type().IsRegular() || strings.HasPrefix(n, ".") || !strings.HasSuffix(n, ".md") {
		return "", false
	}
	name := strings.TrimSuffix(n, ".md")
	return name, name != ""
}

func holdsAll(s string, words []string) bool {
	for _, w := range words {
		if !strings.Contains(s, w) {
			return false
		}
	}
	return true
}

func sortKey(e Entry) string {
	if e.Date != "" {
		return e.Date
	}
	return e.Modified.UTC().Format("2006-01-02T15:04")
}

func describe(name string, b []byte, info fs.FileInfo) Entry {
	front, body := Split(string(b))
	date, tags := frontFields(front)
	if date == "" {
		if m := dayPrefix.FindStringSubmatch(name); m != nil {
			date = m[1] + "-" + m[2] + "-" + m[3] + "T00:00"
		}
	}
	return Entry{
		Name:     name,
		Title:    TitleOf(name),
		Date:     date,
		Tags:     tags,
		Preview:  preview(body),
		Modified: info.ModTime().UTC(),
		Size:     info.Size(),
	}
}

// Split parts a file into its front matter (between the opening and
// closing `---` lines, without them) and the text after it.
func Split(s string) (front, body string) {
	t := strings.TrimPrefix(s, "\ufeff")
	first, rest, ok := strings.Cut(t, "\n")
	if !ok || strings.TrimRight(first, "\r") != "---" {
		return "", s
	}
	for off := 0; off <= len(rest); {
		line, after, more := strings.Cut(rest[off:], "\n")
		if strings.TrimRight(line, "\r") == "---" {
			return rest[:off], after
		}
		if !more {
			break
		}
		off += len(line) + 1
	}
	return "", s
}

var dateValue = regexp.MustCompile(`^(\d{4})-(\d{2})-(\d{2})(?:[T ](\d{1,2}):(\d{2}))?`)

// frontFields reads `date` and `tags` from front matter: tags inline
// (`[a, b]`, `a, b`) or as a list of `- a` lines.
func frontFields(front string) (date string, tags []string) {
	tags = []string{}
	lines := strings.Split(strings.ReplaceAll(front, "\r", ""), "\n")
	for i := 0; i < len(lines); i++ {
		key, val, ok := strings.Cut(lines[i], ":")
		if !ok || strings.HasPrefix(key, " ") || strings.HasPrefix(key, "\t") {
			continue
		}
		val = strings.TrimSpace(val)
		switch strings.TrimSpace(key) {
		case "date", "created":
			if date != "" {
				continue
			}
			if m := dateValue.FindStringSubmatch(strings.Trim(val, `"'`)); m != nil {
				hh, mm := "00", "00"
				if m[4] != "" {
					hh, mm = m[4], m[5]
					if len(hh) == 1 {
						hh = "0" + hh
					}
				}
				date = m[1] + "-" + m[2] + "-" + m[3] + "T" + hh + ":" + mm
			}
		case "tags":
			if val != "" {
				for _, t := range strings.Split(strings.Trim(val, "[]"), ",") {
					if t = cleanTag(t); t != "" {
						tags = append(tags, t)
					}
				}
				continue
			}
			for i+1 < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i+1]), "- ") {
				i++
				if t := cleanTag(strings.TrimPrefix(strings.TrimSpace(lines[i]), "- ")); t != "" {
					tags = append(tags, t)
				}
			}
		}
	}
	return date, tags
}

func cleanTag(t string) string {
	return strings.TrimPrefix(strings.Trim(strings.TrimSpace(t), `"'`), "#")
}

// preview is the start of an entry's text, without lines that only embed.
func preview(body string) string {
	var b strings.Builder
	for _, line := range strings.Split(body, "\n") {
		l := strings.TrimSpace(line)
		if l == "" || (strings.HasPrefix(l, "![") && (strings.HasSuffix(l, "]]") || strings.HasSuffix(l, ")"))) {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(l)
		if b.Len() >= 300 {
			break
		}
	}
	s := b.String()
	if utf8.RuneCountInString(s) > 300 {
		s = string([]rune(s)[:300])
	}
	return s
}

func version(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Read answers one entry with its text.
func (f *Folder) Read(name string) (Full, error) {
	if !ValidName(name) {
		return Full{}, ErrBadName
	}
	root, err := openRoot(f.Dir)
	if err != nil {
		return Full{}, err
	}
	defer root.Close()
	return read(root, name)
}

func read(root *os.Root, name string) (Full, error) {
	info, err := root.Lstat(name + ".md")
	if errors.Is(err, fs.ErrNotExist) {
		return Full{}, ErrNotFound
	}
	if err != nil {
		return Full{}, err
	}
	if !info.Mode().IsRegular() {
		return Full{}, ErrNotFound
	}
	if info.Size() > MaxEntryBytes {
		return Full{}, ErrTooLarge
	}
	b, err := root.ReadFile(name + ".md")
	if err != nil {
		return Full{}, err
	}
	return Full{Entry: describe(name, b, info), Text: string(b), Version: version(b)}, nil
}

// Written is what a write did.
type Written struct {
	Entry   Full `json:"entry"`
	Created bool `json:"created"`
	Merged  bool `json:"merged"`
	// ConflictCopy names the entry the edit was kept as, when it clashed
	// with an edit made in the folder on the same lines.
	ConflictCopy string `json:"conflict_copy,omitempty"`
	// MovedFrom is the name the edit was sent to, when that entry had
	// been renamed in the folder and the edit went to it under its new
	// name (Entry.Name).
	MovedFrom string `json:"moved_from,omitempty"`
}

// Write puts text in an entry. base is the text the edit started from;
// nil makes a new entry, which a repeat of the same write answers too.
//   - The file holds base: text replaces it.
//   - The file changed since base: the two merge line by line. Where both
//     changed the same lines, the file keeps its text and the edit is kept
//     as a conflict copy beside it, so nothing is lost.
func (f *Folder) Write(ctx context.Context, name, text string, base *string) (Written, error) {
	if !ValidName(name) {
		return Written{}, ErrBadName
	}
	if len(text) > MaxEntryBytes {
		return Written{}, ErrTooLarge
	}
	unlock, err := f.lock(ctx)
	if err != nil {
		return Written{}, err
	}
	defer unlock()
	root, err := openRoot(f.Dir)
	if err != nil {
		return Written{}, err
	}
	defer root.Close()

	cur, err := read(root, name)
	movedFrom := ""
	if errors.Is(err, ErrNotFound) && base != nil {
		// Renamed in the folder while the edit waited: the entry is the
		// one file still holding the text the edit started from.
		moved, ferr := holding(root, *base)
		if ferr != nil {
			return Written{}, ferr
		}
		if moved != "" {
			movedFrom, name = name, moved
			cur, err = read(root, name)
		}
	}
	out, err := write(root, name, text, base, cur, err, f.now())
	if err == nil && movedFrom != "" {
		out.MovedFrom = movedFrom
	}
	return out, err
}

// holding answers the one entry whose file holds exactly text, or "" when
// none does, or more than one.
func holding(root *os.Root, text string) (string, error) {
	dir, err := root.Open(".")
	if err != nil {
		return "", err
	}
	des, err := dir.ReadDir(-1)
	dir.Close()
	if err != nil {
		return "", err
	}
	found := ""
	for _, de := range des {
		name, ok := entryFile(de)
		if !ok {
			continue
		}
		if info, err := de.Info(); err != nil || info.Size() != int64(len(text)) {
			continue
		}
		if b, err := root.ReadFile(de.Name()); err == nil && string(b) == text {
			if found != "" {
				return "", nil
			}
			found = name
		}
	}
	return found, nil
}

// write is Write once the entry is found: cur and err are its read.
func write(root *os.Root, name, text string, base *string, cur Full, err error, now time.Time) (Written, error) {
	switch {
	case errors.Is(err, ErrNotFound):
		if base != nil {
			// Renamed or deleted in the folder since the edit began.
			return Written{}, ErrNotFound
		}
		if clash, err := nameTaken(root, name, ""); err != nil || clash {
			if err == nil {
				err = ErrExists
			}
			return Written{}, err
		}
		if err := writeFile(root, name+".md", []byte(text), 0o644); err != nil {
			return Written{}, err
		}
		full, err := read(root, name)
		return Written{Entry: full, Created: true}, err
	case err != nil:
		return Written{}, err
	}

	if base == nil {
		if cur.Text == text {
			return Written{Entry: cur}, nil
		}
		return Written{}, ErrExists
	}
	if cur.Text == text {
		return Written{Entry: cur}, nil
	}
	out := Written{}
	next := text
	if cur.Text != *base {
		merged, ok := merge.Lines(*base, cur.Text, text)
		if !ok {
			copyName := conflictName(name, now)
			if err := writeFile(root, copyName+".md", []byte(text), 0o644); err != nil {
				return Written{}, err
			}
			out.Entry, out.ConflictCopy = cur, copyName
			return out, nil
		}
		next, out.Merged = merged, true
	}
	mode := fs.FileMode(0o644)
	if info, err := root.Lstat(name + ".md"); err == nil {
		mode = info.Mode().Perm()
	}
	if err := writeFile(root, name+".md", []byte(next), mode); err != nil {
		return Written{}, err
	}
	out.Entry, err = read(root, name)
	return out, err
}

func conflictName(name string, at time.Time) string {
	n := fmt.Sprintf("%s (conflict copy %s)", name, at.UTC().Format("20060102-150405"))
	if len(n) > 200 {
		n = n[len(n)-200:]
	}
	return strings.TrimSpace(strings.TrimLeft(n, "."))
}

// nameTaken reports whether an entry other than except is named name,
// case aside: Obsidian links names without their case.
func nameTaken(root *os.Root, name, except string) (bool, error) {
	dir, err := root.Open(".")
	if err != nil {
		return false, err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return false, err
	}
	want := strings.ToLower(name + ".md")
	for _, n := range names {
		if strings.ToLower(n) == want && n != except+".md" {
			return true, nil
		}
	}
	return false, nil
}

// Rename gives an entry a new name. Its attachments keep theirs: the text
// links them by name, not by the entry's. A repeat of a rename that
// already happened changes nothing.
func (f *Folder) Rename(ctx context.Context, from, to string) (Full, error) {
	if !ValidName(from) || !ValidName(to) {
		return Full{}, ErrBadName
	}
	unlock, err := f.lock(ctx)
	if err != nil {
		return Full{}, err
	}
	defer unlock()
	root, err := openRoot(f.Dir)
	if err != nil {
		return Full{}, err
	}
	defer root.Close()
	if from == to {
		return read(root, from)
	}
	if _, err := read(root, from); errors.Is(err, ErrNotFound) {
		if full, err := read(root, to); err == nil {
			return full, nil
		}
		return Full{}, ErrNotFound
	} else if err != nil {
		return Full{}, err
	}
	if clash, err := nameTaken(root, to, from); err != nil || clash {
		if err == nil {
			err = ErrExists
		}
		return Full{}, err
	}
	if err := root.Rename(from+".md", to+".md"); err != nil {
		return Full{}, err
	}
	return read(root, to)
}

// TrashDir is where a deleted entry goes, inside the journal's folder:
// hidden, so neither Core nor Obsidian lists it, and kept, so moving the
// file back restores the entry.
const TrashDir = ".trash"

// Trash deletes an entry by moving its file into TrashDir; a file of the
// same name already there is kept, and the new one named with the time.
// Its attachments stay, as Obsidian leaves them. Deleting an entry that
// isn't there changes nothing, so the queue can send it again.
func (f *Folder) Trash(ctx context.Context, name string) error {
	if !ValidName(name) {
		return ErrBadName
	}
	unlock, err := f.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	root, err := openRoot(f.Dir)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Lstat(name + ".md")
	if errors.Is(err, fs.ErrNotExist) || (err == nil && !info.Mode().IsRegular()) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := root.Mkdir(TrashDir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	to := TrashDir + "/" + name + ".md"
	if _, err := root.Lstat(to); err == nil {
		to = fmt.Sprintf("%s/%s (deleted %s).md", TrashDir, name, f.now().UTC().Format("20060102-150405"))
	}
	return root.Rename(name+".md", to)
}

// writeFile writes b to name through a hidden file renamed over it, so
// neither Obsidian nor Syncthing ever sees half a file.
func writeFile(root *os.Root, name string, b []byte, mode fs.FileMode) error {
	tmp := ".core-journal-" + rand.Text()[:12] + ".tmp"
	fh, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = fh.Write(b)
	if err == nil {
		err = fh.Sync()
	}
	if cerr := fh.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Rename(tmp, name)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

// OpenAsset opens a file in the assets folder for reading.
func (f *Folder) OpenAsset(name string) (*os.File, fs.FileInfo, error) {
	if !validAsset(name) {
		return nil, nil, ErrNotFound
	}
	root, err := openRoot(f.Assets)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && !info.Mode().IsRegular()) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	fh, err := root.Open(name)
	return fh, info, err
}

// AssetExts are the attachments Core saves: images, videos and PDFs.
var AssetExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".webp": true, ".gif": true, ".avif": true,
	".heic": true, ".mp4": true, ".m4v": true, ".mov": true, ".webm": true, ".mkv": true,
	".3gp": true, ".ogv": true, ".pdf": true,
}

// AddAsset saves an attachment for entry as Obsidian's rename plugin
// names one: `<entry>-<YYYYMMDDHHmmssSSS><ext>`, the time in zone.
func (f *Folder) AddAsset(ctx context.Context, entry, ext string, zone *time.Location, src io.Reader) (string, error) {
	ext = strings.ToLower(ext)
	if !ValidName(entry) || !AssetExts[ext] {
		return "", ErrBadName
	}
	if zone == nil {
		zone = time.UTC
	}
	root, err := openRoot(f.Assets)
	if err != nil {
		return "", err
	}
	defer root.Close()

	tmp, err := receive(root, src)
	if err != nil {
		return "", err
	}
	// Gone once renamed; this clears it on every other way out.
	defer func() { _ = root.Remove(tmp) }()
	// Only naming it takes the lock: a long upload holds up no other write.
	unlock, err := f.lock(ctx)
	if err != nil {
		return "", err
	}
	defer unlock()
	at := f.now().In(zone)
	for range 50 {
		name := fmt.Sprintf("%s-%s%03d%s", entry, at.Format("20060102150405"), at.Nanosecond()/1e6, ext)
		if _, err := root.Lstat(name); errors.Is(err, fs.ErrNotExist) {
			return name, root.Rename(tmp, name)
		}
		at = at.Add(time.Millisecond)
	}
	return "", ErrExists
}

// receive streams src into a hidden file in root and answers its name. An
// attachment may be up to MaxAssetBytes, so it is never held in memory. An upload can take minutes, so the file has the prefix Syncthing
// keeps for its own unfinished files: it never syncs one, and removes one
// left behind (this process killed mid-upload) after a day.
func receive(root *os.Root, src io.Reader) (string, error) {
	tmp := ".syncthing.core-journal-" + rand.Text()[:12] + ".tmp"
	fh, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", err
	}
	n, err := io.Copy(fh, io.LimitReader(src, MaxAssetBytes+1))
	if err == nil && n > MaxAssetBytes {
		err = ErrTooLarge
	}
	if err == nil {
		err = fh.Sync()
	}
	if cerr := fh.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = root.Remove(tmp)
		return "", err
	}
	return tmp, nil
}

// ContentType is how an asset is served, by its extension.
func ContentType(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".avif":
		return "image/avif"
	case ".heic":
		return "image/heic"
	case ".mp4", ".m4v":
		return "video/mp4"
	case ".mov":
		return "video/quicktime"
	case ".webm":
		return "video/webm"
	case ".mkv":
		return "video/x-matroska"
	case ".3gp":
		return "video/3gpp"
	case ".ogv":
		return "video/ogg"
	case ".pdf":
		return "application/pdf"
	}
	return "application/octet-stream"
}
