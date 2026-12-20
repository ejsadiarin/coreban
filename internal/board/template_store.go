package board

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/offline"
)

// ErrTemplateNotFound is returned for a template that is not on the board.
var ErrTemplateNotFound = errors.New("template not found")

// ErrTemplateLabel is returned when a template's labels name one that is
// not on its board.
var ErrTemplateLabel = errors.New("label_ids holds a label that is not on this board")

// ErrTemplateColumn is returned when a template's column is not on its
// board.
var ErrTemplateColumn = errors.New("column_id is not a column on this board")

// Template is a named starting point for new cards on one board
// (coreban#58): the title and description a new card starts with, the
// labels it starts with, and (coregateway#230) the column it starts in and
// its reminders before its date. It is never a card, and the web fills its
// New card composer from it; a card keeps no link to its template.
type Template struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Labels      []Label   `json:"labels"`
	// ColumnID is the column a card made from it starts in, or nil to
	// leave the composer's as it is. Deleting the column clears it.
	ColumnID  *uuid.UUID         `json:"column_id"`
	Reminders []TemplateReminder `json:"reminders"`
}

// TemplateReminder is one reminder a template gives a card, as an offset
// from the date the card is given (the web's DueOffset): Minutes before a
// timed due; Days before a day's due at Time; or at Start on the first day
// of a range. A template holds no dates of its own, so a picked date and
// time is not one.
type TemplateReminder struct {
	Minutes *int   `json:"minutes,omitempty"`
	Days    *int   `json:"days,omitempty"`
	Time    string `json:"time,omitempty"`
	Start   string `json:"start,omitempty"`
}

// MaxTemplateReminders is as many as a new card takes.
const MaxTemplateReminders = 5

// TemplateEdit is a template create or partial edit: a nil field stays as
// it is (or starts empty on create); LabelIDs replaces the labels when set,
// and Reminders the reminders. SetColumn sets ColumnID, nil clearing it.
type TemplateEdit struct {
	Name        *string
	Title       *string
	Description *string
	LabelIDs    *[]uuid.UUID
	SetColumn   bool
	ColumnID    *uuid.UUID
	Reminders   *[]TemplateReminder
}

const (
	fieldTemplateTitle     = "title"
	fieldTemplateLabels    = "labels"
	fieldTemplateColumn    = "column"
	fieldTemplateReminders = "reminders"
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
		out[i] = Template{ID: r.ID, Name: r.Name, Title: r.Title, Description: r.Description, Labels: ls,
			ColumnID: optID(r.ColumnID), Reminders: parseReminders(r.Reminders)}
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
		times.Set(n.EditedAt, fieldName, fieldTemplateTitle, fieldDescription, fieldTemplateLabels,
			fieldTemplateColumn, fieldTemplateReminders)
		column := pgtype.UUID{}
		if e.SetColumn && e.ColumnID != nil {
			c, err := templateColumn(ctx, q, boardID, *e.ColumnID)
			if err != nil {
				return err
			}
			column = c
		}
		reminders := []TemplateReminder{}
		if e.Reminders != nil {
			reminders = *e.Reminders
		}
		k, err := q.CreateTemplate(ctx, dbgen.CreateTemplateParams{ID: n.ID, BoardID: boardID, Name: deref(e.Name),
			Title: deref(e.Title), Description: deref(e.Description), ColumnID: column,
			Reminders: remindersJSON(reminders), FieldEditedAt: times.JSON()})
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
		p := dbgen.UpdateTemplateParams{ID: id, BoardID: boardID, Name: cur.Name, Title: cur.Title, Description: cur.Description,
			ColumnID: cur.ColumnID, Reminders: cur.Reminders}
		if e.Name != nil && times.Apply(fieldName, at) {
			p.Name = *e.Name
		}
		if e.Title != nil && times.Apply(fieldTemplateTitle, at) {
			p.Title = *e.Title
		}
		if e.Description != nil && times.Apply(fieldDescription, at) {
			p.Description = *e.Description
		}
		if e.SetColumn && times.Apply(fieldTemplateColumn, at) {
			p.ColumnID = pgtype.UUID{}
			if e.ColumnID != nil {
				if p.ColumnID, err = templateColumn(ctx, q, boardID, *e.ColumnID); err != nil {
					return err
				}
			}
		}
		if e.Reminders != nil && times.Apply(fieldTemplateReminders, at) {
			p.Reminders = remindersJSON(*e.Reminders)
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
	t := Template{ID: row.ID, Name: row.Name, Title: row.Title, Description: row.Description, Labels: []Label{},
		ColumnID: optID(row.ColumnID), Reminders: parseReminders(row.Reminders)}
	for _, r := range rows {
		t.Labels = append(t.Labels, Label{ID: r.ID, Name: r.Name, Color: textPtr(r.Color)})
	}
	return t, nil
}

// templateColumn is the column for a template, which must be on its board.
func templateColumn(ctx context.Context, q *dbgen.Queries, boardID, columnID uuid.UUID) (pgtype.UUID, error) {
	_, err := q.GetColumn(ctx, dbgen.GetColumnParams{ID: columnID, BoardID: boardID})
	if errors.Is(err, pgx.ErrNoRows) {
		return pgtype.UUID{}, ErrTemplateColumn
	}
	if err != nil {
		return pgtype.UUID{}, err
	}
	return pgtype.UUID{Bytes: columnID, Valid: true}, nil
}

func optID(id pgtype.UUID) *uuid.UUID {
	if !id.Valid {
		return nil
	}
	u := uuid.UUID(id.Bytes)
	return &u
}

func remindersJSON(rs []TemplateReminder) []byte {
	b, _ := json.Marshal(rs)
	return b
}

// parseReminders reads a template's stored reminders; what it can't read
// is left out rather than failing the template.
func parseReminders(b []byte) []TemplateReminder {
	rs := []TemplateReminder{}
	if err := json.Unmarshal(b, &rs); err != nil || rs == nil {
		return []TemplateReminder{}
	}
	return rs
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
