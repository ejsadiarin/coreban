package note

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	"github.com/ejsadiarin/coreban/internal/attachment"
	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/feedlink"
	"github.com/ejsadiarin/coreban/internal/offline"
	"github.com/ejsadiarin/coreban/internal/reminder"
	"github.com/ejsadiarin/coreban/internal/weeks"
)

// ReminderRenderer shows reminder rows the way the owner sees their
// reminders now (reminder.Handler.Render).
type ReminderRenderer func(ctx context.Context, owner uuid.UUID, rows []dbgen.GetReminderRow) ([]reminder.Reminder, error)

// Store persists notes through the sqlc queries in
// internal/db/queries/notes.sql, which scope every statement by owner_id.
type Store struct {
	Pool *pgxpool.Pool
	// Reminders renders linked reminders.
	Reminders ReminderRenderer
	// Bucket holds attachment files; nil when none is configured.
	Bucket *attachment.Bucket
	// FilesQueued hears that a deleted note queued its attachments' files
	// for deletion (the attachment cleaner's Wake); nil for none.
	FilesQueued func()
	// Weeks is the clock weekly boards carry over by: archiving or
	// restoring a card through its note follows the weeks as any card
	// write does (ADR-0008).
	Weeks *weeks.Clock
}

func (s *Store) queries() *dbgen.Queries { return dbgen.New(s.Pool) }

// NewNote is a note about to be posted.
type NewNote struct {
	// ID is the note's id; IDGiven says the web picked it (ADR-0007), so
	// a note the owner already holds under it is a resend.
	ID      uuid.UUID
	IDGiven bool
	// PostedAt is when the web says the note was written (capped at now
	// by the database); nil is now.
	PostedAt *time.Time
}

func (n NewNote) postedAt() pgtype.Timestamptz {
	if n.PostedAt == nil {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: *n.PostedAt, Valid: true}
}

// existing returns the owner's note under a web-picked id, if the owner
// already holds one: a resend gets it back as it is.
func (s *Store) existing(ctx context.Context, owner uuid.UUID, n NewNote) (Note, bool, error) {
	if !n.IDGiven {
		return Note{}, false, nil
	}
	row, err := s.queries().GetNote(ctx, dbgen.GetNoteParams{ID: n.ID, OwnerID: owner})
	if errors.Is(err, pgx.ErrNoRows) {
		return Note{}, false, nil
	}
	if err != nil {
		return Note{}, false, err
	}
	out, err := s.one(ctx, owner, row)
	return out, true, err
}

// taken answers a create whose id was already taken when it was inserted:
// the owner's note under it (a resend that raced the first send), or
// offline.ErrIDTaken when another owner holds it.
func (s *Store) taken(ctx context.Context, owner uuid.UUID, n NewNote) (Note, bool, error) {
	out, found, err := s.existing(ctx, owner, NewNote{ID: n.ID, IDGiven: true})
	if err == nil && !found {
		err = offline.ErrIDTaken
	}
	return out, false, err
}

// errIDTaken tells a transaction's caller that its insert found the id
// taken.
var errIDTaken = errors.New("id taken")

// Post adds a note to the owner's feed at n.PostedAt: text (already clean,
// CleanText; empty for none), uploads (attachment ids, distinct, at most
// attachment.MaxPerNote, in album order), or both. Each upload must be
// the owner's, not yet posted (ErrNotYourUpload), and in the bucket at the
// size it declared (ErrNotUploaded). A reply names the note it answers in
// replyTo: one of the owner's notes that isn't archived (ErrReplyTarget);
// one the owner doesn't hold, which may have been permanently deleted
// while the reply waited to be sent, leaves it a plain note. It reports
// whether it created the note: a note the owner already holds under a
// web-picked id comes back as it is.
func (s *Store) Post(ctx context.Context, owner uuid.UUID, n NewNote, text string, uploads []uuid.UUID, replyTo *uuid.UUID) (Note, bool, error) {
	if out, found, err := s.existing(ctx, owner, n); found || err != nil {
		return out, false, err
	}
	if text == "" && len(uploads) == 0 {
		return Note{}, false, ErrTextRequired
	}
	if len(uploads) > 0 {
		if err := s.checkUploads(ctx, owner, uploads); err != nil {
			return Note{}, false, err
		}
	}
	var row dbgen.Note
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		if replyTo != nil {
			archived, err := q.LockReplyTarget(ctx, dbgen.LockReplyTargetParams{ID: *replyTo, OwnerID: owner})
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				replyTo = nil
			case err != nil:
				return err
			case archived:
				return ErrReplyTarget
			}
		}
		var err error
		row, err = q.CreateNote(ctx, dbgen.CreateNoteParams{
			ID: n.ID, OwnerID: owner, Body: pgtype.Text{String: text, Valid: text != ""},
			AttachmentCount: int16(len(uploads)), ReplyToID: optionalID(replyTo), PostedAt: n.postedAt(),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return errIDTaken
		}
		if err != nil || len(uploads) == 0 {
			return err
		}
		// Another post may have taken an upload since checkUploads.
		k, err := q.AttachToNote(ctx, dbgen.AttachToNoteParams{
			NoteID: pgtype.UUID{Bytes: row.ID, Valid: true}, OwnerID: owner, Ids: uploads,
		})
		if err == nil && k != int64(len(uploads)) {
			err = ErrNotYourUpload
		}
		return err
	})
	if errors.Is(err, errIDTaken) {
		return s.taken(ctx, owner, n)
	}
	if err != nil {
		return Note{}, false, err
	}
	out, err := s.one(ctx, owner, row)
	return out, true, err
}

