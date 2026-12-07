package board

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/offline"
)

// ErrLabelNotFound is returned for a label that is not on the board.
var ErrLabelNotFound = errors.New("label not found")

// LabelTakenError is returned when the board already has a label with the
// name (ignoring case).
type LabelTakenError struct{ Name string }

func (e *LabelTakenError) Error() string {
	return fmt.Sprintf("this board already has a label named %q", e.Name)
}

// uniqueViolation is Postgres's SQLSTATE for a unique constraint breach.
const uniqueViolation = "23505"

// labelTaken turns a unique violation on the label name into
// LabelTakenError.
func labelTaken(err error, name string) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation {
		return &LabelTakenError{Name: name}
	}
	return err
}

// ownedBoard confirms the board is the owner's.
func ownedBoard(ctx context.Context, q *dbgen.Queries, owner, boardID uuid.UUID) error {
	_, err := q.GetBoard(ctx, dbgen.GetBoardParams{ID: boardID, OwnerID: owner})
	return notFound(err)
}

// attachLabels sets each card's labels from the board's labelling.
func attachLabels(ctx context.Context, q *dbgen.Queries, boardID uuid.UUID, cards []Card) error {
	if len(cards) == 0 {
		return nil
	}
	rows, err := q.ListBoardCardLabels(ctx, boardID)
	if err != nil {
		return err
	}
	byCard := map[uuid.UUID][]Label{}
	for _, r := range rows {
		byCard[r.CardID] = append(byCard[r.CardID], Label{ID: r.ID, Name: r.Name, Color: textPtr(r.Color)})
	}
	for i := range cards {
		if ls := byCard[cards[i].ID]; ls != nil {
			cards[i].Labels = ls
		}
	}
	return nil
}

// ListLabels returns the board's labels by name.
func (s *Store) ListLabels(ctx context.Context, owner, boardID uuid.UUID) ([]Label, error) {
	q := s.queries()
	if err := ownedBoard(ctx, q, owner, boardID); err != nil {
		return nil, err
	}
	rows, err := q.ListLabels(ctx, boardID)
	if err != nil {
		return nil, err
	}
	out := make([]Label, len(rows))
	for i, r := range rows {
		out[i] = Label{ID: r.ID, Name: r.Name, Color: textPtr(r.Color)}
	}
	return out, nil
}

// CreateLabel defines a label on one of the owner's boards. A label the
// owner already holds under a web-picked id comes back as it is, from
// whichever board it is on (created false); one another owner holds is
// offline.ErrIDTaken. A label made offline on two devices under the same
// name becomes one: the board's existing label answers the create
// (matched true) instead of a 409 (coreban#42).
func (s *Store) CreateLabel(ctx context.Context, owner, boardID uuid.UUID, n New, name string, color *string) (l Label, created, matched bool, err error) {
	if n.IDGiven {
		if l, err = s.ownedLabel(ctx, owner, n.ID); !errors.Is(err, ErrLabelNotFound) {
			return l, false, false, err
		}
	}
	q := s.queries()
	if err := ownedBoard(ctx, q, owner, boardID); err != nil {
		return Label{}, false, false, err
	}
	times := offline.EditTimes{}
	times.Set(n.EditedAt, fieldName, fieldColor)
	k, err := q.CreateLabel(ctx, dbgen.CreateLabelParams{ID: n.ID, BoardID: boardID, Name: name, Color: text(color), FieldEditedAt: times.JSON()})
	if err != nil {
		err = labelTaken(err, name)
		// A resend racing the first send can meet its name before its id.
		var taken *LabelTakenError
		if errors.As(err, &taken) && n.IDGiven {
			if l, owned := s.ownedLabel(ctx, owner, n.ID); owned == nil {
				return l, false, false, nil
			}
			// Two devices made the same name offline: the first to arrive
			// is the label (coreban#42).
			if l, matched, found := labelByName(ctx, q, boardID, name); found != nil {
				return Label{}, false, false, found
			} else if matched {
				return l, false, true, nil
			}
		}
		return Label{}, false, false, err
	}
	switch {
	case k == 0:
		// A resend that raced the first send, or another owner's id.
		if l, err = s.ownedLabel(ctx, owner, n.ID); errors.Is(err, ErrLabelNotFound) {
			err = offline.ErrIDTaken
		}
		return l, false, false, err
	}
	return Label{ID: n.ID, Name: name, Color: color}, true, false, nil
}

// labelByName reads the board's label with this name, ignoring case.
func labelByName(ctx context.Context, q *dbgen.Queries, boardID uuid.UUID, name string) (Label, bool, error) {
	row, err := q.GetLabelByName(ctx, dbgen.GetLabelByNameParams{BoardID: boardID, Name: name})
	if errors.Is(err, pgx.ErrNoRows) {
		return Label{}, false, nil
	}
	if err != nil {
		return Label{}, false, err
	}
	return Label{ID: row.ID, Name: row.Name, Color: textPtr(row.Color)}, true, nil
}

