package export

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ejsadiarin/coreban/internal/attachment"
	"github.com/ejsadiarin/coreban/internal/board"
	"github.com/ejsadiarin/coreban/internal/calfeed"
	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/note"
	"github.com/ejsadiarin/coreban/internal/offline"
	"github.com/ejsadiarin/coreban/internal/reminder"
	"github.com/ejsadiarin/coreban/internal/weeks"
)

const (
	StatusImported = "imported"
	StatusFailed   = "failed"
)

// Result is the shared part result (coregateway ADR-0008). A failed import
// wrote nothing; Errors says why. Warnings name what an import left out.
type Result struct {
	Part     string            `json:"part"`
	Format   string            `json:"format"`
	Version  int               `json:"version"`
	DryRun   bool              `json:"dry_run"`
	Status   string            `json:"status"`
	Counts   map[string]*Count `json:"counts"`
	Errors   []Problem         `json:"errors"`
	Warnings []Problem         `json:"warnings"`
}

type Count struct {
	Created int `json:"created"`
	Skipped int `json:"skipped"`
}

type Problem struct {
	Entity string     `json:"entity"`
	ID     *uuid.UUID `json:"id,omitempty"`
	Reason string     `json:"reason"`
}

// failure is a problem with the file, not the service: it fails the part.
type failure struct{ problems []Problem }

func (f *failure) Error() string { return fmt.Sprintf("%d import errors", len(f.problems)) }

func fail(entity string, id uuid.UUID, reason string) error {
	return &failure{problems: []Problem{{Entity: entity, ID: &id, Reason: reason}}}
}

// rowFailure turns a constraint or data error on one row into a failure
// naming it; anything else is the service's own error.
func rowFailure(entity string, id uuid.UUID, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (strings.HasPrefix(pgErr.Code, "22") || strings.HasPrefix(pgErr.Code, "23")) {
		return fail(entity, id, pgErr.Message)
	}
	return err
}