// checkUploads makes sure every upload is the owner's, waiting, and whole
// in the bucket. It runs before the note's transaction: it calls the
// bucket, which shouldn't hold a transaction open.
func (s *Store) checkUploads(ctx context.Context, owner uuid.UUID, uploads []uuid.UUID) error {
	if s.Bucket == nil {
		return attachment.ErrNoBucket
	}
	rows, err := s.queries().ListUploads(ctx, dbgen.ListUploadsParams{OwnerID: owner, Ids: uploads})
	if err != nil {
		return err
	}
	if len(rows) != len(uploads) {
		return ErrNotYourUpload
	}
	// One round trip for all of them, not one per file.
	g, gctx := errgroup.WithContext(ctx)
	for _, a := range rows {
		g.Go(func() error {
			ok, err := s.Bucket.Uploaded(gctx, a)
			if err != nil {
				return fmt.Errorf("check upload %s: %w", a.ID, err)
			}
			if !ok {
				return ErrNotUploaded
			}
			return nil
		})
	}
	return g.Wait()
}

// PostRecord adds a note to the owner's feed at n.PostedAt showing the
// expense or income (feedlink.CrossService) the web just created in
// corefinance. coreban can't check recordID; a record already linked to
// one of the owner's notes is refused (ErrRecordTaken). It reports whether
// it created the note, as Post does.
func (s *Store) PostRecord(ctx context.Context, owner uuid.UUID, n NewNote, kind string, recordID uuid.UUID) (Note, bool, error) {
	if out, found, err := s.existing(ctx, owner, n); found || err != nil {
		return out, false, err
	}
	row, err := s.queries().CreateRecordNote(ctx, dbgen.CreateRecordNoteParams{
		ID: n.ID, OwnerID: owner, PostedAt: n.postedAt(),
		LinkKind: pgtype.Text{String: kind, Valid: true}, RecordID: pgtype.UUID{Bytes: recordID, Valid: true},
	})
	var pgErr *pgconn.PgError
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return s.taken(ctx, owner, n)
	case errors.As(err, &pgErr) && pgErr.Code == uniqueViolation && pgErr.ConstraintName == "notes_record_key":
		return Note{}, false, ErrRecordTaken
	case err != nil:
		return Note{}, false, err
	}
	out, err := s.one(ctx, owner, row)
	return out, true, err
}

const uniqueViolation = "23505"

// Span is the part of the feed one page is read from: the notes placed
// before the cursor (the newest of all, with none) within Scope (ScopeAll,
// ScopeBudget or ScopeNotes), at most Size of them. Archived notes are left
// out unless WithArchived (ADR-0006); OnlyPinned keeps only pinned notes,
// and OnlyPages only pages.
type Span struct {
	Before       *Cursor
	Scope        string
	WithArchived bool
	OnlyPinned   bool
	OnlyPages    bool
	Size         int
}

func (sp Span) cursor() (at pgtype.Timestamptz, seq pgtype.Int8) {
	if sp.Before != nil {
		at = pgtype.Timestamptz{Time: sp.Before.PostedAt, Valid: true}
		seq = pgtype.Int8{Int64: sp.Before.Seq, Valid: true}
	}
	return at, seq
}

func (sp Span) scope() pgtype.Text {
	return pgtype.Text{String: sp.Scope, Valid: sp.Scope != ScopeAll}
}

// Feed returns one page of the owner's feed: the newest notes of the span,
// oldest first. Links to attachments are signed only with links set: an
// admin's targeted read of another owner sees that they exist, never the
// files.
func (s *Store) Feed(ctx context.Context, owner uuid.UUID, sp Span, links bool) (Page, error) {
	at, seq := sp.cursor()
	rows, err := s.queries().ListNotes(ctx, dbgen.ListNotesParams{
		OwnerID: owner, BeforePostedAt: at, BeforeSeq: seq, Scope: sp.scope(),
		WithArchived: sp.WithArchived, OnlyPinned: sp.OnlyPinned, OnlyPages: sp.OnlyPages, RowLimit: int32(sp.Size + 1),
	})
	if err != nil {
		return Page{}, err
	}
	return s.page(ctx, owner, rows, sp.Size, links)
}

