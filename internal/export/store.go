package export

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ejsadiarin/coreban/internal/attachment"
	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/reminder"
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
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Export is the owner's kanban part.
func (s *Store) Export(ctx context.Context, owner uuid.UUID) (*Part, error) {
	q := dbgen.New(s.Pool)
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
	cardLabels, err := q.PartCardLabels(ctx, owner)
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
		data.Boards = append(data.Boards, Board{ID: b.ID, Name: b.Name, Columns: []Column{}, Labels: []Label{},
			Cards: []Card{}, CreatedAt: stamp(b.CreatedAt), UpdatedAt: stamp(b.UpdatedAt)})
	}
	for i := range data.Boards {
		byBoard[data.Boards[i].ID] = &data.Boards[i]
	}
	for _, c := range columns {
		b := byBoard[c.BoardID]
		b.Columns = append(b.Columns, Column{ID: c.ID, Name: c.Name, Status: c.Status, Position: c.Position, CreatedAt: stamp(c.CreatedAt)})
	}
	for _, l := range labels {
		b := byBoard[l.BoardID]
		b.Labels = append(b.Labels, Label{ID: l.ID, Name: l.Name, CreatedAt: stamp(l.CreatedAt)})
	}
	labelsOf := map[uuid.UUID][]uuid.UUID{}
	for _, cl := range cardLabels {
		labelsOf[cl.CardID] = append(labelsOf[cl.CardID], cl.LabelID)
	}
	for _, k := range cards {
		b := byBoard[k.BoardID]
		card := Card{ID: k.ID, ColumnID: k.ColumnID, Title: k.Title, Description: k.Description, Position: k.Position,
			DueAt: stamp(k.DueAt), ArchivedAt: stamp(k.ArchivedAt), Labels: nonNil(labelsOf[k.ID]),
			CreatedAt: stamp(k.CreatedAt), UpdatedAt: stamp(k.UpdatedAt)}
		if k.DueDate.Valid {
			d := k.DueDate.Time.Format(time.DateOnly)
			card.DueDate = &d
		}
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
			PosterBytes: int8(a.PosterBytes), CreatedAt: stamp(a.CreatedAt)})
	}
	for _, n := range notes {
		note := Note{ID: n.ID, Body: text(n.Body), ArchivedCard: n.ArchivedCard, ArchivedAt: stamp(n.ArchivedAt),
			PostedAt: n.PostedAt.Time.UTC(), Origin: n.Origin, IsReply: n.IsReply, ReplyTo: optUUID(n.ReplyToID),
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
		Counts: map[string]*Count{"boards": {}, "columns": {}, "labels": {}, "cards": {}, "reminders": {}, "notes": {}, "attachments": {}},
		Errors: []Problem{}, Warnings: []Problem{}}

	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	in := &importer{store: s, q: dbgen.New(tx), owner: owner, data: data, res: res, now: s.now(), dryRun: dryRun,
		media: opts.Media, quota: opts.Quota, original: map[uuid.UUID]uuid.UUID{}}
	err = in.run(ctx)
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
	// Media is the files sent with the part, if any.
	Media Media
	// Quota is how many attachment bytes the owner may store (0: none).
	Quota int64
}

// Media is the attachment files sent with an import, named by the ids in
// the file (before a copy derives new ones): "<id>" and "<id>.poster".
type Media interface {
	Size(name string) (int64, bool)
	Open(name string) (io.ReadCloser, error)
}

// UploadLease is how long an import's uploaded files are kept from the
// cleaner while it runs. An import that doesn't commit leaves them queued,
// and they are deleted once it runs out.
const UploadLease = 6 * time.Hour

type importer struct {
	store  *Store
	q      *dbgen.Queries
	owner  uuid.UUID
	data   *Data
	res    *Result
	now    time.Time
	dryRun bool
	media  Media
	quota  int64
	// original is a copied attachment's id in the file, by its new id.
	original map[uuid.UUID]uuid.UUID
	uploads  []upload
}

