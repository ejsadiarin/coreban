package note

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/merge"
)

// Conflict is one of the owner's conflict copies still in the feed: the
// note CopyID holds an edit of the note OfID that changed the same lines
// as another and didn't become its text (coreban#61).
type Conflict struct {
	CopyID    uuid.UUID `json:"copy_id"`
	OfID      uuid.UUID `json:"of_id"`
	MadeAt    time.Time `json:"made_at"`
	FirstLine string    `json:"first_line"`
}

// conflict is text set aside as a conflict copy, and when it was written.
type conflict struct {
	text string
	at   time.Time
}

// resolved is what an edit of a note's text does: change it to text, or
// not, and keep aside as a conflict copy, unless it is empty
// (asideIsCurrent: the note's text before the edit).
type resolved struct {
	change         bool
	text           string
	aside          string
	asideIsCurrent bool
}

// resolveText decides an edit of a note's text from current to next. With
// no base, the newer text wins whole (wins: the edit is no older than the
// text's last edit; ADR-0007). An edit made from the text as it is
// applies, whatever its time. One made from an older text is merged with
// what changed since, line by line; where both changed the same lines, the
// newer text wins and the other is set aside.
func resolveText(current, next string, base *string, wins bool) resolved {
	switch {
	case next == current:
		return resolved{}
	case base == nil:
		return resolved{change: wins, text: next}
	case *base == current:
		return resolved{change: true, text: next}
	}
	if merged, ok := merge.Lines(*base, current, next); ok {
		return resolved{change: merged != current, text: merged}
	}
	if wins {
		return resolved{change: true, text: next, aside: current, asideIsCurrent: true}
	}
	return resolved{aside: next}
}

// ConflictTitle is text with its first line marked as a conflict copy
// written at at.
func ConflictTitle(text string, at time.Time) string {
	first, rest, more := strings.Cut(text, "\n")
	first += " (conflict copy, " + at.UTC().Format("2 Jan 2006 15:04") + " UTC)"
	if !more {
		return first
	}
	return first + "\n" + rest
}

// keepConflict makes c a conflict copy of the note of, under id, in q's
// transaction: a page, titled as a copy, if the note is one (or c is too
// long for a plain note), else a plain note. Making one twice under one id
// makes it once.
func keepConflict(ctx context.Context, q *dbgen.Queries, owner, of, id uuid.UUID, page, admin bool, c conflict) (dbgen.Note, error) {
	text := c.text
	if !page && utf8.RuneCountInString(text) > MaxNoteText(admin) {
		page = true
	}
	if page {
		if t := ConflictTitle(text, c.at); utf8.RuneCountInString(t) <= MaxPageLength {
			text = t
		}
	}
	row, err := q.CreateConflictCopy(ctx, dbgen.CreateConflictCopyParams{
		ID: id, OwnerID: owner, Body: pgtype.Text{String: text, Valid: true}, Page: page,
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return dbgen.Note{}, fmt.Errorf("keep a conflict copy: %w", err)
	}
	if err := q.AddNoteConflict(ctx, dbgen.AddNoteConflictParams{CopyID: id, OfID: of, OwnerID: owner}); err != nil {
		return dbgen.Note{}, fmt.Errorf("keep a conflict copy: %w", err)
	}
	return row, nil
}

// KeepConflict makes text, written at at, a conflict copy of the owner's
// note of, under id: what the page vault does with a conflict copy
// Syncthing made of a page's file. Making one twice under one id makes it
// once. text must already be clean (CleanPageText). Only an admin has a
// page vault, so the copy has an admin's length.
func (s *Store) KeepConflict(ctx context.Context, owner, of, id uuid.UUID, text string, at time.Time) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		n, err := q.GetNote(ctx, dbgen.GetNoteParams{ID: of, OwnerID: owner})
		if err != nil {
			return notFound(err)
		}
		_, err = keepConflict(ctx, q, owner, of, id, n.PageMadeAt.Valid, true, conflict{text: text, at: at})
		return err
	})
}

// Conflicts lists the owner's conflict copies still in the feed, newest
// first.
func (s *Store) Conflicts(ctx context.Context, owner uuid.UUID) ([]Conflict, error) {
	rows, err := s.queries().ListNoteConflicts(ctx, owner)
	if err != nil {
		return nil, fmt.Errorf("list conflict copies: %w", err)
	}
	out := make([]Conflict, 0, len(rows))
	for _, r := range rows {
		out = append(out, Conflict{CopyID: r.CopyID, OfID: r.OfID, MadeAt: r.MadeAt.Time, FirstLine: r.FirstLine})
	}
	return out, nil
}