// Search returns one page of the owner's notes that match, as Feed pages
// all of them: those showing every one of words (CleanSearch), and those
// linking one of records, which the web matched live in corefinance
// (ADR-0003).
func (s *Store) Search(ctx context.Context, owner uuid.UUID, words []string, records []RecordRef, sp Span) (Page, error) {
	at, seq := sp.cursor()
	p := dbgen.SearchNotesParams{
		OwnerID: owner, BeforePostedAt: at, BeforeSeq: seq, Scope: sp.scope(),
		WithArchived: sp.WithArchived, OnlyPinned: sp.OnlyPinned, OnlyPages: sp.OnlyPages, RowLimit: int32(sp.Size + 1),
		Words: words, RecordKinds: []string{}, RecordIds: []uuid.UUID{},
	}
	for _, w := range words {
		p.Amounts = append(p.Amounts, searchAmount(w))
	}
	for _, r := range records {
		p.RecordKinds = append(p.RecordKinds, r.Kind)
		p.RecordIds = append(p.RecordIds, r.ID)
	}
	rows, err := s.queries().SearchNotes(ctx, p)
	if err != nil {
		return Page{}, fmt.Errorf("search notes: %w", err)
	}
	return s.page(ctx, owner, rows, sp.Size, true)
}

// page turns rows, newest first and one more than size when an older page
// exists, into a page.
func (s *Store) page(ctx context.Context, owner uuid.UUID, rows []dbgen.Note, size int, links bool) (Page, error) {
	var p Page
	if len(rows) > size {
		last := rows[size-1]
		older := Cursor{PostedAt: last.PostedAt.Time, Seq: last.Seq}.String()
		p.Older = &older
		rows = rows[:size]
	}
	slices.Reverse(rows)
	var err error
	if p.Notes, err = s.render(ctx, owner, rows, links); err != nil {
		return Page{}, err
	}
	return p, nil
}

// Sync gives each budget record a note on its own date (ADR-0005), in one
// transaction: a record without a note gets one at its PostedAt, and a note
// whose local date (in tz, an IANA name) isn't its record's moves to
// PostedAt, which must fall on the record's date. A timed record's note
// moves to PostedAt whenever it is elsewhere (coreban#30). A record named
// twice counts once. It reports how many notes it created and moved.
func (s *Store) Sync(ctx context.Context, owner uuid.UUID, tz string, records []SyncRecord) (created, moved int, err error) {
	p := dbgen.SyncRecordNotesParams{OwnerID: owner, Tz: tz}
	timed := dbgen.MoveTimedRecordNotesParams{OwnerID: owner}
	seen := map[[2]string]bool{}
	for _, r := range records {
		k := [2]string{r.Kind, r.ID.String()}
		if seen[k] {
			continue
		}
		seen[k] = true
		p.Ids = append(p.Ids, uuid.New())
		p.Kinds = append(p.Kinds, r.Kind)
		p.RecordIds = append(p.RecordIds, r.ID)
		p.PostedAts = append(p.PostedAts, pgtype.Timestamptz{Time: r.PostedAt, Valid: true})
		if r.Timed {
			timed.Kinds = append(timed.Kinds, r.Kind)
			timed.RecordIds = append(timed.RecordIds, r.ID)
			timed.PostedAts = append(timed.PostedAts, pgtype.Timestamptz{Time: r.PostedAt, Valid: true})
		}
	}
	if len(p.Ids) == 0 {
		return 0, 0, nil
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		rows, err := q.SyncRecordNotes(ctx, p)
		if err != nil {
			return err
		}
		for _, inserted := range rows {
			if inserted {
				created++
			} else {
				moved++
			}
		}
		// After the upsert, so a note it just placed or re-dated is
		// already where it belongs and isn't counted twice.
		if len(timed.RecordIds) > 0 {
			n, err := q.MoveTimedRecordNotes(ctx, timed)
			if err != nil {
				return err
			}
			moved += int(n)
		}
		return nil
	})
	if err != nil {
		return 0, 0, fmt.Errorf("sync budget notes: %w", err)
	}
	return created, moved, nil
}

