package board

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/feedlink"
	"github.com/ejsadiarin/coreban/internal/offline"
)

// ErrCardNotFound is returned when a card does not exist on the owner's
// board. Like ErrNotFound, it never distinguishes "missing" from "someone
// else's".
var ErrCardNotFound = errors.New("card not found")

// ErrColumnNotFound is returned for a column that is not on the board: one
// a card names, or one being changed.
var ErrColumnNotFound = errors.New("column not found on this board")

// ErrCardArchived is returned for a move of an archived card.
var ErrCardArchived = errors.New("card is archived")

func cardFromRow(r dbgen.GetCardRow) Card {
	c := Card{
		ID: r.ID, BoardID: r.BoardID, ColumnID: r.ColumnID, Status: Status(r.Status),
		Title: r.Title, Description: r.Description, Labels: []Label{},
		BlockedBy: []LinkedCard{}, Blocks: []LinkedCard{},
		CreatedAt: r.CreatedAt.Time, UpdatedAt: r.UpdatedAt.Time,
	}
	switch {
	case r.DueDate.Valid:
		c.Due = &Due{Date: r.DueDate.Time.Format(dateLayout)}
	case r.DueAt.Valid:
		at := r.DueAt.Time
		c.Due = &Due{At: &at}
	}
	if c.Due != nil && r.DueStart.Valid {
		c.Due.Start = r.DueStart.Time.Format(dateLayout)
	}
	if r.ArchivedAt.Valid {
		at := r.ArchivedAt.Time
		c.ArchivedAt = &at
	}
	if Cadence(r.Cadence) == CadenceWeekly {
		c.Week = Plan{set: true, Week: dateOrNil(r.Week)}
		c.Weeks, c.Slipped = formatWeeks(r.Weeks), formatWeeks(r.Slipped)
	}
	return c
}

// lockColumn confirms column is on the owner's board and holds it for the
// transaction, so concurrent placements in it are serialised. A board the
// owner can't see answers ErrNotFound; a column not on it ErrColumnNotFound.
func lockColumn(ctx context.Context, q *dbgen.Queries, owner, boardID, column uuid.UUID) error {
	_, err := q.LockOwnedColumn(ctx, dbgen.LockOwnedColumnParams{ID: column, BoardID: boardID, OwnerID: owner})
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if _, err := q.GetBoard(ctx, dbgen.GetBoardParams{ID: boardID, OwnerID: owner}); err != nil {
		return notFound(err)
	}
	return ErrColumnNotFound
}

