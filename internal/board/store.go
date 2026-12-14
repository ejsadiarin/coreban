package board

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/offline"
	"github.com/ejsadiarin/coreban/internal/weeks"
)

// Store persists boards through the sqlc queries in
// internal/db/queries/boards.sql, which scope every board statement by
// owner_id: an owner can never read or change another owner's board.
type Store struct {
	Pool *pgxpool.Pool
	// Weeks says which week it is for an owner, which weekly boards plan
	// and carry over by (ADR-0008).
	Weeks *weeks.Clock
}

// write runs fn in a transaction as a card write (weeks.Write), with the
// owner's current week, then read (when not nil) in the same transaction:
// a response read there shows every card the write brought back.
func (s *Store) write(ctx context.Context, owner uuid.UUID, fn func(q *dbgen.Queries, current time.Time) error, read func(q *dbgen.Queries) error) error {
	current, err := s.Weeks.Current(ctx, owner)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		if err := weeks.Write(ctx, q, owner, current, func() error { return fn(q, current) }); err != nil || read == nil {
			return err
		}
		return read(q)
	})
}

// catchUp carries over the owner's cards before a read, so it shows each
// card in the week it is in now, and returns the owner's current week.
func (s *Store) catchUp(ctx context.Context, owner uuid.UUID) (time.Time, error) {
	current, err := s.Weeks.Current(ctx, owner)
	if err != nil {
		return time.Time{}, err
	}
	return current, weeks.CarryOver(ctx, s.queries(), owner, current)
}

func (s *Store) queries() *dbgen.Queries { return dbgen.New(s.Pool) }

// Create makes a board with the default columns in one transaction. A
// board the owner already holds under a web-picked id comes back as it is
// (created false); one another owner holds is offline.ErrIDTaken. When
// columnIDs is given (one per default column), the columns take those ids
// so cards made offline can name them before the board syncs (coreban#43).
func (s *Store) Create(ctx context.Context, owner uuid.UUID, n New, name string, columnIDs []uuid.UUID) (b Board, created bool, err error) {
	if n.IDGiven {
		if b, err = s.Get(ctx, owner, n.ID, nil); !errors.Is(err, ErrNotFound) {
			return b, false, err
		}
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		b = Board{ID: n.ID, Name: name, Cadence: CadenceContinuous}
		times := offline.EditTimes{}
		times.Set(n.EditedAt, fieldName)
		row, err := q.CreateBoard(ctx, dbgen.CreateBoardParams{ID: b.ID, OwnerID: owner, Name: name, FieldEditedAt: times.JSON()})
		if errors.Is(err, pgx.ErrNoRows) {
			return errIDTaken
		}
		if err != nil {
			return fmt.Errorf("insert board: %w", err)
		}
		b.CreatedAt, b.UpdatedAt = row.CreatedAt.Time, row.UpdatedAt.Time
		for i, c := range defaultColumns {
			c.ID, c.Position, c.Cards = uuid.New(), float64(i), []Card{}
			if columnIDs != nil {
				c.ID = columnIDs[i]
			}
			times := offline.EditTimes{}
			times.Set(n.EditedAt, fieldName, fieldStatus, fieldPosition)
			k, err := q.CreateColumn(ctx, dbgen.CreateColumnParams{
				ID: c.ID, BoardID: b.ID, Name: c.Name, Status: string(c.Status), Position: c.Position,
				FieldEditedAt: times.JSON(),
			})
			if err != nil {
				return fmt.Errorf("insert column: %w", err)
			}
			if k == 0 {
				// A column id another board holds: the board rolls back.
				return errIDTaken
			}
			b.Columns = append(b.Columns, c)
		}
		return nil
	})
	if errors.Is(err, errIDTaken) {
		// A resend that raced the first send, or another owner's id.
		if b, err = s.Get(ctx, owner, n.ID, nil); errors.Is(err, ErrNotFound) {
			err = offline.ErrIDTaken
		}
		return b, false, err
	}
	return b, err == nil, err
}

