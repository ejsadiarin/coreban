package export

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// badRequest is a multipart import that isn't shaped as one: a 400.
type badRequest struct{ msg string }

func (b badRequest) Error() string { return b.msg }

// mediaName is a file field's name: "media/<attachment id>", with
// ".poster" for a video's poster.
var mediaName = regexp.MustCompile(`^media/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})(\.poster)?$`)

// readMultipart reads a multipart import: the "part" field first, then
// its files, each written to a temporary directory as it arrives so none
// is held in memory. The caller removes the files.
func readMultipart(w http.ResponseWriter, r *http.Request) ([]byte, *spooled, error) {
	r.Body = http.MaxBytesReader(w, r.Body, MaxMediaImportBytes)
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, nil, badRequest{"invalid multipart body"}
	}
	first, err := mr.NextPart()
	if err != nil || first.FormName() != "part" {
		return nil, nil, badRequest{`a multipart import starts with its "part" field`}
	}
	raw, err := io.ReadAll(io.LimitReader(first, MaxImportBytes+1))
	if err != nil {
		return nil, nil, err
	}
	if len(raw) > MaxImportBytes {
		return nil, nil, badRequest{"the part is larger than 25 MB"}
	}
	dir, err := os.MkdirTemp("", "coreban-import-")
	if err != nil {
		return nil, nil, err
	}
	files := &spooled{dir: dir, sizes: map[string]int64{}}
	for {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return raw, files, nil
		}
		if err != nil {
			return nil, files, err
		}
		m := mediaName.FindStringSubmatch(p.FormName())
		if m == nil {
			return nil, files, badRequest{fmt.Sprintf("unexpected field %q: files are media/<attachment id>[.poster]", p.FormName())}
		}
		name := m[1] + m[2]
		if _, dup := files.sizes[name]; dup {
			return nil, files, badRequest{fmt.Sprintf("%s appears more than once", p.FormName())}
		}
		f, err := os.Create(files.path(name))
		if err != nil {
			return nil, files, err
		}
		n, err := io.Copy(f, p)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return nil, files, err
		}
		files.sizes[name] = n
	}
}

// spooled is an import's files in a temporary directory.
type spooled struct {
	dir   string
	sizes map[string]int64
}

var _ Media = (*spooled)(nil)

func (s *spooled) path(name string) string {
	return filepath.Join(s.dir, strings.ReplaceAll(name, "/", "_"))
}

func (s *spooled) Size(name string) (int64, bool) {
	n, ok := s.sizes[name]
	return n, ok
}

func (s *spooled) Open(name string) (io.ReadCloser, error) {
	if _, ok := s.sizes[name]; !ok {
		return nil, os.ErrNotExist
	}
	return os.Open(s.path(name))
}

func (s *spooled) remove() { _ = os.RemoveAll(s.dir) }