// CreateCard adds a card with a title at the bottom of a column on one of
// the owner's boards. With link, the card gets its note in the Feed in
// the same transaction. For a card with a web-picked id, a column the
// owner holds on no board, which may have been deleted while the card
// waited to be sent, puts the card at the bottom of the board's first
// column instead (ColumnGone); otherwise, and for a column on another of the owner's
// boards, a column not on the board is ErrColumnNotFound. A card the owner already holds
// under a web-picked id comes back as it is (created false); one another
// owner holds is offline.ErrIDTaken. On a weekly board the card goes into
// plan's week, or the current week when plan isn't given; a
// week on a continuous board is ErrNotWeekly, one already ended
// ErrPastWeek. With parent, the card is a subtask of that card on the board
// (coreban#72) and, on a weekly board without a plan, goes into its
// parent's week (the current week for one that has ended). A parent
// that is gone is ErrParentNotFound, except for a card with a web-picked
// id, made while the parent was there: that card is created plain
// (ParentGone).
func (s *Store) CreateCard(ctx context.Context, owner, boardID, column uuid.UUID, n New, title string, link *feedlink.Target, plan PlanChoice, parent *uuid.UUID) (c Card, created bool, err error) {
	if n.IDGiven {
		if c, err = s.ownedCard(ctx, owner, n.ID); !errors.Is(err, ErrCardNotFound) {
			return c, false, err
		}
	}
	gone, parentGone := false, false
	err = s.write(ctx, owner, func(q *dbgen.Queries, current time.Time) error {
		err := ErrColumnNotFound
		if column != uuid.Nil {
			err = lockColumn(ctx, q, owner, boardID, column)
		}
		// Only a write from the web's queue (with its id) can have waited
		// while its column was deleted; any other names a wrong column.
		if errors.Is(err, ErrColumnNotFound) && column != uuid.Nil && n.IDGiven {
			if column, gone, err = firstColumnIfGone(ctx, q, owner, boardID, column); err == nil {
				err = lockColumn(ctx, q, owner, boardID, column)
			}
		}
		if err != nil {
			return err
		}
		var parentWeek *pgtype.Date
		if parent != nil {
			pw, problem, err := lockParent(ctx, q, owner, boardID, uuid.Nil, *parent)
			switch {
			case err != nil:
				return err
			case problem != nil && n.IDGiven:
				parent, parentGone = nil, true
			case problem != nil:
				return problem
			default:
				parentWeek = &pw
			}
		}
		week, weekly, err := createPlan(ctx, q, owner, boardID, plan, current, parentWeek)
		if err != nil {
			return err
		}
		times := offline.EditTimes{}
		times.Set(n.EditedAt, fieldTitle, fieldPlace)
		if weekly {
			times.Set(n.EditedAt, fieldWeek)
		}
		if parent != nil {
			times.Set(n.EditedAt, fieldParent)
		}
		k, err := q.CreateCard(ctx, dbgen.CreateCardParams{
			ID: n.ID, BoardID: boardID, ColumnID: column, Title: title, FieldEditedAt: times.JSON(),
			Week: pgWeek(week), Weeks: pgWeeks(replan(nil, nil, week, current)),
		})
		switch {
		case err != nil:
			return fmt.Errorf("insert card: %w", err)
		case k == 0:
			return errIDTaken
		}
		if parent != nil {
			if err := setParent(ctx, q, n.ID, parent, times.JSON()); err != nil {
				return fmt.Errorf("set card parent: %w", err)
			}
		}
		if link != nil {
			if err := feedlink.Link(ctx, q, owner, *link, feedlink.Record{Kind: feedlink.KindCard, ID: n.ID}); err != nil {
				return err
			}
		}
		return nil
	}, func(q *dbgen.Queries) (err error) {
		c, err = readCard(ctx, q, owner, boardID, n.ID)
		return err
	})
	if errors.Is(err, errIDTaken) {
		if c, err = s.ownedCard(ctx, owner, n.ID); errors.Is(err, ErrCardNotFound) {
			err = offline.ErrIDTaken
		}
		return c, false, err
	}
	c.ColumnGone, c.ParentGone = gone, parentGone
	return c, err == nil, err
}

// firstColumnIfGone is where a new or moved card goes whose column isn't
// on its board: the board's first column when the owner holds the column on no
// board (gone reports this), or ErrColumnNotFound when it is on another of
// theirs.
func firstColumnIfGone(ctx context.Context, q *dbgen.Queries, owner, boardID, column uuid.UUID) (uuid.UUID, bool, error) {
	_, err := q.GetOwnedColumn(ctx, dbgen.GetOwnedColumnParams{ID: column, OwnerID: owner})
	switch {
	case err == nil:
		return uuid.Nil, false, ErrColumnNotFound
	case !errors.Is(err, pgx.ErrNoRows):
		return uuid.Nil, false, err
	}
	first, err := q.FirstColumn(ctx, boardID)
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("first column: %w", err)
	}
	return first, true, nil
}