// DeleteRecord deletes the note of one of the owner's budget records when
// the sync made it. A note posted from the Feed stays (ErrPostedFromFeed);
// a record with no note is ErrNotFound.
func (s *Store) DeleteRecord(ctx context.Context, owner uuid.UUID, kind string, recordID uuid.UUID) error {
	origin, err := s.queries().DeleteRecordNote(ctx, dbgen.DeleteRecordNoteParams{
		OwnerID: owner, LinkKind: pgtype.Text{String: kind, Valid: true},
		RecordID: pgtype.UUID{Bytes: recordID, Valid: true},
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotFound
	case err != nil:
		return err
	case origin != OriginBudget:
		return ErrPostedFromFeed
	}
	return nil
}

// Edit is a change to one note; nil fields are left as they are.
type Edit struct {
	// Text must already be clean (CleanText); empty clears it, which only
	// a note with attachments may do (ErrTextRequired).
	Text     *string
	Archived *bool
	// Pinned pins or unpins the note.
	Pinned *bool
	// Page makes the note a page, or a plain note again; a linked note
	// can't be one (ErrLinked), nor one with no text (ErrPageNeedsText).
	Page *bool
	// Front is the note's front matter, already clean (CleanFront). A new
	// date in it moves the note there in the feed, never past now; a
	// linked note has none (ErrLinked).
	Front *string
	// Snapshot is what the web last showed of an expense or income it
	// found gone: a JSON object, kept only if the note has none yet.
	Snapshot json.RawMessage
	// Base is the text Text was edited from, when the device sent it: an
	// edit made over a newer text is merged into it, line by line, and
	// where both changed the same lines the one that loses is kept as a
	// conflict copy (coreban#61). Without it, the newer text wins whole.
	Base *string
	// EditedAt is when the device made the edit, already capped at now
	// (offline.Time): text, archived, pinned and page change only where it is no
	// older than their last edit (ADR-0007).
	EditedAt time.Time
	// Admin gives the note an admin's length (MaxNoteText).
	Admin bool
}

// Note fields that keep an edit time.
const (
	fieldText     = "text"
	fieldArchived = "archived"
	fieldPinned   = "pinned"
	fieldPage     = "page"
	fieldFront    = "front"
)

// Edit applies e to one of the owner's notes, field by field: Text,
// Archived, Pinned and Page each change only when e.EditedAt is no older than
// that field's last edit, so the latest edit of each wins whatever order
// they arrive in.
// Archiving or restoring happens before a text change, so a note can be
// restored and edited at once, but an archived note's text can't change
// (ErrArchived) unless the edit was made before it was archived, and a
// linked note has none of its own (ErrLinked).
//
// Archiving a linked note archives its card, or deletes its reminder for
// good, in the same transaction. Restoring brings back a card that was
// archived along with the note; a deleted reminder stays deleted.
// Archiving an expense or income note changes only the note: the web has
// deleted the record in corefinance first (ADR-0003), and sends the
// content it last showed as the snapshot, which is kept whatever the
// edit time (the first snapshot wins).
func (s *Store) Edit(ctx context.Context, owner, id uuid.UUID, e Edit) (Note, error) {
	var row dbgen.Note
	var current time.Time
	if e.Archived != nil {
		var err error
		if current, err = s.Weeks.Current(ctx, owner); err != nil {
			return Note{}, err
		}
	}
	var zone *time.Location
	if e.Front != nil {
		var err error
		if zone, err = s.Weeks.Zones.Zone(ctx, owner); err != nil {
			return Note{}, fmt.Errorf("owner timezone: %w", err)
		}
	}
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		edit := func() error {
			cur, err := q.GetNoteForUpdate(ctx, dbgen.GetNoteForUpdateParams{ID: id, OwnerID: owner})
			if err != nil {
				return notFound(err)
			}
			row, err = s.edit(ctx, q, owner, id, cur, e, zone)
			return err
		}
		// Archiving or restoring may archive or restore a linked card: a
		// card write (weeks.Write), whose carry-over takes its cards before
		// the note is locked, the order a card delete takes them in.
		if e.Archived != nil {
			return weeks.Write(ctx, q, owner, current, edit)
		}
		return edit()
	})
	if err != nil {
		return Note{}, err
	}
	return s.one(ctx, owner, row)
}

