// Package calfeed reads external calendars into Core by their iCal
// address (coreban#59): a calendar feed is fetched in the background, its
// events expanded into occurrences within a window, and those kept until
// the next good fetch. Nothing is ever written back.
package calfeed

import (
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/emersion/go-ical"
	"github.com/teambition/rrule-go"
)

// Occurrence is one occurrence of an event read from a feed. A timed one
// has Start and End instants; an all-day one has StartDate and EndDate
// (the end exclusive, as in iCal), dates with no zone, in UTC.
type Occurrence struct {
	UID         string
	Title       string
	Location    string
	Description string
	// Link is the link to join it online, empty without one.
	Link       string
	AllDay     bool
	Start, End time.Time
}

// Parsed is what one fetch of a feed read.
type Parsed struct {
	// Name is the calendar's own name (X-WR-CALNAME), empty without one.
	Name        string
	Occurrences []Occurrence
	// Truncated says more occurrences fell in the window than were kept.
	Truncated bool
}

// Limits on what a feed may hold.
const (
	// MaxOccurrences is how many occurrences one feed keeps.
	MaxOccurrences = 5000
	// maxPerEvent is how many occurrences one recurring event may add.
	maxPerEvent = 1000
	// maxSteps is how many occurrences of one rule are walked, before and
	// within the window, before it is cut off.
	maxSteps       = 100000
	maxTitle       = 500
	maxLocation    = 500
	maxDescription = 2000
)

// Window is the span a feed's occurrences are kept for, around now: a
// year back and two ahead.
func Window(now time.Time) (from, to time.Time) {
	return now.AddDate(-1, 0, 0), now.AddDate(2, 0, 0)
}

// ErrNotCalendar says a fetch answered with something other than iCal.
var ErrNotCalendar = errors.New("the address did not answer with an iCal calendar")

// Parse reads an iCal calendar and expands its events into the
// occurrences that overlap [from, to). An event it cannot read (a bad
// date, an unknown rule) is left out rather than failing the feed.
func Parse(r io.Reader, from, to time.Time) (Parsed, error) {
	cal, err := ical.NewDecoder(r).Decode()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return Parsed{}, ErrNotCalendar
		}
		return Parsed{}, fmt.Errorf("%w: %v", ErrNotCalendar, err)
	}
	if cal.Name != ical.CompCalendar {
		return Parsed{}, ErrNotCalendar
	}
	p := Parsed{Name: clip(textProp(cal.Props, "X-WR-CALNAME"), 100)}
	// Floating times (no zone) are read in the calendar's own zone.
	floating := time.UTC
	if tz := textProp(cal.Props, "X-WR-TIMEZONE"); tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			floating = loc
		}
	}

	// Group by UID: the master (no RECURRENCE-ID) and its overrides.
	type group struct {
		master    *ical.Event
		overrides []ical.Event
	}
	groups := map[string]*group{}
	var order []string
	for _, ev := range cal.Events() {
		uid := textProp(ev.Props, ical.PropUID)
		g := groups[uid]
		if g == nil {
			g = &group{}
			groups[uid] = g
			order = append(order, uid)
		}
		if ev.Props.Get(ical.PropRecurrenceID) != nil {
			g.overrides = append(g.overrides, ev)
		} else if g.master == nil {
			e := ev
			g.master = &e
		}
	}

	add := func(o Occurrence) {
		if len(p.Occurrences) >= MaxOccurrences {
			p.Truncated = true
			return
		}
		p.Occurrences = append(p.Occurrences, o)
	}
	for _, uid := range order {
		g := groups[uid]
		// Occurrences the overrides replace (or cancel), by their
		// original start.
		replaced := map[int64]bool{}
		for _, ov := range g.overrides {
			if rid, _, err := dateTime(ov.Props.Get(ical.PropRecurrenceID), floating); err == nil {
				replaced[rid.Unix()] = true
			}
		}
		if g.master != nil {
			for _, o := range expand(*g.master, uid, floating, from, to, replaced) {
				add(o)
			}
		}
		for _, ov := range g.overrides {
			if o, ok := single(ov, uid, floating); ok && overlaps(o, from, to) {
				add(o)
			}
		}
	}
	sort.SliceStable(p.Occurrences, func(i, j int) bool { return p.Occurrences[i].Start.Before(p.Occurrences[j].Start) })
	return p, nil
}

// expand returns ev's occurrences overlapping [from, to), leaving out those
// whose start is in replaced. A cancelled event has none.
func expand(ev ical.Event, uid string, floating *time.Location, from, to time.Time, replaced map[int64]bool) []Occurrence {
	base, ok := single(ev, uid, floating)
	if !ok {
		return nil
	}
	if ev.Props.Get(ical.PropRecurrenceRule) == nil && ev.Props.Get(ical.PropRecurrenceDates) == nil {
		if overlaps(base, from, to) && !replaced[base.Start.Unix()] {
			return []Occurrence{base}
		}
		return nil
	}
	set, err := recurrence(ev, base.Start, floating)
	if err != nil {
		// An unreadable rule still shows its first occurrence.
		if overlaps(base, from, to) {
			return []Occurrence{base}
		}
		return nil
	}
	length := base.End.Sub(base.Start)
	var out []Occurrence
	next := set.Iterator()
	steps := 0
	for start, ok := next(); ok; start, ok = next() {
		// A rule from long ago at a fine frequency is cut off rather than
		// walked for ever.
		if steps++; !start.Before(to) || len(out) >= maxPerEvent || steps > maxSteps {
			break
		}
		if replaced[start.Unix()] {
			continue
		}
		o := base
		o.Start = start
		if base.AllDay {
			// Whole days, whatever DST does to a 24-hour count.
			days := int(length.Round(24*time.Hour) / (24 * time.Hour))
			o.End = start.AddDate(0, 0, max(days, 1))
		} else {
			o.End = start.Add(length)
		}
		if overlaps(o, from, to) {
			out = append(out, o)
		}
	}
	return out
}

