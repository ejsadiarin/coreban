package note

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// A page's front matter (coreban#78): the owner's properties for it, as
// the text between a Markdown file's --- lines. Core reads only its date;
// tags and every other key are the owner's words.

// MaxFront is the most characters a page's front matter holds.
const MaxFront = 10000

// The keys the vault writes above the owner's in a page's file: never part
// of the owner's own.
var coreKeys = map[string]bool{"core_id": true, "created": true}

var (
	frontKey  = regexp.MustCompile(`^([A-Za-z_][\w-]*):`)
	frontDate = regexp.MustCompile(`^date:\s*["']?(\d{4}-\d{2}-\d{2})(?:[T ](\d{1,2}):(\d{2}))?`)
)

// CleanFront is front matter as Core keeps it: \n line breaks, no blank
// end, and without the vault's own keys.
func CleanFront(s string) (string, error) {
	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return "", errors.New("properties must be plain text")
	}
	var out []string
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if t := strings.TrimRight(l, " \t"); t == "---" || t == "..." {
			return "", errors.New("properties can't hold a line of --- or ...")
		}
		if m := frontKey.FindStringSubmatch(l); m != nil && coreKeys[m[1]] {
			continue
		}
		out = append(out, l)
	}
	front := strings.TrimRight(strings.Join(out, "\n"), " \t\n")
	if utf8.RuneCountInString(front) > MaxFront {
		return "", fmt.Errorf("properties hold at most %d characters", MaxFront)
	}
	return front, nil
}

// frontTime is the moment front's date names in loc, if it has one.
func frontTime(front string, loc *time.Location) (time.Time, bool) {
	for _, l := range strings.Split(front, "\n") {
		m := frontDate.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		wall := m[1] + " 0:00"
		if m[2] != "" {
			wall = m[1] + " " + m[2] + ":" + m[3]
		}
		t, err := time.ParseInLocation("2006-01-02 15:04", wall, loc)
		return t, err == nil
	}
	return time.Time{}, false
}

// MergeFront is front with the keys of more it doesn't have, after its own.
func MergeFront(front, more string) string {
	have := map[string]bool{}
	for _, l := range strings.Split(front, "\n") {
		if m := frontKey.FindStringSubmatch(l); m != nil {
			have[m[1]] = true
		}
	}
	var add []string
	keep := false
	for _, l := range strings.Split(more, "\n") {
		if m := frontKey.FindStringSubmatch(l); m != nil {
			keep = !have[m[1]]
		}
		if keep {
			add = append(add, l)
		}
	}
	if len(add) == 0 {
		return front
	}
	if front != "" {
		add = append([]string{front}, add...)
	}
	return strings.Join(add, "\n")
}
