// Package linkpreview reads what a link in a note is about, for the web to
// show under the note: today only a Reddit post's title, subreddit and
// author, from Reddit's oEmbed, which a browser can't read itself (no CORS)
// and which needs no account. Nothing is kept: each read goes to Reddit, and
// the web keeps what it was shown. YouTube needs none of this; the web reads
// it directly.
package linkpreview

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ejsadiarin/coreban/internal/helper"
)

const (
	// DefaultOEmbed is Reddit's oEmbed endpoint.
	DefaultOEmbed = "https://www.reddit.com/oembed"
	maxLink       = 2048
	maxBody       = 256 << 10
	userAgent     = "coreban-link-preview/1"
)

// Preview is what the web shows for a Reddit post.
type Preview struct {
	Site      string `json:"site"`
	URL       string `json:"url"`
	Title     string `json:"title"`
	Subreddit string `json:"subreddit,omitempty"`
	Author    string `json:"author,omitempty"`
}

// Handler serves /links.
type Handler struct {
	// Client reads from Reddit; nil uses one that only talks https to
	// Reddit's own hosts.
	Client *http.Client
	// OEmbed is the oEmbed endpoint; empty uses DefaultOEmbed.
	OEmbed string
}

// Mount registers the link routes.
func (h *Handler) Mount(r chi.Router) {
	r.Get("/preview", h.preview)
}

var (
	errNotPost   = errors.New("only a Reddit post's link has a preview")
	errNoPost    = errors.New("Reddit has no such post, or it was removed")
	errUnreached = errors.New("Reddit could not be read just now")
)

func (h *Handler) preview(w http.ResponseWriter, r *http.Request) {
	if _, ok := helper.GetUserID(w, r); !ok {
		return
	}
	p, err := h.Read(r.Context(), r.URL.Query().Get("url"))
	switch {
	case errors.Is(err, errNotPost):
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, errNoPost):
		helper.RespondErrorJSON(w, http.StatusNotFound, err.Error())
	case err != nil:
		helper.RespondErrorJSON(w, http.StatusBadGateway, errUnreached.Error())
	default:
		// The browser may keep it a day; the web keeps it longer itself.
		w.Header().Set("Cache-Control", "private, max-age=86400")
		helper.RespondJSON(w, http.StatusOK, p)
	}
}

// Read reads the preview of the Reddit post raw links to.
func (h *Handler) Read(ctx context.Context, raw string) (Preview, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	post, share, ok := RedditPost(raw)
	if !ok {
		return Preview{}, errNotPost
	}
	if share {
		var err error
		if post, err = h.follow(ctx, post); err != nil {
			return Preview{}, err
		}
	}
	endpoint := h.OEmbed
	if endpoint == "" {
		endpoint = DefaultOEmbed
	}
	var body struct {
		Title  string `json:"title"`
		Author string `json:"author_name"`
		HTML   string `json:"html"`
	}
	if err := h.getJSON(ctx, endpoint+"?"+url.Values{"url": {post}, "format": {"json"}}.Encode(), &body); err != nil {
		return Preview{}, err
	}
	p := Preview{Site: "reddit", URL: post, Title: strings.TrimSpace(html.UnescapeString(body.Title)), Author: body.Author}
	// The embed links the post by its real address, subreddit and all.
	if m := firstLink.FindStringSubmatch(body.HTML); m != nil {
		if real, _, ok := RedditPost(html.UnescapeString(m[1])); ok {
			p.URL = real
		}
		if p.Title == "" {
			p.Title = strings.TrimSpace(html.UnescapeString(m[2]))
		}
	}
	if m := postPath.FindStringSubmatch(strings.TrimPrefix(p.URL, "https://www.reddit.com")); m != nil && m[1] == "r" && m[2] != "all" {
		p.Subreddit = m[2]
	}
	if p.Title == "" {
		return Preview{}, errUnreached
	}
	return p, nil
}

func (h *Handler) getJSON(ctx context.Context, address string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := h.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return errNoPost
	case resp.StatusCode != http.StatusOK:
		return errUnreached
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(v)
}

// follow reads where a share link redirects, which must be a post.
func (h *Handler) follow(ctx context.Context, share string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, share, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", userAgent)
	c := *h.client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", errNoPost
	}
	loc, err := resp.Location()
	if err != nil {
		return "", errUnreached
	}
	post, again, ok := RedditPost(loc.String())
	if !ok || again {
		return "", errUnreached
	}
	return post, nil
}

func (h *Handler) client() *http.Client {
	if h.Client != nil {
		return h.Client
	}
	return redditClient
}

// redditClient follows redirects only to Reddit, over https.
var redditClient = &http.Client{
	Timeout: 10 * time.Second,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 || req.URL.Scheme != "https" || !redditHost(req.URL.Hostname()) {
			return errors.New("redirect away from Reddit")
		}
		return nil
	},
}

var (
	// /r/sub/comments/id/…, /user/name/comments/id/…, /comments/id/…
	postPath = regexp.MustCompile(`^/(?:(r|u|user)/([A-Za-z0-9_-]{1,32})/)?comments/([a-z0-9]{1,12})(?:/|$)`)
	// /r/sub/s/code: a share link that redirects to a post.
	sharePath = regexp.MustCompile(`^/r/([A-Za-z0-9_]{1,32})/s/([A-Za-z0-9]{1,20})/?$`)
	shortPath = regexp.MustCompile(`^/([a-z0-9]{1,12})/?$`)
	firstLink = regexp.MustCompile(`(?s)<a href="([^"]*)"[^>]*>(.*?)</a>`)
)

func redditHost(host string) bool {
	host = strings.ToLower(host)
	return host == "reddit.com" || strings.HasSuffix(host, ".reddit.com") || host == "redd.it"
}

// RedditPost reads raw as a link to a Reddit post and gives its canonical
// address; share says it is a share link (as Reddit's app shares), to
// follow to the post first.
func RedditPost(raw string) (post string, share, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxLink {
		return "", false, false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || !redditHost(u.Hostname()) || u.Port() != "" {
		return "", false, false
	}
	// A link without the subreddit reads as one in r/all: Reddit's oEmbed
	// takes only a post's full address, and answers with its real one.
	if strings.EqualFold(u.Hostname(), "redd.it") {
		if m := shortPath.FindStringSubmatch(u.Path); m != nil {
			return "https://www.reddit.com/r/all/comments/" + m[1] + "/", false, true
		}
		return "", false, false
	}
	if m := postPath.FindStringSubmatch(u.Path); m != nil {
		if m[1] == "" {
			m[1], m[2] = "r", "all"
		}
		if m[1] == "u" {
			m[1] = "user"
		}
		return "https://www.reddit.com/" + m[1] + "/" + m[2] + "/comments/" + m[3] + "/", false, true
	}
	if m := sharePath.FindStringSubmatch(u.Path); m != nil {
		return "https://www.reddit.com/r/" + m[1] + "/s/" + m[2], true, true
	}
	return "", false, false
}
