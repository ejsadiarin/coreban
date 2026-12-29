package savelink

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
)

var (
	videoID     = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	description = regexp.MustCompile(`"shortDescription":("(?:[^"\\]|\\.)*")`)
	published   = regexp.MustCompile(`"publishDate":"([^"]+)"`)
)

// youTubeVideo is the id of the video u leads to, or "".
func youTubeVideo(u *url.URL) string {
	host := strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(u.Hostname()), "www."), "m.")
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	id := ""
	switch host {
	case "youtu.be":
		id = parts[0]
	case "youtube.com", "music.youtube.com":
		if parts[0] == "watch" {
			id = u.Query().Get("v")
		} else if len(parts) > 1 && (parts[0] == "shorts" || parts[0] == "live" || parts[0] == "embed") {
			id = parts[1]
		}
	}
	if videoID.MatchString(id) {
		return id
	}
	return ""
}

// readYouTube keeps a video's title, channel, picture and description.
// What is said in it has no public way to be read.
func (r *Reader) readYouTube(ctx context.Context, id string) (*Doc, error) {
	base := r.YouTube
	if base == "" {
		base = "https://www.youtube.com"
	}
	link := "https://www.youtube.com/watch?v=" + id
	var about struct {
		Title  string `json:"title"`
		Author string `json:"author_name"`
	}
	if err := r.getJSON(ctx, base+"/oembed?"+url.Values{"url": {link}, "format": {"json"}}.Encode(), &about); err != nil {
		return nil, err
	}
	d := &Doc{URL: link, Site: "YouTube", Title: about.Title, Author: about.Author}
	picture := "https://i.ytimg.com/vi/" + id + "/"
	d.Body = d.image(Image{URL: picture + "maxresdefault.jpg", Instead: picture + "hqdefault.jpg", Alt: about.Title})
	// The description is only on the video's own page; without it the rest
	// is still worth keeping.
	if page, _, err := r.get(ctx, base+"/watch?v="+id, "text/html", maxHTML); err == nil {
		var text string
		if m := description.FindSubmatch(page); m != nil && json.Unmarshal(m[1], &text) == nil {
			d.Body += "\n\n" + escape(text)
		}
		if m := published.FindSubmatch(page); m != nil {
			d.Published = date(string(m[1]))
		}
	}
	return d, nil
}
