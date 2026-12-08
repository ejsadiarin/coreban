package calfeed

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
)

// Syncer fetches every feed as it comes due, one at a time. A feed is
// claimed (its next fetch put off) in its own commit before it is
// fetched, so several syncers never fetch the same one at once.
type Syncer struct {
	Store *Store
	wake  chan struct{}
}

// NewSyncer returns a syncer fetching through s.
func NewSyncer(s *Store) *Syncer {
	return &Syncer{Store: s, wake: make(chan struct{}, 1)}
}

// Wake makes Run look for due feeds now.
func (y *Syncer) Wake() {
	select {
	case y.wake <- struct{}{}:
	default:
	}
}

// Run fetches due feeds until ctx ends, sleeping until the next one is
// due (at most SyncEvery) or a wake.
func (y *Syncer) Run(ctx context.Context) {
	for {
		wait := time.Minute
		if err := y.Tick(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Error("calendars: sync failed", "error", err)
		} else {
			wait = y.untilNext(ctx)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-y.wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// Tick fetches every feed due by now.
func (y *Syncer) Tick(ctx context.Context) error {
	q := dbgen.New(y.Store.Pool)
	for {
		row, err := q.ClaimCalendarFeed(ctx, dbgen.ClaimCalendarFeedParams{
			Now:        pgtype.Timestamptz{Time: y.Store.now(), Valid: true},
			RetryAfter: pgtype.Interval{Microseconds: SyncEvery.Microseconds(), Valid: true},
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := y.Store.sync(ctx, row.ID, row.Address, false); err != nil {
			return err
		}
	}
}

func (y *Syncer) untilNext(ctx context.Context) time.Duration {
	next, err := dbgen.New(y.Store.Pool).EarliestCalendarSync(ctx)
	if err != nil || !next.Valid {
		return SyncEvery
	}
	return min(max(next.Time.Sub(y.Store.now()), time.Second), SyncEvery)
}