// Store exports and imports one owner's kanban part.
type Store struct {
	Pool *pgxpool.Pool
	// Bucket holds attachment files; nil means none are there.
	Bucket *attachment.Bucket
	// Cap is how many reminders one owner may have (0: no limit). A func,
	// so it reads the configured cap set after wiring.
	Cap func() int
	Now func() time.Time
	// Weeks says which week it is for an owner: cards carry over to it
	// before an export reads them and after an import writes them.
	Weeks *weeks.Clock
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Export is the owner's kanban part.
func (s *Store) Export(ctx context.Context, owner uuid.UUID, secrets bool) (*Part, error) {
	q := dbgen.New(s.Pool)
	// Cards are read in the week they are in now (ADR-0008).
	current, err := s.Weeks.Current(ctx, owner)
	if err != nil {
		return nil, err
	}
	if err := weeks.CarryOver(ctx, q, owner, current); err != nil {
		return nil, err
	}
	boards, err := q.PartBoards(ctx, owner)
	if err != nil {
		return nil, err
	}
	columns, err := q.PartColumns(ctx, owner)
	if err != nil {
		return nil, err
	}
	labels, err := q.PartLabels(ctx, owner)
	if err != nil {
		return nil, err
	}
	cards, err := q.PartCards(ctx, owner)
	if err != nil {
		return nil, err
	}
	boardWeeks, err := q.PartBoardWeeks(ctx, owner)
	if err != nil {
		return nil, err
	}
	cardLabels, err := q.PartCardLabels(ctx, owner)
	if err != nil {
		return nil, err
	}
	templates, err := q.PartTemplates(ctx, owner)
	if err != nil {
		return nil, err
	}
	templateLabels, err := q.PartTemplateLabels(ctx, owner)
	if err != nil {
		return nil, err
	}
	reminders, err := q.PartReminders(ctx, owner)
	if err != nil {
		return nil, err
	}
	notes, err := q.PartNotes(ctx, owner)
	if err != nil {
		return nil, err
	}
	attachments, err := q.PartAttachments(ctx, owner)
	if err != nil {
		return nil, err
	}

	data := Data{Boards: []Board{}, Reminders: []Reminder{}, Notes: []Note{}}
	byBoard := map[uuid.UUID]*Board{}
	for _, b := range boards {
		data.Boards = append(data.Boards, Board{ID: b.ID, Name: b.Name, Cadence: b.Cadence, Columns: []Column{},
			Labels: []Label{}, Cards: []Card{}, Weeks: []Week{}, CreatedAt: stamp(b.CreatedAt), UpdatedAt: stamp(b.UpdatedAt)})
	}
	for i := range data.Boards {
		byBoard[data.Boards[i].ID] = &data.Boards[i]
	}
	// Columns come in board order; the part numbers them 0..n-1 in it, so
	// decimal positions (ADR-0007) keep the file's integer positions.
	for _, c := range columns {
		b := byBoard[c.BoardID]
		b.Columns = append(b.Columns, Column{ID: c.ID, Name: c.Name, Status: c.Status,
			Position: int32(len(b.Columns)), CreatedAt: stamp(c.CreatedAt)})
	}
	for _, l := range labels {
		b := byBoard[l.BoardID]
		b.Labels = append(b.Labels, Label{ID: l.ID, Name: l.Name, Color: text(l.Color), CreatedAt: stamp(l.CreatedAt)})
	}
	for _, w := range boardWeeks {
		b := byBoard[w.BoardID]
		b.Weeks = append(b.Weeks, Week{Week: dateOf(w.Week), Goal: text(w.Goal), Retro: text(w.Retro)})
	}
	labelsOf := map[uuid.UUID][]uuid.UUID{}
	for _, cl := range cardLabels {
		labelsOf[cl.CardID] = append(labelsOf[cl.CardID], cl.LabelID)
	}
	for _, tl := range templateLabels {
		labelsOf[tl.TemplateID] = append(labelsOf[tl.TemplateID], tl.LabelID)
	}
	for _, t := range templates {
		b := byBoard[t.BoardID]
		tp := Template{ID: t.ID, Name: t.Name, Title: t.Title, Description: t.Description,
			Labels: nonNil(labelsOf[t.ID]), ColumnID: optUUID(t.ColumnID), CreatedAt: stamp(t.CreatedAt), UpdatedAt: stamp(t.UpdatedAt)}
		if err := json.Unmarshal(t.Reminders, &tp.Reminders); err != nil {
			return nil, err
		}
		b.Templates = append(b.Templates, tp)
	}
	blocks, err := q.PartCardBlocks(ctx, owner)
	if err != nil {
		return nil, err
	}
	blockersOf := map[uuid.UUID][]uuid.UUID{}
	for _, l := range blocks {
		blockersOf[l.CardID] = append(blockersOf[l.CardID], l.BlockedByID)
	}
	for _, k := range cards {
		b := byBoard[k.BoardID]
		card := Card{ID: k.ID, ColumnID: k.ColumnID, Title: k.Title, Description: k.Description, Position: k.Position,
			DueAt: stamp(k.DueAt), ArchivedAt: stamp(k.ArchivedAt), Labels: nonNil(labelsOf[k.ID]),
			CreatedAt: stamp(k.CreatedAt), UpdatedAt: stamp(k.UpdatedAt)}
		if k.DueDate.Valid {
			d := dateOf(k.DueDate)
			card.DueDate = &d
		}
		if k.DueStart.Valid {
			d := dateOf(k.DueStart)
			card.DueStart = &d
		}
		if k.ParentID.Valid {
			parent := uuid.UUID(k.ParentID.Bytes)
			card.ParentID = &parent
		}
		card.BlockedBy = blockersOf[k.ID]
		times, err := offline.ParseEditTimes(k.FieldEditedAt)
		if err != nil {
			return nil, fmt.Errorf("card %s: %w", k.ID, err)
		}
		if _, planned := times[fieldWeek]; planned {
			card.Week.Set = true
			if k.Week.Valid {
				w := dateOf(k.Week)
				card.Week.Week = &w
			}
		}
		card.Weeks, card.Slipped = datesOf(k.Weeks), datesOf(k.Slipped)
		b.Cards = append(b.Cards, card)
	}
	for _, r := range reminders {
		sched, err := reminder.ExportSchedule(r)
		if err != nil {
			return nil, fmt.Errorf("reminder %s: %w", r.ID, err)
		}
		data.Reminders = append(data.Reminders, Reminder{ID: r.ID, Message: r.Message, CardID: optUUID(r.CardID),
			Schedule: sched, Zone: text(r.NextTz), NextAt: stamp(r.NextFireAt), LastSentAt: stamp(r.LastDeliveryAt),
			LastSentLate: r.LastDeliveryLate, CreatedAt: stamp(r.CreatedAt)})
	}
	filesOf := map[uuid.UUID][]Attachment{}
	for _, a := range attachments {
		filesOf[a.NoteID.Bytes] = append(filesOf[a.NoteID.Bytes], Attachment{ID: a.ID, Position: a.Position.Int16,
			Kind: a.Kind, ContentType: a.ContentType, SizeBytes: a.SizeBytes, Width: int4(a.Width), Height: int4(a.Height),
			PosterBytes: int8(a.PosterBytes), Name: text(a.Name), CreatedAt: stamp(a.CreatedAt)})
	}
	for _, n := range notes {
		note := Note{ID: n.ID, Body: text(n.Body), ArchivedCard: n.ArchivedCard, ArchivedAt: stamp(n.ArchivedAt),
			PinnedAt: stamp(n.PinnedAt), PageMadeAt: stamp(n.PageMadeAt), Front: n.Front, PostedAt: n.PostedAt.Time.UTC(), Origin: n.Origin, IsReply: n.IsReply, ReplyTo: optUUID(n.ReplyToID),
			Attachments: nonNilFiles(filesOf[n.ID]), CreatedAt: stamp(n.CreatedAt), UpdatedAt: stamp(n.UpdatedAt)}
		if n.LinkKind.Valid {
			note.Link = &Link{Kind: n.LinkKind.String, ReminderID: optUUID(n.ReminderID), CardID: optUUID(n.CardID),
				RecordID: optUUID(n.RecordID)}
		}
		if len(n.Snapshot) > 0 {
			note.Snapshot = cleanSnapshot(n.Snapshot, nil)
		}
		data.Notes = append(data.Notes, note)
	}

	if data.Quests, err = questsOf(ctx, q, owner); err != nil {
		return nil, err
	}

	if secrets {
		feeds, err := q.PartCalendarFeeds(ctx, owner)
		if err != nil {
			return nil, err
		}
		data.Calendars = []Calendar{}
		for _, f := range feeds {
			c := Calendar{ID: f.ID, Name: f.Name, Shown: f.Shown, Address: f.Address, CreatedAt: stamp(f.CreatedAt)}
			if f.Color.Valid {
				c.Color = &f.Color.String
			}
			data.Calendars = append(data.Calendars, c)
		}
	}

	slog.Info("export.Store.Export: completed", "owner", owner, "boards", len(data.Boards),
		"reminders", len(data.Reminders), "notes", len(data.Notes))
	return &Part{Schema: PartSchema, Format: PartFormat, Version: PartVersion,
		ExportedAt: s.now().UTC().Truncate(time.Second), Source: PartSource{Service: "coreban"}, Data: data}, nil
}

// Import loads a kanban part into the owner's data in one transaction, all
// or nothing (coregateway ADR-0008). Ids are kept, unless the file is
// another account's: then every row gets an id derived from the owner (see
// adopt). A row the owner already has is skipped. A dry run rolls back. The error is the service's; a problem with the file is a
// failed result.
func (s *Store) Import(ctx context.Context, owner uuid.UUID, data *Data, version int, dryRun bool, opts ImportOptions) (*Result, error) {
	res := &Result{Part: PartName, Format: PartFormat, Version: version, DryRun: dryRun, Status: StatusImported,
		Counts: map[string]*Count{"boards": {}, "columns": {}, "labels": {}, "cards": {}, "templates": {}, "weeks": {}, "reminders": {}, "notes": {}, "attachments": {}, "calendars": {}, "quests": {}},
		Errors: []Problem{}, Warnings: []Problem{}}

	// The files stream to the bucket before the transaction opens, so a
	// long upload holds no transaction or lock; the rows, and the quota
	// check that counts them, are written in one transaction after.
	in := &importer{store: s, q: dbgen.New(s.Pool), owner: owner, data: data, res: res, now: s.now(), dryRun: dryRun,
		files: opts.Files, quota: opts.Quota, admin: opts.Admin, original: map[uuid.UUID]uuid.UUID{}, present: map[uuid.UUID]bool{},
		wanted: map[string]want{}, arrived: map[string]bool{}, queued: map[string]bool{}}
	err := in.prepare(ctx)
	var tx pgx.Tx
	if err == nil {
		if tx, err = s.Pool.Begin(ctx); err != nil {
			return nil, err
		}
		defer tx.Rollback(ctx)
		in.q = dbgen.New(tx)
		err = in.write(ctx)
	}
	var f *failure
	switch {
	case errors.As(err, &f):
		res.Status, res.Errors, res.Warnings = StatusFailed, f.problems, []Problem{}
		for _, c := range res.Counts {
			*c = Count{}
		}
		return res, nil
	case err != nil:
		return nil, err
	}
	if dryRun {
		return res, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	slog.Info("export.Store.Import: completed", "owner", owner, "version", version)
	return res, nil
}

// ImportOptions are what an import brings besides the part.
type ImportOptions struct {
	// Files is the files sent after the part, if any, read once in order.
	Files Files
	// Quota is how many attachment bytes the owner may store (0: none).
	Quota int64
	// Admin gives the import an admin's limit for each file.
	Admin bool
}

// Files is the attachment files sent with an import, as they arrive. Each
// is named by the ids in the file (before a copy derives new ones): "<id>"
// and "<id>.poster".
type Files interface {
	// Next is the next file, or io.EOF after the last. Its reader is good
	// until the next call.
	Next() (name string, body io.Reader, err error)
}

// ErrTooLarge is an import whose files add up to more than the owner's
// quota: it was refused while reading, and nothing it sent was kept.
var ErrTooLarge = errors.New("the attachments in this import add up to more than your storage")

// StreamError is the request breaking off while its files were read.
type StreamError struct{ Err error }

func (e *StreamError) Error() string { return "reading the import's files: " + e.Err.Error() }
func (e *StreamError) Unwrap() error { return e.Err }

// UploadLease is how long an import's uploaded files are kept from the
// cleaner while it runs. An import that doesn't commit leaves them queued,
// and they are deleted once it runs out. It counts from each file's upload
// and outlasts the gateway's limit on an import, twelve hours.
const UploadLease = 13 * time.Hour

type importer struct {
	store  *Store
	q      *dbgen.Queries
	owner  uuid.UUID
	data   *Data
	res    *Result
	now    time.Time
	dryRun bool
	files  Files
	quota  int64
	admin  bool
	// original is a copied attachment's id in the file, by its new id.
	original map[uuid.UUID]uuid.UUID
	// existing is the notes the owner already has, skipped whole.
	existing map[uuid.UUID]bool
	// present is the attachments whose files are in storage already.
	present map[uuid.UUID]bool
	// wanted is the files the import still needs, by name; arrived those
	// that came (and, unless a dry run, were uploaded).
	wanted  map[string]want
	arrived map[string]bool
	// queued is the keys this import uploaded, queued for the cleaner;
	// kept those whose attachment rows it wrote.
	queued map[string]bool
	kept   []string
}

// want is a file the import needs: where it goes and what it must be.
type want struct {
	key, contentType string
	size             int64
	poster           bool
	att              Attachment
}

func (in *importer) count(entity string, rows int64) {
	if rows > 0 {
		in.res.Counts[entity].Created++
	} else {
		in.res.Counts[entity].Skipped++
	}
}

func (in *importer) warn(entity string, id uuid.UUID, reason string) {
	in.res.Warnings = append(in.res.Warnings, Problem{Entity: entity, ID: &id, Reason: reason})
}

// prepare checks the file, settles its ids, and streams its files to the
// bucket, outside any transaction.
func (in *importer) prepare(ctx context.Context) error {
	if err := in.checkIDs(); err != nil {
		return err
	}
	if err := in.adopt(ctx); err != nil {
		return err
	}
	if err := in.checkForeign(ctx); err != nil {
		return err
	}
	if err := in.plan(ctx); err != nil {
		return err
	}
	return in.stream(ctx)
}

// write writes the rows in the import's transaction, all or nothing.
func (in *importer) write(ctx context.Context) error {
	if err := in.boards(ctx); err != nil {
		return err
	}
	if err := in.reminders(ctx); err != nil {
		return err
	}
	if err := in.notes(ctx); err != nil {
		return err
	}
	if err := in.calendars(ctx); err != nil {
		return err
	}
	if err := in.quests(ctx); err != nil {
		return err
	}
	return in.keep(ctx)
}

// checkIDs refuses a file with a missing or repeated id.
func (in *importer) checkIDs() error {
	seen := map[uuid.UUID]bool{}
	check := func(entity string, id uuid.UUID) error {
		if id == uuid.Nil {
			return fail(entity, id, "id is missing")
		}
		if seen[id] {
			return fail(entity, id, "id appears more than once in the file")
		}
		seen[id] = true
		return nil
	}
	for _, b := range in.data.Boards {
		if err := check("board", b.ID); err != nil {
			return err
		}
		for _, c := range b.Columns {
			if err := check("column", c.ID); err != nil {
				return err
			}
		}
		for _, l := range b.Labels {
			if err := check("label", l.ID); err != nil {
				return err
			}
		}
		for _, k := range b.Cards {
			if err := check("card", k.ID); err != nil {
				return err
			}
		}
		for _, t := range b.Templates {
			if err := check("template", t.ID); err != nil {
				return err
			}
		}
	}
	for _, r := range in.data.Reminders {
		if err := check("reminder", r.ID); err != nil {
			return err
		}
	}
	for _, c := range in.data.Calendars {
		if err := check("calendar", c.ID); err != nil {
			return err
		}
	}
	for _, q := range in.data.Quests {
		if err := check("quest", q.ID); err != nil {
			return err
		}
	}
	for _, n := range in.data.Notes {
		if err := check("note", n.ID); err != nil {
			return err
		}
		for _, a := range n.Attachments {
			if err := check("attachment", a.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// ids is every id the file's rows have.
func (d *Data) ids() []uuid.UUID {
	var out []uuid.UUID
	for _, b := range d.Boards {
		out = append(out, b.ID)
		for _, c := range b.Columns {
			out = append(out, c.ID)
		}
		for _, l := range b.Labels {
			out = append(out, l.ID)
		}
		for _, k := range b.Cards {
			out = append(out, k.ID)
		}
		for _, t := range b.Templates {
			out = append(out, t.ID)
		}
	}
	for _, r := range d.Reminders {
		out = append(out, r.ID)
	}
	for _, c := range d.Calendars {
		out = append(out, c.ID)
	}
	for _, q := range d.Quests {
		out = append(out, q.ID)
	}
	for _, n := range d.Notes {
		out = append(out, n.ID)
		for _, a := range n.Attachments {
			out = append(out, a.ID)
		}
	}
	return out
}

// adopt decides whether the file is a copy of another account's data and,
// if so, gives every row the id it derives for this owner, links and all
// (coregateway ADR-0008). It is a copy when any of its ids is held by
// another account, or when the owner already holds any derived id (an
// earlier copy of it). Otherwise the ids are kept, so restoring into the
// same account is unchanged. A copied attachment's file stays with its
// account, so it is left out like any file that isn't in storage.
func (in *importer) adopt(ctx context.Context) error {
	ids := in.data.ids()
	if len(ids) == 0 {
		return nil
	}
	foreign, err := in.q.PartForeignIDs(ctx, dbgen.PartForeignIDsParams{OwnerID: in.owner, BoardIds: ids,
		ColumnIds: ids, LabelIds: ids, CardIds: ids, TemplateIds: ids, ReminderIds: ids, NoteIds: ids, AttachmentIds: ids,
		CalendarIds: ids, QuestIds: ids})
	if err != nil {
		return err
	}
	if len(foreign) == 0 {
		derived := make([]uuid.UUID, len(ids))
		for i, id := range ids {
			derived[i] = DeriveID(in.owner, id)
		}
		copied, err := in.q.PartOwnIDs(ctx, dbgen.PartOwnIDsParams{OwnerID: in.owner, Ids: derived})
		if err != nil {
			return err
		}
		if len(copied) == 0 {
			return nil
		}
	}

	to := func(id uuid.UUID) uuid.UUID { return DeriveID(in.owner, id) }
	toOpt := func(id *uuid.UUID) *uuid.UUID {
		if id == nil {
			return nil
		}
		v := to(*id)
		return &v
	}
	for i := range in.data.Boards {
		b := &in.data.Boards[i]
		b.ID = to(b.ID)
		for j := range b.Columns {
			b.Columns[j].ID = to(b.Columns[j].ID)
		}
		for j := range b.Labels {
			b.Labels[j].ID = to(b.Labels[j].ID)
		}
		for j := range b.Cards {
			k := &b.Cards[j]
			k.ID, k.ColumnID, k.ParentID = to(k.ID), to(k.ColumnID), toOpt(k.ParentID)
			for l := range k.BlockedBy {
				k.BlockedBy[l] = to(k.BlockedBy[l])
			}
			for l := range k.Labels {
				k.Labels[l] = to(k.Labels[l])
			}
		}
		for j := range b.Templates {
			t := &b.Templates[j]
			t.ID, t.ColumnID = to(t.ID), toOpt(t.ColumnID)
			for l := range t.Labels {
				t.Labels[l] = to(t.Labels[l])
			}
		}
	}
	for i := range in.data.Reminders {
		r := &in.data.Reminders[i]
		r.ID, r.CardID = to(r.ID), toOpt(r.CardID)
	}
	for i := range in.data.Calendars {
		in.data.Calendars[i].ID = to(in.data.Calendars[i].ID)
	}
	for i := range in.data.Quests {
		in.data.Quests[i].ID = to(in.data.Quests[i].ID)
	}
	for i := range in.data.Notes {
		n := &in.data.Notes[i]
		n.ID, n.ReplyTo = to(n.ID), toOpt(n.ReplyTo)
		n.Snapshot = cleanSnapshot(n.Snapshot, to)
		if l := n.Link; l != nil {
			l.ReminderID, l.CardID, l.RecordID = toOpt(l.ReminderID), toOpt(l.CardID), toOpt(l.RecordID)
		}
		for j := range n.Attachments {
			a := &n.Attachments[j]
			in.original[to(a.ID)] = a.ID
			a.ID = to(a.ID)
		}
	}
	return nil
}

// DeriveID is the id a row copied from another account gets in the owner's:
// a name-based UUID (version 5) of the original id in the owner's
// namespace. Every service derives the same way, so links between parts
// still meet: a note's budget record is derived as corefinance derives it
// (coregateway ADR-0008).
func DeriveID(owner, id uuid.UUID) uuid.UUID {
	return uuid.NewSHA1(owner, id[:])
}

// checkForeign fails the import when any id in the file is another owner's.
// After adopt only a derived id could be, which no real file reaches.
func (in *importer) checkForeign(ctx context.Context) error {
	p := dbgen.PartForeignIDsParams{OwnerID: in.owner, BoardIds: []uuid.UUID{}, ColumnIds: []uuid.UUID{},
		LabelIds: []uuid.UUID{}, CardIds: []uuid.UUID{}, TemplateIds: []uuid.UUID{}, ReminderIds: []uuid.UUID{}, NoteIds: []uuid.UUID{},
		AttachmentIds: []uuid.UUID{}, CalendarIds: []uuid.UUID{}, QuestIds: []uuid.UUID{}}
	for _, b := range in.data.Boards {
		p.BoardIds = append(p.BoardIds, b.ID)
		for _, c := range b.Columns {
			p.ColumnIds = append(p.ColumnIds, c.ID)
		}
		for _, l := range b.Labels {
			p.LabelIds = append(p.LabelIds, l.ID)
		}
		for _, k := range b.Cards {
			p.CardIds = append(p.CardIds, k.ID)
		}
		for _, t := range b.Templates {
			p.TemplateIds = append(p.TemplateIds, t.ID)
		}
	}
	for _, r := range in.data.Reminders {
		p.ReminderIds = append(p.ReminderIds, r.ID)
	}
	for _, c := range in.data.Calendars {
		p.CalendarIds = append(p.CalendarIds, c.ID)
	}
	for _, q := range in.data.Quests {
		p.QuestIds = append(p.QuestIds, q.ID)
	}
	for _, n := range in.data.Notes {
		p.NoteIds = append(p.NoteIds, n.ID)
		for _, a := range n.Attachments {
			p.AttachmentIds = append(p.AttachmentIds, a.ID)
		}
	}
	rows, err := in.q.PartForeignIDs(ctx, p)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	f := &failure{}
	for _, r := range rows {
		id := r.ID
		f.problems = append(f.problems, Problem{Entity: r.Entity, ID: &id, Reason: "id belongs to another user"})
	}
	return f
}

// boards imports each board with its columns, labels and cards. A column
// added to a board the owner already has goes after its last column; a
// label whose name the board already has is that label.
func (in *importer) boards(ctx context.Context) error {
	// The owner's cards carry over first, so a card from the file that
	// joins a weekly board below is the only one left in a past week.
	current, err := in.store.Weeks.Current(ctx, in.owner)
	if err != nil {
		return err
	}
	if err := weeks.CarryOver(ctx, in.q, in.owner, current); err != nil {
		return err
	}
	for _, b := range in.data.Boards {
		cadence := b.Cadence
		switch cadence {
		case "":
			cadence = "continuous"
		case "continuous", "weekly":
		default:
			return fail("board", b.ID, "cadence is not continuous or weekly")
		}
		n, err := in.q.PartImportBoard(ctx, dbgen.PartImportBoardParams{ID: b.ID, OwnerID: in.owner, Name: b.Name,
			Cadence: cadence, CreatedAt: ts(b.CreatedAt), UpdatedAt: ts(b.UpdatedAt)})
		if err != nil {
			return rowFailure("board", b.ID, err)
		}
		in.count("boards", n)
		existing := n == 0
		// A continuous board's cards joining a weekly board the owner has
		// are what switching their board to weekly would make them.
		joinsWeekly := false
		if existing && cadence != "weekly" {
			there, err := in.q.GetBoard(ctx, dbgen.GetBoardParams{ID: b.ID, OwnerID: in.owner})
			if err != nil {
				return err
			}
			joinsWeekly = there.Cadence == "weekly"
		}

		columns := append([]Column(nil), b.Columns...)
		sort.SliceStable(columns, func(i, j int) bool { return columns[i].Position < columns[j].Position })
		for _, c := range columns {
			pos := float64(c.Position)
			if existing {
				there, err := in.q.PartColumnExists(ctx, c.ID)
				if err != nil {
					return err
				}
				if there {
					in.count("columns", 0)
					continue
				}
				if pos, err = in.q.PartNextColumnPosition(ctx, b.ID); err != nil {
					return err
				}
			}
			n, err := in.q.PartImportColumn(ctx, dbgen.PartImportColumnParams{ID: c.ID, BoardID: b.ID, Name: c.Name,
				Status: c.Status, Position: pos, CreatedAt: ts(c.CreatedAt)})
			if err != nil {
				return rowFailure("column", c.ID, err)
			}
			in.count("columns", n)
		}

		labelIDs := map[uuid.UUID]uuid.UUID{}
		for _, l := range b.Labels {
			same, err := in.q.PartLabelByName(ctx, dbgen.PartLabelByNameParams{BoardID: b.ID, Name: l.Name})
			switch {
			case err == nil:
				labelIDs[l.ID] = same
				in.count("labels", 0)
				continue
			case !errors.Is(err, pgx.ErrNoRows):
				return err
			}
			n, err := in.q.PartImportLabel(ctx, dbgen.PartImportLabelParams{ID: l.ID, BoardID: b.ID, Name: l.Name, Color: importColor(l.Color), CreatedAt: ts(l.CreatedAt)})
			if err != nil {
				return rowFailure("label", l.ID, err)
			}
			in.count("labels", n)
			labelIDs[l.ID] = l.ID
		}

		// Cards the file adds, for their parents once all are in.
		var added []Card
		for _, k := range b.Cards {
			p := dbgen.PartImportCardParams{ID: k.ID, BoardID: b.ID, ColumnID: k.ColumnID, Title: k.Title,
				Description: k.Description, Position: k.Position, DueAt: ts(k.DueAt), ArchivedAt: ts(k.ArchivedAt),
				CreatedAt: ts(k.CreatedAt), UpdatedAt: ts(k.UpdatedAt)}
			if k.DueDate != nil {
				d, err := time.Parse(time.DateOnly, *k.DueDate)
				if err != nil {
					return fail("card", k.ID, "due_date is not a date")
				}
				p.DueDate = pgtype.Date{Time: d, Valid: true}
			}
			if k.DueStart != nil {
				d, err := time.Parse(time.DateOnly, *k.DueStart)
				if err != nil || (k.DueDate == nil && k.DueAt == nil) {
					return fail("card", k.ID, "due_start is not a date, or has no due")
				}
				p.DueStart = pgtype.Date{Time: d, Valid: true}
			}
			if err := in.cardWeeks(&p, k); err != nil {
				return err
			}
			n, err := in.q.PartImportCard(ctx, p)
			if err != nil {
				return rowFailure("card", k.ID, err)
			}
			in.count("cards", n)
			if n == 0 {
				continue // the owner's own card stays as it is
			}
			added = append(added, k)
			for _, l := range k.Labels {
				id, ok := labelIDs[l]
				if !ok {
					continue // a label the file doesn't list on this board
				}
				if err := in.q.PartImportCardLabel(ctx, dbgen.PartImportCardLabelParams{CardID: k.ID, LabelID: id}); err != nil {
					return rowFailure("card", k.ID, err)
				}
			}
		}

		for _, k := range added {
			if k.ParentID == nil {
				continue
			}
			err := in.q.PartImportCardParent(ctx, dbgen.PartImportCardParentParams{ID: k.ID,
				ParentID: pgtype.UUID{Bytes: *k.ParentID, Valid: true}})
			if err != nil {
				return rowFailure("card", k.ID, err)
			}
		}

		for _, k := range added {
			for _, blocker := range k.BlockedBy {
				err := in.q.PartImportCardBlock(ctx, dbgen.PartImportCardBlockParams{CardID: k.ID, BlockedByID: blocker})
				if err != nil {
					return rowFailure("card", k.ID, err)
				}
			}
		}

		for _, t := range b.Templates {
			if strings.TrimSpace(t.Name) == "" {
				return fail("template", t.ID, "name is blank")
			}
			// Its column must be one the file lists on this board.
			var column *uuid.UUID
			for _, c := range b.Columns {
				if t.ColumnID != nil && c.ID == *t.ColumnID {
					column = t.ColumnID
				}
			}
			if t.ColumnID != nil && column == nil {
				return fail("template", t.ID, "column_id is not a column of its board")
			}
			if len(t.Reminders) > board.MaxTemplateReminders {
				return fail("template", t.ID, "reminders holds too many")
			}
			for _, r := range t.Reminders {
				if msg := board.CheckTemplateReminder(r); msg != "" {
					return fail("template", t.ID, "a reminder "+msg)
				}
			}
			if t.Reminders == nil {
				t.Reminders = []board.TemplateReminder{}
			}
			reminders, err := json.Marshal(t.Reminders)
			if err != nil {
				return err
			}
			n, err := in.q.PartImportTemplate(ctx, dbgen.PartImportTemplateParams{ID: t.ID, BoardID: b.ID,
				Name: strings.TrimSpace(t.Name), Title: t.Title, Description: t.Description,
				ColumnID: pgUUID(column), Reminders: reminders,
				CreatedAt: ts(t.CreatedAt), UpdatedAt: ts(t.UpdatedAt)})
			if err != nil {
				return rowFailure("template", t.ID, err)
			}
			in.count("templates", n)
			if n == 0 {
				continue // the owner's own template stays as it is
			}
			for _, l := range t.Labels {
				id, ok := labelIDs[l]
				if !ok {
					continue // a label the file doesn't list on this board
				}
				if err := in.q.PartImportTemplateLabel(ctx, dbgen.PartImportTemplateLabelParams{TemplateID: t.ID, LabelID: id}); err != nil {
					return rowFailure("template", t.ID, err)
				}
			}
		}

		if joinsWeekly {
			if err := in.q.SlipCardsLeftWhileContinuous(ctx, dbgen.SlipCardsLeftWhileContinuousParams{
				BoardID: b.ID, Week: pgtype.Date{Time: current, Valid: true},
			}); err != nil {
				return err
			}
			if err := in.q.PlanCardsNeverPlanned(ctx, dbgen.PlanCardsNeverPlannedParams{
				BoardID: b.ID, Week: pgtype.Date{Time: current, Valid: true}, At: pgtype.Timestamptz{Time: in.now, Valid: true},
			}); err != nil {
				return err
			}
		}

		for _, w := range b.Weeks {
			if w.Goal == nil && w.Retro == nil {
				continue // nothing to keep
			}
			week, err := monday(w.Week)
			if err != nil {
				return fail("board", b.ID, "week "+err.Error())
			}
			if blank(w.Goal) || blank(w.Retro) {
				return fail("board", b.ID, "a week's goal or retro note is blank")
			}
			if longer(w.Goal, board.MaxGoal) || longer(w.Retro, board.MaxRetro) {
				return fail("board", b.ID, fmt.Sprintf("a week's goal is over %d characters or its retro note over %d", board.MaxGoal, board.MaxRetro))
			}
			n, err := in.q.PartImportBoardWeek(ctx, dbgen.PartImportBoardWeekParams{BoardID: b.ID, Week: week,
				Goal: pgText(w.Goal), Retro: pgText(w.Retro)})
			if err != nil {
				return rowFailure("board", b.ID, err)
			}
			in.count("weeks", n)
		}
	}
	// A card planned into a week that has since ended carries over, as it
	// would have had it stayed (ADR-0008).
	return weeks.CarryOver(ctx, in.q, in.owner, current)
}

// fieldWeek is a card's plan's edit time (ADR-0007, ADR-0008).
const fieldWeek = "week"

// cardWeeks sets a card's plan and week history from the file. A planned
// card (or one sent to the Backlog) gets a "week" edit time, its own last
// change, so switching its board to weekly leaves it where it is.
func (in *importer) cardWeeks(p *dbgen.PartImportCardParams, k Card) error {
	var err error
	if p.Weeks, err = mondays(k.Weeks); err != nil {
		return fail("card", k.ID, "weeks: "+err.Error())
	}
	if p.Slipped, err = mondays(k.Slipped); err != nil {
		return fail("card", k.ID, "slipped: "+err.Error())
	}
	p.FieldEditedAt = offline.EditTimes{}.JSON()
	if !k.Week.Set {
		return nil
	}
	if k.Week.Week != nil {
		d, err := monday(*k.Week.Week)
		if err != nil {
			return fail("card", k.ID, "week "+err.Error())
		}
		p.Week = d
	}
	at := in.now
	if k.UpdatedAt != nil && k.UpdatedAt.Before(at) {
		at = *k.UpdatedAt
	}
	times := offline.EditTimes{}
	times.Set(at, fieldWeek)
	p.FieldEditedAt = times.JSON()
	return nil
}

// monday parses a week, the date of its Monday.
func monday(s string) (pgtype.Date, error) {
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return pgtype.Date{}, fmt.Errorf("%q is not a date", s)
	}
	if d.Weekday() != time.Monday {
		return pgtype.Date{}, fmt.Errorf("%s is not a Monday", s)
	}
	return pgtype.Date{Time: d, Valid: true}, nil
}

// mondays parses a list of weeks; none is an empty list.
func mondays(ss []string) ([]pgtype.Date, error) {
	out := make([]pgtype.Date, 0, len(ss))
	for _, s := range ss {
		d, err := monday(s)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

// blank is a text that is there but holds only whitespace.
func blank(s *string) bool { return s != nil && strings.TrimSpace(*s) == "" }

// longer is a text over limit characters.
func longer(s *string, limit int) bool { return s != nil && utf8.RuneCountInString(*s) > limit }

func dateOf(d pgtype.Date) string { return d.Time.Format(time.DateOnly) }

func datesOf(ds []pgtype.Date) []string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = dateOf(d)
	}
	return out
}

// reminders imports each reminder so it carries on from its next
// occurrence after now, then holds the owner to the reminder cap.
func (in *importer) reminders(ctx context.Context) error {
	for _, r := range in.data.Reminders {
		zone := ""
		if r.Zone != nil {
			zone = *r.Zone
		}
		row, err := reminder.ImportRow(r.Schedule, zone, r.NextAt, r.LastSentAt, in.now)
		if err != nil {
			return fail("reminder", r.ID, err.Error())
		}
		n, err := in.q.PartImportReminder(ctx, dbgen.PartImportReminderParams{ID: r.ID, OwnerID: in.owner,
			Message: r.Message, StartsAt: row.StartsAt, Rrule: row.Rrule, LocalStart: row.LocalStart,
			NextFireAt: row.NextFireAt, NextTz: row.NextTZ, CardID: pgUUID(r.CardID), LastDeliveryAt: ts(r.LastSentAt),
			LastDeliveryLate: r.LastSentLate, CreatedAt: ts(r.CreatedAt)})
		if err != nil {
			return rowFailure("reminder", r.ID, err)
		}
		in.count("reminders", n)
	}
	limit := 0
	if in.store.Cap != nil {
		limit = in.store.Cap()
	}
	if limit > 0 && in.res.Counts["reminders"].Created > 0 {
		total, err := in.q.PartCountReminders(ctx, in.owner)
		if err != nil {
			return err
		}
		if total > int64(limit) {
			return &failure{problems: []Problem{{Entity: "reminder",
				Reason: fmt.Sprintf("this would make %d reminders; each owner may have %d", total, limit)}}}
		}
	}
	return nil
}

// calendars imports each calendar feed, checked as one the owner adds, and
// holds the owner to the feed cap. The syncer fetches each new one soon
// after the import commits.
func (in *importer) calendars(ctx context.Context) error {
	for _, c := range in.data.Calendars {
		name := strings.TrimSpace(c.Name)
		if name == "" || utf8.RuneCountInString(name) > 100 {
			return fail("calendar", c.ID, "name must be 1 to 100 characters")
		}
		if c.Color != nil && !slices.Contains(board.LabelColors, *c.Color) {
			return fail("calendar", c.ID, "color must be null or one of "+strings.Join(board.LabelColors, ", "))
		}
		address, err := calfeed.NormalizeAddress(c.Address)
		if err != nil {
			return fail("calendar", c.ID, err.Error())
		}
		n, err := in.q.PartImportCalendarFeed(ctx, dbgen.PartImportCalendarFeedParams{ID: c.ID, OwnerID: in.owner,
			Name: name, Color: pgText(c.Color), Address: address, Shown: c.Shown, CreatedAt: ts(c.CreatedAt)})
		if err != nil {
			return rowFailure("calendar", c.ID, err)
		}
		in.count("calendars", n)
	}
	if in.res.Counts["calendars"].Created > 0 {
		total, err := in.q.PartCountCalendarFeeds(ctx, in.owner)
		if err != nil {
			return err
		}
		if total > calfeed.MaxFeeds {
			return &failure{problems: []Problem{{Entity: "calendar",
				Reason: fmt.Sprintf("this would make %d calendars; each owner may have %d", total, calfeed.MaxFeeds)}}}
		}
	}
	return nil
}

// notes imports notes oldest first. A link to a reminder or card the owner
// doesn't have is kept as its snapshot; a budget record is linked by id and
// shows as missing until it is imported. An attachment whose file isn't in
// storage is left out, and a note left with nothing to show is skipped.
func (in *importer) notes(ctx context.Context) error {
	notes := append([]Note(nil), in.data.Notes...)
	sort.SliceStable(notes, func(i, j int) bool { return notes[i].PostedAt.Before(notes[j].PostedAt) })

	var reminderIDs, cardIDs []uuid.UUID
	for _, n := range notes {
		if n.Link != nil && n.Link.ReminderID != nil {
			reminderIDs = append(reminderIDs, *n.Link.ReminderID)
		}
		if n.Link != nil && n.Link.CardID != nil {
			cardIDs = append(cardIDs, *n.Link.CardID)
		}
	}
	ownedReminders, err := in.owned(ctx, reminderIDs, func(ids []uuid.UUID) ([]uuid.UUID, error) {
		return in.q.PartOwnedReminders(ctx, dbgen.PartOwnedRemindersParams{OwnerID: in.owner, Ids: ids})
	})
	if err != nil {
		return err
	}
	ownedCards, err := in.owned(ctx, cardIDs, func(ids []uuid.UUID) ([]uuid.UUID, error) {
		return in.q.PartOwnedCards(ctx, dbgen.PartOwnedCardsParams{OwnerID: in.owner, Ids: ids})
	})
	if err != nil {
		return err
	}

	existing := in.existing
	created := map[uuid.UUID]bool{}
	for _, n := range notes {
		if existing[n.ID] {
			in.res.Counts["notes"].Skipped++
			in.res.Counts["attachments"].Skipped += len(n.Attachments)
			continue
		}
		files := in.noteFiles(n)
		if n.Body == nil && n.Link == nil && len(files) == 0 {
			in.warn("note", n.ID, "none of its photos or videos are in storage, so it was left out")
			in.res.Counts["notes"].Skipped++
			continue
		}
		front, err := note.CleanFront(n.Front)
		if err != nil {
			return fail("note", n.ID, err.Error())
		}
		p := dbgen.PartImportNoteParams{ID: n.ID, OwnerID: in.owner, Body: pgText(n.Body), ArchivedAt: ts(n.ArchivedAt),
			PinnedAt: ts(n.PinnedAt), PageMadeAt: ts(n.PageMadeAt),
			Snapshot: []byte(n.Snapshot), ArchivedCard: n.ArchivedCard, AttachmentCount: int16(len(files)),
			PostedAt: ts(&n.PostedAt), Origin: n.Origin, IsReply: n.IsReply, Front: front,
			CreatedAt: ts(n.CreatedAt), UpdatedAt: ts(n.UpdatedAt)}
		if p.Origin == "" {
			p.Origin = "feed"
		}
		if len(n.Snapshot) == 0 || string(n.Snapshot) == "null" {
			p.Snapshot = nil
		} else {
			p.Snapshot = cleanSnapshot(n.Snapshot, nil)
		}
		if l := n.Link; l != nil {
			p.LinkKind = pgtype.Text{String: l.Kind, Valid: true}
			if l.ReminderID != nil && ownedReminders[*l.ReminderID] {
				p.ReminderID = pgUUID(l.ReminderID)
			}
			if l.CardID != nil && ownedCards[*l.CardID] {
				p.CardID = pgUUID(l.CardID)
			}
			p.RecordID = pgUUID(l.RecordID)
		}
		// The table allows a plain note an admin's length, whoever owns it.
		if limit := note.MaxNoteText(in.admin); n.Body != nil && n.PageMadeAt == nil && utf8.RuneCountInString(*n.Body) > limit {
			return fail("note", n.ID, fmt.Sprintf("a note holds at most %d characters", limit))
		}
		rows, err := in.q.PartImportNote(ctx, p)
		if err != nil {
			return rowFailure("note", n.ID, err)
		}
		in.count("notes", rows)
		if rows == 0 {
			in.res.Counts["attachments"].Skipped += len(n.Attachments)
			continue
		}
		created[n.ID] = true
		for _, a := range files {
			rows, err := in.q.PartImportAttachment(ctx, dbgen.PartImportAttachmentParams{ID: a.ID, OwnerID: in.owner,
				NoteID: pgtype.UUID{Bytes: n.ID, Valid: true}, Position: pgtype.Int2{Int16: a.Position, Valid: true},
				Kind: a.Kind, ContentType: a.ContentType, SizeBytes: a.SizeBytes, Width: pgInt4(a.Width),
				Height: pgInt4(a.Height), PosterBytes: pgInt8(a.PosterBytes), Name: pgText(a.Name), CreatedAt: ts(a.CreatedAt)})
			if err != nil {
				return rowFailure("attachment", a.ID, err)
			}
			in.count("attachments", rows)
			for _, key := range []string{attachment.Key(in.owner, a.ID), attachment.PosterKey(in.owner, a.ID)} {
				if rows > 0 && in.queued[key] {
					in.kept = append(in.kept, key)
				}
			}
		}
	}

	// Replies point at their quoted note once every note is in: a quote
	// of one the owner doesn't have shows as deleted.
	var quoted []uuid.UUID
	for _, n := range notes {
		if created[n.ID] && n.ReplyTo != nil {
			quoted = append(quoted, *n.ReplyTo)
		}
	}
	ownedNotes, err := in.owned(ctx, quoted, func(ids []uuid.UUID) ([]uuid.UUID, error) {
		return in.q.PartOwnedNotes(ctx, dbgen.PartOwnedNotesParams{OwnerID: in.owner, Ids: ids})
	})
	if err != nil {
		return err
	}
	for _, n := range notes {
		if created[n.ID] && n.ReplyTo != nil && ownedNotes[*n.ReplyTo] {
			if err := in.q.PartSetReplyTo(ctx, dbgen.PartSetReplyToParams{ID: n.ID, OwnerID: in.owner,
				ReplyToID: pgtype.UUID{Bytes: *n.ReplyTo, Valid: true}}); err != nil {
				return rowFailure("note", n.ID, err)
			}
		}
	}
	return nil
}

// plan finds, before any file arrives, which attachments already have
// their file in storage and which files the import still needs. Notes the
// owner already has are skipped whole, files and all. A file queued for
// deletion is not kept: the cleaner is about to take it.
func (in *importer) plan(ctx context.Context) error {
	ids := make([]uuid.UUID, 0, len(in.data.Notes))
	for _, n := range in.data.Notes {
		ids = append(ids, n.ID)
	}
	var err error
	in.existing, err = in.owned(ctx, ids, func(ids []uuid.UUID) ([]uuid.UUID, error) {
		return in.q.PartOwnedNotes(ctx, dbgen.PartOwnedNotesParams{OwnerID: in.owner, Ids: ids})
	})
	if err != nil {
		return err
	}
	b := in.store.Bucket
	if b == nil {
		return nil
	}
	var atts []Attachment
	var keys []string
	for _, n := range in.data.Notes {
		if in.existing[n.ID] {
			continue
		}
		for _, a := range n.Attachments {
			atts = append(atts, a)
			keys = append(keys, attachment.Key(in.owner, a.ID))
		}
	}
	if len(keys) == 0 {
		return nil
	}
	queued, err := in.q.PartQueuedKeys(ctx, keys)
	if err != nil {
		return err
	}
	leaving := map[string]bool{}
	for _, k := range queued {
		leaving[k] = true
	}
	for _, a := range atts {
		key := attachment.Key(in.owner, a.ID)
		if !leaving[key] {
			_, ok, err := b.Size(ctx, key)
			if err != nil {
				return err
			}
			if ok {
				in.present[a.ID] = true
				continue
			}
		}
		name := a.ID.String()
		if orig, ok := in.original[a.ID]; ok {
			name = orig.String()
		}
		in.wanted[name] = want{key: key, contentType: a.ContentType, size: a.SizeBytes, att: a}
		if a.PosterBytes != nil {
			in.wanted[name+".poster"] = want{key: attachment.PosterKey(in.owner, a.ID),
				contentType: attachment.PosterContentType, size: *a.PosterBytes, poster: true, att: a}
		}
	}
	return nil
}

// stream reads the files as they arrive and uploads each one the import
// needs straight to the bucket, checked like an upload, holding the owner
// to their quota as it goes: an upload past it fails the part, and files
// adding up to more than the whole quota stop the request (ErrTooLarge).
// Each file is queued for the cleaner before it is uploaded, in its own
// transaction; keep takes those whose rows were written back off. A file
// the import doesn't need is read and dropped. A dry run uploads nothing.
func (in *importer) stream(ctx context.Context) error {
	if in.files == nil {
		return nil
	}
	// What the owner stores now; keep checks again, under the owner's lock,
	// with every row in.
	var used int64
	if in.quota > 0 {
		var err error
		if used, err = in.q.AttachmentUsage(ctx, in.owner); err != nil {
			return err
		}
	}
	var read, uploaded int64
	over := func(n int64) error {
		read += n
		if in.quota > 0 && read > in.quota {
			return ErrTooLarge
		}
		return nil
	}
	for {
		name, body, err := in.files.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return &StreamError{err}
		}
		w, ok := in.wanted[name]
		if !ok || in.arrived[name] {
			left := int64(-1)
			if in.quota > 0 {
				left = in.quota - read
			}
			n, err := drain(body, left)
			if err != nil {
				return err
			}
			if err := over(n); err != nil {
				return err
			}
			continue
		}
		if err := w.check(in.admin); err != nil {
			return err
		}
		if in.quota > 0 && used+uploaded+w.size > in.quota {
			return &failure{problems: []Problem{{Entity: "attachment", Reason: fmt.Sprintf(
				"these attachments would take you past your %d MB of storage", in.quota>>20)}}}
		}
		if err := over(w.size); err != nil {
			return err
		}
		if err := in.upload(ctx, w, body); err != nil {
			return err
		}
		in.arrived[name] = true
		uploaded += w.size
	}
}

// check refuses a file Core wouldn't keep: one the Feed wouldn't take as
// an upload, or the page vault wouldn't (attachment.Request.CheckKept).
func (w want) check(admin bool) error {
	if w.poster {
		if w.size <= 0 || w.size > attachment.MaxPosterBytes {
			return fail("attachment", w.att.ID, "a poster may be at most 1 MB")
		}
		return nil
	}
	req := attachment.Request{Kind: w.att.Kind, ContentType: w.att.ContentType, Size: w.size, Width: w.att.Width, Height: w.att.Height, Name: w.att.Name}
	if refused := req.CheckKept(admin); refused != nil {
		return fail("attachment", w.att.ID, refused.Reason)
	}
	return nil
}

// upload stores one file of exactly the size the part gives it. A file of
// another size fails the part; whatever reached the bucket stays queued.
func (in *importer) upload(ctx context.Context, w want, body io.Reader) error {
	short := func(n int64) error {
		return fail("attachment", w.att.ID, fmt.Sprintf("its file is %d bytes, but the part says %d", n, w.size))
	}
	r := &countingReader{r: io.LimitReader(body, w.size)}
	if in.dryRun {
		if _, err := io.Copy(io.Discard, r); err != nil {
			return &StreamError{err}
		}
	} else {
		if err := dbgen.New(in.store.Pool).PartQueueUpload(ctx, dbgen.PartQueueUploadParams{Key: w.key, OwnerID: in.owner,
			SizeBytes: w.size, LeaseUntil: pgtype.Timestamptz{Time: in.store.now().Add(UploadLease), Valid: true}}); err != nil {
			return err
		}
		in.queued[w.key] = true
		err := in.store.Bucket.Put(ctx, w.key, w.contentType, r, w.size)
		switch {
		case r.err != nil:
			return &StreamError{r.err}
		case r.n < w.size:
			return short(r.n)
		case err != nil:
			return fmt.Errorf("upload %s: %w", w.key, err)
		}
	}
	if r.n < w.size {
		return short(r.n)
	}
	extra, err := io.Copy(io.Discard, body)
	if err != nil {
		return &StreamError{err}
	}
	if extra > 0 {
		return short(w.size + extra)
	}
	return nil
}

// drain reads a file the import doesn't need. With a quota it stops just
// past what is left of it, as the request is refused then anyway.
func drain(body io.Reader, left int64) (int64, error) {
	r := body
	if left >= 0 {
		r = io.LimitReader(body, left+1)
	}
	n, err := io.Copy(io.Discard, r)
	if err != nil {
		return n, &StreamError{err}
	}
	return n, nil
}

type countingReader struct {
	r   io.Reader
	n   int64
	err error
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		c.err = err
	}
	return n, err
}

// noteFiles is a note's attachments whose files the owner will have, in
// position order: in storage already, or arrived with the import. A video
// whose poster didn't come keeps no poster. The rest are reported and
// left out.
func (in *importer) noteFiles(n Note) []Attachment {
	var out []Attachment
	for _, a := range n.Attachments {
		name := a.ID.String()
		if orig, ok := in.original[a.ID]; ok {
			name = orig.String()
		}
		if !in.present[a.ID] && !in.arrived[name] {
			in.warn("attachment", a.ID, "its file isn't in storage, so it was left out")
			in.res.Counts["attachments"].Skipped++
			continue
		}
		if !in.present[a.ID] && !in.arrived[name+".poster"] {
			a.PosterBytes = nil
		}
		out = append(out, a)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Position < out[j].Position })
	for i := range out {
		out[i].Position = int16(i)
	}
	return out
}

// keep takes the uploads whose attachment rows were written off the
// cleaner's queue, so they stay if the import commits, and holds the owner
// to their quota with every row in. Uploads no row took stay queued.
func (in *importer) keep(ctx context.Context) error {
	if len(in.kept) > 0 {
		n, err := in.q.PartKeepUploads(ctx, in.kept)
		if err != nil {
			return err
		}
		if n != int64(len(in.kept)) {
			// The cleaner took some: their rows would point at nothing.
			return &failure{problems: []Problem{{Entity: "attachment", Reason: fmt.Sprintf(
				"%d of the uploaded files were cleaned up before the import finished; import it again", int64(len(in.kept))-n)}}}
		}
	}
	if in.quota <= 0 || in.res.Counts["attachments"].Created == 0 {
		return nil
	}
	if err := in.q.LockAttachmentOwner(ctx, in.owner); err != nil {
		return err
	}
	used, err := in.q.AttachmentUsage(ctx, in.owner)
	if err != nil {
		return err
	}
	if used > in.quota {
		return &failure{problems: []Problem{{Entity: "attachment", Reason: fmt.Sprintf(
			"these attachments would take you to %d MB of your %d MB of storage", used>>20, in.quota>>20)}}}
	}
	return nil
}

func (in *importer) owned(_ context.Context, ids []uuid.UUID, find func([]uuid.UUID) ([]uuid.UUID, error)) (map[uuid.UUID]bool, error) {
	out := map[uuid.UUID]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	found, err := find(ids)
	if err != nil {
		return nil, err
	}
	for _, id := range found {
		out[id] = true
	}
	return out, nil
}

func stamp(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time.UTC()
	return &v
}

func ts(t *time.Time) pgtype.Timestamptz {
	if t == nil {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: *t, Valid: true}
}

// importColor keeps a label's colour when it is one coreban knows; any
// other is left automatic rather than failing the import.
func importColor(c *string) pgtype.Text {
	if c == nil || !board.ValidLabelColor(*c) {
		return pgtype.Text{}
	}
	return pgtype.Text{String: *c, Valid: true}
}

func text(t pgtype.Text) *string {
	if !t.Valid {
		return nil
	}
	s := t.String
	return &s
}

func pgText(s *string) pgtype.Text {
	if s == nil {
		return pgtype.Text{}
	}
	return pgtype.Text{String: *s, Valid: true}
}

func optUUID(id pgtype.UUID) *uuid.UUID {
	if !id.Valid {
		return nil
	}
	v := uuid.UUID(id.Bytes)
	return &v
}

func pgUUID(id *uuid.UUID) pgtype.UUID {
	if id == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: *id, Valid: true}
}

func int4(v pgtype.Int4) *int32 {
	if !v.Valid {
		return nil
	}
	n := v.Int32
	return &n
}

func int8(v pgtype.Int8) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

func pgInt4(v *int32) pgtype.Int4 {
	if v == nil {
		return pgtype.Int4{}
	}
	return pgtype.Int4{Int32: *v, Valid: true}
}

func pgInt8(v *int64) pgtype.Int8 {
	if v == nil {
		return pgtype.Int8{}
	}
	return pgtype.Int8{Int64: *v, Valid: true}
}

func nonNil(ids []uuid.UUID) []uuid.UUID {
	if ids == nil {
		return []uuid.UUID{}
	}
	return ids
}

func nonNilFiles(a []Attachment) []Attachment {
	if a == nil {
		return []Attachment{}
	}
	return a
}

// snapshotIDs are the keys in a snapshot that name the owner's own rows: a
// copy derives them like every other id. A category id is the system's,
// the same in every account, so it is not one of them.
var snapshotIDs = []string{"id", "card_id", "board_id", "card_board_id", "column_id", "source_rule_id"}

// cleanSnapshot is a note's snapshot without the account it came from
// (owner_id, user_id), and with its own row ids passed through derive when
// one is given. A snapshot that isn't a JSON object is kept as it is.
func cleanSnapshot(raw json.RawMessage, derive func(uuid.UUID) uuid.UUID) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return raw
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return raw
	}
	delete(obj, "owner_id")
	delete(obj, "user_id")
	if derive != nil {
		for _, k := range snapshotIDs {
			var v string
			if json.Unmarshal(obj[k], &v) != nil {
				continue
			}
			if id, err := uuid.Parse(v); err == nil {
				obj[k], _ = json.Marshal(derive(id).String())
			}
		}
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return out
}
