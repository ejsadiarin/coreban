package export

import (
	"context"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"

	"github.com/ejsadiarin/coreban/internal/attachment"
	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
)

// MissingFile is an attachment whose file or poster isn't in storage.
type MissingFile struct {
	ID       uuid.UUID `json:"id"`
	Kind     string    `json:"kind"`
	Name     *string   `json:"name,omitempty"`
	NoteDate time.Time `json:"note_date"`
}

// checksAtOnce is how many files are looked up in storage at a time.
const checksAtOnce = 16

// MissingFiles lists the owner's posted attachments that a full export leaves
// out, in the order of their notes. Only sizes are read, no file.
func (s *Store) MissingFiles(ctx context.Context, owner uuid.UUID) ([]MissingFile, error) {
	q := dbgen.New(s.Pool)
	attachments, err := q.PartAttachments(ctx, owner)
	if err != nil {
		return nil, err
	}
	notes, err := q.PartNotes(ctx, owner)
	if err != nil {
		return nil, err
	}
	gone := make([]bool, len(attachments))
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(checksAtOnce)
	for i, a := range attachments {
		g.Go(func() error {
			size, ok, err := s.Bucket.Size(ctx, attachment.Key(owner, a.ID))
			if err != nil {
				return err
			}
			gone[i] = !ok || size != a.SizeBytes
			if gone[i] || !a.PosterBytes.Valid {
				return nil
			}
			size, ok, err = s.Bucket.Size(ctx, attachment.PosterKey(owner, a.ID))
			gone[i] = !ok || size != a.PosterBytes.Int64
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	missing := []MissingFile{}
	for _, n := range notes {
		for i, a := range attachments {
			if gone[i] && a.NoteID.Bytes == n.ID {
				m := MissingFile{ID: a.ID, Kind: a.Kind, NoteDate: n.CreatedAt.Time.UTC()}
				if a.Name.Valid {
					m.Name = &a.Name.String
				}
				missing = append(missing, m)
			}
		}
	}
	return missing, nil
}
