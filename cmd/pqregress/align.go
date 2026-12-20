package main

import (
	"regexp"
	"slices"
	"strings"
)

// noNewlineRe matches the commands that print without a final newline.
var noNewlineRe = regexp.MustCompile(`^\s*\\(echo|qecho|warn)\s+-n(\s|$)`)

// Chunk is the part of a psql output that belongs to one Stmt.
type Chunk struct {
	Found bool
	Out   []string // output lines after the echoed anchor, up to the next found anchor
}

// Align finds the anchor of every statement in out as a contiguous block of
// lines, searching forward from the previous match. The result has one Chunk
// per statement. The comment and blank lines psql echoes before a statement
// belong to no chunk.
func Align(stmts []Stmt, out []byte) []Chunk {
	lines := strings.Split(string(out), "\n")
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	res := make([]Chunk, len(stmts))
	pos, prev := 0, -1
	for i, s := range stmts {
		j, cut := index(lines, s.Anchor, pos, false)
		if j < 0 && i > 0 && noNewlineRe.MatchString(stmts[i-1].Anchor[0]) {
			j, cut = index(lines, s.Anchor, pos, true)
		}
		if j < 0 {
			continue
		}
		if prev >= 0 {
			end := j
			if k := len(s.lead); cut == 0 && end-k >= pos && slices.Equal(lines[end-k:end], s.lead) {
				end -= k
			}
			res[prev].Out = lines[pos:end:end]
			if cut > 0 {
				res[prev].Out = append(res[prev].Out, lines[j][:cut])
			}
		}
		res[i].Found = true
		prev, pos = i, j+len(s.Anchor)
	}
	if prev >= 0 {
		res[prev].Out = lines[pos:]
	}
	return res
}

// index returns the first j >= from with lines[j:] starting with block, or -1.
// With tail, the first line of block may also end a longer output line (psql
// \echo -n leaves no newline before the next echoed line; the caller allows
// it only after such a command); cut is then the
// length of the text before it.
func index(lines, block []string, from int, tail bool) (j, cut int) {
	for j = from; j+len(block) <= len(lines); j++ {
		l := lines[j]
		if l != block[0] && !(tail && strings.HasSuffix(l, block[0])) {
			continue
		}
		if slices.Equal(lines[j+1:j+len(block)], block[1:]) {
			return j, len(l) - len(block[0])
		}
	}
	return -1, 0
}