// edit applies e to the locked note cur, in its transaction. zone, the
// owner's, is what a date in e.Front is read in.
func (s *Store) edit(ctx context.Context, q *dbgen.Queries, owner, id uuid.UUID, cur dbgen.Note, e Edit, zone *time.Location) (dbgen.Note, error) {
	times, err := offline.ParseEditTimes(cur.FieldEditedAt)
	if err != nil {
		return dbgen.Note{}, err
	}
	archivedAt, archivedCard := cur.ArchivedAt, cur.ArchivedCard
	if e.Archived != nil && times.Apply(fieldArchived, e.EditedAt) {
		switch {
		case *e.Archived && !archivedAt.Valid:
			archivedAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
			times[offline.ArchivedSince] = e.EditedAt
			if archivedCard, err = archiveRecord(ctx, q, owner, cur, e.EditedAt); err != nil {
				return dbgen.Note{}, err
			}
		case !*e.Archived && archivedAt.Valid:
			archivedAt = pgtype.Timestamptz{}
			if cur.ArchivedCard && cur.CardID.Valid {
				if err := q.RestoreCard(ctx, cur.CardID.Bytes); err != nil {
					return dbgen.Note{}, fmt.Errorf("restore card: %w", err)
				}
				if err := cardArchiveTimes(ctx, q, cur.CardID.Bytes, e.EditedAt, false); err != nil {
					return dbgen.Note{}, err
				}
			}
			archivedCard = false
		}
	}
	if e.Snapshot != nil {
		if !cur.RecordID.Valid {
			return dbgen.Note{}, ErrTakesNoSnapshot
		}
		if err := q.SaveRecordSnapshot(ctx, dbgen.SaveRecordSnapshotParams{
			ID: id, OwnerID: owner, Snapshot: e.Snapshot,
		}); err != nil {
			return dbgen.Note{}, fmt.Errorf("save snapshot: %w", err)
		}
	}
	pinnedAt := cur.PinnedAt
	if e.Pinned != nil && times.Apply(fieldPinned, e.EditedAt) {
		switch {
		case *e.Pinned && !pinnedAt.Valid:
			pinnedAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
		case !*e.Pinned:
			pinnedAt = pgtype.Timestamptz{}
		}
	}
	pageMadeAt := cur.PageMadeAt
	if e.Page != nil {
		if cur.LinkKind.Valid {
			return dbgen.Note{}, ErrLinked
		}
		if *e.Page && !cur.Body.Valid {
			return dbgen.Note{}, ErrPageNeedsText
		}
		if times.Apply(fieldPage, e.EditedAt) {
			switch {
			case *e.Page && !pageMadeAt.Valid:
				pageMadeAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
			case !*e.Page:
				pageMadeAt = pgtype.Timestamptz{}
			}
		}
	}
	front, postedAt := cur.Front, cur.PostedAt
	if e.Front != nil {
		if cur.LinkKind.Valid {
			return dbgen.Note{}, ErrLinked
		}
		if *e.Front != front && times.MadeWhileArchived(archivedAt.Valid, e.EditedAt) {
			return dbgen.Note{}, ErrArchived
		}
		if times.Apply(fieldFront, e.EditedAt) {
			was, dated := frontTime(front, zone)
			front = *e.Front
			at, ok := frontTime(front, zone)
			// A date that was there already moves nothing, whatever else
			// changed around it.
			if dated && at.Equal(was) {
				ok = false
			}
			if now := time.Now(); at.After(now) {
				at = now
			}
			// To the minute, so a note that stays where it is keeps its
			// seconds, and its place among those of the same minute.
			if ok && !at.Equal(postedAt.Time.Truncate(time.Minute)) {
				postedAt = pgtype.Timestamptz{Time: at, Valid: true}
			}
		}
	}
	body := cur.Body
	var aside *conflict
	if e.Text != nil {
		if cur.LinkKind.Valid {
			return dbgen.Note{}, ErrLinked
		}
		was := times[fieldText]
		r := resolveText(cur.Body.String, *e.Text, e.Base, times.Wins(fieldText, e.EditedAt))
		if r.change {
			// An edit made while the note was still live applies
			// even if it arrives after the archive.
			if times.MadeWhileArchived(archivedAt.Valid, e.EditedAt) {
				return dbgen.Note{}, ErrArchived
			}
			if r.text == "" && cur.AttachmentCount == 0 {
				return dbgen.Note{}, ErrTextRequired
			}
			if times.Wins(fieldText, e.EditedAt) {
				times[fieldText] = e.EditedAt
			}
			body = pgtype.Text{String: r.text, Valid: r.text != ""}
		}
		if r.aside != "" {
			at := e.EditedAt
			if r.asideIsCurrent {
				at = was
			}
			aside = &conflict{text: r.aside, at: at}
		}
	}
	// Only an edit of the text or of being a page is held to the limit: a
	// long note whose owner is no longer an admin can still be pinned or
	// archived.
	if limit := MaxNoteText(e.Admin); !pageMadeAt.Valid && (body != cur.Body || cur.PageMadeAt.Valid) &&
		utf8.RuneCountInString(body.String) > limit {
		return dbgen.Note{}, fmt.Errorf("a note holds at most %d characters; %w", limit, ErrTooLongForNote)
	}
	row, err := q.UpdateNote(ctx, dbgen.UpdateNoteParams{
		ID: id, OwnerID: owner, Body: body, ArchivedAt: archivedAt, ArchivedCard: archivedCard,
		FieldEditedAt: times.JSON(), PinnedAt: pinnedAt, PageMadeAt: pageMadeAt,
		Front: front, PostedAt: postedAt,
	})
	if err != nil || aside == nil {
		return row, err
	}
	// The same edit made again over the same text, by a vault pass that was
	// cut short, keeps one copy.
	base := ""
	if e.Base != nil {
		base = *e.Base
	}
	copyID := uuid.NewSHA1(id, []byte(base+"\x00"+aside.text))
	if _, err := keepConflict(ctx, q, owner, id, copyID, pageMadeAt.Valid, e.Admin, *aside); err != nil {
		return dbgen.Note{}, err
	}
	return row, nil
}