// ownedCard reads one of the owner's cards from whichever board it is on.
func (s *Store) ownedCard(ctx context.Context, owner, id uuid.UUID) (Card, error) {
	if _, err := s.catchUp(ctx, owner); err != nil {
		return Card{}, err
	}
	q := s.queries()
	row, err := q.GetOwnedCard(ctx, dbgen.GetOwnedCardParams{ID: id, OwnerID: owner})
	if errors.Is(err, pgx.ErrNoRows) {
		return Card{}, ErrCardNotFound
	}
	if err != nil {
		return Card{}, err
	}
	return readCard(ctx, q, owner, row.BoardID, id)
}

// GetCard returns one card on one of the owner's boards.
func (s *Store) GetCard(ctx context.Context, owner, boardID, id uuid.UUID) (Card, error) {
	if _, err := s.catchUp(ctx, owner); err != nil {
		return Card{}, err
	}
	return readCard(ctx, s.queries(), owner, boardID, id)
}

// readCard reads one card on one of the owner's boards, with its labels.
func readCard(ctx context.Context, q *dbgen.Queries, owner, boardID, id uuid.UUID) (Card, error) {
	row, err := q.GetCard(ctx, dbgen.GetCardParams{ID: id, BoardID: boardID, OwnerID: owner})
	if errors.Is(err, pgx.ErrNoRows) {
		return Card{}, ErrCardNotFound
	}
	if err != nil {
		return Card{}, err
	}
	cards := []Card{cardFromRow(row)}
	if err := attachCardDetails(ctx, q, boardID, cards); err != nil {
		return Card{}, err
	}
	return cards[0], nil
}

// CardEdit is a partial edit: nil fields (and Due unless SetDue) are left
// as they are.
type CardEdit struct {
	Title       *string
	Description *string
	// SetDue replaces the due with Due; a nil Due clears it.
	SetDue bool
	Due    *Due
	// Archived archives (true) or restores (false) the card. A restored
	// card goes to the bottom of its column.
	Archived *bool
	// Plan, when given, plans the card into a week or the Backlog.
	Plan PlanChoice
	// SetParent makes the card a subtask of Parent, or a plain card when
	// Parent is nil (coreban#72).
	SetParent bool
	Parent    *uuid.UUID
}