// List returns the owner's boards, oldest first, without columns.
func (s *Store) List(ctx context.Context, owner uuid.UUID) ([]Board, error) {
	current, err := s.catchUp(ctx, owner)
	if err != nil {
		return nil, err
	}
	var boards []Board
	err = pgx.BeginTxFunc(ctx, s.Pool, snapshot, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		rows, err := q.ListBoards(ctx, owner)
		if err != nil {
			return err
		}
		counts, err := q.ListBoardProgress(ctx, dbgen.ListBoardProgressParams{
			OwnerID: owner,
			Week:    pgtype.Date{Time: current, Valid: true},
		})
		if err != nil {
			return err
		}
		progress := map[uuid.UUID]map[Status]int{}
		for _, c := range counts {
			if progress[c.BoardID] == nil {
				progress[c.BoardID] = map[Status]int{}
			}
			progress[c.BoardID][Status(c.Status)] = int(c.Cards)
		}
		boards = make([]Board, 0, len(rows))
		for _, r := range rows {
			b := boardFromRow(r.ID, r.Name, r.Cadence, r.CreatedAt, r.UpdatedAt)
			b.Default = r.IsDefault
			b.Progress = map[Status]int{StatusTodo: 0, StatusInProgress: 0, StatusDone: 0}
			for st, n := range progress[r.ID] {
				b.Progress[st] = n
			}
			boards = append(boards, b)
		}
		return nil
	})
	return boards, err
}

// Get returns one of the owner's boards with its columns in board order and
// each column's cards in priority order, read from one snapshot so a
// concurrent change can't split them. A weekly board's columns hold only
// the cards planned into week, the current week when nil.
func (s *Store) Get(ctx context.Context, owner, id uuid.UUID, week *time.Time) (Board, error) {
	current, err := s.catchUp(ctx, owner)
	if err != nil {
		return Board{}, err
	}
	if week == nil {
		week = &current
	}
	var b Board
	err = pgx.BeginTxFunc(ctx, s.Pool, snapshot, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		row, err := q.GetBoard(ctx, dbgen.GetBoardParams{ID: id, OwnerID: owner})
		if err != nil {
			return notFound(err)
		}
		b = boardFromRow(id, row.Name, row.Cadence, row.CreatedAt, row.UpdatedAt)
		b.Default = row.IsDefault
		b, err = readBoard(ctx, q, b, *week)
		return err
	})
	return b, err
}

// snapshot is a read-only transaction that sees one moment, so a
// concurrent change can't split what it reads.
var snapshot = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

// boardFromRow is a board from the fields every board query reads, without
// its columns. (sqlc gives each query its own row type.)
func boardFromRow(id uuid.UUID, name, cadence string, created, updated pgtype.Timestamptz) Board {
	return Board{ID: id, Name: name, Cadence: Cadence(cadence), CreatedAt: created.Time, UpdatedAt: updated.Time}
}

// readBoard fills b's columns with its cards in priority order; a weekly
// board's columns hold only the cards planned into week.
func readBoard(ctx context.Context, q *dbgen.Queries, b Board, week time.Time) (Board, error) {
	if b.Cadence == CadenceWeekly {
		w := formatWeek(week)
		b.Week = &w
	}
	cols, err := q.ListColumns(ctx, b.ID)
	if err != nil {
		return Board{}, err
	}
	cards, err := q.ListBoardCards(ctx, b.ID)
	if err != nil {
		return Board{}, err
	}
	all := boardCards(cards)
	if err := attachCardDetails(ctx, q, b.ID, all); err != nil {
		return Board{}, err
	}
	byColumn := map[uuid.UUID][]Card{}
	for _, k := range all {
		if b.Week != nil && !k.Week.in(week) {
			continue
		}
		byColumn[k.ColumnID] = append(byColumn[k.ColumnID], k)
	}
	b.Columns = make([]Column, 0, len(cols))
	for _, c := range cols {
		colCards := byColumn[c.ID]
		if colCards == nil {
			colCards = []Card{}
		}
		b.Columns = append(b.Columns, Column{
			ID: c.ID, Name: c.Name, Status: Status(c.Status), Position: c.Position, Cards: colCards,
		})
	}
	return b, nil
}

