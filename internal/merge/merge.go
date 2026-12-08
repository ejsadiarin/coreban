// Package merge joins two edits of one text made from the same starting
// text, line by line, as diff3 does (coreban#61).
package merge

import "strings"

// maxCells bounds the work of comparing two texts: the lines left after
// their common start and end, multiplied. Past it, Lines reports a
// conflict rather than spend the memory.
const maxCells = 4_000_000

// Lines merges a and b, two edits of base, line by line. Where only one
// of them changed a stretch of base, its change is taken; where both made
// the same change, it is taken once. ok is false when both changed the
// same lines differently: the caller keeps one whole and the other aside.
func Lines(base, a, b string) (merged string, ok bool) {
	switch {
	case a == b, base == b:
		return a, true
	case base == a:
		return b, true
	}
	o, x, y := split(base), split(a), split(b)
	mx, okx := matches(o, x)
	my, oky := matches(o, y)
	if !okx || !oky {
		return "", false
	}
	var out []string
	i, ix, iy := 0, 0, 0
	for i < len(o) || ix < len(x) || iy < len(y) {
		// A line all three keep where they are.
		if i < len(o) && mx[i] == ix && my[i] == iy {
			out = append(out, o[i])
			i, ix, iy = i+1, ix+1, iy+1
			continue
		}
		// Up to the next line of base both edits kept.
		end, ex, ey := len(o), len(x), len(y)
		for k := i; k < len(o); k++ {
			if mx[k] >= 0 && my[k] >= 0 {
				end, ex, ey = k, mx[k], my[k]
				break
			}
		}
		was, nx, ny := o[i:end], x[ix:ex], y[iy:ey]
		switch {
		case same(nx, was):
			out = append(out, ny...)
		case same(ny, was), same(nx, ny):
			out = append(out, nx...)
		default:
			return "", false
		}
		i, ix, iy = end, ex, ey
	}
	return strings.Join(out, "\n"), true
}

func split(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func same(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// matches pairs the lines of o with lines of x in a longest common
// subsequence: m[i] is the line of x that o[i] stays as, or -1. ok is
// false when the texts are too far apart to compare within maxCells.
func matches(o, x []string) (m []int, ok bool) {
	m = make([]int, len(o))
	for i := range m {
		m[i] = -1
	}
	// The common start and end need no table.
	pre := 0
	for pre < len(o) && pre < len(x) && o[pre] == x[pre] {
		m[pre] = pre
		pre++
	}
	suf := 0
	for suf < len(o)-pre && suf < len(x)-pre && o[len(o)-1-suf] == x[len(x)-1-suf] {
		m[len(o)-1-suf] = len(x) - 1 - suf
		suf++
	}
	a, b := o[pre:len(o)-suf], x[pre:len(x)-suf]
	if len(a) == 0 || len(b) == 0 {
		return m, true
	}
	if len(a)*len(b) > maxCells {
		return nil, false
	}
	// lcs[i][j] is the length of the longest common subsequence of a[i:]
	// and b[j:].
	w := len(b) + 1
	lcs := make([]int32, (len(a)+1)*w)
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i*w+j] = lcs[(i+1)*w+j+1] + 1
			} else {
				lcs[i*w+j] = max(lcs[(i+1)*w+j], lcs[i*w+j+1])
			}
		}
	}
	for i, j := 0, 0; i < len(a) && j < len(b); {
		switch {
		case a[i] == b[j]:
			m[pre+i] = pre + j
			i, j = i+1, j+1
		case lcs[(i+1)*w+j] >= lcs[i*w+j+1]:
			i++
		default:
			j++
		}
	}
	return m, true
}
