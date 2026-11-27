package reminder

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
)

// ExportSchedule is a stored reminder's schedule as the API shows it, for
// the kanban part of an export (coregateway ADR-0008).
func ExportSchedule(r dbgen.Reminder) (Schedule, error) {
	if !r.Rrule.Valid {
		at := r.StartsAt.Time.UTC()
		return Schedule{Kind: KindOnce, At: &at}, nil
	}
	rl, err := parseRule(r.Rrule.String, r.LocalStart.Time)
	if err != nil {
		return Schedule{}, err
	}
	return rl.schedule(), nil
}

// ImportedRow is an imported reminder's schedule as stored.
type ImportedRow struct {
	StartsAt   pgtype.Timestamptz
	Rrule      pgtype.Text
	LocalStart pgtype.Timestamp
	NextFireAt pgtype.Timestamptz
	NextTZ     pgtype.Text
}

// ImportRow stores an exported schedule so the reminder carries on from its
// next occurrence after now and never sends one in the past or twice
// (ADR-0002): a one-off whose moment has passed, or that was already sent
// (next is nil), is done; a recurring one fires next at its first
// occurrence in zone after both now and its last send.
func ImportRow(s Schedule, zone string, next, lastSent *time.Time, now time.Time) (ImportedRow, error) {
	if s.Kind == KindOnce {
		if s.At == nil {
			return ImportedRow{}, errors.New(`a "once" schedule needs at`)
		}
		row := ImportedRow{StartsAt: timestamptz(*s.At)}
		if next != nil && next.After(now) {
			row.NextFireAt = timestamptz(*next)
		}
		return row, nil
	}
	if strings.TrimSpace(zone) == "" {
		zone = "UTC"
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return ImportedRow{}, fmt.Errorf("zone %q is not an IANA timezone", zone)
	}
	from := s.From
	if from == "" && s.Kind == KindEvery {
		return ImportedRow{}, errors.New(`an "every" schedule needs from`)
	}
	parsed, err := parseSchedule(scheduleRequest{Kind: s.Kind, Time: s.Time, Weekdays: s.Weekdays, Days: s.Days, From: from}, loc, now)
	if err != nil {
		return ImportedRow{}, err
	}
	r := ruleOf(parsed, now.In(loc).Format(dateLayout))
	after := now
	if lastSent != nil && !lastSent.Before(after) {
		after = lastSent.Add(time.Minute)
	}
	return ImportedRow{
		Rrule:      pgtype.Text{String: r.rrule(), Valid: true},
		LocalStart: pgtype.Timestamp{Time: r.start, Valid: true},
		NextFireAt: timestamptz(r.next(after, loc)),
		NextTZ:     pgtype.Text{String: loc.String(), Valid: true},
	}, nil
}
