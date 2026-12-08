package calfeed

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// Limits on a fetch.
const (
	fetchTimeout = 30 * time.Second
	// maxBody is the largest calendar a fetch reads.
	maxBody      = 10 << 20
	maxRedirects = 5
	maxAddress   = 2048
)

// ErrAddress is a validation failure on an address the owner gave; its
// message says what to fix.
type ErrAddress struct{ msg string }

func (e ErrAddress) Error() string { return e.msg }

// NormalizeAddress checks raw is an https (or webcal) address and returns
// it as https. It never echoes the address back in its error.
func NormalizeAddress(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ErrAddress{"address is required"}
	}
	if len(s) > maxAddress {
		return "", ErrAddress{"address is too long"}
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", ErrAddress{"address must be a full https:// or webcal:// link"}
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "webcal", "webcals":
		u.Scheme = "https"
	default:
		return "", ErrAddress{"address must be a full https:// or webcal:// link"}
	}
	if u.User != nil {
		return "", ErrAddress{"address must not hold a user name or password"}
	}
	u.Fragment = ""
	return u.String(), nil
}

// Hint names an address without giving its secret away: the host, and
// for a Google calendar its calendar id (often the account's email).
func Hint(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	parts := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
	// /calendar/ical/<calendar id>/<private-…|public>/basic.ics
	if host == "calendar.google.com" && len(parts) >= 3 && parts[0] == "calendar" && parts[1] == "ical" {
		if id, err := url.PathUnescape(parts[2]); err == nil && id != "" {
			return host + " · " + id
		}
	}
	return host
}

// Fetcher reads feeds over the internet. coreban runs inside the homelab,
// so by default it reaches only public addresses: a feed can't be pointed
// at the gateway, the database or anything else on the private network.
type Fetcher struct {
	// Client, when set, is used as is (tests). Otherwise a client that
	// refuses non-public addresses is used.
	Client *http.Client
}

// Fetch reads the feed at address and expands it into [from, to). Its
// errors are fit to show the owner and never hold the address.
func (f *Fetcher) Fetch(ctx context.Context, address string, from, to time.Time) (Parsed, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return Parsed{}, errors.New("the address can't be read")
	}
	req.Header.Set("Accept", "text/calendar, */*;q=0.5")
	req.Header.Set("User-Agent", "coreban-calendar/1")
	resp, err := f.client().Do(req)
	if err != nil {
		return Parsed{}, describe(err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return Parsed{}, fmt.Errorf("the address answered %d: the calendar is gone or the address was reset", resp.StatusCode)
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return Parsed{}, fmt.Errorf("the address answered %d: it is not a secret or public address, or it was reset", resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		return Parsed{}, fmt.Errorf("the address answered %d", resp.StatusCode)
	}
	body := io.LimitReader(resp.Body, maxBody+1)
	data, err := io.ReadAll(body)
	if err != nil {
		return Parsed{}, describe(err)
	}
	if len(data) > maxBody {
		return Parsed{}, fmt.Errorf("the calendar is over %d MB", maxBody>>20)
	}
	return Parse(strings.NewReader(string(data)), from, to)
}

func (f *Fetcher) client() *http.Client {
	if f.Client != nil {
		return f.Client
	}
	return publicClient
}

// describe turns a transport error into words without the address in them.
func describe(err error) error {
	var blocked errBlocked
	switch {
	case errors.As(err, &blocked):
		return errors.New("the address points inside the private network, which coreban doesn't fetch from")
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("the address took too long to answer")
	case errors.Is(err, errTooManyRedirects):
		return errors.New("the address redirected too many times")
	case errors.Is(err, errInsecureRedirect):
		return errors.New("the address redirected away from https")
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return errors.New("the address's host could not be found")
	}
	return errors.New("the address could not be reached")
}

var (
	errTooManyRedirects = errors.New("too many redirects")
	errInsecureRedirect = errors.New("redirect away from https")
)

// errBlocked is a connection refused for going to a non-public address.
type errBlocked struct{ ip netip.Addr }

func (e errBlocked) Error() string { return "non-public address " + e.ip.String() }

// publicClient connects only to public unicast addresses, checked on the
// address actually dialled (after DNS), so a redirect or a rebinding name
// can't reach the private network either.
var publicClient = &http.Client{
	Transport: &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout: 10 * time.Second,
			Control: func(_, address string, _ syscall.RawConn) error {
				ap, err := netip.ParseAddrPort(address)
				if err != nil {
					return err
				}
				if ip := ap.Addr().Unmap(); !public(ip) {
					return errBlocked{ip}
				}
				return nil
			},
		}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		MaxIdleConns:          10,
		IdleConnTimeout:       90 * time.Second,
	},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return errTooManyRedirects
		}
		if req.URL.Scheme != "https" {
			return errInsecureRedirect
		}
		return nil
	},
}

// public says ip is a global unicast address outside the private,
// shared (CGNAT) and documentation ranges.
func public(ip netip.Addr) bool {
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, p := range nonPublic {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"), // shared address space (CGNAT, Tailscale)
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("64:ff9b::/96"),
}
