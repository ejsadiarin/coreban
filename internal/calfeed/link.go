package calfeed

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/emersion/go-ical"
)

// maxLink is the longest join link kept; a longer one is left out rather
// than cut, since a cut link doesn't open.
const maxLink = 2000

// meetingHosts are the hosts of online meeting links, matched with their
// subdomains (us02web.zoom.us).
var meetingHosts = []string{
	"meet.google.com", "teams.microsoft.com", "teams.live.com", "zoom.us", "zoomgov.com",
	"webex.com", "whereby.com", "meet.jit.si", "gotomeeting.com", "chime.aws", "skype.com",
}

var urlPattern = regexp.MustCompile(`https?://[^\s<>"'\\]+`)

// joinLink is the link to join an event online, if it has one: Google's
// own conference link, the event's URL, or else the first meeting link in
// its location or description, read whole before the description is cut
// (coreban#63).
func joinLink(props ical.Props, location, description string) string {
	for _, name := range []string{"X-GOOGLE-CONFERENCE", ical.PropURL} {
		if v := strings.TrimSpace(textProp(props, name)); webLink(v) {
			return v
		}
	}
	for _, text := range []string{location, description} {
		for _, m := range urlPattern.FindAllString(text, -1) {
			m = strings.TrimRight(m, ".,;:!?)]}*")
			if webLink(m) && meetingLink(m) {
				return m
			}
		}
	}
	return ""
}

// webLink says s is an http(s) address short enough to keep.
func webLink(s string) bool {
	if s == "" || len(s) > maxLink {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}

func meetingLink(s string) bool {
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, h := range meetingHosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			return true
		}
	}
	return false
}
