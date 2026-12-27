// Package attachment keeps the images, videos and files posted with plain notes
// (ADR-0004). Their bytes live in an S3-compatible bucket; coreban keeps a
// row per attachment, signs the links phones upload and read them through,
// and holds each owner under a quota.
package attachment

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
)

// Kinds of attachment, and what each may be. Images arrive already
// re-encoded to WebP on the phone, or as an animated GIF kept as it is;
// videos as they were recorded; files (documents, spreadsheets, archives)
// as they were picked, under the name they were picked as.
const (
	KindImage = "image"
	KindVideo = "video"
	KindFile  = "file"
)

var contentTypes = map[string][]string{
	KindImage: {"image/webp", "image/gif"},
	KindVideo: {"video/mp4", "video/webm", "video/quicktime"},
	KindFile:  fileTypes,
}

// vaultImages are the images a page in the page vault may embed beyond
// those the web uploads: as they were saved there (coreban#60).
var vaultImages = []string{"image/png", "image/jpeg"}

// fileTypes are the files a note takes beyond images and videos. Nothing
// a browser would run (HTML, SVG, scripts) is among them.
var fileTypes = []string{
	"application/pdf",
	"application/msword",
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	"application/vnd.ms-excel",
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	"application/vnd.ms-powerpoint",
	"application/vnd.openxmlformats-officedocument.presentationml.presentation",
	"application/vnd.oasis.opendocument.text",
	"application/vnd.oasis.opendocument.spreadsheet",
	"application/vnd.oasis.opendocument.presentation",
	"application/rtf",
	"text/plain",
	"text/csv",
	"text/markdown",
	"application/zip",
}

// Size limits, in bytes, and how many attachments one note holds.
const (
	MaxImageBytes = 5 << 20
	MaxVideoBytes = 25 << 20
	MaxFileBytes  = 25 << 20
	// MaxAdminBytes is an admin's limit for any of the three
	// (coregateway#258).
	MaxAdminBytes  = 100 << 20
	MaxNameLength  = 255
	MaxPosterBytes = 1 << 20
	// MaxPerNote holds for every note posted; an admin's page may take
	// more afterwards, as many as it needs (coreban#60).
	MaxPerNote = 10
)

// ErrNoBucket is returned when attachments are used on a server with no
// bucket configured.
var ErrNoBucket = errors.New("attachments aren't set up on this server")

// DefaultQuota is how much one owner may store unless ATTACHMENT_QUOTA
// says otherwise. Admins have none.
const DefaultQuota = 5 << 30

// PosterContentType is a video's poster frame, taken by the phone.
const PosterContentType = "image/webp"

