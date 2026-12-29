package savelink

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

var xPath = regexp.MustCompile(`^/(?:[A-Za-z0-9_]{1,20}|i/web|i)/status(?:es)?/([0-9]{1,20})(?:/|$)`)

// xPost is the id of the X post u leads to, or "".
func xPost(u *url.URL) string {
	switch strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(u.Hostname()), "www."), "mobile.") {
	case "x.com", "twitter.com", "fxtwitter.com", "vxtwitter.com", "fixupx.com":
		if m := xPath.FindStringSubmatch(u.Path); m != nil {
			return m[1]
		}
	}
	return ""
}

// xStatus is a post as FxTwitter's API gives it. A post that is gone comes
// as a tombstone, with no author.
type xStatus struct {
	URL     string `json:"url"`
	ID      string `json:"id"`
	Text    string `json:"text"`
	Created string `json:"created_at"`
	Author  *struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		Handle string `json:"screen_name"`
	} `json:"author"`
	Media struct {
		All []struct {
			Type      string  `json:"type"`
			URL       string  `json:"url"`
			Thumbnail string  `json:"thumbnail_url"`
			Alt       string  `json:"altText"`
			Formats   []xFile `json:"formats"`
		} `json:"all"`
	} `json:"media"`
	Quote   *xStatus  `json:"quote"`
	Article *xArticle `json:"article"`
}

func (s *xStatus) by() string { return s.Author.Name + " (@" + s.Author.Handle + ")" }

// readX keeps a post and the rest of its author's thread. X itself shows a
// post only to its own scripts, so it is read through FxTwitter's public
// API, which learns the post's id and nothing about who asks; when that is
// down, X's oEmbed gives the start of the text.
func (r *Reader) readX(ctx context.Context, id string) (*Doc, error) {
	base := r.FxTwitter
	if base == "" {
		base = "https://api.fxtwitter.com"
	}
	var got struct {
		Status *xStatus   `json:"status"`
		Thread []*xStatus `json:"thread"`
	}
	// FxTwitter can take long over a post it hasn't seen lately, and answers
	// at once when asked again.
	var err error
	for range 2 {
		trying, cancel := context.WithTimeout(ctx, r.patience())
		err = r.getJSON(trying, base+"/2/thread/"+id, &got)
		cancel()
		if err == nil {
			break
		}
	}
	if err != nil {
		return r.readXStart(ctx, id)
	}
	if got.Status == nil || got.Status.Author == nil {
		return nil, Unreadable{"the post is gone, or isn't public"}
	}
	first := got.Status
	posts := []*xStatus{}
	for _, s := range got.Thread {
		if s != nil && s.Author != nil && s.Author.ID == first.Author.ID {
			posts = append(posts, s)
		}
	}
	if len(posts) == 0 {
		posts = append(posts, first)
	}
	d := &Doc{URL: first.URL, Site: "X", Author: first.by(), Published: date(first.Created)}
	start := posts[0]
	switch {
	case start.Article != nil && start.Article.Title != "":
		d.Title = start.Article.Title
	case oneLine(start.Text) != "":
		d.Title = start.Author.Name + ": " + cut(oneLine(start.Text), 90)
	default:
		d.Title = "A post by " + start.Author.Name
	}
	bodies := make([]string, len(posts))
	for i, s := range posts {
		bodies[i] = d.post(s, true)
	}
	d.Body = strings.Join(bodies, "\n\n---\n\n")
	return d, nil
}

// patience is how long one try of FxTwitter may take.
func (r *Reader) patience() time.Duration {
	if r.Patience > 0 {
		return r.Patience
	}
	return 9 * time.Second
}

