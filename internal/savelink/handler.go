package savelink

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // DecodeConfig reads an image's size
	_ "image/jpeg"
	_ "image/png"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"

	"github.com/ejsadiarin/coreban/internal/attachment"
	"github.com/ejsadiarin/coreban/internal/auth"
	"github.com/ejsadiarin/coreban/internal/helper"
	"github.com/ejsadiarin/coreban/internal/note"
	"github.com/ejsadiarin/coreban/internal/offline"
	"github.com/ejsadiarin/coreban/internal/vault"
)

// Limits on a save. The gateway gives an answer 30 seconds, so the text and
// images get most of it and storing the page the rest.
const (
	readTime   = 12 * time.Second
	imagesTime = 20 * time.Second
	saveTime   = 27 * time.Second
	// maxImage is the largest image kept: a few are held in memory at once.
	maxImage = 10 << 20
	// maxImages is the most images an admin's page is given. Everyone
	// else's notes hold attachment.MaxPerNote.
	maxImages = 40
	atOnce    = 3
	// leastSide is the narrowest a picture is, in pixels: less is a
	// tracking dot or an icon.
	leastSide = 40
	maxBody   = 1 << 20
)

// Handler saves links as pages.
type Handler struct {
	Reader      *Reader
	Notes       *note.Store
	Attachments *attachment.Store
	// Bucket is nil when none is configured: pages then keep links to
	// their images.
	Bucket *attachment.Bucket
	Quota  int64
	Now    func() time.Time

	// saving holds how many saves run at once, since each holds a page and
	// images in memory.
	saving chan struct{}
}

// NewHandler returns a Handler that reads the real sites.
func NewHandler(notes *note.Store, files *attachment.Store) *Handler {
	return &Handler{Reader: &Reader{}, Notes: notes, Attachments: files, Now: time.Now, saving: make(chan struct{}, 2)}
}

// Mount registers the route on r.
func (h *Handler) Mount(r chi.Router) { r.Post("/save", h.save) }

type saveRequest struct {
	// ID is the page's id the web picked, so a resend saves it once;
	// optional.
	ID  *string `json:"id"`
	URL string  `json:"url"`
	// Text is the post's text pasted by the owner, for a site that doesn't
	// let Core read it.
	Text string `json:"text"`
}

// Saved is the page made, and what it lacks.
type Saved struct {
	Note note.Note `json:"note"`
	// MissingImages is how many images couldn't be kept: the page links
	// them where they were.
	MissingImages int `json:"missing_images"`
	// NoText says the page holds only the title and link.
	NoText bool `json:"no_text"`
}

func (h *Handler) save(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	if auth.HasScope(r.Context(), "guest") {
		helper.RespondErrorJSON(w, http.StatusForbidden, "demo accounts can't save links")
		return
	}
	var req saveRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "invalid request body")
		return
	}
	id, given, err := offline.ParseID(req.ID)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	link, err := Clean(req.URL)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	if given {
		if n, err := h.Notes.Get(r.Context(), owner, id); err == nil {
			helper.RespondJSON(w, http.StatusOK, Saved{Note: n})
			return
		} else if !errors.Is(err, note.ErrNotFound) {
			helper.RespondServerError(w, err, "failed to save the link")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), saveTime)
	defer cancel()
	select {
	case h.saving <- struct{}{}:
		defer func() { <-h.saving }()
	case <-ctx.Done():
		helper.RespondErrorJSON(w, http.StatusServiceUnavailable, "other links are being saved; try again in a moment")
		return
	}
	out, err := h.Save(ctx, owner, id, link, req.Text, auth.HasScope(r.Context(), "admin"))
	var unreadable Unreadable
	switch {
	case errors.As(err, &unreadable):
		helper.RespondErrorJSON(w, http.StatusUnprocessableEntity, unreadable.Why)
	case errors.Is(err, offline.ErrIDTaken):
		helper.RespondErrorJSON(w, http.StatusConflict, err.Error())
	case err != nil:
		helper.RespondServerError(w, err, "failed to save the link")
	default:
		helper.RespondJSON(w, http.StatusCreated, out)
	}
}

// Save makes the page of link, from pasted when the owner gave its text.
func (h *Handler) Save(ctx context.Context, owner, id uuid.UUID, link *url.URL, pasted string, admin bool) (Saved, error) {
	started := time.Now()
	reading, cancel := context.WithTimeout(ctx, readTime)
	doc, err := h.Reader.Read(reading, link)
	cancel()
	pasted = strings.TrimSpace(pasted)
	if pasted != "" {
		if err != nil {
			first, rest, _ := strings.Cut(pasted, "\n")
			doc = &Doc{URL: link.String(), Site: strings.TrimPrefix(link.Hostname(), "www."), Title: first}
			if pasted = strings.TrimSpace(rest); utf8.RuneCountInString(oneLine(first)) > maxTitle {
				// The first line was a paragraph, not a title.
				pasted = strings.TrimSpace(first + "\n" + rest)
			}
		}
		doc.Body, doc.Images = pasted, nil
	} else if err != nil {
		return Saved{}, err
	}

	var files []file
	if len(doc.Images) > 0 && h.Bucket != nil {
		fetching, cancel := context.WithDeadline(ctx, started.Add(imagesTime))
		files = h.keep(fetching, ctx, owner, doc, admin)
		cancel()
	}
	text, missing := fill(doc, files)
	text, err = note.CleanPageText(shorten(text, note.MaxPageLength))
	if err != nil {
		return Saved{}, err
	}
	n, err := h.Notes.PostPage(ctx, owner, id, text)
	if err != nil {
		return Saved{}, err
	}
	var uploads []uuid.UUID
	for _, f := range files {
		if f.id != uuid.Nil {
			uploads = append(uploads, f.id)
		}
	}
	if len(uploads) > 0 {
		if n, err = h.Notes.AddAttachments(ctx, owner, id, uploads); err != nil {
			// A page whose images lead nowhere is worse than none: the
			// owner tries again, and the cleaner sweeps the uploads.
			gone, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if e := h.Notes.Delete(gone, owner, id); e != nil {
				slog.Error("savelink: page left without its images", "note", id, "error", e)
			}
			return Saved{}, err
		}
	}
	return Saved{Note: n, MissingImages: missing, NoText: doc.Body == ""}, nil
}