// EditCard changes a card's title, markdown description, due, whether it
// is archived, or its week. Each field changes only when at is no older
// than its last edit (ADR-0007). A card is planned into the current week
// or a later one (else ErrPastWeek), never out of a week that has ended
// (ErrWeekEnded), and only on a weekly board (ErrNotWeekly). A parent
// must be another card on the board (ErrParentSelf, ErrParentNotFound)
// that isn't one of the card's own subtasks at any depth (ErrParentCycle).
func (s *Store) EditCard(ctx context.Context, owner, boardID, id uuid.UUID, e CardEdit, at time.Time) (Card, error) {
	var c Card
	err := s.write(ctx, owner, func(q *dbgen.Queries, current time.Time) error {
		// Both cards before anything else, in the order lockParent takes.
		var parentProblem error
		if e.SetParent && e.Parent != nil {
			var err error
			if _, parentProblem, err = lockParent(ctx, q, owner, boardID, id, *e.Parent); err != nil {
				return err
			}
		}
		locked, err := q.LockOwnedCard(ctx, dbgen.LockOwnedCardParams{ID: id, BoardID: boardID, OwnerID: owner})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrCardNotFound
		}
		if err != nil {
			return err
		}
		times, err := offline.ParseEditTimes(locked.FieldEditedAt)
		if err != nil {
			return err
		}
		p := dbgen.UpdateCardParams{ID: id, BoardID: boardID, OwnerID: owner}
		if e.Title != nil && times.Apply(fieldTitle, at) {
			p.Title = text(e.Title)
		}
		if e.Description != nil && times.Apply(fieldDescription, at) {
			p.Description = text(e.Description)
		}
		if e.SetDue && times.Apply(fieldDue, at) {
			p.SetDue = true
			if e.Due != nil {
				if e.Due.At != nil {
					p.DueAt = pgtype.Timestamptz{Time: *e.Due.At, Valid: true}
				} else {
					d, err := time.Parse(dateLayout, e.Due.Date)
					if err != nil {
						return fmt.Errorf("due %q is not a date: %w", e.Due.Date, err)
					}
					p.DueDate = pgtype.Date{Time: d, Valid: true}
				}
				if e.Due.Start != "" {
					d, err := time.Parse(dateLayout, e.Due.Start)
					if err != nil {
						return fmt.Errorf("due start %q is not a date: %w", e.Due.Start, err)
					}
					p.DueStart = pgtype.Date{Time: d, Valid: true}
				}
			}
		}
		week, replanned, err := planEdit(locked, e.Plan, times, at, current)
		if err != nil {
			return err
		}
		reparent := e.SetParent && times.Wins(fieldParent, at)
		if reparent {
			if parentProblem != nil {
				return parentProblem
			}
			times.Apply(fieldParent, at)
		}
		archive := e.Archived != nil && times.Apply(fieldArchived, at)
		if archive && *e.Archived && !locked.ArchivedAt.Valid {
			times[offline.ArchivedSince] = at
		}
		p.FieldEditedAt = times.JSON()
		if _, err := q.UpdateCard(ctx, p); err != nil {
			return err
		}
		if reparent {
			if err := setParent(ctx, q, id, e.Parent, p.FieldEditedAt); err != nil {
				return fmt.Errorf("set card parent: %w", err)
			}
		}
		if replanned {
			err := q.SetCardWeek(ctx, dbgen.SetCardWeekParams{
				ID: id, Week: pgWeek(week), FieldEditedAt: p.FieldEditedAt,
				Weeks: pgWeeks(replan(weeksFromPG(locked.Weeks), dateOrNil(locked.Week), week, current)),
			})
			if err != nil {
				return fmt.Errorf("plan card: %w", err)
			}
		}
		switch {
		case !archive:
		case *e.Archived:
			err = q.ArchiveCard(ctx, id)
		default:
			err = q.RestoreCard(ctx, id)
		}
		if err != nil {
			return fmt.Errorf("archive or restore card: %w", err)
		}
		return nil
	}, func(q *dbgen.Queries) (err error) {
		c, err = readCard(ctx, q, owner, boardID, id)
		return err
	})
	return c, err
}

// createPlan is the week a new card on the board goes into (nil: the
// Backlog, or none on a continuous board), and whether the board is weekly.
// A subtask with no plan goes into parentWeek, its parent's, or the
// current week when that has ended.
func createPlan(ctx context.Context, q *dbgen.Queries, owner, boardID uuid.UUID, plan PlanChoice, current time.Time, parentWeek *pgtype.Date) (*time.Time, bool, error) {
	board, err := q.GetBoard(ctx, dbgen.GetBoardParams{ID: boardID, OwnerID: owner})
	if err != nil {
		return nil, false, notFound(err)
	}
	weekly := Cadence(board.Cadence) == CadenceWeekly
	if !plan.Given {
		if weekly && parentWeek != nil {
			week := dateOrNil(*parentWeek)
			if week != nil && week.Before(current) {
				week = &current
			}
			return week, true, nil
		}
		if weekly {
			return &current, true, nil
		}
		return nil, false, nil
	}
	week, err := plan.resolve(Cadence(board.Cadence), current)
	return week, err == nil, err
}

// planEdit checks a card edit's plan against the locked card and, when it
// wins by edit time and changes the card's week, records the edit time and
// reports the week it goes into (nil: the Backlog). A plan that loses by
// edit time is left out quietly, as any other field is (ADR-0007).
func planEdit(locked dbgen.LockOwnedCardRow, plan PlanChoice, times offline.EditTimes, at, current time.Time) (*time.Time, bool, error) {
	if !plan.Given || !times.Wins(fieldWeek, at) {
		return nil, false, nil
	}
	to, err := plan.resolve(Cadence(locked.Cadence), current)
	if err != nil {
		return nil, false, err
	}
	from := dateOrNil(locked.Week)
	if sameWeek(from, to) {
		return nil, false, nil
	}
	if from != nil && from.Before(current) {
		return nil, false, ErrWeekEnded
	}
	if times.MadeWhileArchived(locked.ArchivedAt.Valid, at) {
		return nil, false, ErrCardArchived
	}
	times.Apply(fieldWeek, at)
	return to, true, nil
}

