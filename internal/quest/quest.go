// Package quest is the owner's daily quests (coregateway#209): things they
// mean to do on set days, and how far each got on each day. A quest is not
// a card (it never sits on a board) and not a reminder (it can be cleared).
package quest

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	// Cap is how many quests one owner may have, archived ones included.
	Cap = 100
	// BackDays is how many days back a quest day may still be written, so
	// a tick made offline counts when it syncs.
	BackDays = 30
	// maxAmount bounds a goal and a day's progress.
	maxAmount = 100000
	// MaxParts is how many parts one quest may have (coregateway#223).
	MaxParts = 6
)

var (
	// ErrNotFound is a quest the owner doesn't have.
	ErrNotFound = errors.New("quest not found")
	// ErrCapReached is a create past Cap.
	ErrCapReached = fmt.Errorf("you already have %d quests, the most one owner may have; delete one first", Cap)
)

// errInvalid is a request the owner can fix; its text is for them to read.
type errInvalid string

func (e errInvalid) Error() string { return string(e) }

// Areas are the parts of life a quest grows, in the order they are shown.
var Areas = []string{"body", "voice", "mind", "craft"}

// Kinds are what opening a quest does: nothing, a speaking game, or a quiet
// timer to look back.
var Kinds = []string{"plain", "speak", "reflect"}

// Weekdays is a set of weekdays, written as ISO numbers (Monday is 1).
type Weekdays int16

// WeekdaysOf reads ISO weekday numbers; they must name at least one day.
func WeekdaysOf(days []int) (Weekdays, error) {
	var w Weekdays
	for _, d := range days {
		if d < 1 || d > 7 {
			return 0, errInvalid("days must be weekday numbers, 1 (Monday) to 7 (Sunday)")
		}
		w |= 1 << (d - 1)
	}
	if w == 0 {
		return 0, errInvalid("days must name at least one weekday")
	}
	return w, nil
}

// List is w as ISO weekday numbers, in order.
func (w Weekdays) List() []int {
	out := []int{}
	for d := 1; d <= 7; d++ {
		if w&(1<<(d-1)) != 0 {
			out = append(out, d)
		}
	}
	return out
}

// Has says day falls on one of w.
func (w Weekdays) Has(day time.Time) bool {
	return w&(1<<((int(day.Weekday())+6)%7)) != 0
}

// Fields are what the owner sets on a quest. A quest with Parts has a goal
// of its number of parts, no unit and a step of 1: each part counts to its
// own goal.
type Fields struct {
	Title, Detail, Area, Kind string
	Days                      Weekdays
	Goal                      int32
	Unit                      string
	Step                      int32
	Parts                     []Part
}

// Part is one counter of a quest with parts (coregateway#223), such as
// "Push-ups, 100, by 10". A goal of 1 with no unit is ticked.
type Part struct {
	Name string `json:"name"`
	Goal int32  `json:"goal"`
	Unit string `json:"unit"`
	Step int32  `json:"step"`
}

func (p Part) normalize() (Part, error) {
	p.Name, p.Unit = strings.TrimSpace(p.Name), strings.TrimSpace(p.Unit)
	switch {
	case p.Name == "" || utf8.RuneCountInString(p.Name) > 40:
		return p, errInvalid("each part's name must be 1 to 40 characters")
	case p.Goal < 1 || p.Goal > maxAmount:
		return p, errInvalid(fmt.Sprintf("each part's goal must be 1 to %d", maxAmount))
	case utf8.RuneCountInString(p.Unit) > 16:
		return p, errInvalid("each part's unit must be at most 16 characters")
	case p.Step < 1 || p.Step > p.Goal:
		return p, errInvalid("each part's step must be at least 1 and no more than its goal")
	}
	return p, nil
}

// PartsJSON is parts as stored: never null.
func PartsJSON(parts []Part) []byte {
	if len(parts) == 0 {
		return []byte("[]")
	}
	b, _ := json.Marshal(parts)
	return b
}

// PartsOf reads stored parts; anything unreadable is no parts.
func PartsOf(raw []byte) []Part {
	out := []Part{}
	_ = json.Unmarshal(raw, &out)
	if out == nil {
		out = []Part{}
	}
	return out
}

