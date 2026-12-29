package savelink_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/linkpreview"
	"github.com/ejsadiarin/coreban/internal/savelink"
	"github.com/ejsadiarin/coreban/internal/testharness"
)

func picture(w, h int) string {
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewGray(image.Rect(0, 0, w, h)))
	return b.String()
}

// web answers every request by its whole address; anything else is 404.
type web map[string]string

func (s web) RoundTrip(r *http.Request) (*http.Response, error) {
	body, ok := s[r.URL.Scheme+"://"+r.URL.Host+r.URL.Path]
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: r}
	if !ok {
		resp.StatusCode = http.StatusNotFound
	}
	if body == "forbidden" {
		resp.StatusCode = http.StatusForbidden
	}
	resp.ContentLength = int64(len(body))
	if strings.HasPrefix(body, "<") {
		resp.Header.Set("Content-Type", "text/html; charset=utf-8")
	}
	resp.Body = io.NopCloser(strings.NewReader(body))
	return resp, nil
}

type saved struct {
	Note struct {
		ID          string  `json:"id"`
		Text        string  `json:"text"`
		PageMadeAt  *string `json:"page_made_at"`
		Attachments []struct {
			Filename string `json:"filename"`
			URL      string `json:"url"`
			Kind     string `json:"kind"`
			Poster   string `json:"poster_url"`
			Width    int    `json:"width"`
		} `json:"attachments"`
	} `json:"note"`
	MissingImages int    `json:"missing_images"`
	MissingVideos int    `json:"missing_videos"`
	NoText        bool   `json:"no_text"`
	Error         string `json:"error"`
}

type saver struct {
	t *testing.T
	h http.Handler
}

func newSaver(t *testing.T, sites web, id testharness.Identity) saver {
	t.Helper()
	s := testharness.Server(t, id)
	s.UseAttachments(testharness.Bucket(t), 0)
	client := &http.Client{Transport: sites}
	s.SaveLink.Reader = &savelink.Reader{Client: client, Reddit: &linkpreview.Handler{Client: client}}
	return saver{t, s.Routes()}
}

func (s saver) save(want int, body map[string]any) saved {
	s.t.Helper()
	b, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	s.h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/coreban/links/save", bytes.NewReader(b)))
	if rec.Code != want {
		s.t.Fatalf("save %v: status %d, want %d: %s", body, rec.Code, want, rec.Body)
	}
	var out saved
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

func has(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(text, w) {
			t.Errorf("no %q in:\n%s", w, text)
		}
	}
}

const words = "The lamp was lit every evening at dusk, and the keeper climbed the stairs with oil and a clean cloth, whatever the weather was doing outside. "