// upload is a file the import stores in the bucket.
type upload struct {
	key, name, contentType string
	size                   int64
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

func (in *importer) run(ctx context.Context) error {
	if err := in.checkIDs(); err != nil {
		return err
	}
	if err := in.adopt(ctx); err != nil {
		return err
	}
	if err := in.checkForeign(ctx); err != nil {
		return err
	}
	if err := in.boards(ctx); err != nil {
		return err
	}
	if err := in.reminders(ctx); err != nil {
		return err
	}
	if err := in.notes(ctx); err != nil {
		return err
	}
	return in.storeFiles(ctx)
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
	}
	for _, r := range in.data.Reminders {
		if err := check("reminder", r.ID); err != nil {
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
	}
	for _, r := range d.Reminders {
		out = append(out, r.ID)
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
		ColumnIds: ids, LabelIds: ids, CardIds: ids, ReminderIds: ids, NoteIds: ids, AttachmentIds: ids})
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
			k.ID, k.ColumnID = to(k.ID), to(k.ColumnID)
			for l := range k.Labels {
				k.Labels[l] = to(k.Labels[l])
			}
		}
	}
	for i := range in.data.Reminders {
		r := &in.data.Reminders[i]
		r.ID, r.CardID = to(r.ID), toOpt(r.CardID)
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
		LabelIds: []uuid.UUID{}, CardIds: []uuid.UUID{}, ReminderIds: []uuid.UUID{}, NoteIds: []uuid.UUID{},
		AttachmentIds: []uuid.UUID{}}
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
	}
	for _, r := range in.data.Reminders {
		p.ReminderIds = append(p.ReminderIds, r.ID)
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
	for _, b := range in.data.Boards {
		n, err := in.q.PartImportBoard(ctx, dbgen.PartImportBoardParams{ID: b.ID, OwnerID: in.owner, Name: b.Name,
			CreatedAt: ts(b.CreatedAt), UpdatedAt: ts(b.UpdatedAt)})
		if err != nil {
			return rowFailure("board", b.ID, err)
		}
		in.count("boards", n)
		existing := n == 0

		columns := append([]Column(nil), b.Columns...)
		sort.SliceStable(columns, func(i, j int) bool { return columns[i].Position < columns[j].Position })
		for _, c := range columns {
			pos := c.Position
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
			n, err := in.q.PartImportLabel(ctx, dbgen.PartImportLabelParams{ID: l.ID, BoardID: b.ID, Name: l.Name, CreatedAt: ts(l.CreatedAt)})
			if err != nil {
				return rowFailure("label", l.ID, err)
			}
			in.count("labels", n)
			labelIDs[l.ID] = l.ID
		}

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
			n, err := in.q.PartImportCard(ctx, p)
			if err != nil {
				return rowFailure("card", k.ID, err)
			}
			in.count("cards", n)
			if n == 0 {
				continue // the owner's own card stays as it is
			}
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
	}
	return nil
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

	// Notes the owner already has are skipped whole, files and all, without
	// asking storage about them.
	var ids []uuid.UUID
	for _, n := range notes {
		ids = append(ids, n.ID)
	}
	existing, err := in.owned(ctx, ids, func(ids []uuid.UUID) ([]uuid.UUID, error) {
		return in.q.PartOwnedNotes(ctx, dbgen.PartOwnedNotesParams{OwnerID: in.owner, Ids: ids})
	})
	if err != nil {
		return err
	}

	created := map[uuid.UUID]bool{}
	for _, n := range notes {
		if existing[n.ID] {
			in.res.Counts["notes"].Skipped++
			in.res.Counts["attachments"].Skipped += len(n.Attachments)
			continue
		}
		files, err := in.files(ctx, n)
		if err != nil {
			return err
		}
		if n.Body == nil && n.Link == nil && len(files) == 0 {
			in.warn("note", n.ID, "none of its photos or videos are in storage, so it was left out")
			in.res.Counts["notes"].Skipped++
			continue
		}
		p := dbgen.PartImportNoteParams{ID: n.ID, OwnerID: in.owner, Body: pgText(n.Body), ArchivedAt: ts(n.ArchivedAt),
			Snapshot: []byte(n.Snapshot), ArchivedCard: n.ArchivedCard, AttachmentCount: int16(len(files)),
			PostedAt: ts(&n.PostedAt), Origin: n.Origin, IsReply: n.IsReply,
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
				Height: pgInt4(a.Height), PosterBytes: pgInt8(a.PosterBytes), CreatedAt: ts(a.CreatedAt)})
			if err != nil {
				return rowFailure("attachment", a.ID, err)
			}
			in.count("attachments", rows)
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

// files is a note's attachments whose files the owner will have, in
// position order: each is in the bucket already (a restore), or comes with
// the import. The rest are reported and left out.
func (in *importer) files(ctx context.Context, n Note) ([]Attachment, error) {
	var out []Attachment
	for _, a := range n.Attachments {
		ok, err := in.file(ctx, &a)
		if err != nil {
			return nil, err
		}
		if !ok {
			in.warn("attachment", a.ID, "its file isn't in storage, so it was left out")
			in.res.Counts["attachments"].Skipped++
			continue
		}
		out = append(out, a)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Position < out[j].Position })
	for i := range out {
		out[i].Position = int16(i)
	}
	return out, nil
}

