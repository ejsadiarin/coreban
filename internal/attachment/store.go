package attachment

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/offline"
)

// Store keeps attachment rows through internal/db/queries/attachments.sql,
// which scopes every statement by owner_id.
type Store struct {
	Pool *pgxpool.Pool
}

// Get returns one of the owner's attachments, posted or not; ok is false
// when the owner holds none under id.
func (s *Store) Get(ctx context.Context, owner, id uuid.UUID) (row dbgen.Attachment, ok bool, err error) {
	row, err = dbgen.New(s.Pool).GetAttachment(ctx, dbgen.GetAttachmentParams{ID: id, OwnerID: owner})
	if errors.Is(err, pgx.ErrNoRows) {
		return row, false, nil
	}
	return row, err == nil, err
}

// Reserve records an upload the owner is about to make, unless it would
// take them over quota bytes (0: no quota). Every row counts, posted or
// not, so an upload that never becomes a note still uses the quota until
// it is swept. An id the owner already holds is a resend: that row comes
// back as it is (created false) and counts once; one another owner holds
// is offline.ErrIDTaken.
func (s *Store) Reserve(ctx context.Context, owner, id uuid.UUID, r Request, quota int64) (row dbgen.Attachment, created bool, err error) {
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		if quota > 0 {
			if err := q.LockAttachmentOwner(ctx, owner); err != nil {
				return err
			}
			// A resend already counts: it mustn't be refused as over quota.
			got, err := q.GetAttachment(ctx, dbgen.GetAttachmentParams{ID: id, OwnerID: owner})
			if err == nil {
				row = got
				return nil
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			// Another owner's id is refused as taken, not as over quota.
			if taken, err := q.AttachmentIDTaken(ctx, id); err != nil || taken {
				if err == nil {
					err = offline.ErrIDTaken
				}
				return err
			}
			used, err := q.AttachmentUsage(ctx, owner)
			if err != nil {
				return err
			}
			if used+r.Bytes() > quota {
				return &QuotaError{Used: used, Quota: quota}
			}
		}
		p := dbgen.ReserveAttachmentParams{
			ID: id, OwnerID: owner, Kind: r.Kind, ContentType: r.ContentType, SizeBytes: r.Size,
		}
		if r.Width != nil {
			p.Width = pgtype.Int4{Int32: *r.Width, Valid: true}
		}
		if r.Height != nil {
			p.Height = pgtype.Int4{Int32: *r.Height, Valid: true}
		}
		if r.Name != nil {
			p.Name = pgtype.Text{String: *r.Name, Valid: true}
		}
		if r.Poster != nil {
			p.PosterBytes = pgtype.Int8{Int64: r.Poster.Size, Valid: true}
		}
		got, err := q.ReserveAttachment(ctx, p)
		if errors.Is(err, pgx.ErrNoRows) {
			// Taken: by this owner's resend, or by another owner.
			got, err = q.GetAttachment(ctx, dbgen.GetAttachmentParams{ID: id, OwnerID: owner})
			if errors.Is(err, pgx.ErrNoRows) {
				return offline.ErrIDTaken
			}
			row = got
			return err
		}
		row, created = got, err == nil
		return err
	})
	return row, created, err
}

// Uploaded reports whether a's file, and its poster if it declared one,
// are in the bucket at the sizes it declared.
func (b *Bucket) Uploaded(ctx context.Context, a dbgen.Attachment) (bool, error) {
	files := map[string]int64{Key(a.OwnerID, a.ID): a.SizeBytes}
	if a.PosterBytes.Valid {
		files[PosterKey(a.OwnerID, a.ID)] = a.PosterBytes.Int64
	}
	for key, want := range files {
		size, ok, err := b.Size(ctx, key)
		if err != nil || !ok || size != want {
			return false, err
		}
	}
	return true, nil
}

// Reservation is what the web gets back: the attachment's id and where
// to upload it, and its poster. A resend for an attachment already posted
// in a note gets Posted and no links: its file is fixed (ADR-0004).
type Reservation struct {
	ID           uuid.UUID  `json:"id"`
	Upload       *Link      `json:"upload,omitempty"`
	PosterUpload *Link      `json:"poster_upload,omitempty"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
	Posted       bool       `json:"posted,omitempty"`
}