// Request describes a file the web is about to upload.
type Request struct {
	Kind        string `json:"kind"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	Width       *int32 `json:"width"`
	Height      *int32 `json:"height"`
	// Name is what a file was picked as; only a file has one.
	Name *string `json:"name"`
	// Poster is a video's poster frame, uploaded beside it.
	Poster *struct {
		Size int64 `json:"size"`
	} `json:"poster"`
}

// Refusal is a file the Feed doesn't take, and why.
type Refusal struct {
	// TooLarge separates a file over its size limit from one that is
	// not allowed at all.
	TooLarge bool
	Reason   string
}

func (r *Refusal) Error() string { return r.Reason }

// Check refuses a request for a file the Feed doesn't take, by an admin's
// size limit or everyone else's. An image or
// video may be named too, as a page names what it embeds (coreban#64), by
// a name ending in its type's extension, so the vault writes a file it
// reads back as the same kind.
func (r Request) Check(admin bool) *Refusal {
	if r.Kind != KindFile && r.Name != nil && !nameFits(*r.Name, r.ContentType) {
		return &Refusal{Reason: fmt.Sprintf("an image or video's name must end in .%s", extensions[r.ContentType])}
	}
	return r.check(contentTypes[r.Kind], admin)
}

// nameFits reports whether a media name ends in its content type's
// extension (.jpg or .jpeg for a JPEG).
func nameFits(name, contentType string) bool {
	ext := strings.ToLower(path.Ext(name))
	want := extensions[contentType]
	return want != "" && (ext == "."+want || (want == "jpg" && ext == ".jpeg"))
}

// CheckKept is Check for a file Core keeps without the web uploading it:
// one from the page vault, or one an import brings back (coreban#60). An
// image may be a PNG or JPEG too, as saved in the vault, and an image or
// video may keep the name it had there.
func (r Request) CheckKept(admin bool) *Refusal {
	allowed := contentTypes[r.Kind]
	if r.Kind == KindImage {
		allowed = append(slices.Clone(allowed), vaultImages...)
	}
	return r.check(allowed, admin)
}

// maxBytes is the largest file of kind the caller may attach.
func maxBytes(kind string, admin bool) int64 {
	switch {
	case admin:
		return MaxAdminBytes
	case kind == KindImage:
		return MaxImageBytes
	case kind == KindVideo:
		return MaxVideoBytes
	}
	return MaxFileBytes
}

func (r Request) check(allowed []string, admin bool) *Refusal {
	limit := maxBytes(r.Kind, admin)
	switch {
	case allowed == nil:
		return &Refusal{Reason: `kind must be "image", "video" or "file"`}
	case !slices.Contains(allowed, r.ContentType):
		return &Refusal{Reason: fmt.Sprintf("a %s must be one of %s", r.Kind, strings.Join(allowed, ", "))}
	case r.Size <= 0:
		return &Refusal{Reason: "size must be the file's size in bytes"}
	case r.Width != nil && *r.Width <= 0, r.Height != nil && *r.Height <= 0:
		return &Refusal{Reason: "width and height must be positive"}
	case r.Size > limit:
		article := "a"
		if r.Kind == KindImage {
			article = "an"
		}
		return &Refusal{TooLarge: true, Reason: fmt.Sprintf("%s %s may be at most %d MB", article, r.Kind, limit>>20)}
	case r.Kind == KindFile && (r.Width != nil || r.Height != nil):
		return &Refusal{Reason: "only an image or video has a width and height"}
	case r.Kind == KindFile && r.Name == nil:
		return &Refusal{Reason: "a file must have a name"}
	}
	if r.Name != nil {
		if reason := checkName(*r.Name); reason != "" {
			return &Refusal{Reason: reason}
		}
	}
	if r.Poster != nil {
		switch {
		case r.Kind != KindVideo:
			return &Refusal{Reason: "only a video has a poster"}
		case r.Poster.Size <= 0:
			return &Refusal{Reason: "poster size must be its size in bytes"}
		case r.Poster.Size > MaxPosterBytes:
			return &Refusal{TooLarge: true, Reason: "a poster may be at most 1 MB"}
		}
	}
	return nil
}

// checkName refuses a file name that couldn't be saved as one: blank,
// over 255 characters, holding a path or control characters, or not
// valid UTF-8.
func checkName(name string) string {
	switch {
	case strings.TrimSpace(name) == "":
		return "a file's name can't be blank"
	case !utf8.ValidString(name):
		return "a file's name must be valid UTF-8"
	case utf8.RuneCountInString(name) > MaxNameLength:
		return "a file's name may be at most 255 characters"
	case strings.ContainsAny(name, `/\`), strings.IndexFunc(name, unicode.IsControl) >= 0:
		return "a file's name can't hold slashes or control characters"
	}
	return ""
}

// Bytes is what the request counts toward the quota.
func (r Request) Bytes() int64 {
	n := r.Size
	if r.Poster != nil {
		n += r.Poster.Size
	}
	return n
}

// QuotaError is a reservation that would take the owner over their quota.
type QuotaError struct {
	Used, Quota int64
}

func (e *QuotaError) Error() string {
	return fmt.Sprintf("storage quota reached: %s of %s used (%d of %d bytes)",
		human(e.Used), human(e.Quota), e.Used, e.Quota)
}

func human(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	default:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
}

// View is an attachment as a note shows it. The links are signed afresh
// for each read and absent on an admin's targeted read of another owner.
// Filename is what the web saves it as on Download: it fetches URL itself,
// which works the same on every S3-compatible store. A file keeps the
// name it was picked as; an image or video is named by the Feed.
type View struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	Width       *int32 `json:"width,omitempty"`
	Height      *int32 `json:"height,omitempty"`
	Filename    string `json:"filename"`
	URL         string `json:"url,omitempty"`
	PosterURL   string `json:"poster_url,omitempty"`
}

var extensions = map[string]string{
	"image/webp": "webp", "image/gif": "gif", "image/png": "png", "image/jpeg": "jpg",
	"video/mp4": "mp4", "video/webm": "webm", "video/quicktime": "mov",
}

// Render shows rows as their notes do, signing links on b when links is
// set (and b is configured).
func Render(ctx context.Context, b *Bucket, rows []dbgen.Attachment, links bool) ([]View, error) {
	out := make([]View, len(rows))
	for i, a := range rows {
		v := View{
			ID: a.ID.String(), Kind: a.Kind, ContentType: a.ContentType, Size: a.SizeBytes,
			Filename: fmt.Sprintf("coreban-%s-%s.%s",
				a.CreatedAt.Time.UTC().Format("20060102"), a.ID.String()[:8], extensions[a.ContentType]),
		}
		if a.Name.Valid {
			v.Filename = a.Name.String
		}
		if a.Width.Valid {
			v.Width = &a.Width.Int32
		}
		if a.Height.Valid {
			v.Height = &a.Height.Int32
		}
		if links && b != nil {
			var err error
			if v.URL, err = b.ReadLink(ctx, Key(a.OwnerID, a.ID)); err != nil {
				return nil, err
			}
			if a.PosterBytes.Valid {
				if v.PosterURL, err = b.ReadLink(ctx, PosterKey(a.OwnerID, a.ID)); err != nil {
					return nil, err
				}
			}
		}
		out[i] = v
	}
	return out, nil
}
