// Package weeks holds what every part of coreban that touches cards
// shares about weekly boards (ADR-0008): which week it is for an owner,
// and carry-over, which runs before every read or write of an owner's
// cards rather than on a schedule (Write wraps a write in it).
package weeks

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
)

// Clock says which week it is for an owner: now, in their timezone.
type Clock struct {
	Now   func() time.Time
	Zones interface {
		Zone(ctx context.Context, owner uuid.UUID) (*time.Location, error)
	}
}

// Current is the owner's current week, by its Monday.
func (c *Clock) Current(ctx context.Context, owner uuid.UUID) (time.Time, error) {
	loc, err := c.Zones.Zone(ctx, owner)
	if err != nil {
		return time.Time{}, fmt.Errorf("owner timezone: %w", err)
	}
	return Of(c.Now(), loc), nil
}

// Of is the week holding t in loc, by its Monday: a date at midnight UTC,
// the way a DATE column reads back.
func Of(t time.Time, loc *time.Location) time.Time {
	y, m, d := t.In(loc).Date()
	day := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	return day.AddDate(0, 0, -((int(day.Weekday()) + 6) % 7))
}

// CarryOver moves every unfinished card of the owner's left in a week that
// has ended into current, slipping out of each week it passes through. Run
// it before reading or changing the owner's cards, in the same transaction
// as a write.
func CarryOver(ctx context.Context, q *dbgen.Queries, owner uuid.UUID, current time.Time) error {
	if err := q.CarryOverCards(ctx, dbgen.CarryOverCardsParams{OwnerID: owner, CurrentWeek: date(current)}); err != nil {
		return fmt.Errorf("carry over cards: %w", err)
	}
	return nil
}

// BringBackReopened moves into current, without slipping, every card a
// write just reopened or restored in a week that has ended. Run it after
// that write, in its transaction, which CarryOver began.
func BringBackReopened(ctx context.Context, q *dbgen.Queries, owner uuid.UUID, current time.Time) error {
	if err := q.BringBackReopenedCards(ctx, dbgen.BringBackReopenedCardsParams{OwnerID: owner, CurrentWeek: date(current)}); err != nil {
		return fmt.Errorf("bring back reopened cards: %w", err)
	}
	return nil
}

// Write runs a card write, fn, between CarryOver and BringBackReopened in
// the transaction q belongs to. Every write that can complete, archive,
// reopen or restore a card, or plan one, goes through it. Carry-over takes
// the owner's stale cards first, before fn locks anything: a later run in
// the same week finds none, so it rarely holds a card fn will want.
func Write(ctx context.Context, q *dbgen.Queries, owner uuid.UUID, current time.Time, fn func() error) error {
	if err := CarryOver(ctx, q, owner, current); err != nil {
		return err
	}
	if err := fn(); err != nil {
		return err
	}
	return BringBackReopened(ctx, q, owner, current)
}

// date is a week as a DATE parameter.
func date(w time.Time) pgtype.Date { return pgtype.Date{Time: w, Valid: true} }
