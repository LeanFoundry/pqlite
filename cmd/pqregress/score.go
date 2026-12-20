package main

import (
	"regexp"
	"slices"
	"strings"
)

// Verdict is the M2 result of one chunk.
type Verdict int

const (
	Exact     Verdict = iota // equal output, or the chunk is missing on both sides (after \quit)
	Unordered                // same rows in another order
	Fail                     // different output
	Missing                  // found on one side only
)

var separatorRe = regexp.MustCompile(`^-+(\+-+)*$`)

// Score compares the expected and the actual output of one chunk.
func Score(st Stmt, want, got Chunk) Verdict {
	switch {
	case !want.Found && !got.Found:
		return Exact
	case !want.Found || !got.Found:
		return Missing
	case slices.Equal(want.Out, got.Out):
		return Exact
	case !rowOrderMatters(st) &&
		unorderedEqual(want.Out, got.Out):
		return Unordered
	}
	return Fail
}

// rowOrderMatters reports whether the line order of st's output is meaningful:
// ORDER BY, plan output (EXPLAIN) and \d commands.
func rowOrderMatters(st Stmt) bool {
	return st.Ordered || st.Explain || len(st.Anchor) > 0 && strings.HasPrefix(strings.TrimSpace(st.Anchor[0]), `\d`)
}

// unorderedEqual reports whether two result tables have the same header and
// separator and the same rows below them in any order. A row with multi-line
// cells (continuation marked by a trailing "+") sorts as one row.
func unorderedEqual(a, b []string) bool {
	i, j := slices.IndexFunc(a, separatorRe.MatchString), slices.IndexFunc(b, separatorRe.MatchString)
	if i < 0 || i != j || !slices.Equal(a[:i+1], b[:i+1]) {
		return false
	}
	ra, rb := rows(a[i+1:]), rows(b[i+1:])
	slices.Sort(ra)
	slices.Sort(rb)
	return slices.Equal(ra, rb)
}

// rows joins the lines of a multi-line row into one string each.
func rows(lines []string) []string {
	var out []string
	cur := ""
	for _, l := range lines {
		cur += l
		if strings.HasSuffix(l, "+") {
			cur += "\n"
			continue
		}
		out = append(out, cur)
		cur = ""
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}