// ownedLabel reads one of the owner's labels from whichever board it is on.
func (s *Store) ownedLabel(ctx context.Context, owner, id uuid.UUID) (Label, error) {
	row, err := s.queries().GetOwnedLabel(ctx, dbgen.GetOwnedLabelParams{ID: id, OwnerID: owner})
	if errors.Is(err, pgx.ErrNoRows) {
		return Label{}, ErrLabelNotFound
	}
	return Label{ID: row.ID, Name: row.Name, Color: textPtr(row.Color)}, err
}

// EditLabel renames or recolours one of the board's labels. Each field
// applies unless it was last changed after at (ADR-0007); the label comes
// back as it now is.
func (s *Store) EditLabel(ctx context.Context, owner, boardID, id uuid.UUID, e LabelEdit, at time.Time) (Label, error) {
	var l Label
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		if err := ownedBoard(ctx, q, owner, boardID); err != nil {
			return err
		}
		cur, err := q.LockLabel(ctx, dbgen.LockLabelParams{ID: id, BoardID: boardID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrLabelNotFound
		}
		if err != nil {
			return err
		}
		l = Label{ID: id, Name: cur.Name, Color: textPtr(cur.Color)}
		times, err := offline.ParseEditTimes(cur.FieldEditedAt)
		if err != nil {
			return err
		}
		next := l
		if e.Name != nil && times.Apply(fieldName, at) {
			next.Name = *e.Name
		}
		if e.SetColor && times.Apply(fieldColor, at) {
			next.Color = e.Color
		}
		p := dbgen.UpdateLabelParams{ID: id, BoardID: boardID, Name: next.Name, Color: text(next.Color), FieldEditedAt: times.JSON()}
		if err := q.UpdateLabel(ctx, p); err != nil {
			return labelTaken(err, next.Name)
		}
		l = next
		return nil
	})
	return l, err
}

// textPtr reads a nullable text column.
func textPtr(t pgtype.Text) *string {
	if !t.Valid {
		return nil
	}
	v := t.String
	return &v
}

// DeleteLabel deletes one of the board's labels, detaching it from its
// cards.
func (s *Store) DeleteLabel(ctx context.Context, owner, boardID, id uuid.UUID) error {
	q := s.queries()
	if err := ownedBoard(ctx, q, owner, boardID); err != nil {
		return err
	}
	n, err := q.DeleteLabel(ctx, dbgen.DeleteLabelParams{ID: id, BoardID: boardID})
	if err == nil && n == 0 {
		return ErrLabelNotFound
	}
	return err
}

// SetCardLabel applies (on) or removes a board label on one of its cards,
// and returns the card as it now is. Both are idempotent; a label from
// another board is ErrLabelNotFound. Each label on a card keeps its own
// edit time (ADR-0007): the change applies (applied) only when at is no
// older than that label's last change on the card.
func (s *Store) SetCardLabel(ctx context.Context, owner, boardID, cardID, labelID uuid.UUID, on bool, at time.Time) (c Card, applied bool, err error) {
	if _, err := s.catchUp(ctx, owner); err != nil {
		return Card{}, false, err
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		if err := ownedBoard(ctx, q, owner, boardID); err != nil {
			return err
		}
		raw, err := q.LockCardLabels(ctx, dbgen.LockCardLabelsParams{ID: cardID, BoardID: boardID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrCardNotFound
		}
		if err != nil {
			return err
		}
		if _, err := q.LabelOnBoard(ctx, dbgen.LabelOnBoardParams{ID: labelID, BoardID: boardID}); errors.Is(err, pgx.ErrNoRows) {
			return ErrLabelNotFound
		} else if err != nil {
			return err
		}
		times, err := offline.ParseEditTimes(raw)
		if err != nil {
			return err
		}
		if applied = times.Apply(cardLabelField(times, labelID), at); applied {
			if err := writeCardLabel(ctx, q, cardID, labelID, on, times); err != nil {
				return err
			}
		}
		c, err = readCard(ctx, q, owner, boardID, cardID)
		return err
	})
	return c, applied && err == nil, err
}

// cardLabelField is the edit-time key of one label on a card. A card
// whose labels last changed while they were one field (fieldLabels) gives
// that time to each label that has no time of its own yet.
func cardLabelField(times offline.EditTimes, labelID uuid.UUID) string {
	key := fieldLabel + labelID.String()
	if _, own := times[key]; !own {
		if whole, ok := times[fieldLabels]; ok {
			times[key] = whole
		}
	}
	return key
}

// writeCardLabel applies or removes the label and records the card's edit
// times.
func writeCardLabel(ctx context.Context, q *dbgen.Queries, cardID, labelID uuid.UUID, on bool, times offline.EditTimes) error {
	var err error
	if on {
		err = q.ApplyLabel(ctx, dbgen.ApplyLabelParams{CardID: cardID, LabelID: labelID})
	} else {
		err = q.RemoveLabel(ctx, dbgen.RemoveLabelParams{CardID: cardID, LabelID: labelID})
	}
	// A label deleted since LabelOnBoard is caught by the foreign key.
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == foreignKeyViolation {
		return ErrLabelNotFound
	}
	if err != nil {
		return err
	}
	return q.SetCardEditTimes(ctx, dbgen.SetCardEditTimesParams{ID: cardID, FieldEditedAt: times.JSON()})
}