// readXStart keeps what X's own oEmbed gives of a post: its text, cut short
// when it is a long one, and no images.
func (r *Reader) readXStart(ctx context.Context, id string) (*Doc, error) {
	base := r.XEmbed
	if base == "" {
		base = "https://publish.x.com"
	}
	var got struct {
		URL    string `json:"url"`
		Author string `json:"author_name"`
		HTML   string `json:"html"`
	}
	link := "https://x.com/i/status/" + id
	if err := r.getJSON(ctx, base+"/oembed?"+url.Values{"url": {link}, "omit_script": {"1"}}.Encode(), &got); err != nil {
		return nil, err
	}
	doc, err := html.Parse(strings.NewReader(got.HTML))
	if err != nil {
		return nil, Unreadable{"the post could not be read"}
	}
	var text strings.Builder
	for n := range doc.Descendants() {
		if n.DataAtom != atom.P {
			continue
		}
		for t := range n.Descendants() {
			if t.Type == html.TextNode {
				text.WriteString(t.Data)
			} else if t.DataAtom == atom.Br {
				text.WriteString("\n")
			}
		}
		break
	}
	body := strings.TrimSpace(text.String())
	if body == "" {
		return nil, Unreadable{"the post could not be read"}
	}
	d := &Doc{URL: link, Site: "X", Author: got.Author, Title: got.Author + ": " + cut(oneLine(body), 90)}
	d.Body = escape(body) + "\n\n*Only the start of the post could be read. It may be longer, or have images.*"
	return d, nil
}

// post is one post's text, images and the post it quotes.
func (d *Doc) post(s *xStatus, quotes bool) string {
	var parts []string
	if s.Article != nil {
		parts = append(parts, d.article(s.Article, s.URL))
	} else if s.Text != "" {
		parts = append(parts, escape(s.Text))
	}
	for _, m := range s.Media.All {
		switch {
		case m.Type == "photo" && m.URL != "":
			parts = append(parts, d.image(Image{URL: m.URL, Alt: oneLine(m.Alt)}))
		case m.Type == "video" || m.Type == "gif":
			files := m.Formats
			if len(files) == 0 {
				files = []xFile{{URL: m.URL}}
			}
			parts = append(parts, d.image(Image{URL: m.Thumbnail, Alt: "Video", Videos: best(files), Watch: s.URL}))
		}
	}
	if q := s.Quote; quotes && q != nil && q.Author != nil {
		parts = append(parts, "**Quoting "+escape(q.by())+"** · [Original]("+target(q.URL)+")", d.post(q, false))
	}
	return strings.Join(parts, "\n\n")
}

// xArticle is a long article on X: blocks of text whose styles and links
// are given as ranges, in UTF-16 units.
type xArticle struct {
	Title   string `json:"title"`
	Cover   xMedia `json:"cover_media"`
	Content struct {
		Blocks []xBlock `json:"blocks"`
		Map    []struct {
			Key   json.Number `json:"key"`
			Value struct {
				Type string `json:"type"`
				Data struct {
					URL      string `json:"url"`
					Markdown string `json:"markdown"`
					TweetID  string `json:"tweetId"`
					Media    []struct {
						ID string `json:"mediaId"`
					} `json:"mediaItems"`
				} `json:"data"`
			} `json:"value"`
		} `json:"entityMap"`
	} `json:"content"`
	Media []xMedia `json:"media_entities"`
}

// xMedia is an article's image, or a video by its still and files.
type xMedia struct {
	ID   string `json:"media_id"`
	Info struct {
		Image string `json:"original_img_url"`
		Still struct {
			Image string `json:"original_img_url"`
		} `json:"preview_image"`
		Files []xFile `json:"variants"`
	} `json:"media_info"`
}

func (m xMedia) image(link string) (Image, bool) {
	if m.Info.Image != "" {
		return Image{URL: m.Info.Image}, true
	}
	i := Image{URL: m.Info.Still.Image, Alt: "Video", Videos: best(m.Info.Files), Watch: link}
	return i, i.URL != "" || len(i.Videos) > 0
}

// xFile is one size of a video. Articles and posts name its bitrate and kind
// differently.
type xFile struct {
	URL     string `json:"url"`
	Bitrate int    `json:"bitrate"`
	BitRate int    `json:"bit_rate"`
}

// best is a video's MP4 files, the best first. The rest are playlists.
func best(files []xFile) []string {
	files = slices.Clone(files)
	slices.SortStableFunc(files, func(a, b xFile) int { return max(b.Bitrate, b.BitRate) - max(a.Bitrate, a.BitRate) })
	var out []string
	for _, f := range files {
		if u, err := url.Parse(f.URL); err == nil && strings.HasSuffix(u.Path, ".mp4") {
			out = append(out, f.URL)
		}
	}
	return out
}

type xRange struct {
	Key    json.Number `json:"key"`
	Style  string      `json:"style"`
	Offset int         `json:"offset"`
	Length int         `json:"length"`
}

