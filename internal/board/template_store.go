package board

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/offline"
)

// ErrTemplateNotFound is returned for a template that is not on the board.
var ErrTemplateNotFound = errors.New("template not found")

// ErrTemplateLabel is returned when a template's labels name one that is
// not on its board.
var ErrTemplateLabel = errors.New("label_ids holds a label that is not on this board")

// Template is a named starting point for new cards on one board
// (coreban#58): the title and description a new card starts with, and the
// labels it starts with. It is never a card, and the web fills its New card
// composer from it; a card keeps no link to its template.
type Template struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Labels      []Label   `json:"labels"`
}

// TemplateEdit is a template create or partial edit: a nil field stays as
// it is (or starts empty on create); LabelIDs replaces the labels when set.
type TemplateEdit struct {
	Name        *string
	Title       *string
	Description *string
	LabelIDs    *[]uuid.UUID
}

const (
	fieldTemplateTitle  = "title"
	fieldTemplateLabels = "labels"
)

// ListTemplates returns the board's templates by name, with their labels.
func (s *Store) ListTemplates(ctx context.Context, owner, boardID uuid.UUID) ([]Template, error) {
	q := s.queries()
	if err := ownedBoard(ctx, q, owner, boardID); err != nil {
		return nil, err
	}
	rows, err := q.ListTemplates(ctx, boardID)
	if err != nil {
		return nil, err
	}
	labelRows, err := q.ListBoardTemplateLabels(ctx, boardID)
	if err != nil {
		return nil, err
	}
	byTemplate := map[uuid.UUID][]Label{}
	for _, r := range labelRows {
		byTemplate[r.TemplateID] = append(byTemplate[r.TemplateID], Label{ID: r.ID, Name: r.Name, Color: textPtr(r.Color)})
	}
	out := make([]Template, len(rows))
	for i, r := range rows {
		ls := byTemplate[r.ID]
		if ls == nil {
			ls = []Label{}
		}
		out[i] = Template{ID: r.ID, Name: r.Name, Title: r.Title, Description: r.Description, Labels: ls}
	}
	return out, nil
}

// CreateTemplate defines a template on one of the owner's boards. A
// template the owner already holds under a web-picked id comes back as it
// is (created false); one another owner holds is offline.ErrIDTaken.
func (s *Store) CreateTemplate(ctx context.Context, owner, boardID uuid.UUID, n New, e TemplateEdit) (t Template, created bool, err error) {
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		if err := ownedBoard(ctx, q, owner, boardID); err != nil {
			return err
		}
		if n.IDGiven {
			if row, err := q.GetOwnedTemplate(ctx, dbgen.GetOwnedTemplateParams{ID: n.ID, OwnerID: owner}); err == nil {
				t, err = readTemplate(ctx, q, row.BoardID, n.ID)
				return err
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		times := offline.EditTimes{}
		times.Set(n.EditedAt, fieldName, fieldTemplateTitle, fieldDescription, fieldTemplateLabels)
		k, err := q.CreateTemplate(ctx, dbgen.CreateTemplateParams{ID: n.ID, BoardID: boardID, Name: deref(e.Name),
			Title: deref(e.Title), Description: deref(e.Description), FieldEditedAt: times.JSON()})
		if err != nil {
			return err
		}
		if k == 0 {
			return offline.ErrIDTaken
		}
		created = true
		if e.LabelIDs != nil {
			if err := setTemplateLabels(ctx, q, boardID, n.ID, *e.LabelIDs); err != nil {
				return err
			}
		}
		t, err = readTemplate(ctx, q, boardID, n.ID)
		return err
	})
	return t, created, err
}

// EditTemplate changes one of the board's templates. Each field applies
// unless it was last changed after at (ADR-0007); the template comes back
// as it now is.
func (s *Store) EditTemplate(ctx context.Context, owner, boardID, id uuid.UUID, e TemplateEdit, at time.Time) (Template, error) {
	var t Template
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		if err := ownedBoard(ctx, q, owner, boardID); err != nil {
			return err
		}
		cur, err := q.LockTemplate(ctx, dbgen.LockTemplateParams{ID: id, BoardID: boardID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTemplateNotFound
		}
		if err != nil {
			return err
		}
		times, err := offline.ParseEditTimes(cur.FieldEditedAt)
		if err != nil {
			return err
		}
		p := dbgen.UpdateTemplateParams{ID: id, BoardID: boardID, Name: cur.Name, Title: cur.Title, Description: cur.Description}
		if e.Name != nil && times.Apply(fieldName, at) {
			p.Name = *e.Name
		}
		if e.Title != nil && times.Apply(fieldTemplateTitle, at) {
			p.Title = *e.Title
		}
		if e.Description != nil && times.Apply(fieldDescription, at) {
			p.Description = *e.Description
		}
		if e.LabelIDs != nil && times.Apply(fieldTemplateLabels, at) {
			if err := setTemplateLabels(ctx, q, boardID, id, *e.LabelIDs); err != nil {
				return err
			}
		}
		p.FieldEditedAt = times.JSON()
		if err := q.UpdateTemplate(ctx, p); err != nil {
			return err
		}
		t, err = readTemplate(ctx, q, boardID, id)
		return err
	})
	return t, err
}

// DeleteTemplate deletes one of the board's templates. Cards made from it
// are left as they are.
func (s *Store) DeleteTemplate(ctx context.Context, owner, boardID, id uuid.UUID) error {
	q := s.queries()
	if err := ownedBoard(ctx, q, owner, boardID); err != nil {
		return err
	}
	n, err := q.DeleteTemplate(ctx, dbgen.DeleteTemplateParams{ID: id, BoardID: boardID})
	if err == nil && n == 0 {
		return ErrTemplateNotFound
	}
	return err
}

// setTemplateLabels replaces the template's labels, all of which must be
// the board's.
func setTemplateLabels(ctx context.Context, q *dbgen.Queries, boardID, id uuid.UUID, labelIDs []uuid.UUID) error {
	ids := uniqueIDs(labelIDs)
	n, err := q.CountBoardLabels(ctx, dbgen.CountBoardLabelsParams{BoardID: boardID, LabelIds: ids})
	if err != nil {
		return err
	}
	if int(n) != len(ids) {
		return ErrTemplateLabel
	}
	if err := q.ClearTemplateLabels(ctx, id); err != nil {
		return err
	}
	return q.AddTemplateLabels(ctx, dbgen.AddTemplateLabelsParams{TemplateID: id, BoardID: boardID, LabelIds: ids})
}

// readTemplate reads one of the board's templates with its labels.
func readTemplate(ctx context.Context, q *dbgen.Queries, boardID, id uuid.UUID) (Template, error) {
	row, err := q.GetTemplate(ctx, dbgen.GetTemplateParams{ID: id, BoardID: boardID})
	if errors.Is(err, pgx.ErrNoRows) {
		return Template{}, ErrTemplateNotFound
	}
	if err != nil {
		return Template{}, err
	}
	rows, err := q.TemplateLabels(ctx, id)
	if err != nil {
		return Template{}, err
	}
	t := Template{ID: row.ID, Name: row.Name, Title: row.Title, Description: row.Description, Labels: []Label{}}
	for _, r := range rows {
		t.Labels = append(t.Labels, Label{ID: r.ID, Name: r.Name, Color: textPtr(r.Color)})
	}
	return t, nil
}

func uniqueIDs(ids []uuid.UUID) []uuid.UUID {
	seen := map[uuid.UUID]bool{}
	out := []uuid.UUID{}
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