// archiveRecord does to a note's record what archiving the note does: its
// card is archived (reporting whether this did it), its reminder deleted.
// The record goes first, so the note is never archived while its record
// lives on.
func archiveRecord(ctx context.Context, q *dbgen.Queries, owner uuid.UUID, n dbgen.Note, at time.Time) (bool, error) {
	switch {
	case n.CardID.Valid:
		rows, err := q.ArchiveLinkedCard(ctx, dbgen.ArchiveLinkedCardParams{ID: n.CardID.Bytes, OwnerID: owner})
		if err != nil {
			return false, fmt.Errorf("archive card: %w", err)
		}
		if rows > 0 {
			if err := cardArchiveTimes(ctx, q, n.CardID.Bytes, at, true); err != nil {
				return false, err
			}
		}
		return rows > 0, nil
	case n.ReminderID.Valid:
		if err := q.DeleteLinkedReminder(ctx, dbgen.DeleteLinkedReminderParams{ID: n.ReminderID.Bytes, OwnerID: owner}); err != nil {
			return false, fmt.Errorf("delete reminder: %w", err)
		}
	}
	return false, nil
}

// cardArchiveTimes gives a card its note archived (archived) or restored
// at at the edit time of that, as if the card had been edited, so a
// delayed edit of the card's own made before then can't undo it.
func cardArchiveTimes(ctx context.Context, q *dbgen.Queries, card uuid.UUID, at time.Time, archived bool) error {
	times := offline.EditTimes{fieldArchived: at}
	if archived {
		times[offline.ArchivedSince] = at
	}
	err := q.MergeCardArchiveTimes(ctx, dbgen.MergeCardArchiveTimesParams{
		ID: card, Times: times.JSON(), At: pgtype.Timestamptz{Time: at, Valid: true},
	})
	if err != nil {
		return fmt.Errorf("card edit times: %w", err)
	}
	return nil
}

// Delete permanently deletes one of the owner's notes. Its attachments'
// rows go with it, and their files are queued for the cleaner in the same
// transaction (ADR-0004).
func (s *Store) Delete(ctx context.Context, owner, id uuid.UUID) error {
	attached, err := s.queries().DeleteNote(ctx, dbgen.DeleteNoteParams{ID: id, OwnerID: owner})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if attached > 0 && s.FilesQueued != nil {
		s.FilesQueued()
	}
	return nil
}

// Get reads one of the owner's notes, archived or not, as the Feed shows
// it (ErrNotFound when it isn't theirs).
func (s *Store) Get(ctx context.Context, owner, id uuid.UUID) (Note, error) {
	row, err := s.queries().GetNote(ctx, dbgen.GetNoteParams{ID: id, OwnerID: owner})
	if err != nil {
		return Note{}, notFound(err)
	}
	return s.one(ctx, owner, row)
}

func (s *Store) one(ctx context.Context, owner uuid.UUID, row dbgen.Note) (Note, error) {
	notes, err := s.render(ctx, owner, []dbgen.Note{row}, true)
	if err != nil {
		return Note{}, err
	}
	return notes[0], nil
}

// render turns rows into notes, reading every linked record live in one
// query per kind, and a deleted one from its note's snapshot, and gives
// each reply the note it quotes. links signs attachment links (see Feed).
func (s *Store) render(ctx context.Context, owner uuid.UUID, rows []dbgen.Note, links bool) ([]Note, error) {
	out, err := s.renderNotes(ctx, owner, rows, links)
	if err != nil {
		return nil, err
	}
	return out, s.quote(ctx, owner, rows, out, links)
}

