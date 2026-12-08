package calfeed

import (
	"strings"
	"testing"
	"time"
)

// googleFeed is shaped like a Google Calendar secret address's basic.ics:
// a VTIMEZONE, TZID times, a weekly series with an EXDATE, a moved and a
// cancelled occurrence, an all-day event over two days, and a UTC one.
const googleFeed = "BEGIN:VCALENDAR\r\n" +
	"PRODID:-//Google Inc//Google Calendar 70.9054//EN\r\n" +
	"VERSION:2.0\r\n" +
	"CALSCALE:GREGORIAN\r\n" +
	"METHOD:PUBLISH\r\n" +
	"X-WR-CALNAME:Work\r\n" +
	"X-WR-TIMEZONE:Asia/Manila\r\n" +
	"BEGIN:VTIMEZONE\r\n" +
	"TZID:Asia/Manila\r\n" +
	"X-LIC-LOCATION:Asia/Manila\r\n" +
	"BEGIN:STANDARD\r\n" +
	"TZOFFSETFROM:+0800\r\n" +
	"TZOFFSETTO:+0800\r\n" +
	"TZNAME:PST\r\n" +
	"DTSTART:19700101T000000\r\n" +
	"END:STANDARD\r\n" +
	"END:VTIMEZONE\r\n" +
	// Weekly standup on Mondays at 09:00 Manila, five times; the second
	// is skipped by EXDATE, the third moved, the fourth cancelled.
	"BEGIN:VEVENT\r\n" +
	"DTSTART;TZID=Asia/Manila:20261102T090000\r\n" +
	"DTEND;TZID=Asia/Manila:20261102T093000\r\n" +
	"RRULE:FREQ=WEEKLY;COUNT=5;BYDAY=MO\r\n" +
	"EXDATE;TZID=Asia/Manila:20261109T090000\r\n" +
	"DTSTAMP:20261201T000000Z\r\n" +
	"UID:standup@google.com\r\n" +
	"SUMMARY:Standup\r\n" +
	"LOCATION:Room 4\\, 2F\r\n" +
	"STATUS:CONFIRMED\r\n" +
	"END:VEVENT\r\n" +
	"BEGIN:VEVENT\r\n" +
	"DTSTART;TZID=Asia/Manila:20261117T140000\r\n" +
	"DTEND;TZID=Asia/Manila:20261117T143000\r\n" +
	"RECURRENCE-ID;TZID=Asia/Manila:20261116T090000\r\n" +
	"UID:standup@google.com\r\n" +
	"SUMMARY:Standup (moved)\r\n" +
	"END:VEVENT\r\n" +
	"BEGIN:VEVENT\r\n" +
	"DTSTART;TZID=Asia/Manila:20261123T090000\r\n" +
	"DTEND;TZID=Asia/Manila:20261123T093000\r\n" +
	"RECURRENCE-ID;TZID=Asia/Manila:20261123T090000\r\n" +
	"UID:standup@google.com\r\n" +
	"SUMMARY:Standup\r\n" +
	"STATUS:CANCELLED\r\n" +
	"END:VEVENT\r\n" +
	"BEGIN:VEVENT\r\n" +
	"DTSTART;VALUE=DATE:20261224\r\n" +
	"DTEND;VALUE=DATE:20261226\r\n" +
	"UID:holiday@google.com\r\n" +
	"SUMMARY:Christmas break\r\n" +
	"END:VEVENT\r\n" +
	"BEGIN:VEVENT\r\n" +
	"DTSTART:20261205T010000Z\r\n" +
	"DTEND:20261205T020000Z\r\n" +
	"UID:call@google.com\r\n" +
	"DESCRIPTION:Join: https://meet.example/abc\\nBring notes\r\n" +
	"END:VEVENT\r\n" +
	"END:VCALENDAR\r\n"

var manila, _ = time.LoadLocation("Asia/Manila")

func parse(t *testing.T, feed string, from, to time.Time) Parsed {
	t.Helper()
	p, err := Parse(strings.NewReader(feed), from, to)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return p
}

