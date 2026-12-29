// Package savelink makes a page out of a link (coregateway#287): the post or
// article it leads to, as Markdown, with its images kept as the page's own
// attachments, so the page outlives the original.
//
// A page is read as an honest client, with coreban's own name. A site that
// refuses it is left alone: the owner pastes the text instead.
package savelink

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ejsadiarin/coreban/internal/linkpreview"
	"github.com/ejsadiarin/coreban/internal/publicnet"
)

const (
	maxLink   = 2048
	maxHTML   = 5 << 20
	maxTitle  = 140
	userAgent = "coreban-link-saver/1"
)

// ErrLink is a link that can't be one to save.
var ErrLink = errors.New("that isn't a web link")

// Unreadable is a page that gave no text, and why, fit to show the owner.
type Unreadable struct{ Why string }

func (e Unreadable) Error() string { return e.Why }

// Image is an image or video a Doc holds, by where it is now.
type Image struct {
	URL string
	// Instead is tried when URL has nothing.
	Instead string
	Alt     string
	// Videos are a video's files, the best first; URL is then its still, and
	// Watch where it plays when no file could be kept.
	Videos []string
	Watch  string
}

// Doc is what a link leads to. Body is Markdown, with a mark (Doc.image)
// where each image goes.
type Doc struct {
	URL       string
	Site      string
	Title     string
	Author    string
	Published time.Time
	Body      string
	Images    []Image
}

// image adds an image and gives the mark that stands for it in Body: in
// characters no text uses, so nothing escapes or splits it.
func (d *Doc) image(i Image) string {
	for n, has := range d.Images {
		if has.URL == i.URL && len(has.Videos) == len(i.Videos) {
			return mark(n)
		}
	}
	d.Images = append(d.Images, i)
	return mark(len(d.Images) - 1)
}

func mark(n int) string { return fmt.Sprintf("\uE000%d\uE001", n) }

// Reader reads links.
type Reader struct {
	// Client fetches pages, posts and images; nil uses publicnet's, which
	// reaches public addresses only.
	Client *http.Client
	// Reddit reads what little Reddit tells.
	Reddit *linkpreview.Handler
	// FxTwitter, XEmbed and YouTube are where those are read, for tests;
	// empty uses the real ones.
	FxTwitter, XEmbed, YouTube string
	// Patience is how long one try of FxTwitter may take; 0 is 9 seconds.
	Patience time.Duration
}

func (r *Reader) client() *http.Client {
	if r.Client != nil {
		return r.Client
	}
	return publicnet.Client
}