// recurrence builds ev's recurrence set from DTSTART, RRULE, RDATE and
// EXDATE, each RDATE and EXDATE line possibly holding several values.
func recurrence(ev ical.Event, start time.Time, floating *time.Location) (*rrule.Set, error) {
	set := &rrule.Set{}
	if prop := ev.Props.Get(ical.PropRecurrenceRule); prop != nil {
		opt, err := rrule.StrToROptionInLocation(prop.Value, start.Location())
		if err != nil {
			return nil, err
		}
		opt.Dtstart = start
		rule, err := rrule.NewRRule(*opt)
		if err != nil {
			return nil, err
		}
		set.RRule(rule)
	} else {
		// RDATEs alone recur from DTSTART itself.
		set.RDate(start)
	}
	set.DTStart(start)
	for _, t := range multi(ev.Props.Values(ical.PropRecurrenceDates), start.Location(), floating) {
		set.RDate(t)
	}
	for _, t := range multi(ev.Props.Values(ical.PropExceptionDates), start.Location(), floating) {
		set.ExDate(t)
	}
	return set, nil
}

// multi reads every date or date-time in props, split on commas. A value
// it can't read is skipped.
func multi(props []ical.Prop, startLoc, floating *time.Location) []time.Time {
	var out []time.Time
	for _, prop := range props {
		for _, v := range strings.Split(prop.Value, ",") {
			p := prop
			p.Value = strings.TrimSpace(v)
			if t, allDay, err := dateTime(&p, floating); err == nil {
				if allDay {
					// An all-day start is read in UTC; so are its dates.
					t = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
				}
				out = append(out, t)
			}
		}
	}
	return out
}

// single reads ev as one occurrence at its own DTSTART. It reports false
// for a cancelled event or one with no readable start.
func single(ev ical.Event, uid string, floating *time.Location) (Occurrence, bool) {
	if strings.EqualFold(textProp(ev.Props, ical.PropStatus), "CANCELLED") {
		return Occurrence{}, false
	}
	start, allDay, err := dateTime(ev.Props.Get(ical.PropDateTimeStart), floating)
	if err != nil {
		return Occurrence{}, false
	}
	location := strings.TrimSpace(textProp(ev.Props, ical.PropLocation))
	description := strings.TrimSpace(textProp(ev.Props, ical.PropDescription))
	o := Occurrence{
		UID:         clip(uid, 500),
		Title:       clip(strings.TrimSpace(textProp(ev.Props, ical.PropSummary)), maxTitle),
		Location:    clip(location, maxLocation),
		Description: clip(description, maxDescription),
		Link:        joinLink(ev.Props, location, description),
		AllDay:      allDay,
		Start:       start,
	}
	if o.Title == "" {
		o.Title = "(No title)"
	}
	end, endAllDay, err := dateTime(ev.Props.Get(ical.PropDateTimeEnd), floating)
	switch {
	case err == nil && endAllDay == allDay && !end.Before(start):
		o.End = end
	case ev.Props.Get(ical.PropDuration) != nil:
		if d, err := ev.Props.Get(ical.PropDuration).Duration(); err == nil && d >= 0 {
			o.End = start.Add(d)
		} else {
			o.End = start
		}
	default:
		o.End = start
	}
	if allDay && !o.End.After(start) {
		o.End = start.AddDate(0, 0, 1)
	}
	return o, true
}

// dateTime reads prop as a date (allDay, at UTC midnight) or a date-time:
// UTC, in its TZID, or floating in floating. A TZID this server's zone
// database doesn't know is read as floating rather than refused.
func dateTime(prop *ical.Prop, floating *time.Location) (t time.Time, allDay bool, err error) {
	if prop == nil {
		return time.Time{}, false, errors.New("missing")
	}
	v := strings.TrimSpace(prop.Value)
	if prop.ValueType() == ical.ValueDate || len(v) == len("20060102") {
		t, err := time.ParseInLocation("20060102", v, time.UTC)
		return t, true, err
	}
	if strings.HasSuffix(v, "Z") {
		t, err := time.ParseInLocation("20060102T150405Z", v, time.UTC)
		return t, false, err
	}
	loc := floating
	if tzid := prop.Params.Get(ical.PropTimezoneID); tzid != "" {
		if l, err := time.LoadLocation(strings.Trim(tzid, `"`)); err == nil {
			loc = l
		}
	}
	t, err = time.ParseInLocation("20060102T150405", v, loc)
	return t, false, err
}

// overlaps says o falls at least partly in [from, to). An instant event
// (End == Start) counts when it starts inside.
func overlaps(o Occurrence, from, to time.Time) bool {
	if !o.Start.Before(to) {
		return false
	}
	return o.End.After(from) || !o.Start.Before(from)
}

func textProp(props ical.Props, name string) string {
	s, err := props.Text(name)
	if err != nil {
		if p := props.Get(name); p != nil {
			return p.Value
		}
	}
	return s
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
