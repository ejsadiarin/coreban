package journal

import (
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"

	"github.com/ejsadiarin/coreban/internal/helper"
)

// Forward serves the journal's routes from the journal service at target
// (`coreban-api journal`, coreban#71), the one process that touches the
// journal's folder. The request goes as it came, path and token included:
// the journal service verifies the token itself and answers everything,
// so coreban-api holds no folder and no file state, and can run anywhere.
func Forward(target *url.URL) http.Handler {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// A write waits on the journal lock for milliseconds; anything this
	// slow is a service that's stuck.
	transport.ResponseHeaderTimeout = 60 * time.Second
	return &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = target.Host
		},
		Transport: transport,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			slog.Error("journal: forward to the journal service", "error", err)
			helper.RespondErrorJSON(w, http.StatusServiceUnavailable, "the journal isn't reachable right now; try again in a moment")
		},
	}
}