type xBlock struct {
	Type     string   `json:"type"`
	Text     string   `json:"text"`
	Styles   []xRange `json:"inlineStyleRanges"`
	Entities []xRange `json:"entityRanges"`
}

func (d *Doc) article(a *xArticle, link string) string {
	var out strings.Builder
	if i, ok := a.Cover.image(link); ok {
		out.WriteString(d.image(i))
	}
	links := map[string]string{}
	atoms := map[string]string{}
	for _, e := range a.Content.Map {
		key, data := e.Key.String(), e.Value.Data
		switch e.Value.Type {
		case "LINK":
			links[key] = data.URL
		case "MARKDOWN":
			atoms[key] = data.Markdown
		case "TWEET":
			atoms[key] = "[A post on X](https://x.com/i/status/" + url.PathEscape(data.TweetID) + ")"
		case "DIVIDER":
			atoms[key] = "---"
		case "MEDIA":
			var marks []string
			for _, item := range data.Media {
				for _, m := range a.Media {
					if i, ok := m.image(link); ok && m.ID == item.ID {
						marks = append(marks, d.image(i))
					}
				}
			}
			atoms[key] = strings.Join(marks, "\n\n")
		}
	}
	number, before := 0, ""
	for _, b := range a.Content.Blocks {
		list := b.Type == "ordered-list-item" || b.Type == "unordered-list-item"
		if list && b.Type == before {
			out.WriteString("\n")
		} else {
			out.WriteString("\n\n")
			number = 0
		}
		before = b.Type
		switch text := b.markdown(links); b.Type {
		case "atomic":
			for _, e := range b.Entities {
				out.WriteString(atoms[e.Key.String()])
			}
		case "header-one":
			out.WriteString("## " + oneLine(text))
		case "header-two", "header-three":
			out.WriteString("### " + oneLine(text))
		case "blockquote":
			out.WriteString("> " + strings.ReplaceAll(text, "\n", "\n> "))
		case "code-block":
			out.WriteString("```\n" + b.Text + "\n```")
		case "unordered-list-item":
			out.WriteString("- " + oneLine(text))
		case "ordered-list-item":
			number++
			out.WriteString(fmt.Sprintf("%d. %s", number, oneLine(text)))
		default:
			out.WriteString(text)
		}
	}
	return strings.TrimSpace(out.String())
}

// markdown is a block's text with its bold, italics and links.
func (b xBlock) markdown(links map[string]string) string {
	units := utf16.Encode([]rune(b.Text))
	type look struct {
		bold, italic bool
		link         string
	}
	looks := make([]look, len(units))
	over := func(r xRange, set func(*look)) {
		for i := max(0, r.Offset); i < min(len(units), r.Offset+r.Length); i++ {
			set(&looks[i])
		}
	}
	for _, s := range b.Styles {
		switch strings.ToLower(s.Style) {
		case "bold":
			over(s, func(l *look) { l.bold = true })
		case "italic":
			over(s, func(l *look) { l.italic = true })
		}
	}
	for _, e := range b.Entities {
		if to := links[e.Key.String()]; to != "" {
			over(e, func(l *look) { l.link = to })
		}
	}
	var out strings.Builder
	for i := 0; i < len(units); {
		j := i + 1
		for j < len(units) && looks[j] == looks[i] {
			j++
		}
		text, l := string(utf16.Decode(units[i:j])), looks[i]
		i = j
		core := strings.TrimSpace(text)
		if core == "" || l == (look{}) {
			if l == (look{}) && core != "" {
				text = escapeInline(text)
			}
			out.WriteString(text)
			continue
		}
		// Marks go right against the words, or Markdown doesn't take them.
		lead := text[:strings.Index(text, core)]
		trail := text[len(lead)+len(core):]
		s := escapeInline(core)
		if l.italic {
			s = "*" + s + "*"
		}
		if l.bold {
			s = "**" + s + "**"
		}
		if l.link != "" {
			s = "[" + s + "](" + target(l.link) + ")"
		}
		out.WriteString(lead + s + trail)
	}
	return out.String()
}

// escapeInline is escape for a piece of a line, keeping the spaces it
// starts with.
func escapeInline(s string) string {
	body := strings.TrimLeft(s, " \t")
	return s[:len(s)-len(body)] + escape(body)
}
