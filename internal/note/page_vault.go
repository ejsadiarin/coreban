package note

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
)

// ErrNotAPage is returned when adding attachments to a note that isn't a
// live page of the owner's: only a page takes them after it is posted.
var ErrNotAPage = errors.New("only a page takes attachments after it is posted")

// PostPage adds a page to the owner's feed straight away under id, posted
// now: what a new file in the page vault becomes (coreban#60). The worker
// picks id and writes it into the file first, so a page is never made
// twice for one file. text must already be clean (CleanPageText). An id
// the owner already holds is that page as it is; another owner's is
// offline.ErrIDTaken.
func (s *Store) PostPage(ctx context.Context, owner, id uuid.UUID, text string) (Note, error) {
	row, err := s.queries().CreatePageNote(ctx, dbgen.CreatePageNoteParams{
		ID: id, OwnerID: owner, Body: pgtype.Text{String: text, Valid: true},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		out, _, err := s.taken(ctx, owner, NewNote{ID: id, IDGiven: true})
		return out, err
	}
	if err != nil {
		return Note{}, err
	}
	return s.one(ctx, owner, row)
}

// AddAttachments gives one of the owner's live pages more uploads, after
// the attachments it holds, as many as it needs. Only an admin's page
// takes them (the handler checks; coreban#60): every other note keeps the
// attachments it was posted with (ADR-0004). Each upload is checked as
// Post checks them.
func (s *Store) AddAttachments(ctx context.Context, owner, id uuid.UUID, uploads []uuid.UUID) (Note, error) {
	if len(uploads) == 0 {
		return s.Get(ctx, owner, id)
	}
	n, err := s.Get(ctx, owner, id)
	if err != nil {
		return Note{}, err
	}
	if n.PageMadeAt == nil || n.ArchivedAt != nil || n.Link != nil {
		return Note{}, ErrNotAPage
	}
	if err := s.checkUploads(ctx, owner, uploads); err != nil {
		return Note{}, err
	}
	var row dbgen.Note
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		cur, err := q.GetNoteForUpdate(ctx, dbgen.GetNoteForUpdateParams{ID: id, OwnerID: owner})
		if err != nil {
			return notFound(err)
		}
		if !cur.PageMadeAt.Valid || cur.ArchivedAt.Valid || cur.LinkKind.Valid {
			return ErrNotAPage
		}
		k, err := q.AddToNote(ctx, dbgen.AddToNoteParams{
			NoteID: pgtype.UUID{Bytes: id, Valid: true}, FromPosition: int32(cur.AttachmentCount),
			OwnerID: owner, Ids: uploads,
		})
		if err != nil {
			return err
		}
		if k != int64(len(uploads)) {
			return ErrNotYourUpload
		}
		if err := q.CountNoteAttachments(ctx, dbgen.CountNoteAttachmentsParams{ID: id, OwnerID: owner}); err != nil {
			return err
		}
		row, err = q.GetNote(ctx, dbgen.GetNoteParams{ID: id, OwnerID: owner})
		return err
	})
	if err != nil {
		return Note{}, err
	}
	return s.one(ctx, owner, row)
}
