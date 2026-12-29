package savelink

import (
	"bytes"
	"context"
	"mime"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	readability "codeberg.org/readeck/go-readability/v2"
	"github.com/JohannesKaufmann/html-to-markdown/v2/converter"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/base"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/commonmark"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/strikethrough"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/table"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/html/charset"
)

// leastText is how much text, in characters, a page must give to be taken
// as an article: less is a login wall or a page drawn by its scripts.
const leastText = 200

// readArticle keeps the article of a web page: what a browser's reader
// view shows.
func (r *Reader) readArticle(ctx context.Context, u *url.URL) (*Doc, error) {
	b, resp, err := r.get(ctx, u.String(), "text/html,application/xhtml+xml", maxHTML)
	if err != nil {
		return nil, err
	}
	kind := resp.Header.Get("Content-Type")
	if t, _, _ := mime.ParseMediaType(kind); t != "" && t != "text/html" && t != "application/xhtml+xml" {
		return nil, Unreadable{"the link is a file, not a page"}
	}
	in, err := charset.NewReader(bytes.NewReader(b), kind)
	if err != nil {
		return nil, Unreadable{"the page's text can't be read"}
	}
	at := resp.Request.URL
	a, err := readability.FromReader(in, at)
	if err != nil || a.Node == nil {
		return nil, Unreadable{"no article was found on that page"}
	}
	var plain bytes.Buffer
	if err := a.RenderText(&plain); err != nil || utf8.RuneCountInString(oneLine(plain.String())) < leastText {
		return nil, Unreadable{"no article was found on that page"}
	}
	d := &Doc{URL: at.String(), Title: a.Title(), Author: a.Byline(), Site: a.SiteName()}
	if d.Site == "" {
		d.Site = strings.TrimPrefix(at.Hostname(), "www.")
	}
	if t, err := a.PublishedTime(); err == nil {
		d.Published = t
	}
	d.markImages(a.Node, at)
	md, err := converter.NewConverter(converter.WithPlugins(
		base.NewBasePlugin(), commonmark.NewCommonmarkPlugin(), table.NewTablePlugin(), strikethrough.NewStrikethroughPlugin(),
	)).ConvertNode(a.Node, converter.WithDomain(at.Scheme+"://"+at.Host), converter.WithContext(ctx))
	if err != nil {
		return nil, Unreadable{"the article could not be read"}
	}
	d.Body = string(md)
	// The picture an article opens with is often left out of its text.
	if lead := a.ImageURL(); len(d.Images) == 0 && lead != "" {
		if i, err := at.Parse(lead); err == nil && web(i) {
			d.Body = d.image(Image{URL: i.String()}) + "\n\n" + d.Body
		}
	}
	return d, nil
}

func web(u *url.URL) bool { return (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" }

// markImages puts a mark in place of every image under n, and drops links'
// tooltips. A link that
// holds only an image goes with it: the page keeps the image itself.
func (d *Doc) markImages(n *html.Node, at *url.URL) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		img := c
		if c.Type == html.ElementNode && c.DataAtom == atom.A {
			// A tooltip would show as text in the page's editor.
			c.Attr = slices.DeleteFunc(c.Attr, func(a html.Attribute) bool { return a.Key == "title" })
			img = onlyImage(c)
		}
		if img == nil || img.DataAtom != atom.Img {
			d.markImages(c, at)
			c = next
			continue
		}
		var src, alt string
		for _, a := range img.Attr {
			switch a.Key {
			case "src":
				src = a.Val
			case "alt":
				alt = oneLine(a.Val)
			}
		}
		text := ""
		if u, err := at.Parse(strings.TrimSpace(src)); src != "" && err == nil && web(u) {
			u.Scheme = "https"
			text = d.image(Image{URL: u.String(), Alt: alt})
		}
		n.InsertBefore(&html.Node{Type: html.TextNode, Data: text}, c)
		n.RemoveChild(c)
		c = next
	}
}

// onlyImage is the one image a holds, or nil when it holds anything else.
func onlyImage(a *html.Node) *html.Node {
	var found *html.Node
	for n := range a.Descendants() {
		switch {
		case n.Type == html.TextNode && strings.TrimSpace(n.Data) != "":
			return nil
		case n.DataAtom == atom.Img:
			if found != nil {
				return nil
			}
			found = n
		}
	}
	return found
}

func date(s string) time.Time {
	for _, layout := range []string{time.RFC3339, time.RubyDate, time.DateOnly} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}