// Clean checks raw is a web link, and gives it over https.
func Clean(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxLink {
		return nil, ErrLink
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || !strings.Contains(u.Hostname(), ".") {
		return nil, ErrLink
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
	case "http":
		if u.Port() != "" {
			return nil, ErrLink
		}
		u.Scheme = "https"
	default:
		return nil, ErrLink
	}
	return u, nil
}

// Read reads the post or article u leads to. A Reddit post comes without
// its text, which Reddit doesn't give out.
func (r *Reader) Read(ctx context.Context, u *url.URL) (*Doc, error) {
	if id := xPost(u); id != "" {
		return r.readX(ctx, id)
	}
	if id := youTubeVideo(u); id != "" {
		return r.readYouTube(ctx, id)
	}
	if _, _, ok := linkpreview.RedditPost(u.String()); ok {
		return r.readReddit(ctx, u)
	}
	return r.readArticle(ctx, u)
}

func (r *Reader) readReddit(ctx context.Context, u *url.URL) (*Doc, error) {
	h := r.Reddit
	if h == nil {
		h = &linkpreview.Handler{}
	}
	p, err := h.Read(ctx, u.String())
	if errors.Is(err, linkpreview.ErrNoPost) {
		return nil, Unreadable{err.Error()}
	}
	if err != nil {
		return nil, Unreadable{linkpreview.ErrUnreached.Error()}
	}
	d := &Doc{URL: p.URL, Site: "Reddit", Title: p.Title}
	if p.Subreddit != "" {
		d.Site = "r/" + p.Subreddit
	}
	if p.Author != "" {
		d.Author = "u/" + p.Author
	}
	return d, nil
}

// get reads address, which must answer 200, up to limit bytes.
func (r *Reader) get(ctx context.Context, address, accept string, limit int64) ([]byte, *http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, nil, Unreadable{"the link can't be read"}
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", userAgent)
	resp, err := r.client().Do(req)
	if err != nil {
		return nil, nil, describe(err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return nil, resp, Unreadable{"there is nothing at that link any more"}
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests:
		return nil, resp, Unreadable{"the site doesn't let Core read it"}
	case resp.StatusCode != http.StatusOK:
		return nil, resp, Unreadable{fmt.Sprintf("the site answered %d", resp.StatusCode)}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, resp, describe(err)
	}
	if int64(len(b)) > limit {
		return nil, resp, Unreadable{fmt.Sprintf("it is over %d MB", limit>>20)}
	}
	return b, resp, nil
}

func (r *Reader) getJSON(ctx context.Context, address string, v any) error {
	b, _, err := r.get(ctx, address, "application/json", maxHTML)
	if err != nil {
		return err
	}
	if json.NewDecoder(bytes.NewReader(b)).Decode(v) != nil {
		return Unreadable{"the site's answer made no sense"}
	}
	return nil
}

func describe(err error) error {
	var blocked publicnet.ErrBlocked
	var dns *net.DNSError
	switch {
	case errors.As(err, &blocked):
		return Unreadable{"the link points inside the private network, which coreban doesn't read"}
	case errors.Is(err, context.DeadlineExceeded):
		return Unreadable{"the site took too long to answer"}
	case errors.Is(err, publicnet.ErrTooManyRedirects), errors.Is(err, publicnet.ErrInsecureRedirect):
		return Unreadable{"the link leads round in circles, or away from https"}
	case errors.As(err, &dns):
		return Unreadable{"there is no such site"}
	}
	return Unreadable{"the site could not be reached"}
}

// Text is the page a doc becomes: its title on the first line, where it
// came from, and its body, images still marks.
func (d *Doc) Text() string {
	var from []string
	if d.Author != "" {
		from = append(from, escape(oneLine(d.Author)))
	}
	if d.Site != "" {
		from = append(from, escape(oneLine(d.Site)))
	}
	if !d.Published.IsZero() {
		from = append(from, d.Published.UTC().Format("2 Jan 2006"))
	}
	from = append(from, "[Original]("+target(d.URL)+")")
	title := cut(oneLine(d.Title), maxTitle)
	if title == "" {
		title = "Saved link"
	}
	return strings.TrimSpace(title + "\n\n> " + strings.Join(from, " · ") + "\n\n" + strings.TrimSpace(d.Body))
}

// target is an address as a Markdown link takes it.
func target(address string) string {
	return strings.NewReplacer("(", "%28", ")", "%29", " ", "%20", "<", "%3C", ">", "%3E", "\n", "").Replace(address)
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// cut shortens s to max characters, at a word.
func cut(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	head := string([]rune(s)[:max])
	if i := strings.LastIndexFunc(head, unicode.IsSpace); i > len(head)/2 {
		head = head[:i]
	}
	return strings.TrimRight(head, " ,.;:-") + "…"
}

// escape keeps plain text plain in Markdown: only marks that would change
// how it reads are escaped, and never inside a link, which must stay whole.
func escape(text string) string {
	lines := strings.Split(text, "\n")
	for n, line := range lines {
		words := strings.Split(line, " ")
		for i, w := range words {
			if strings.Contains(w, "://") {
				continue
			}
			var b strings.Builder
			rs := []rune(w)
			for j, c := range rs {
				inside := j > 0 && j < len(rs)-1 && wordRune(rs[j-1]) && wordRune(rs[j+1])
				if strings.ContainsRune("\\*`<[~", c) || (c == '_' && !inside) {
					b.WriteByte('\\')
				}
				b.WriteRune(c)
			}
			words[i] = b.String()
		}
		line = strings.Join(words, " ")
		// A line opening as a heading, quote, list or rule.
		if t := strings.TrimLeft(line, " \t"); t != "" {
			if first := t[0]; strings.HasPrefix(strings.TrimLeft(t, "#"), " ") && first == '#' || first == '>' || first == '=' ||
				(first == '-' || first == '+') && (len(t) == 1 || t[1] == ' ' || t[1] == first) {
				line = "\\" + t
			} else {
				line = t
			}
		}
		lines[n] = line
	}
	return strings.Join(lines, "\n")
}

func wordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