func TestAnArticleBecomesAPageWithItsImages(t *testing.T) {
	sites := web{
		"https://blog.example.com/lamps": `<html><head><title>How lamps work</title><meta property="og:site_name" content="Lamp Blog"></head><body><nav>Home | About</nav>
			<article><h1>How lamps work</h1><p>` + strings.Repeat(words, 4) + `</p><p><a href="/big"><img src="/lamp.png" alt="A lamp"></a></p>
			<h2>Oil</h2><p>` + strings.Repeat(words, 4) + ` See <a href="/oil" title="Oil">the oil page</a>.</p><p><img src="/gone.png" alt="Lost [one]"><img src="/dot.png"></p><p>` + strings.Repeat(words, 3) + `</p></article></body></html>`,
		"https://blog.example.com/lamp.png": picture(320, 200),
		"https://blog.example.com/dot.png":  picture(1, 1),
	}
	s := newSaver(t, sites, testharness.Identity{Owner: uuid.New(), Scopes: []string{"admin"}})
	id := uuid.NewString()
	got := s.save(http.StatusCreated, map[string]any{"id": id, "url": "http://blog.example.com/lamps"})
	if got.Note.ID != id || got.Note.PageMadeAt == nil || !strings.HasPrefix(got.Note.Text, "How lamps work\n\n> ") {
		t.Errorf("page = %+v", got.Note)
	}
	if len(got.Note.Attachments) != 1 || got.Note.Attachments[0].Width != 320 || got.MissingImages != 1 {
		t.Fatalf("attachments = %+v, missing %d", got.Note.Attachments, got.MissingImages)
	}
	name := strings.ReplaceAll(got.Note.Attachments[0].Filename, " ", "%20")
	has(t, got.Note.Text, "Lamp Blog", "[Original](https://blog.example.com/lamps)", "\n\n![](attachments/"+name+")\n\n",
		"## Oil", "[the oil page](https://blog.example.com/oil)", "[Image: Lost one](https://blog.example.com/gone.png)")
	if strings.Contains(got.Note.Text, "About") || strings.Contains(got.Note.Text, "dot.png") || strings.ContainsAny(got.Note.Text, "\uE000\uE001") {
		t.Errorf("text has what it shouldn't:\n%s", got.Note.Text)
	}
	resp, err := http.Get(got.Note.Attachments[0].URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if b, _ := io.ReadAll(resp.Body); string(b) != sites["https://blog.example.com/lamp.png"] {
		t.Errorf("the stored image isn't the original: %d, %d bytes", resp.StatusCode, len(b))
	}
	// A resend is the same page, not a second one.
	if again := s.save(http.StatusOK, map[string]any{"id": id, "url": "https://blog.example.com/lamps"}); again.Note.ID != id || len(again.Note.Attachments) != 1 {
		t.Errorf("resend = %+v", again.Note)
	}
}

func TestAThreadOnXIsKeptWithItsPhotosAndQuote(t *testing.T) {
	post := func(id, author, text, more string) string {
		return fmt.Sprintf(`{"id":%q,"url":"https://x.com/ann/status/%s","text":%q,"created_at":"Tue Mar 10 20:50:14 +0000 2026","author":{"id":%q,"name":"Ann","screen_name":"ann_b"}%s}`, id, id, text, author, more)
	}
	first := post("11", "1", "# One *thing*\nabout snake_case https://a.example/x_y_z", `,"media":{"all":[{"type":"photo","url":"https://pbs.twimg.com/media/a.jpg?name=orig","altText":"A cat"}]},"quote":`+post("5", "9", "the quoted one", ""))
	s := newSaver(t, web{
		"https://api.fxtwitter.com/2/thread/11": `{"status":` + first + `,"thread":[` + first + `,` + post("12", "1", "Two", "") + `,` + post("13", "7", "a stranger", "") + `]}`,
		"https://pbs.twimg.com/media/a.jpg":     picture(100, 100),
	}, testharness.Identity{Owner: uuid.New()})
	got := s.save(http.StatusCreated, map[string]any{"url": "https://twitter.com/ann_b/status/11?s=20"})
	if len(got.Note.Attachments) != 1 || got.MissingImages != 0 {
		t.Errorf("attachments = %+v, missing %d", got.Note.Attachments, got.MissingImages)
	}
	has(t, got.Note.Text, "Ann: # One *thing* about", "· X · 10 Mar 2026 · [Original](https://x.com/ann/status/11)",
		"\\# One \\*thing\\*\nabout snake_case https://a.example/x_y_z", "![](attachments/", "**Quoting Ann", "the quoted one", "\n\n---\n\nTwo")
	if strings.Contains(got.Note.Text, "stranger") {
		t.Error("kept someone else's reply")
	}
}

func TestALongArticleOnXKeepsItsShape(t *testing.T) {
	s := newSaver(t, web{
		"https://api.fxtwitter.com/2/thread/21": `{"status":{"id":"21","url":"https://x.com/a/status/21","text":"","author":{"id":"1","name":"A","screen_name":"a"},"article":{"title":"On lamps",
			"cover_media":{"media_id":"1","media_info":{"original_img_url":"https://pbs.twimg.com/c.jpg"}},
			"media_entities":[{"media_id":"2","media_info":{"original_img_url":"https://pbs.twimg.com/d.jpg"}}],
			"content":{"entityMap":[{"key":"0","value":{"type":"LINK","data":{"url":"https://a.example/"}}},{"key":"1","value":{"type":"MEDIA","data":{"mediaItems":[{"mediaId":"2"}]}}}],
			"blocks":[{"type":"header-one","text":"Oil"},
			{"type":"unstyled","text":"😀 Bold and link","inlineStyleRanges":[{"style":"Bold","offset":3,"length":5}],"entityRanges":[{"key":0,"offset":12,"length":4}]},
			{"type":"atomic","text":" ","entityRanges":[{"key":1,"offset":0,"length":1}]},
			{"type":"ordered-list-item","text":"one"},{"type":"ordered-list-item","text":"two"},{"type":"blockquote","text":"said"}]}}}}`,
		"https://pbs.twimg.com/c.jpg": picture(100, 100), "https://pbs.twimg.com/d.jpg": picture(90, 90),
	}, testharness.Identity{Owner: uuid.New()})
	got := s.save(http.StatusCreated, map[string]any{"url": "https://x.com/i/web/status/21"})
	if len(got.Note.Attachments) != 2 {
		t.Errorf("attachments = %+v", got.Note.Attachments)
	}
	has(t, got.Note.Text, "On lamps\n\n>", "## Oil\n\n😀 **Bold** and [link](https://a.example/)\n\n![](attachments/", "1. one\n2. two\n\n> said")
}

// clip is enough of an MP4 to be told as one.
func clip(size int) string {
	head := "\x00\x00\x00\x18ftypiso5\x00\x00\x02\x00iso5iso6"
	return head + strings.Repeat("v", size-len(head))
}

func fetched(t *testing.T, address string) string {
	t.Helper()
	resp, err := http.Get(address)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

const still = "RIFF\x10\x00\x00\x00WEBPVP8 a still"

func TestAVideoInAnArticleOnXIsCopied(t *testing.T) {
	// The shape X gives: the still under preview_image, the files unsorted,
	// the best of them too large.
	s := newSaver(t, web{
		"https://api.fxtwitter.com/2/thread/31": `{"status":{"id":"31","url":"https://x.com/a/status/31","author":{"id":"1","name":"A","screen_name":"a"},"article":{"title":"On lamps","cover_media":{},
			"media_entities":[{"media_id":"2","media_info":{"__typename":"ApiVideo","preview_image":{"original_img_url":"https://pbs.twimg.com/thumb/s.jpg"},"variants":[
				{"content_type":"application/x-mpegURL","url":"https://video.twimg.com/a.m3u8"},{"bit_rate":256000,"content_type":"video/mp4","url":"https://video.twimg.com/low.mp4?tag=1"},
				{"bit_rate":2176000,"content_type":"video/mp4","url":"https://video.twimg.com/mid.mp4?tag=1"},{"bit_rate":10368000,"content_type":"video/mp4","url":"https://video.twimg.com/top.mp4?tag=1"}]}}],
			"content":{"entityMap":[{"key":"0","value":{"type":"MEDIA","data":{"mediaItems":[{"mediaId":"2"}]}}}],
			"blocks":[{"type":"unstyled","text":"before"},{"type":"atomic","text":" ","entityRanges":[{"key":0,"offset":0,"length":1}]},{"type":"unstyled","text":"after"}]}}}}`,
		"https://pbs.twimg.com/thumb/s.jpg": still,
		"https://video.twimg.com/low.mp4":   clip(100),
		"https://video.twimg.com/mid.mp4":   clip(5000),
		"https://video.twimg.com/top.mp4":   clip(61 << 20),
	}, testharness.Identity{Owner: uuid.New(), Scopes: []string{"admin"}})
	got := s.save(http.StatusCreated, map[string]any{"url": "https://x.com/a/status/31"})
	if len(got.Note.Attachments) != 1 || got.Note.Attachments[0].Kind != "video" || got.MissingVideos != 0 {
		t.Fatalf("attachments = %+v, missing %d", got.Note.Attachments, got.MissingVideos)
	}
	v := got.Note.Attachments[0]
	if fetched(t, v.URL) != clip(5000) || fetched(t, v.Poster) != still {
		t.Error("the stored video or its poster isn't the original")
	}
	has(t, got.Note.Text, "before\n\n![](attachments/"+strings.ReplaceAll(v.Filename, " ", "%20")+")\n\nafter")
	if strings.Contains(got.Note.Text, "Watch the video") {
		t.Error("a copied video still has a link")
	}
}

func TestAVideoThatCantBeCopiedKeepsItsStillAndLink(t *testing.T) {
	s := newSaver(t, web{
		"https://api.fxtwitter.com/2/thread/32": `{"status":{"id":"32","url":"https://x.com/a/status/32","text":"Look","author":{"id":"1","name":"A","screen_name":"a"},"media":{"all":[
			{"type":"video","url":"https://video.twimg.com/gone.mp4","thumbnail_url":"https://pbs.twimg.com/thumb/s.jpg","formats":[{"url":"https://video.twimg.com/gone.mp4","bitrate":1}]},
			{"type":"gif","url":"https://video.twimg.com/tweet_video/g.mp4","thumbnail_url":"https://pbs.twimg.com/thumb/g.jpg"}]}}}`,
		"https://pbs.twimg.com/thumb/s.jpg":         picture(100, 100),
		"https://video.twimg.com/tweet_video/g.mp4": clip(300),
	}, testharness.Identity{Owner: uuid.New()})
	got := s.save(http.StatusCreated, map[string]any{"url": "https://x.com/a/status/32"})
	if len(got.Note.Attachments) != 2 || got.Note.Attachments[0].Kind != "image" || got.Note.Attachments[1].Kind != "video" || got.MissingVideos != 1 || got.MissingImages != 0 {
		t.Fatalf("attachments = %+v, missing %d videos, %d images", got.Note.Attachments, got.MissingVideos, got.MissingImages)
	}
	if n := strings.Count(got.Note.Text, "[Watch the video on X](https://x.com/a/status/32)"); n != 1 {
		t.Errorf("%d links to watch in:\n%s", n, got.Note.Text)
	}
}

// sleepy answers nothing the first time it is asked, like FxTwitter with a
// post it hasn't seen.
type sleepy struct {
	web
	asked int
}

func (s *sleepy) RoundTrip(r *http.Request) (*http.Response, error) {
	if s.asked++; s.asked == 1 {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	return s.web.RoundTrip(r)
}

func TestASlowPostIsAskedForAgain(t *testing.T) {
	sites := &sleepy{web: web{"https://api.fxtwitter.com/2/thread/41": `{"status":{"id":"41","url":"https://x.com/a/status/41","text":"All of it","author":{"id":"1","name":"A","screen_name":"a"}}}`}}
	srv := testharness.Server(t, testharness.Identity{Owner: uuid.New()})
	srv.SaveLink.Reader = &savelink.Reader{Client: &http.Client{Transport: sites}, Patience: 50 * time.Millisecond}
	got := saver{t, srv.Routes()}.save(http.StatusCreated, map[string]any{"url": "https://x.com/a/status/41"})
	if !strings.HasSuffix(got.Note.Text, "\n\nAll of it") {
		t.Errorf("text = %s", got.Note.Text)
	}
}

func TestXsOwnEmbedStandsInWhenFxTwitterIsDown(t *testing.T) {
	s := newSaver(t, web{
		"https://publish.x.com/oembed": `{"author_name":"jack","html":"<blockquote><p>just setting up<br>my twttr &amp; more</p>&mdash; jack</blockquote>"}`,
	}, testharness.Identity{Owner: uuid.New()})
	got := s.save(http.StatusCreated, map[string]any{"url": "https://x.com/jack/status/20"})
	has(t, got.Note.Text, "jack: just setting up my twttr & more", "just setting up\nmy twttr & more", "Only the start")
}

func TestAYouTubeVideoKeepsItsDescriptionAndPicture(t *testing.T) {
	s := newSaver(t, web{
		"https://www.youtube.com/oembed":                   `{"title":"Lamps","author_name":"Ann"}`,
		"https://www.youtube.com/watch":                    `<html><script>var x={"shortDescription":"Line \"one\"\nLine two","publishDate":"2026-03-10T01:00:00-07:00"}</script>`,
		"https://i.ytimg.com/vi/aaaaaaaaaaa/hqdefault.jpg": picture(480, 360),
	}, testharness.Identity{Owner: uuid.New()})
	got := s.save(http.StatusCreated, map[string]any{"url": "https://youtu.be/aaaaaaaaaaa?si=x"})
	if len(got.Note.Attachments) != 1 {
		t.Errorf("attachments = %+v", got.Note.Attachments)
	}
	has(t, got.Note.Text, "Lamps\n\n> Ann · YouTube · 10 Mar 2026", "Line \"one\"\nLine two")
}

func TestARedditPostKeepsItsTitleAndThePastedText(t *testing.T) {
	s := newSaver(t, web{
		"https://www.reddit.com/oembed": `{"author_name":"gopher","title":"Generics","html":"<a href=\"https://www.reddit.com/r/golang/comments/abc/generics/\">Generics</a>"}`,
	}, testharness.Identity{Owner: uuid.New()})
	link := "https://www.reddit.com/r/golang/comments/abc/generics/"
	got := s.save(http.StatusCreated, map[string]any{"url": link})
	if !got.NoText {
		t.Error("a page with only the title didn't say so")
	}
	has(t, got.Note.Text, "Generics\n\n> u/gopher · r/golang · [Original]")
	got = s.save(http.StatusCreated, map[string]any{"url": link, "text": " All of **it** \n"})
	if got.NoText || !strings.HasSuffix(got.Note.Text, "\n\nAll of **it**") {
		t.Errorf("pasted: %v\n%s", got.NoText, got.Note.Text)
	}
}

func TestALinkThatCantBeReadSaysWhy(t *testing.T) {
	s := newSaver(t, web{
		"https://a.example/no":    "forbidden",
		"https://a.example/empty": "<html><body><div id=app></div></body></html>",
	}, testharness.Identity{Owner: uuid.New()})
	for link, why := range map[string]string{
		"https://a.example/no": "doesn't let Core", "https://a.example/empty": "no article", "https://a.example/gone": "nothing at that link",
	} {
		if got := s.save(http.StatusUnprocessableEntity, map[string]any{"url": link}); !strings.Contains(got.Error, why) {
			t.Errorf("%s: %q", link, got.Error)
		}
	}
	for _, link := range []string{"", "lamps", "file:///etc/passwd", "https://u:p@a.example/", "http://localhost/", "http://a.example:8080/"} {
		s.save(http.StatusBadRequest, map[string]any{"url": link})
	}
	// The owner's paste saves it all the same.
	got := s.save(http.StatusCreated, map[string]any{"url": "https://a.example/no", "text": "My title\n\nThe rest"})
	has(t, got.Note.Text, "My title\n\n> a.example · [Original](https://a.example/no)\n\nThe rest")
}

func TestOnlyPublicAddressesAndRealAccountsSave(t *testing.T) {
	srv := testharness.Server(t, testharness.Identity{Owner: uuid.New()})
	s := saver{t, srv.Routes()}
	if got := s.save(http.StatusUnprocessableEntity, map[string]any{"url": "https://127.0.0.1/secret"}); !strings.Contains(got.Error, "private network") {
		t.Errorf("loopback: %q", got.Error)
	}
	guest := newSaver(t, web{}, testharness.Identity{Owner: uuid.New(), Scopes: []string{"guest"}})
	guest.save(http.StatusForbidden, map[string]any{"url": "https://a.example/"})
}
