package weeks

import (
	"testing"
	"time"
)

func TestWeeksStartOnMondayInTheOwnersTimezone(t *testing.T) {
	manila, err := time.LoadLocation("Asia/Manila")
	if err != nil {
		t.Fatal(err)
	}
	// Sunday 23:30 UTC is already Monday 07:30 in Manila.
	at := time.Date(2026, 12, 6, 23, 30, 0, 0, time.UTC)
	if got := Of(at, time.UTC).Format(time.DateOnly); got != "2026-11-30" {
		t.Errorf("week in UTC = %s, want 2026-11-30", got)
	}
	if got := Of(at, manila).Format(time.DateOnly); got != "2026-12-07" {
		t.Errorf("week in Manila = %s, want 2026-12-07", got)
	}
}