// file decides where an attachment's file comes from. A file already in
// the bucket is kept, unless it is queued for deletion; otherwise the
// import's own file is checked as an upload would be and planned for
// upload. A video whose poster didn't come keeps no poster.
func (in *importer) file(ctx context.Context, a *Attachment) (bool, error) {
	b := in.store.Bucket
	if b == nil {
		return false, nil
	}
	key, posterKey := attachment.Key(in.owner, a.ID), attachment.PosterKey(in.owner, a.ID)
	queued, err := in.q.PartQueuedKeys(ctx, []string{key})
	if err != nil {
		return false, err
	}
	if len(queued) == 0 {
		if _, ok, err := b.Size(ctx, key); err != nil || ok {
			return ok, err
		}
	}
	if in.media == nil {
		return false, nil
	}
	name := a.ID.String()
	if orig, ok := in.original[a.ID]; ok {
		name = orig.String()
	}
	size, ok := in.media.Size(name)
	if !ok {
		return false, nil
	}
	if size != a.SizeBytes {
		return false, fail("attachment", a.ID, fmt.Sprintf("its file is %d bytes, but size_bytes says %d", size, a.SizeBytes))
	}
	req := attachment.Request{Kind: a.Kind, ContentType: a.ContentType, Size: a.SizeBytes, Width: a.Width, Height: a.Height}
	posterSize, hasPoster := in.media.Size(name + ".poster")
	if a.PosterBytes != nil && hasPoster {
		if posterSize != *a.PosterBytes {
			return false, fail("attachment", a.ID, fmt.Sprintf("its poster is %d bytes, but poster_bytes says %d", posterSize, *a.PosterBytes))
		}
		req.Poster = &struct {
			Size int64 `json:"size"`
		}{Size: posterSize}
	} else {
		a.PosterBytes = nil
	}
	if refused := req.Check(); refused != nil {
		return false, fail("attachment", a.ID, refused.Reason)
	}
	in.uploads = append(in.uploads, upload{key: key, name: name, contentType: a.ContentType, size: size})
	if req.Poster != nil {
		in.uploads = append(in.uploads, upload{key: posterKey, name: name + ".poster",
			contentType: attachment.PosterContentType, size: posterSize})
	}
	return true, nil
}

// storeFiles uploads the files the import brought, once its rows are in.
// The owner's quota counts them (the rows just written included); going
// over fails the part. Each file is queued for the cleaner first, in its
// own transaction, and this transaction takes it off the queue, so a file
// stays only if the import commits. A dry run uploads nothing.
func (in *importer) storeFiles(ctx context.Context) error {
	if len(in.uploads) == 0 {
		return nil
	}
	if in.quota > 0 {
		if err := in.q.LockAttachmentOwner(ctx, in.owner); err != nil {
			return err
		}
		used, err := in.q.AttachmentUsage(ctx, in.owner)
		if err != nil {
			return err
		}
		if used > in.quota {
			return &failure{problems: []Problem{{Entity: "attachment", Reason: fmt.Sprintf(
				"these photos and videos would take you to %d MB of your %d MB of storage",
				used>>20, in.quota>>20)}}}
		}
	}
	if in.dryRun {
		return nil
	}
	queue := dbgen.New(in.store.Pool)
	keys := make([]string, 0, len(in.uploads))
	for _, u := range in.uploads {
		if err := queue.PartQueueUpload(ctx, dbgen.PartQueueUploadParams{Key: u.key, OwnerID: in.owner,
			SizeBytes: u.size, LeaseUntil: pgtype.Timestamptz{Time: in.now.Add(UploadLease), Valid: true}}); err != nil {
			return err
		}
		keys = append(keys, u.key)
	}
	for _, u := range in.uploads {
		if err := in.put(ctx, u); err != nil {
			return fmt.Errorf("upload %s: %w", u.key, err)
		}
	}
	return in.q.PartKeepUploads(ctx, keys)
}

func (in *importer) put(ctx context.Context, u upload) error {
	f, err := in.media.Open(u.name)
	if err != nil {
		return err
	}
	defer f.Close()
	return in.store.Bucket.Put(ctx, u.key, u.contentType, f, u.size)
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
