package board

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// Cadence is how a board's work is time-boxed (ADR-0008).
type Cadence string

const (
	// CadenceContinuous is one kanban of all the board's cards: every
	// board's cadence until the owner changes it.
	CadenceContinuous Cadence = "continuous"
	// CadenceWeekly plans the board's cards into weeks, the rest in its
	// Backlog.
	CadenceWeekly Cadence = "weekly"
)

// Valid reports whether c is a cadence.
func (c Cadence) Valid() bool { return c == CadenceContinuous || c == CadenceWeekly }

// fieldCadence is a board's cadence and fieldWeek a card's week, as edit
// time fields.
const (
	fieldCadence = "cadence"
	fieldWeek    = "week"
)

// A week is named by its Monday: a date at midnight UTC, the way a DATE
// column reads back.

// weekOf is the week holding t in loc, the owner's timezone.
func weekOf(t time.Time, loc *time.Location) time.Time {
	y, m, d := t.In(loc).Date()
	day := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	return day.AddDate(0, 0, -((int(day.Weekday()) + 6) % 7))
}

// ErrNotWeekly is returned for planning a card on a board that isn't
// weekly.
var ErrNotWeekly = errors.New("the board isn't weekly")

// ErrPastWeek is returned for planning a card into a week that has ended.
var ErrPastWeek = errors.New("that week has already ended")

// ErrWeekEnded is returned for planning a card out of a week that has
// ended: past weeks are history (ADR-0008).
var ErrWeekEnded = errors.New("the card's week has ended")

// PlanChoice is a write's choice of a card's week: Given false leaves it
// to coreban (a new card on a weekly board goes into the current week);
// else Week, nil for the Backlog. Queued says the write came from the
// web's Outbox (it carried its id or edit time), so it may arrive after
// its week has ended.
type PlanChoice struct {
	Given  bool
	Week   *time.Time
	Queued bool
}

// resolve is the week a given plan puts a card into on a board with
// cadence, as of the current week: only a weekly board plans
// (ErrNotWeekly), into the current week or a later one. A plan into a week
// that has ended is ErrPastWeek, unless it was queued: made in that week
// and sent late from the web's Outbox, it lands in the current week, where
// carry-over would have taken it (ADR-0008).
func (p PlanChoice) resolve(cadence Cadence, current time.Time) (*time.Time, error) {
	switch {
	case cadence != CadenceWeekly:
		return nil, ErrNotWeekly
	case p.Week == nil || !p.Week.Before(current):
		return p.Week, nil
	case p.Queued:
		return &current, nil
	}
	return nil, ErrPastWeek
}

// parsePlan reads a write's optional "week": absent, null (the Backlog),
// or a week's Monday.
func parsePlan(raw json.RawMessage) (PlanChoice, error) {
	if len(raw) == 0 {
		return PlanChoice{}, nil
	}
	if string(raw) == "null" {
		return PlanChoice{Given: true}, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return PlanChoice{}, errNotAWeek
	}
	w, err := parseWeek(s)
	if err != nil {
		return PlanChoice{}, err
	}
	return PlanChoice{Given: true, Week: &w}, nil
}

// errNotAWeek is the 400 detail for a week that is not a Monday date.
var errNotAWeek = errors.New("week must be a Monday such as 2026-11-30")

// parseWeek reads a week's Monday ("2026-11-30").
func parseWeek(s string) (time.Time, error) {
	d, err := time.Parse(dateLayout, s)
	if err != nil || d.Weekday() != time.Monday {
		return time.Time{}, errNotAWeek
	}
	return d, nil
}

// formatWeek writes a week as its Monday ("2026-11-30").
func formatWeek(w time.Time) string { return w.Format(dateLayout) }

// pgWeek is a card's week as its DATE column, NULL for the Backlog.
func pgWeek(w *time.Time) pgtype.Date {
	if w == nil {
		return pgtype.Date{}
	}
	return pgtype.Date{Time: *w, Valid: true}
}

// pgWeeks is a card's week history as its DATE[] column.
func pgWeeks(ws []time.Time) []pgtype.Date {
	out := make([]pgtype.Date, len(ws))
	for i, w := range ws {
		out[i] = pgtype.Date{Time: w, Valid: true}
	}
	return out
}

// weeksFromPG reads a card's week history from its DATE[] column.
func weeksFromPG(ds []pgtype.Date) []time.Time {
	out := make([]time.Time, 0, len(ds))
	for _, d := range ds {
		out = append(out, d.Time)
	}
	return out
}

// Plan is where a card on a weekly board stands: planned into a week, or
// in the Backlog (Week nil). On a continuous board it is unset and left
// out of the card, so a board switched back hides its plans (ADR-0008).
type Plan struct {
	set  bool
	Week *time.Time
}

// IsZero leaves an unset plan out of a card (omitzero).
func (p Plan) IsZero() bool { return !p.set }

// MarshalJSON writes the week's Monday, or null for the Backlog.
func (p Plan) MarshalJSON() ([]byte, error) {
	if p.Week == nil {
		return []byte("null"), nil
	}
	return json.Marshal(formatWeek(*p.Week))
}

// in reports whether the plan is week.
func (p Plan) in(week time.Time) bool { return p.Week != nil && p.Week.Equal(week) }

// replan is a card's week history after it moves from week from to week
// to (either nil, the Backlog) while current is the current week: a week
// it leaves before that week has ended is dropped, and the week it goes
// into is added. Weeks a card can still enter are never earlier than
// those it has left, so the history stays oldest first.
func replan(weeks []time.Time, from, to *time.Time, current time.Time) []time.Time {
	out := make([]time.Time, 0, len(weeks)+1)
	for _, w := range weeks {
		if from != nil && w.Equal(*from) && !w.Before(current) {
			continue
		}
		out = append(out, w)
	}
	if to != nil && (len(out) == 0 || !out[len(out)-1].Equal(*to)) {
		out = append(out, *to)
	}
	return out
}