// quote fills in each reply's ReplyTo, reading every quoted note in one
// query and rendering them together. A quoted note carries no quote of its
// own.
func (s *Store) quote(ctx context.Context, owner uuid.UUID, rows []dbgen.Note, out []Note, links bool) error {
	var ids []uuid.UUID
	for _, r := range rows {
		if r.ReplyToID.Valid {
			ids = append(ids, r.ReplyToID.Bytes)
		}
	}
	quoted := map[uuid.UUID]*Note{}
	if len(ids) > 0 {
		qrows, err := s.queries().ListQuotedNotes(ctx, dbgen.ListQuotedNotesParams{OwnerID: owner, Ids: ids})
		if err != nil {
			return err
		}
		notes, err := s.renderNotes(ctx, owner, qrows, links)
		if err != nil {
			return err
		}
		for i := range notes {
			quoted[notes[i].ID] = &notes[i]
		}
	}
	for i, r := range rows {
		if !r.IsReply {
			continue
		}
		q := &Quote{}
		if r.ReplyToID.Valid {
			q.Note = quoted[r.ReplyToID.Bytes]
		}
		q.Deleted = q.Note == nil
		out[i].ReplyTo = q
	}
	return nil
}

func optionalID(id *uuid.UUID) pgtype.UUID {
	if id == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: *id, Valid: true}
}

// renderNotes is render without the quotes.
func (s *Store) renderNotes(ctx context.Context, owner uuid.UUID, rows []dbgen.Note, links bool) ([]Note, error) {
	var reminderIDs, cardIDs, attachedIDs []uuid.UUID
	for _, r := range rows {
		if r.AttachmentCount > 0 {
			attachedIDs = append(attachedIDs, r.ID)
		}
		if r.ReminderID.Valid {
			reminderIDs = append(reminderIDs, r.ReminderID.Bytes)
		}
		if r.CardID.Valid {
			cardIDs = append(cardIDs, r.CardID.Bytes)
		}
	}
	q := s.queries()

	// Live and snapshot reminders render together: one owner view for all.
	var reminderRows []dbgen.GetReminderRow
	reminderAt := map[int]int{} // note index → reminderRows index
	if len(reminderIDs) > 0 {
		live, err := q.ListNoteReminders(ctx, dbgen.ListNoteRemindersParams{OwnerID: owner, Ids: reminderIDs})
		if err != nil {
			return nil, err
		}
		byID := map[uuid.UUID]dbgen.GetReminderRow{}
		for _, r := range live {
			byID[r.ID] = dbgen.GetReminderRow(r)
		}
		for i, r := range rows {
			if lr, ok := byID[r.ReminderID.Bytes]; ok && r.ReminderID.Valid {
				reminderAt[i] = len(reminderRows)
				reminderRows = append(reminderRows, lr)
			}
		}
	}
	for i, r := range rows {
		if r.LinkKind.String != feedlink.KindReminder || r.ReminderID.Valid || r.Snapshot == nil {
			continue
		}
		var snap dbgen.GetReminderRow
		if err := json.Unmarshal(r.Snapshot, &snap); err != nil {
			return nil, fmt.Errorf("note %s: reminder snapshot: %w", r.ID, err)
		}
		reminderAt[i] = len(reminderRows)
		reminderRows = append(reminderRows, snap)
	}
	var reminders []reminder.Reminder
	if len(reminderRows) > 0 {
		var err error
		if reminders, err = s.Reminders(ctx, owner, reminderRows); err != nil {
			return nil, err
		}
	}

	cards := map[uuid.UUID]dbgen.ListNoteCardsRow{}
	if len(cardIDs) > 0 {
		live, err := q.ListNoteCards(ctx, dbgen.ListNoteCardsParams{OwnerID: owner, Ids: cardIDs})
		if err != nil {
			return nil, err
		}
		for _, c := range live {
			cards[c.ID] = c
		}
	}
	details, err := noteCardDetails(ctx, q, owner, cardIDs)
	if err != nil {
		return nil, err
	}

	attached := map[uuid.UUID][]attachment.View{}
	if len(attachedIDs) > 0 {
		all, err := q.ListNoteAttachments(ctx, dbgen.ListNoteAttachmentsParams{OwnerID: owner, NoteIds: attachedIDs})
		if err != nil {
			return nil, err
		}
		views, err := attachment.Render(ctx, s.Bucket, all, links)
		if err != nil {
			return nil, err
		}
		for i, a := range all {
			attached[a.NoteID.Bytes] = append(attached[a.NoteID.Bytes], views[i])
		}
	}

	out := make([]Note, len(rows))
	for i, r := range rows {
		n := Note{
			ID: r.ID, Text: r.Body.String, Attachments: attached[r.ID],
			PostedAt: r.PostedAt.Time, Origin: r.Origin, Front: r.Front,
			CreatedAt: r.CreatedAt.Time, UpdatedAt: r.UpdatedAt.Time,
		}
		if r.ArchivedAt.Valid {
			at := r.ArchivedAt.Time
			n.ArchivedAt = &at
		}
		if r.PinnedAt.Valid {
			at := r.PinnedAt.Time
			n.PinnedAt = &at
		}
		if r.PageMadeAt.Valid {
			at := r.PageMadeAt.Time
			n.PageMadeAt = &at
		}
		if r.LinkKind.Valid {
			l := &Link{Kind: r.LinkKind.String}
			switch l.Kind {
			case feedlink.KindReminder:
				l.Deleted = !r.ReminderID.Valid
				if j, ok := reminderAt[i]; ok {
					l.Reminder = &reminders[j]
				}
			case feedlink.KindExpense, feedlink.KindIncome:
				id := uuid.UUID(r.RecordID.Bytes)
				l.RecordID = &id
				l.Deleted = r.Snapshot != nil
				if l.Kind == feedlink.KindExpense {
					l.Expense = r.Snapshot
				} else {
					l.Income = r.Snapshot
				}
			case feedlink.KindCard:
				l.Deleted = !r.CardID.Valid
				c, ok := cards[r.CardID.Bytes]
				if !r.CardID.Valid && r.Snapshot != nil {
					if err := json.Unmarshal(r.Snapshot, &c); err != nil {
						return nil, fmt.Errorf("note %s: card snapshot: %w", r.ID, err)
					}
					ok = true
				}
				if ok {
					l.Card = cardOf(c)
					if r.CardID.Valid {
						d := details[r.CardID.Bytes]
						l.Card.Labels, l.Card.Due, l.Card.Description = d.labels, d.due, d.description
					}
				}
			}
			n.Link = l
		}
		out[i] = n
	}
	return out, nil
}