// CountsJSON is a day's part counts as stored: never null.
func CountsJSON(counts []int32) []byte {
	if len(counts) == 0 {
		return []byte("[]")
	}
	b, _ := json.Marshal(counts)
	return b
}

// CountsOf reads a day's stored part counts.
func CountsOf(raw []byte) []int32 {
	var out []int32
	_ = json.Unmarshal(raw, &out)
	return out
}

// Tally fits a day's counts to parts, one each, from 0 to maxAmount, and
// says how many parts reached their goal: the day's progress.
func Tally(parts []Part, counts []int32) ([]int32, int32) {
	fit := make([]int32, len(parts))
	var done int32
	for i, p := range parts {
		if i < len(counts) {
			fit[i] = min(max(counts[i], 0), maxAmount)
		}
		if fit[i] >= p.Goal {
			done++
		}
	}
	return fit, done
}

// Refit carries a day's counts from one set of parts to another by name,
// so a part kept keeps its count wherever it moved.
func Refit(from []Part, counts []int32, to []Part) []int32 {
	byName := map[string]int32{}
	for i, p := range from {
		if i < len(counts) {
			byName[p.Name] = counts[i]
		}
	}
	out := make([]int32, len(to))
	for i, p := range to {
		out[i] = byName[p.Name]
	}
	return out
}

// Normalize trims f and checks it.
func (f Fields) Normalize() (Fields, error) {
	f.Title, f.Detail, f.Unit = strings.TrimSpace(f.Title), strings.TrimSpace(f.Detail), strings.TrimSpace(f.Unit)
	if len(f.Parts) > MaxParts {
		return f, errInvalid(fmt.Sprintf("a quest may have at most %d parts", MaxParts))
	}
	if len(f.Parts) > 0 {
		parts := make([]Part, len(f.Parts))
		for i, p := range f.Parts {
			var err error
			if parts[i], err = p.normalize(); err != nil {
				return f, err
			}
		}
		f.Parts, f.Goal, f.Unit, f.Step = parts, int32(len(parts)), "", 1
	} else {
		f.Parts = nil
	}
	switch {
	case f.Title == "" || utf8.RuneCountInString(f.Title) > 120:
		return f, errInvalid("title must be 1 to 120 characters")
	case utf8.RuneCountInString(f.Detail) > 300:
		return f, errInvalid("detail must be at most 300 characters")
	case !slices.Contains(Areas, f.Area):
		return f, errInvalid("area must be one of " + strings.Join(Areas, ", "))
	case !slices.Contains(Kinds, f.Kind):
		return f, errInvalid("kind must be one of " + strings.Join(Kinds, ", "))
	case f.Days < 1 || f.Days > 127:
		return f, errInvalid("days must name at least one weekday")
	case f.Goal < 1 || f.Goal > maxAmount:
		return f, errInvalid(fmt.Sprintf("goal must be 1 to %d", maxAmount))
	case utf8.RuneCountInString(f.Unit) > 16:
		return f, errInvalid("unit must be at most 16 characters")
	case f.Step < 1 || f.Step > f.Goal:
		return f, errInvalid("step must be at least 1 and no more than the goal")
	}
	return f, nil
}

