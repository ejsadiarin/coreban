package board

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/offline"
)

// BoardWeek is one week of a board, by its Monday: its optional week goal
// and retro note (ADR-0008).
type BoardWeek struct {
	Week  string  `json:"week"`
	Goal  *string `json:"goal"`
	Retro *string `json:"retro"`
}

// Review is a Week review: the week's goal and retro note, and its cards,
// each in one group. Remaining is what the week still holds unfinished:
// only a week that hasn't ended has any.
type Review struct {
	BoardWeek
	Completed []Card `json:"completed"`
	Slipped   []Card `json:"slipped"`
	Archived  []Card `json:"archived"`
	Remaining []Card `json:"remaining"`
}

func (r Review) inZone(loc *time.Location) Review {
	r.Completed = cardList(r.Completed).inZone(loc)
	r.Slipped = cardList(r.Slipped).inZone(loc)
	r.Archived = cardList(r.Archived).inZone(loc)
	r.Remaining = cardList(r.Remaining).inZone(loc)
	return r
}

// Edit-time fields of a board's week.
const (
	fieldGoal  = "goal"
	fieldRetro = "retro"
)

// MaxGoal bounds a week goal, a line of what the week is for, and MaxRetro
// a retro note, in characters.
const (
	MaxGoal  = 500
	MaxRetro = 20000
)

// TextEdit is an edit of an optional text field: Set false leaves it as it
// is; else Text replaces it, nil clearing it.
type TextEdit struct {
	Set  bool
	Text *string
}

// WeekEdit is a partial edit of a board's week.
type WeekEdit struct {
	Goal, Retro TextEdit
}

func boardWeek(week time.Time, goal, retro pgtype.Text) BoardWeek {
	w := BoardWeek{Week: formatWeek(week)}
	if goal.Valid {
		w.Goal = &goal.String
	}
	if retro.Valid {
		w.Retro = &retro.String
	}
	return w
}

// GetWeek (getWeek in a transaction) returns one week of one of the owner's boards; a week never
// written has neither goal nor retro note.
func (s *Store) GetWeek(ctx context.Context, owner, boardID uuid.UUID, week time.Time) (BoardWeek, error) {
	return getWeek(ctx, s.queries(), owner, boardID, week)
}

func getWeek(ctx context.Context, q *dbgen.Queries, owner, boardID uuid.UUID, week time.Time) (BoardWeek, error) {
	if err := ownedBoard(ctx, q, owner, boardID); err != nil {
		return BoardWeek{}, err
	}
	return readWeek(ctx, q, boardID, week)
}

// readWeek reads a week of a board known to be the owner's.
func readWeek(ctx context.Context, q *dbgen.Queries, boardID uuid.UUID, week time.Time) (BoardWeek, error) {
	row, err := q.GetBoardWeek(ctx, dbgen.GetBoardWeekParams{BoardID: boardID, Week: pgWeek(&week)})
	if errors.Is(err, pgx.ErrNoRows) {
		return BoardWeek{Week: formatWeek(week)}, nil
	}
	if err != nil {
		return BoardWeek{}, err
	}
	return boardWeek(week, row.Goal, row.Retro), nil
}

// EditWeek changes a week's goal or retro note on one of the owner's weekly
// boards (else ErrNotWeekly), each unless it was last changed after at
// (ADR-0007).
func (s *Store) EditWeek(ctx context.Context, owner, boardID uuid.UUID, week time.Time, e WeekEdit, at time.Time) (BoardWeek, error) {
	var w BoardWeek
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		board, err := q.LockOwnedBoard(ctx, dbgen.LockOwnedBoardParams{ID: boardID, OwnerID: owner})
		if err != nil {
			return notFound(err)
		}
		if Cadence(board.Cadence) != CadenceWeekly {
			return ErrNotWeekly
		}
		cur, err := q.LockBoardWeek(ctx, dbgen.LockBoardWeekParams{BoardID: boardID, Week: pgWeek(&week)})
		if err != nil {
			return err
		}
		times, err := offline.ParseEditTimes(cur.FieldEditedAt)
		if err != nil {
			return err
		}
		goal, retro := cur.Goal, cur.Retro
		if e.Goal.Set && times.Apply(fieldGoal, at) {
			goal = text(e.Goal.Text)
		}
		if e.Retro.Set && times.Apply(fieldRetro, at) {
			retro = text(e.Retro.Text)
		}
		if err := q.UpdateBoardWeek(ctx, dbgen.UpdateBoardWeekParams{
			BoardID: boardID, Week: pgWeek(&week), Goal: goal, Retro: retro, FieldEditedAt: times.JSON(),
		}); err != nil {
			return err
		}
		w = boardWeek(week, goal, retro)
		return nil
	})
	return w, err
}

// Review returns the Week review of one week of the owner's board, after
// carry-over, read from one snapshot: the current week's reads as it
// stands so far. It is there for any week, also on a board since switched
// back to continuous. A card that slipped out of the week is Slipped; one
// the week holds is Archived or Completed, else Remaining while the week
// hasn't ended. A card a week that has ended still holds unfinished is on
// a board switched to continuous before that week ended: it is Slipped,
// as it will be when the board is weekly again. Each card is in the group
// its state now puts it in.
func (s *Store) Review(ctx context.Context, owner, boardID uuid.UUID, week time.Time) (Review, error) {
	current, err := s.catchUp(ctx, owner)
	if err != nil {
		return Review{}, err
	}
	var r Review
	err = pgx.BeginTxFunc(ctx, s.Pool, snapshot,
		func(tx pgx.Tx) error {
			q := dbgen.New(tx)
			w, err := getWeek(ctx, q, owner, boardID, week)
			if err != nil {
				return err
			}
			rows, err := q.ListWeekCards(ctx, dbgen.ListWeekCardsParams{BoardID: boardID, Week: pgWeek(&week)})
			if err != nil {
				return err
			}
			cards := cardsFromRows(rows, func(row dbgen.ListWeekCardsRow) dbgen.GetCardRow { return dbgen.GetCardRow(row) })
			if err := attachCardDetails(ctx, q, boardID, cards); err != nil {
				return err
			}
			r = Review{BoardWeek: w, Completed: []Card{}, Slipped: []Card{}, Archived: []Card{}, Remaining: []Card{}}
			for i, k := range cards {
				// The row, not the card: a continuous board's cards leave
				// out the weeks they slipped from.
				slipped := slices.ContainsFunc(rows[i].Slipped, func(d pgtype.Date) bool { return d.Time.Equal(week) })
				switch {
				case slipped:
					r.Slipped = append(r.Slipped, k)
				case k.ArchivedAt != nil:
					r.Archived = append(r.Archived, k)
				case k.Status == StatusDone:
					r.Completed = append(r.Completed, k)
				case week.Before(current):
					r.Slipped = append(r.Slipped, k)
				default:
					r.Remaining = append(r.Remaining, k)
				}
			}
			return nil
		})
	return r, err
}