// cardDetail is what a live card's note shows beyond where it is.
type cardDetail struct {
	labels      []CardLabel
	due         *CardDue
	description string
}

// noteCardDetails reads the labels, due and description of the owner's
// cards among ids.
func noteCardDetails(ctx context.Context, q *dbgen.Queries, owner uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]cardDetail, error) {
	out := map[uuid.UUID]cardDetail{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.ListNoteCardDetails(ctx, dbgen.ListNoteCardDetailsParams{OwnerID: owner, Ids: ids})
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		d := cardDetail{description: r.Description}
		switch {
		case r.DueAt.Valid:
			at := r.DueAt.Time.UTC()
			d.due = &CardDue{At: &at}
		case r.DueDate.Valid:
			d.due = &CardDue{Date: r.DueDate.Time.Format("2006-01-02")}
		}
		if d.due != nil && r.DueStart.Valid {
			d.due.Start = r.DueStart.Time.Format("2006-01-02")
		}
		out[r.ID] = d
	}
	labels, err := q.ListNoteCardLabels(ctx, dbgen.ListNoteCardLabelsParams{OwnerID: owner, Ids: ids})
	if err != nil {
		return nil, err
	}
	for _, l := range labels {
		d := out[l.CardID]
		var color *string
		if l.Color.Valid {
			c := l.Color.String
			color = &c
		}
		d.labels = append(d.labels, CardLabel{ID: l.ID, Name: l.Name, Color: color})
		out[l.CardID] = d
	}
	return out, nil
}

func cardOf(c dbgen.ListNoteCardsRow) *Card {
	out := &Card{
		ID: c.ID, BoardID: c.BoardID, BoardName: c.BoardName, ColumnName: c.ColumnName,
		Status: c.Status, Title: c.Title,
	}
	if c.ArchivedAt.Valid {
		at := c.ArchivedAt.Time
		out.ArchivedAt = &at
	}
	return out
}

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// MaxDaysRange is the most days one Days read covers: a month view with
// room to spare.
const MaxDaysRange = 62

// Days lists the dates, from first to last inclusive and counted in loc,
// on which the owner has a note that isn't archived, of any kind and in
// date order ("2026-11-05"). The Feed's calendar marks them.
func (s *Store) Days(ctx context.Context, owner uuid.UUID, loc *time.Location, first, last time.Time) ([]string, error) {
	from := time.Date(first.Year(), first.Month(), first.Day(), 0, 0, 0, 0, loc)
	before := time.Date(last.Year(), last.Month(), last.Day()+1, 0, 0, 0, 0, loc)
	rows, err := s.queries().ListNoteDays(ctx, dbgen.ListNoteDaysParams{
		Tz:       loc.String(),
		OwnerID:  owner,
		FromAt:   pgtype.Timestamptz{Time: from, Valid: true},
		BeforeAt: pgtype.Timestamptz{Time: before, Valid: true},
	})
	if err != nil {
		return nil, fmt.Errorf("list note days: %w", err)
	}
	days := make([]string, 0, len(rows))
	for _, d := range rows {
		days = append(days, d.Time.Format(time.DateOnly))
	}
	return days, nil
}
