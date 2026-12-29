package calfeed

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/ejsadiarin/coreban/internal/publicnet"
)

func TestAnAddressIsHTTPSAndAWebcalOneIsReadAsHTTPS(t *testing.T) {
	ok := map[string]string{
		" https://calendar.google.com/calendar/ical/a%40gmail.com/private-x/basic.ics ": "https://calendar.google.com/calendar/ical/a%40gmail.com/private-x/basic.ics",
		"webcal://example.com/cal.ics#frag":                                             "https://example.com/cal.ics",
	}
	for in, want := range ok {
		if got, err := NormalizeAddress(in); err != nil || got != want {
			t.Errorf("NormalizeAddress(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "http://example.com/cal.ics", "file:///etc/passwd", "calendar.google.com/x", "https://u:p@example.com/x", "https://" + strings.Repeat("a", 2050)} {
		if _, err := NormalizeAddress(in); err == nil {
			t.Errorf("NormalizeAddress(%q) took it", in)
		}
	}
}

func TestAHintNamesTheCalendarNotItsSecret(t *testing.T) {
	cases := map[string]string{
		"https://calendar.google.com/calendar/ical/me%40gmail.com/private-0123abcd/basic.ics":        "calendar.google.com · me@gmail.com",
		"https://calendar.google.com/calendar/ical/abc%40group.calendar.google.com/public/basic.ics": "calendar.google.com · abc@group.calendar.google.com",
		"https://outlook.office365.com/owa/calendar/secret/reachcalendar.ics":                        "outlook.office365.com",
	}
	for in, want := range cases {
		if got := Hint(in); got != want {
			t.Errorf("Hint(%q) = %q, want %q", in, got, want)
		}
		if strings.Contains(Hint(in), "private-") || strings.Contains(Hint(in), "secret") {
			t.Errorf("Hint(%q) gives the secret away", in)
		}
	}
}

func TestOnlyPublicAddressesAreFetched(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.0.0.5", "192.168.1.10", "172.17.0.2", "100.100.1.1", "169.254.169.254", "::1", "fd00::1", "fe80::1", "0.0.0.0"} {
		if publicnet.Public(netip.MustParseAddr(s)) {
			t.Errorf("Public(%s) = true", s)
		}
	}
	for _, s := range []string{"142.250.4.100", "2607:f8b0:4004:c1b::64"} {
		if !publicnet.Public(netip.MustParseAddr(s)) {
			t.Errorf("Public(%s) = false", s)
		}
	}
	// The default client refuses a server on loopback, and says so
	// without naming the address.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(googleFeed))
	}))
	defer srv.Close()
	_, err := (&Fetcher{}).Fetch(context.Background(), srv.URL+"/private-secret/basic.ics", time.Time{}, time.Now())
	if err == nil || !strings.Contains(err.Error(), "private network") || strings.Contains(err.Error(), "secret") {
		t.Errorf("fetch from loopback: %v", err)
	}
}

func TestAFetchReadsTheCalendarOrSaysWhyNot(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		w.Write([]byte(googleFeed))
	}))
	defer srv.Close()
	f := &Fetcher{Client: srv.Client()}
	from, to := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	p, err := f.Fetch(context.Background(), srv.URL+"/basic.ics", from, to)
	if err != nil || p.Name != "Work" || len(p.Occurrences) != 5 {
		t.Fatalf("fetch = %q with %d occurrences, %v", p.Name, len(p.Occurrences), err)
	}
	status = http.StatusNotFound
	if _, err := f.Fetch(context.Background(), srv.URL+"/basic.ics", from, to); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("404: %v", err)
	}
}
