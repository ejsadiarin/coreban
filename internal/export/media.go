package export

import (
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"regexp"
)

// badRequest is a multipart import that isn't shaped as one: a 400.
type badRequest struct{ msg string }

func (b badRequest) Error() string { return b.msg }

// mediaName is a file field's name: "media/<attachment id>", with
// ".poster" for a video's poster.
var mediaName = regexp.MustCompile(`^media/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})(\.poster)?$`)

// readMultipart reads a multipart import's "part" field, which comes
// first. Its files follow, read one at a time as the import streams them
// to the bucket: nothing is written to disk. The request has no size cap
// of its own; the owner's quota is (ErrTooLarge).
func readMultipart(r *http.Request) ([]byte, Files, error) {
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
	return raw, &multipartFiles{mr: mr}, nil
}

// multipartFiles is a multipart request's file fields, in order.
type multipartFiles struct {
	mr *multipart.Reader
}

func (m *multipartFiles) Next() (string, io.Reader, error) {
	p, err := m.mr.NextPart()
	if err != nil {
		return "", nil, err
	}
	match := mediaName.FindStringSubmatch(p.FormName())
	if match == nil {
		return "", nil, badRequest{fmt.Sprintf("unexpected field %q: files are media/<attachment id>[.poster]", p.FormName())}
	}
	return match[1] + match[2], p, nil
}
