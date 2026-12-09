package calfeed

import (
	"strings"
	"testing"
	"time"
)

// event is a feed of one timed event with the given extra lines.
func event(lines ...string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\n" +
		"BEGIN:VEVENT\r\nUID:e\r\nSUMMARY:Meet\r\n" +
		"DTSTART:20261210T050000Z\r\nDTEND:20261210T053000Z\r\n" +
		strings.Join(lines, "") +
		"END:VEVENT\r\nEND:VCALENDAR\r\n"
}

func linkOf(t *testing.T, feed string) string {
	t.Helper()
	p := parse(t, feed, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	if len(p.Occurrences) != 1 {
		t.Fatalf("occurrences = %d, want 1", len(p.Occurrences))
	}
	return p.Occurrences[0].Link
}

func TestAnEventKeepsItsJoinLink(t *testing.T) {
	teams := "https://teams.microsoft.com/l/meetup-join/19%3ameeting_abc%40thread.v2/0?context=%7b%22Tid%22%7d"
	// Long enough to be cut from the description that's kept.
	pad := strings.Repeat("Agenda line\\n", 300)
	cases := map[string]struct {
		feed, want string
	}{
		"Google's conference": {event("X-GOOGLE-CONFERENCE:https://meet.google.com/abc-defg-hij\r\n",
			"DESCRIPTION:Also https://zoom.us/j/1\r\n"), "https://meet.google.com/abc-defg-hij"},
		"its URL":         {event("URL:https://example.com/event/1\r\n"), "https://example.com/event/1"},
		"in the location": {event("LOCATION:https://us02web.zoom.us/j/123?pwd=x\r\n"), "https://us02web.zoom.us/j/123?pwd=x"},
		"Teams, past what's kept of the description": {
			event("LOCATION:Microsoft Teams Meeting\r\n", "DESCRIPTION:", pad, "Join the meeting now<", teams, ">\r\n"), teams},
		"not just any link":  {event("DESCRIPTION:See https://example.com/doc.\r\n"), ""},
		"not another scheme": {event("URL:javascript:alert(1)\r\n"), ""},
		"none":               {event(), ""},
	}
	for name, c := range cases {
		if got := linkOf(t, c.feed); got != c.want {
			t.Errorf("%s: link = %q, want %q", name, got, c.want)
		}
	}
}
