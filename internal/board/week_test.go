package board

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/offline"
)

// monday reads a week's Monday for a test, which must name a valid one.
func monday(s string) time.Time {
	w, err := parseWeek(s)
	if err != nil {
		panic(err)
	}
	return w
}

// A card left in a week that has since ended can't be planned out of it:
// that week is history (ADR-0008). Carry-over (coreban#45) moves it on.
func TestACardCantBePlannedOutOfAWeekThatHasEnded(t *testing.T) {
	current := monday("2026-12-07")
	locked := dbgen.LockOwnedCardRow{
		Cadence: string(CadenceWeekly),
		Week:    pgtype.Date{Time: monday("2026-11-30"), Valid: true},
	}
	next := monday("2026-12-14")
	for _, plan := range []PlanChoice{{Given: true}, {Given: true, Week: &current}, {Given: true, Week: &next}} {
		_, _, err := planEdit(locked, plan, offline.EditTimes{}, time.Now(), current)
		if !errors.Is(err, ErrWeekEnded) {
			t.Errorf("plan %v out of an ended week: err = %v, want ErrWeekEnded", plan.Week, err)
		}
	}
}

func TestWeeksStartOnMondayInTheOwnersTimezone(t *testing.T) {
	manila, err := time.LoadLocation("Asia/Manila")
	if err != nil {
		t.Fatal(err)
	}
	// Sunday 23:30 UTC is already Monday 07:30 in Manila.
	at := time.Date(2026, 12, 6, 23, 30, 0, 0, time.UTC)
	if got := formatWeek(weekOf(at, time.UTC)); got != "2026-11-30" {
		t.Errorf("week in UTC = %s, want 2026-11-30", got)
	}
	if got := formatWeek(weekOf(at, manila)); got != "2026-12-07" {
		t.Errorf("week in Manila = %s, want 2026-12-07", got)
	}
}