// dateOrNil is a nullable DATE column as a date, nil for NULL.
func dateOrNil(d pgtype.Date) *time.Time {
	if !d.Valid {
		return nil
	}
	t := d.Time
	return &t
}

// sameWeek reports whether two plans name the same week, or both the
// Backlog.
func sameWeek(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func text(s *string) pgtype.Text {
	if s == nil {
		return pgtype.Text{}
	}
	return pgtype.Text{String: *s, Valid: true}
}

// MoveCard puts a card into column at index, its slot among the column's
// other cards in priority order (clamped to the column), unless the card
// was last moved after at (ADR-0007): then it stays where it is. The
// card's status follows the column. An archived card can't move
// (ErrCardArchived), unless the move was made before it was archived. Only
// the moved card is rewritten, unless repeated inserts have exhausted the
// gap between its new neighbours, in which case that column is renumbered
// first. For a move that carried its edit time (queued), a column the
// owner holds on no board, which may have been deleted while the move
// waited to be sent, puts the card at the bottom of the board's first
// column instead (ColumnGone); otherwise, and for a column on another of the owner's
// boards, a column not on the board is ErrColumnNotFound.
func (s *Store) MoveCard(ctx context.Context, owner, boardID, id, column uuid.UUID, index int, at time.Time, queued bool) (Card, error) {
	var c Card
	gone, moved := false, false
	err := s.write(ctx, owner, func(q *dbgen.Queries, _ time.Time) error {
		// Column before card, the same order CreateCard takes: a move that
		// renumbers the column then never waits on a card row held by a
		// move that is itself waiting for this column. (Carry-over, before
		// this, only holds cards left in a week that has ended: see
		// weeks.Write.)
		err := lockColumn(ctx, q, owner, boardID, column)
		if errors.Is(err, ErrColumnNotFound) && column != uuid.Nil && queued {
			if column, gone, err = firstColumnIfGone(ctx, q, owner, boardID, column); err == nil {
				err = lockColumn(ctx, q, owner, boardID, column)
			}
		}
		if err != nil {
			return err
		}
		if gone {
			// Its slot was among another column's cards: the bottom of the
			// first column, as a new card goes.
			index = math.MaxInt
		}
		locked, err := q.LockOwnedCard(ctx, dbgen.LockOwnedCardParams{ID: id, BoardID: boardID, OwnerID: owner})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrCardNotFound
		}
		if err != nil {
			return err
		}
		times, err := offline.ParseEditTimes(locked.FieldEditedAt)
		if err != nil {
			return err
		}
		if times.Wins(fieldPlace, at) {
			if times.MadeWhileArchived(locked.ArchivedAt.Valid, at) {
				return ErrCardArchived
			}
			times.Apply(fieldPlace, at)
			if err := placeCard(ctx, q, id, column, index, times); err != nil {
				return err
			}
			moved = true
		}
		return nil
	}, func(q *dbgen.Queries) (err error) {
		c, err = readCard(ctx, q, owner, boardID, id)
		return err
	})
	// A move that lost left the card where it was, wherever that is.
	c.ColumnGone = gone && moved
	return c, err
}