// file is what became of one image: its attachment, or neither id nor
// dropped when it couldn't be kept.
type file struct {
	id   uuid.UUID
	name string
	// dropped is an image too small to be one.
	dropped bool
}

var extensions = map[string]string{"image/jpeg": "jpg", "image/png": "png", "image/gif": "gif", "image/webp": "webp"}

// keep downloads doc's images, within fetching's time, and stores each as
// an upload of the owner's.
func (h *Handler) keep(fetching, ctx context.Context, owner uuid.UUID, doc *Doc, admin bool) []file {
	files := make([]file, len(doc.Images))
	most, quota := attachment.MaxPerNote, h.Quota
	if admin {
		most, quota = maxImages, 0
	}
	stem := vault.FileName(cut(oneLine(doc.Title), 60)) + " " + h.Now().UTC().Format("20060102-150405")
	var g errgroup.Group
	g.SetLimit(atOnce)
	for i, img := range doc.Images {
		if i >= most {
			break
		}
		g.Go(func() error {
			b, err := h.Reader.image(fetching, img)
			if err != nil {
				return nil // counted as missing
			}
			kind := http.DetectContentType(b)
			ext, ok := extensions[kind]
			if !ok {
				return nil
			}
			name := stem + "-" + strconv.Itoa(i+1) + "." + ext
			req := attachment.Request{Kind: attachment.KindImage, ContentType: kind, Size: int64(len(b)), Name: &name}
			if c, _, err := image.DecodeConfig(bytes.NewReader(b)); err == nil && c.Width > 0 && c.Height > 0 {
				if c.Width < leastSide || c.Height < leastSide {
					files[i].dropped = true
					return nil
				}
				wd, ht := int32(c.Width), int32(c.Height)
				req.Width, req.Height = &wd, &ht
			}
			if req.CheckKept(admin) != nil {
				return nil
			}
			id := uuid.New()
			if _, _, err := h.Attachments.Reserve(ctx, owner, id, req, quota); err != nil {
				slog.Warn("savelink: an image had no room", "error", err)
				return nil
			}
			if err := h.Bucket.Put(ctx, attachment.Key(owner, id), kind, bytes.NewReader(b), int64(len(b))); err != nil {
				slog.Warn("savelink: an image wasn't stored", "error", err)
				return nil
			}
			files[i] = file{id: id, name: name}
			return nil
		})
	}
	_ = g.Wait()
	return files
}

func (r *Reader) image(ctx context.Context, i Image) ([]byte, error) {
	b, _, err := r.get(ctx, i.URL, "image/webp,image/png,image/jpeg,image/gif", maxImage)
	if err != nil && i.Instead != "" {
		b, _, err = r.get(ctx, i.Instead, "image/webp,image/png,image/jpeg,image/gif", maxImage)
	}
	return b, err
}

var (
	marks = regexp.MustCompile("\uE000([0-9]+)\uE001")
	gaps  = regexp.MustCompile(`\n[ \t]*\n(?:[ \t]*\n)+`)
)

// fill puts each image where its mark is, on a line of its own: the
// attachment, or a link to the original. It says how many are links.
func fill(doc *Doc, files []file) (string, int) {
	missing := map[int]bool{}
	lines := strings.Split(doc.Text(), "\n")
	for n, line := range lines {
		// A row of a table has to stay one line.
		row := strings.HasPrefix(strings.TrimSpace(line), "|")
		lines[n] = marks.ReplaceAllStringFunc(line, func(m string) string {
			i, err := strconv.Atoi(marks.FindStringSubmatch(m)[1])
			if err != nil || i >= len(doc.Images) {
				return ""
			}
			var f file
			if i < len(files) {
				f = files[i]
			}
			out := ""
			switch {
			case f.dropped:
				return ""
			case f.name != "":
				out = "![](attachments/" + target(url.PathEscape(f.name)) + ")"
			default:
				missing[i] = true
				out = "[" + imageWords(doc.Images[i].Alt) + "](" + target(doc.Images[i].URL) + ")"
			}
			if row {
				return out
			}
			return "\n\n" + out + "\n\n"
		})
	}
	return gaps.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"), len(missing)
}

func imageWords(alt string) string {
	if alt == "" {
		return "Image"
	}
	return "Image: " + strings.NewReplacer("[", "", "]", "").Replace(cut(alt, 120))
}

// shorten cuts a page too long to keep at a paragraph, and says so.
func shorten(text string, max int) string {
	if utf8.RuneCountInString(text) <= max {
		return text
	}
	const says = "\n\n*Cut short: the rest is too long for one page. The original has all of it.*"
	head := string([]rune(text)[:max-utf8.RuneCountInString(says)])
	if i := strings.LastIndex(head, "\n\n"); i > len(head)/2 {
		head = head[:i]
	}
	return fmt.Sprint(strings.TrimSpace(head), says)
}
