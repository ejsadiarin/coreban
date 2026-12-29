// Package publicnet is how coreban reads an address someone gave it.
// coreban runs inside the homelab, so its client reaches only public
// addresses: a link can't be pointed at the gateway, the database or
// anything else on the private network.
package publicnet

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

const maxRedirects = 5

var (
	ErrTooManyRedirects = errors.New("too many redirects")
	ErrInsecureRedirect = errors.New("redirect away from https")
)

// ErrBlocked is a connection refused for going to a non-public address.
type ErrBlocked struct{ IP netip.Addr }

func (e ErrBlocked) Error() string { return "non-public address " + e.IP.String() }

// Client connects only to public unicast addresses, checked on the
// address actually dialled (after DNS), so a redirect or a rebinding name
// can't reach the private network either. It follows redirects over https
// only.
var Client = &http.Client{
	Transport: &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout: 10 * time.Second,
			Control: func(_, address string, _ syscall.RawConn) error {
				ap, err := netip.ParseAddrPort(address)
				if err != nil {
					return err
				}
				if ip := ap.Addr().Unmap(); !Public(ip) {
					return ErrBlocked{ip}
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
			return ErrTooManyRedirects
		}
		if req.URL.Scheme != "https" {
			return ErrInsecureRedirect
		}
		return nil
	},
}

// Public says ip is a global unicast address outside the private,
// shared (CGNAT) and documentation ranges.
func Public(ip netip.Addr) bool {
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