// placeCard writes card id into column at index among its other cards,
// with the card's edit times.
func placeCard(ctx context.Context, q *dbgen.Queries, id, column uuid.UUID, index int, times offline.EditTimes) error {
	others, err := q.ListColumnPositions(ctx, dbgen.ListColumnPositionsParams{ColumnID: column, ID: id})
	if err != nil {
		return err
	}
	positions := make([]float64, len(others))
	for i, o := range others {
		positions[i] = o.Position
	}
	pos, ok := slotPosition(positions, index)
	if !ok {
		if err := q.RenumberColumn(ctx, dbgen.RenumberColumnParams{ColumnID: column, ID: id}); err != nil {
			return fmt.Errorf("renumber column: %w", err)
		}
		for i := range positions {
			positions[i] = float64(i + 1)
		}
		pos, _ = slotPosition(positions, index)
	}
	if err := q.PlaceCard(ctx, dbgen.PlaceCardParams{ID: id, ColumnID: column, Position: pos, FieldEditedAt: times.JSON()}); err != nil {
		return fmt.Errorf("place card: %w", err)
	}
	return nil
}

// ListCards returns the board's cards in priority order, or its archived
// cards (most recently archived first) when archived is true. backlog
// keeps only a weekly board's cards in its Backlog (ErrNotWeekly on a
// continuous board).
func (s *Store) ListCards(ctx context.Context, owner, boardID uuid.UUID, archived, backlog bool) ([]Card, error) {
	if _, err := s.catchUp(ctx, owner); err != nil {
		return nil, err
	}
	q := s.queries()
	board, err := q.GetBoard(ctx, dbgen.GetBoardParams{ID: boardID, OwnerID: owner})
	if err != nil {
		return nil, notFound(err)
	}
	if backlog && Cadence(board.Cadence) != CadenceWeekly {
		return nil, ErrNotWeekly
	}
	var cards []Card
	if archived {
		rows, err := q.ListArchivedCards(ctx, boardID)
		if err != nil {
			return nil, err
		}
		cards = cardsFromRows(rows, func(r dbgen.ListArchivedCardsRow) dbgen.GetCardRow { return dbgen.GetCardRow(r) })
	} else {
		rows, err := q.ListBoardCards(ctx, boardID)
		if err != nil {
			return nil, err
		}
		cards = boardCards(rows)
	}
	if backlog {
		cards = slices.DeleteFunc(cards, func(k Card) bool { return k.Week.Week != nil })
	}
	return cards, attachCardDetails(ctx, q, boardID, cards)
}

// boardCards converts ListBoardCards rows.
func boardCards(rows []dbgen.ListBoardCardsRow) []Card {
	return cardsFromRows(rows, func(r dbgen.ListBoardCardsRow) dbgen.GetCardRow { return dbgen.GetCardRow(r) })
}

// cardsFromRows converts any card listing's rows, which share GetCard's
// columns.
func cardsFromRows[R any](rows []R, asCard func(R) dbgen.GetCardRow) []Card {
	out := make([]Card, len(rows))
	for i, r := range rows {
		out[i] = cardFromRow(asCard(r))
	}
	return out
}

// DeleteCard removes a card for good, archived or not.
func (s *Store) DeleteCard(ctx context.Context, owner, boardID, id uuid.UUID) error {
	n, err := s.queries().DeleteCard(ctx, dbgen.DeleteCardParams{ID: id, BoardID: boardID, OwnerID: owner})
	if err == nil && n == 0 {
		return ErrCardNotFound
	}
	return err
}

// slotPosition returns a position that sorts at index among positions
// (ascending, index clamped to 0..len). It reports false when the two
// neighbours are too close for a distinct midpoint, so the caller must
// spread them out and ask again.
func slotPosition(positions []float64, index int) (float64, bool) {
	n := len(positions)
	index = max(0, min(index, n))
	switch {
	case n == 0:
		return 1, true
	case index == 0:
		return positions[0] - 1, true
	case index == n:
		return positions[n-1] + 1, true
	}
	before, after := positions[index-1], positions[index]
	mid := before + (after-before)/2
	return mid, before < mid && mid < after
}