// BoardEdit is a partial edit of a board: nil fields are left as they are.
type BoardEdit struct {
	Name    *string
	Cadence *Cadence
	// Default sets (true) or clears (false) the board as the owner's
	// default.
	Default *bool
}

// Edit changes a board's name, cadence or being the owner's default, each
// unless it was last changed after at (ADR-0007); the default, unless any
// of the owner's boards' was. Switching a board to weekly plans into week (the
// current one) every card on it that isn't archived or completed and has
// never been planned, so the board looks the same (ADR-0008); switching
// back keeps every plan; cards it left in weeks that have since ended come
// back into the current week without slipping. The board comes back
// showing the current week.
func (s *Store) Edit(ctx context.Context, owner, id uuid.UUID, e BoardEdit, at time.Time) (Board, error) {
	err := s.write(ctx, owner, func(q *dbgen.Queries, week time.Time) error {
		// The default spans the owner's boards, so they are all locked first
		// (in id order) when it changes.
		var latestDefault time.Time
		if e.Default != nil {
			all, err := q.LockOwnerBoardDefaults(ctx, owner)
			if err != nil {
				return err
			}
			for _, b := range all {
				times, err := offline.ParseEditTimes(b.FieldEditedAt)
				if err != nil {
					return err
				}
				if t := times[fieldDefault]; t.After(latestDefault) {
					latestDefault = t
				}
			}
		}
		cur, err := q.LockBoardEdits(ctx, dbgen.LockBoardEditsParams{ID: id, OwnerID: owner})
		if err != nil {
			return notFound(err)
		}
		times, err := offline.ParseEditTimes(cur.FieldEditedAt)
		if err != nil {
			return err
		}
		if e.Name != nil && times.Apply(fieldName, at) {
			if _, err := q.RenameBoard(ctx, dbgen.RenameBoardParams{ID: id, OwnerID: owner, Name: *e.Name, FieldEditedAt: times.JSON()}); err != nil {
				return err
			}
		}
		// A default edit older than the latest to any of the owner's boards
		// loses: the latest choice of default stands.
		if e.Default != nil && !at.Before(latestDefault) {
			times.Set(at, fieldDefault)
			if *e.Default {
				if err := q.ClearOtherDefaultBoards(ctx, dbgen.ClearOtherDefaultBoardsParams{OwnerID: owner, ID: id}); err != nil {
					return err
				}
			}
			if err := q.SetBoardDefault(ctx, dbgen.SetBoardDefaultParams{
				ID: id, OwnerID: owner, IsDefault: *e.Default, FieldEditedAt: times.JSON(),
			}); err != nil {
				return err
			}
		}
		if e.Cadence == nil || !times.Apply(fieldCadence, at) {
			return nil
		}
		if _, err := q.SetBoardCadence(ctx, dbgen.SetBoardCadenceParams{
			ID: id, OwnerID: owner, Cadence: string(*e.Cadence), FieldEditedAt: times.JSON(),
		}); err != nil {
			return err
		}
		if *e.Cadence == CadenceWeekly && Cadence(cur.Cadence) != CadenceWeekly {
			if err := q.SlipCardsLeftWhileContinuous(ctx, dbgen.SlipCardsLeftWhileContinuousParams{
				BoardID: id, Week: pgWeek(&week),
			}); err != nil {
				return err
			}
			return q.PlanCardsNeverPlanned(ctx, dbgen.PlanCardsNeverPlannedParams{
				BoardID: id, Week: pgWeek(&week), At: pgtype.Timestamptz{Time: at, Valid: true},
			})
		}
		return nil
	}, nil)
	if err != nil {
		return Board{}, err
	}
	return s.Get(ctx, owner, id, nil)
}

// Delete removes one of the owner's boards and everything on it.
func (s *Store) Delete(ctx context.Context, owner, id uuid.UUID) error {
	n, err := s.queries().DeleteBoard(ctx, dbgen.DeleteBoardParams{ID: id, OwnerID: owner})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// notFound maps "no row for this owner" to ErrNotFound and passes other
// errors through.
func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}
