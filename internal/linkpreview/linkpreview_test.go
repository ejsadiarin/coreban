package linkpreview

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOnlyARedditPostsLinkIsRead(t *testing.T) {
	posts := map[string]string{
		"https://www.reddit.com/r/IAmA/comments/z1c9z/i_am_barack_obama/": "https://www.reddit.com/r/IAmA/comments/z1c9z/",
		"http://old.reddit.com/r/golang/comments/abc123?utm=x":            "https://www.reddit.com/r/golang/comments/abc123/",
		"https://www.reddit.com/u/someone/comments/abc123/x/":             "https://www.reddit.com/user/someone/comments/abc123/",
	}
	for in, want := range posts {
		if got, share, ok := RedditPost(in); !ok || share || got != want {
			t.Errorf("RedditPost(%q) = %q, %v, %v; want %q", in, got, share, ok, want)
		}
	}
	bare := map[string]string{
		"https://redd.it/abc123":             "https://www.reddit.com/r/all/comments/abc123/",
		"https://reddit.com/comments/abc123": "https://www.reddit.com/r/all/comments/abc123/",
	}
	for in, want := range bare {
		if got, share, ok := RedditPost(in); !ok || share || got != want {
			t.Errorf("RedditPost(%q) = %q, %v, %v; want %q", in, got, share, ok, want)
		}
	}
	if got, share, ok := RedditPost("https://www.reddit.com/r/golang/s/AbC123"); !ok || !share || got != "https://www.reddit.com/r/golang/s/AbC123" {
		t.Errorf("share link = %q, %v, %v", got, share, ok)
	}
	for _, in := range []string{
		"", "https://www.reddit.com/r/golang/", "https://evilreddit.com/r/x/comments/abc/",
		"https://reddit.com.evil.io/r/x/comments/abc/", "javascript:alert(1)", "https://u:p@www.reddit.com/r/x/comments/abc/",
		"https://www.reddit.com:8443/r/x/comments/abc/", "https://youtube.com/watch?v=x", "https://redd.it/",
	} {
		if got, _, ok := RedditPost(in); ok {
			t.Errorf("RedditPost(%q) took it as %q", in, got)
		}
	}
}

// reddit stands in for Reddit: its oEmbed and a share link that redirects.
func reddit(t *testing.T, oembed func(w http.ResponseWriter, r *http.Request)) *Handler {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != userAgent {
			t.Errorf("User-Agent = %q", r.Header.Get("User-Agent"))
		}
		oembed(w, r)
	}))
	t.Cleanup(srv.Close)
	return &Handler{Client: srv.Client(), OEmbed: srv.URL + "/oembed"}
}

func TestAPostReadsAsItsTitleSubredditAndAuthor(t *testing.T) {
	h := reddit(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("url"); got != "https://www.reddit.com/r/IAmA/comments/z1c9z/" {
			t.Errorf("oEmbed asked for %q", got)
		}
		w.Write([]byte(`{"author_name":"PresidentObama","title":"I am Barack Obama &amp; AMA","html":"<blockquote><a href=\"x\">ignored</a></blockquote>"}`))
	})
	p, err := h.Read(context.Background(), "https://old.reddit.com/r/IAmA/comments/z1c9z/i_am/")
	if err != nil {
		t.Fatal(err)
	}
	want := Preview{Site: "reddit", URL: "https://www.reddit.com/r/IAmA/comments/z1c9z/", Title: "I am Barack Obama & AMA", Subreddit: "IAmA", Author: "PresidentObama"}
	if p != want {
		t.Errorf("got %+v, want %+v", p, want)
	}
}

// roundTrip answers each request by f, wherever it goes.
type roundTrip func(*http.Request) *http.Response

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	resp := f(r)
	resp.Request = r
	return resp, nil
}

func answer(status int, header http.Header, body string) *http.Response {
	if header == nil {
		header = http.Header{}
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body))}
}

func TestAShortLinkReadsAsTheRealPostItsEmbedNames(t *testing.T) {
	h := reddit(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("url"); got != "https://www.reddit.com/r/all/comments/abc/" {
			t.Errorf("oEmbed asked for %q", got)
		}
		w.Write([]byte(`{"author_name":"a","html":"<blockquote class=\"reddit-embed-bq\">\n<a href=\"https://www.reddit.com/r/golang/comments/abc/go_generics/\">Go &amp; generics</a><br> by <a href=\"https://www.reddit.com/user/a/\">u/a</a></blockquote>"}`))
	})
	p, err := h.Read(context.Background(), "https://redd.it/abc")
	if err != nil {
		t.Fatal(err)
	}
	want := Preview{Site: "reddit", URL: "https://www.reddit.com/r/golang/comments/abc/", Title: "Go & generics", Subreddit: "golang", Author: "a"}
	if p != want {
		t.Errorf("got %+v, want %+v", p, want)
	}
}

func TestAShareLinkIsFollowedToItsPost(t *testing.T) {
	h := &Handler{Client: &http.Client{Transport: roundTrip(func(r *http.Request) *http.Response {
		switch r.URL.Path {
		case "/r/golang/s/AbC":
			return answer(http.StatusMovedPermanently, http.Header{"Location": {"/r/golang/comments/abc/x/?share_id=1"}}, "")
		case "/oembed":
			if got := r.URL.Query().Get("url"); got != "https://www.reddit.com/r/golang/comments/abc/" {
				t.Errorf("oEmbed asked for %q", got)
			}
			return answer(http.StatusOK, nil, `{"author_name":"a","title":"T"}`)
		}
		t.Errorf("unexpected %s", r.URL)
		return answer(http.StatusTeapot, nil, "")
	})}}
	p, err := h.Read(context.Background(), "https://www.reddit.com/r/golang/s/AbC")
	if err != nil || p.Title != "T" || p.Subreddit != "golang" {
		t.Errorf("got %+v, %v", p, err)
	}
}

func TestAShareLinkThatLeadsNowhereSaysSo(t *testing.T) {
	h := &Handler{Client: &http.Client{Transport: roundTrip(func(r *http.Request) *http.Response {
		if r.URL.Path == "/r/golang/s/gone" {
			return answer(http.StatusNotFound, nil, "")
		}
		return answer(http.StatusFound, http.Header{"Location": {"https://www.reddit.com/r/golang/"}}, "")
	})}}
	if _, err := h.Read(context.Background(), "https://www.reddit.com/r/golang/s/gone"); !errors.Is(err, errNoPost) {
		t.Errorf("gone: err = %v", err)
	}
	if _, err := h.Read(context.Background(), "https://www.reddit.com/r/golang/s/elsewhere"); !errors.Is(err, errUnreached) {
		t.Errorf("to a subreddit: err = %v", err)
	}
}

func TestAMissingPostOrADownRedditSaysSo(t *testing.T) {
	for status, want := range map[int]error{http.StatusNotFound: errNoPost, http.StatusForbidden: errUnreached, http.StatusInternalServerError: errUnreached} {
		h := reddit(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) })
		if _, err := h.Read(context.Background(), "https://www.reddit.com/r/x/comments/abc/"); !errors.Is(err, want) {
			t.Errorf("%d: err = %v, want %v", status, err, want)
		}
	}
	h := &Handler{}
	if _, err := h.Read(context.Background(), "https://example.com/r/x/comments/abc"); !errors.Is(err, errNotPost) {
		t.Errorf("non-Reddit link: err = %v", err)
	}
}
