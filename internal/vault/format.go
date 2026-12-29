// Package vault keeps one admin's pages as Markdown files in a folder on
// the homelab's disk, both ways (coreban#60, ADR-0009): the
// coreban-vault-worker writes each live page as a file, with its
// attachments beside it, and reads back what changed there, so the pages
// open in Obsidian or any other Markdown editor and stay plain files.
package vault

import (
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

// footerMarker starts the part of a file Core keeps itself: embeds of the
// page's attachments its text doesn't already show. Reading a file leaves
// it out, so it never becomes part of the page's text.
const footerMarker = "<!-- core:attachments -->"

// Front matter keys Core writes; any other key in a file's front matter is
// the owner's and is kept as it is.
const (
	keyID      = "core_id"
	keyCreated = "created"
)

// document is a page file as read: the page it names (uuid.Nil for none),
// the owner's own front matter lines, and its text, without the front
// matter or Core's footer.
type document struct {
	id    uuid.UUID
	extra []string
	text  string
}

// parse reads a page file. A file with no front matter is all text.
func parse(b []byte) document {
	s := strings.TrimPrefix(string(b), "\ufeff")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var d document
	if rest, ok := strings.CutPrefix(s, "---\n"); ok {
		lines := strings.Split(rest, "\n")
		for i, line := range lines {
			if line != "---" && line != "..." {
				continue
			}
			for _, l := range lines[:i] {
				key, value, _ := strings.Cut(l, ":")
				switch strings.TrimSpace(key) {
				case keyID:
					if id, err := uuid.Parse(strings.Trim(strings.TrimSpace(value), `"'`)); err == nil {
						d.id = id
					}
				case keyCreated:
				default:
					d.extra = append(d.extra, l)
				}
			}
			s = strings.Join(lines[i+1:], "\n")
			break
		}
	}
	if s == footerMarker || strings.HasPrefix(s, footerMarker+"\n") {
		s = ""
	} else if i := strings.Index(s, "\n"+footerMarker); i >= 0 {
		s = s[:i]
	}
	d.text = s
	return d
}

// render writes a page file: Core's front matter and the owner's own keys,
// the text, and the footer's lines, if any.
func render(id uuid.UUID, created time.Time, text string, extra, footer []string) []byte {
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString(keyID + ": " + id.String() + "\n")
	b.WriteString(keyCreated + ": " + created.UTC().Format(time.RFC3339) + "\n")
	for _, l := range extra {
		b.WriteString(l + "\n")
	}
	b.WriteString("---\n\n")
	b.WriteString(text)
	b.WriteString("\n")
	if len(footer) > 0 {
		b.WriteString("\n" + footerMarker + "\n")
		for _, l := range footer {
			b.WriteString(l + "\n")
		}
	}
	return []byte(b.String())
}

// frontLines is a page's front matter as render takes it.
func frontLines(front string) []string {
	if front == "" {
		return nil
	}
	return strings.Split(front, "\n")
}

// title is a page's title: its first line, without a heading's #s.
func title(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#"))
}

// maxNameRunes is the most characters a file name made from a title keeps.
const maxNameRunes = 80

// FileName makes a title a file's name (without .md) that every system
// Syncthing reaches can hold, and Obsidian can link: no path, reserved or
// control characters, nor a leading dot.
func FileName(t string) string {
	var b strings.Builder
	for _, r := range t {
		switch {
		case strings.ContainsRune(`/\:*?"<>|[]#^`, r), unicode.IsControl(r):
			b.WriteRune(' ')
		default:
			b.WriteRune(r)
		}
	}
	name := strings.Join(strings.Fields(b.String()), " ")
	if utf8.RuneCountInString(name) > maxNameRunes {
		name = strings.TrimSpace(string([]rune(name)[:maxNameRunes]))
	}
	name = strings.Trim(name, ". ")
	if name == "" {
		return "Untitled"
	}
	return name
}

// A reference is a link or embed in a page's text that may name a file in
// the vault: a Markdown link's target, or a wiki link's name.
type reference struct {
	target string
	wiki   bool
}

var (
	markdownLink = regexp.MustCompile(`!?\[[^\]\n]*\]\(\s*(<[^>\n]+>|[^)\s]+)(?:\s+(?:"[^"\n]*"|'[^'\n]*'))?\s*\)`)
	wikiLink     = regexp.MustCompile(`!?\[\[([^\]|#^\n]+)(?:[#^|][^\]\n]*)?\]\]`)
)

// references lists the local files text links or embeds, in order: never
// a web address, an email or a heading in the same page.
func references(text string) []reference {
	var out []reference
	for _, m := range markdownLink.FindAllStringSubmatch(text, -1) {
		t := strings.TrimSuffix(strings.TrimPrefix(m[1], "<"), ">")
		if strings.Contains(t, ":") || strings.HasPrefix(t, "#") {
			continue
		}
		t, _, _ = strings.Cut(t, "#")
		t, _, _ = strings.Cut(t, "?")
		if u, err := url.PathUnescape(t); err == nil {
			t = u
		}
		if t != "" {
			out = append(out, reference{target: t})
		}
	}
	for _, m := range wikiLink.FindAllStringSubmatch(text, -1) {
		if t := strings.TrimSpace(m[1]); t != "" {
			out = append(out, reference{target: t, wiki: true})
		}
	}
	return out
}

// linkTo is a Markdown link target from the page at from to the file at
// to, both relative to the vault, escaped so spaces and the like survive.
func linkTo(from, to string) string {
	dir := path.Dir(from)
	rel := to
	if dir != "." {
		ups := strings.Count(dir, "/") + 1
		rel = strings.Repeat("../", ups) + to
	}
	parts := strings.Split(rel, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// Kinds of attachment by a file's extension, and their content types: what
// a file in the vault may become.
var byExtension = map[string][2]string{
	".webp": {"image", "image/webp"},
	".gif":  {"image", "image/gif"},
	".png":  {"image", "image/png"},
	".jpg":  {"image", "image/jpeg"},
	".jpeg": {"image", "image/jpeg"},
	".mp4":  {"video", "video/mp4"},
	".webm": {"video", "video/webm"},
	".mov":  {"video", "video/quicktime"},
	".pdf":  {"file", "application/pdf"},
	".doc":  {"file", "application/msword"},
	".docx": {"file", "application/vnd.openxmlformats-officedocument.wordprocessingml.document"},
	".xls":  {"file", "application/vnd.ms-excel"},
	".xlsx": {"file", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"},
	".ppt":  {"file", "application/vnd.ms-powerpoint"},
	".pptx": {"file", "application/vnd.openxmlformats-officedocument.presentationml.presentation"},
	".odt":  {"file", "application/vnd.oasis.opendocument.text"},
	".ods":  {"file", "application/vnd.oasis.opendocument.spreadsheet"},
	".odp":  {"file", "application/vnd.oasis.opendocument.presentation"},
	".rtf":  {"file", "application/rtf"},
	".txt":  {"file", "text/plain"},
	".csv":  {"file", "text/csv"},
	".zip":  {"file", "application/zip"},
}

// kindOf is the attachment kind and content type of a vault file, or ok
// false for one that can't be an attachment.
func kindOf(p string) (kind, contentType string, ok bool) {
	k, ok := byExtension[strings.ToLower(path.Ext(p))]
	return k[0], k[1], ok
}