func TestAGoogleFeedExpandsIntoItsOccurrences(t *testing.T) {
	p := parse(t, googleFeed, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	if p.Name != "Work" {
		t.Errorf("Name = %q, want Work", p.Name)
	}
	type row struct {
		title string
		start string
		end   string
		day   bool
	}
	var got []row
	for _, o := range p.Occurrences {
		layout := "2006-01-02 15:04"
		start, end := o.Start.In(manila).Format(layout), o.End.In(manila).Format(layout)
		if o.AllDay {
			start, end = o.Start.Format("2006-01-02"), o.End.Format("2006-01-02")
		}
		got = append(got, row{o.Title, start, end, o.AllDay})
	}
	want := []row{
		{"Standup", "2026-11-02 09:00", "2026-11-02 09:30", false},
		{"Standup (moved)", "2026-11-17 14:00", "2026-11-17 14:30", false},
		{"Standup", "2026-11-30 09:00", "2026-11-30 09:30", false},
		{"(No title)", "2026-12-05 09:00", "2026-12-05 10:00", false},
		{"Christmas break", "2026-12-24", "2026-12-26", true},
	}
	if len(got) != len(want) {
		t.Fatalf("occurrences = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("occurrence %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if p.Occurrences[0].Location != "Room 4, 2F" {
		t.Errorf("Location = %q, want the escaped comma read", p.Occurrences[0].Location)
	}
	if d := p.Occurrences[3].Description; d != "Join: https://meet.example/abc\nBring notes" {
		t.Errorf("Description = %q", d)
	}
}

func TestOnlyOccurrencesInTheWindowAreKept(t *testing.T) {
	// From the 16th: the moved one (17th) and the 30th, not the 2nd. The
	// all-day break ends on the 26th exclusive, so a window from the 25th
	// still holds it; from the 26th it doesn't.
	p := parse(t, googleFeed, time.Date(2026, 11, 16, 0, 0, 0, 0, manila), time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC))
	var titles []string
	for _, o := range p.Occurrences {
		titles = append(titles, o.Title)
	}
	if strings.Join(titles, "|") != "Standup (moved)|Standup|(No title)|Christmas break" {
		t.Errorf("titles = %v", titles)
	}
	p = parse(t, googleFeed, time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	if len(p.Occurrences) != 0 {
		t.Errorf("after the break: %+v, want none", p.Occurrences)
	}
}

func TestAnOpenEndedSeriesStopsAtTheWindowAndKeepsItsWallTimeOverDST(t *testing.T) {
	feed := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\n" +
		"BEGIN:VEVENT\r\nUID:gym\r\nSUMMARY:Gym\r\n" +
		"DTSTART;TZID=America/New_York:20260301T070000\r\n" +
		"DTEND;TZID=America/New_York:20260301T080000\r\n" +
		"RRULE:FREQ=DAILY\r\n" +
		"EXDATE;TZID=America/New_York:20260303T070000,20260304T070000\r\n" +
		"END:VEVENT\r\nEND:VCALENDAR\r\n"
	ny, _ := time.LoadLocation("America/New_York")
	p := parse(t, feed, time.Date(2026, 3, 1, 0, 0, 0, 0, ny), time.Date(2026, 3, 11, 0, 0, 0, 0, ny))
	// The 1st to the 10th, less the 3rd and 4th: 8, every one at 07:00
	// local across the 8 March change.
	if len(p.Occurrences) != 8 {
		t.Fatalf("occurrences = %d, want 8", len(p.Occurrences))
	}
	for _, o := range p.Occurrences {
		if l := o.Start.In(ny); l.Hour() != 7 || o.End.Sub(o.Start) != time.Hour {
			t.Errorf("occurrence at %v, want 07:00 local for an hour", l)
		}
	}
}

func TestAWeeklyAllDaySeriesStaysOnItsDates(t *testing.T) {
	feed := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\n" +
		"BEGIN:VEVENT\r\nUID:trash\r\nSUMMARY:Trash day\r\n" +
		"DTSTART;VALUE=DATE:20261103\r\nDTEND;VALUE=DATE:20261104\r\n" +
		"RRULE:FREQ=WEEKLY;UNTIL=20261124\r\n" +
		"END:VEVENT\r\nEND:VCALENDAR\r\n"
	p := parse(t, feed, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	var days []string
	for _, o := range p.Occurrences {
		if !o.AllDay || o.End.Sub(o.Start) != 24*time.Hour {
			t.Errorf("occurrence %+v, want all-day for one day", o)
		}
		days = append(days, o.Start.Format("01-02"))
	}
	if strings.Join(days, ",") != "11-03,11-10,11-17,11-24" {
		t.Errorf("days = %v", days)
	}
}

func TestSomethingThatIsNotACalendarIsRefused(t *testing.T) {
	for _, body := range []string{"", "<!doctype html><html>Sign in</html>", "BEGIN:VCARD\r\nVERSION:3.0\r\nEND:VCARD\r\n"} {
		if _, err := Parse(strings.NewReader(body), time.Time{}, time.Now()); err == nil {
			t.Errorf("Parse(%q) took it as a calendar", body)
		}
	}
}

func TestAnUnreadableEventIsLeftOutNotTheFeed(t *testing.T) {
	feed := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\n" +
		"BEGIN:VEVENT\r\nUID:bad\r\nSUMMARY:Bad\r\nDTSTART:not-a-date\r\nEND:VEVENT\r\n" +
		"BEGIN:VEVENT\r\nUID:odd\r\nSUMMARY:Odd zone\r\nDTSTART;TZID=Pacific Standard Time:20261201T100000\r\nEND:VEVENT\r\n" +
		"END:VCALENDAR\r\n"
	p := parse(t, feed, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	if len(p.Occurrences) != 1 || p.Occurrences[0].Title != "Odd zone" {
		t.Fatalf("occurrences = %+v, want only Odd zone", p.Occurrences)
	}
	// An unknown zone is read as floating (UTC here), and an event with no
	// end lasts no time.
	if o := p.Occurrences[0]; !o.Start.Equal(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)) || !o.End.Equal(o.Start) {
		t.Errorf("odd zone = %v–%v", o.Start, o.End)
	}
}