// Quest is a quest as the API shows it.
type Quest struct {
	ID     uuid.UUID `json:"id"`
	Title  string    `json:"title"`
	Detail string    `json:"detail"`
	Area   string    `json:"area"`
	Kind   string    `json:"kind"`
	Days   []int     `json:"days"`
	Goal   int32     `json:"goal"`
	Unit   string    `json:"unit"`
	Step   int32     `json:"step"`
	// Parts is its counters, when it has them; [] when it has one.
	Parts      []Part     `json:"parts"`
	Position   float64    `json:"position"`
	StartsOn   string     `json:"starts_on"`
	ArchivedAt *time.Time `json:"archived_at"`
	// Recent is its days written in the last BackDays, newest last, so a
	// device can show and change them offline.
	Recent    []Day     `json:"recent"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Day is how far one quest got on one date, and the goal it had.
type Day struct {
	Date     string `json:"date"`
	Progress int32  `json:"progress"`
	Goal     int32  `json:"goal"`
	// Parts is each part's count that day, for a quest with parts.
	Parts []int32 `json:"parts,omitempty"`
}

// record is a quest with everything needed to tell its days.
type record struct {
	id       uuid.UUID
	title    string
	area     string
	days     Weekdays
	goal     int32
	starts   time.Time
	settled  time.Time
	made     time.Time
	archived bool
	written  map[time.Time]Day
}

// on is how the quest stood on date: ok is false for a day it wasn't
// scheduled. A written day is as it was written; a later one than the last
// settled is worked out from the schedule it has now.
func (r record) on(date time.Time) (d Day, ok bool) {
	if d, ok = r.written[date]; ok {
		// One archived part-way through its last day didn't miss it.
		return d, !r.archived || d.cleared() || !date.After(r.settled)
	}
	if r.archived || date.Before(r.starts) || !date.After(r.settled) || !r.days.Has(date) {
		return Day{}, false
	}
	return Day{Goal: r.goal}, true
}

// cleared says d reached its goal.
func (d Day) cleared() bool { return d.Progress >= d.Goal }

// Summary is how the owner's quests went over the days up to today.
type Summary struct {
	From string `json:"from"`
	To   string `json:"to"`
	// Days has one entry per date, oldest first; Scheduled is 0 on a date
	// with no quests.
	Days []DayCount `json:"days"`
	// Areas counts each area over those dates. Today counts only what is
	// already cleared, since the rest may still be.
	Areas []AreaCount `json:"areas"`
	// Streaks has each quest that isn't archived, longest streak first.
	Streaks []Streak `json:"streaks"`
}

type DayCount struct {
	Date      string `json:"date"`
	Scheduled int    `json:"scheduled"`
	Cleared   int    `json:"cleared"`
}

type AreaCount struct {
	Area      string `json:"area"`
	Scheduled int    `json:"scheduled"`
	Cleared   int    `json:"cleared"`
}

// Streak is a quest's scheduled days cleared in a row, up to today. Days it
// isn't scheduled don't count, and today only adds to it.
type Streak struct {
	ID    uuid.UUID `json:"id"`
	Title string    `json:"title"`
	Days  int       `json:"days"`
}

// streakDays is how far back a streak is counted.
const streakDays = 400

func summarize(quests []record, today time.Time, window int) Summary {
	from := today.AddDate(0, 0, 1-window)
	out := Summary{From: from.Format(time.DateOnly), To: today.Format(time.DateOnly),
		Days: make([]DayCount, window), Areas: []AreaCount{}, Streaks: []Streak{}}
	areas := map[string]*AreaCount{}
	for i := range window {
		date := from.AddDate(0, 0, i)
		n := DayCount{Date: date.Format(time.DateOnly)}
		for _, q := range quests {
			d, ok := q.on(date)
			if !ok {
				continue
			}
			n.Scheduled++
			if d.cleared() {
				n.Cleared++
			} else if date.Equal(today) {
				continue
			}
			a := areas[q.area]
			if a == nil {
				a = &AreaCount{Area: q.area}
				areas[q.area] = a
			}
			a.Scheduled++
			if d.cleared() {
				a.Cleared++
			}
		}
		out.Days[i] = n
	}
	for _, area := range Areas {
		if a := areas[area]; a != nil {
			out.Areas = append(out.Areas, *a)
		}
	}
	for _, q := range quests {
		if q.archived {
			continue
		}
		out.Streaks = append(out.Streaks, Streak{ID: q.id, Title: q.title, Days: q.streak(today)})
	}
	slices.SortStableFunc(out.Streaks, func(a, b Streak) int { return b.Days - a.Days })
	return out
}

func (r record) streak(today time.Time) int {
	n := 0
	for i := range streakDays {
		date := today.AddDate(0, 0, -i)
		d, ok := r.on(date)
		switch {
		case !ok:
		case d.cleared():
			n++
		case i > 0:
			return n
		}
	}
	return n
}

// Date is the calendar date of t in loc, as midnight UTC, which is how this
// package holds dates.
func Date(t time.Time, loc *time.Location) time.Time {
	y, m, d := t.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}
