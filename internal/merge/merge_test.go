package merge

import (
	"strings"
	"testing"
)

func TestLines(t *testing.T) {
	base := "Title\none\ntwo\nthree\nfour"
	for _, c := range []struct {
		name, a, b, want string
		ok               bool
	}{
		{"only a changed", "Title\nONE\ntwo\nthree\nfour", base, "Title\nONE\ntwo\nthree\nfour", true},
		{"only b changed", base, "Title\none\ntwo\nthree\nFOUR", "Title\none\ntwo\nthree\nFOUR", true},
		{"different lines", "Title\nONE\ntwo\nthree\nfour", "Title\none\ntwo\nthree\nFOUR", "Title\nONE\ntwo\nthree\nFOUR", true},
		{"both added at the end", base + "\nfrom a", "Title\nONE\ntwo\nthree\nfour\nfrom b", "", false},
		{"one added, one changed", base + "\nfive", "Title\none\nTWO\nthree\nfour", "Title\none\nTWO\nthree\nfour\nfive", true},
		{"the same change", "Title\none\nTWO\nthree\nfour", "Title\none\nTWO\nthree\nfour", "Title\none\nTWO\nthree\nfour", true},
		{"the same line differently", "Title\none\nTWO\nthree\nfour", "Title\none\nzwei\nthree\nfour", "", false},
		{"a deleted, b changed elsewhere", "Title\none\nthree\nfour", "Title\none\ntwo\nthree\nvier", "Title\none\nthree\nvier", true},
		{"a deleted what b changed", "Title\none\nthree\nfour", "Title\none\nTWO\nthree\nfour", "", false},
		{"inserts in different places", "Title\nnew a\none\ntwo\nthree\nfour", "Title\none\ntwo\nthree\nnew b\nfour", "Title\nnew a\none\ntwo\nthree\nnew b\nfour", true},
		{"both from empty", "a", "b", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := base
			if c.name == "both from empty" {
				b = ""
			}
			got, ok := Lines(b, c.a, c.b)
			if ok != c.ok || got != c.want {
				t.Fatalf("Lines = %q, %v; want %q, %v", got, ok, c.want, c.ok)
			}
		})
	}
}

func TestLinesGivesUpOnTextsTooFarApart(t *testing.T) {
	var a, b, o []string
	for i := range 3000 {
		o = append(o, "line")
		a = append(a, "a"+strings.Repeat("x", i%7))
		b = append(b, "b")
	}
	if _, ok := Lines(strings.Join(o, "\n"), strings.Join(a, "\n"), strings.Join(b, "\n")); ok {
		t.Fatal("merged texts too far apart to compare")
	}
}
