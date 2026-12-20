package pgfunc

import (
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// like.c: the LIKE operators. The database is UTF8 with collation C, so GenericMatchText (like.c:150)
// runs UTF8_MatchText with the deterministic, bytewise comparison. The escape is always \ here: the
// parser turns ESCAPE into a call of like_escape first. The collation is not looked up: GenericMatchText's
// error for an indeterminate collation (22P05) is not raised.

func init() {
	for _, f := range []struct {
		oid  int32
		name bool // the left argument is a name, which ends at its first byte 0 (strlen)
		not  bool
	}{
		{pgoid.F_TEXTLIKE, false, false}, // textlike, like.c:284
		{pgoid.F_TEXTNLIKE, false, true}, // textnlike, like.c:305
		{pgoid.F_NAMELIKE, true, false},  // namelike, like.c:242
		{pgoid.F_NAMENLIKE, true, true},  // namenlike, like.c:263
	} {
		Register(f.oid, strFunc2(func(s, pattern string) (pgtypes.Datum, error) {
			if f.name {
				s, _, _ = strings.Cut(s, "\x00")
			}
			m, err := matchText(s, pattern, 0)
			if err != nil {
				return nil, err
			}
			return boolDatum((m == likeTrue) != f.not), nil
		}))
	}
}

// The answers of matchText (like.c:30). likeAbort is "no match, and the text is too short for any
// later suffix of it to match either", so the search of a % stops.
const (
	likeTrue  = 1
	likeFalse = 0
	likeAbort = -1
)

// likeMaxDepth is the depth of recursion of matchText that stands for max_stack_depth (2048kB): PostgreSQL 18.7
// matches 20,000 '%a' segments and refuses 30,000.
const likeMaxDepth = 25000

// matchText is UTF8_MatchText (like_match.c:81, with NextChar of like.c:142): % matches any
// string, _ one character, and \ takes the next byte of the pattern literally. A pattern that ends in
// \ is 22025, but only where the match reaches that \. The % case recurses once for each
// % of the pattern that has a literal after it; depth counts those calls, and past likeMaxDepth the match fails
// with 54001 as PostgreSQL's check_stack_depth does.
func matchText(t, p string, depth int) (int, error) {
	if depth > likeMaxDepth {
		e := pgerr.New(pgerr.StatementTooComplex, "stack depth limit exceeded")
		e.Hint = pgerr.StackDepthHint
		return 0, e
	}
	if p == "%" {
		return likeTrue, nil
	}
	for len(t) > 0 && len(p) > 0 {
		switch p[0] {
		case '%':
			p = p[1:]
			for len(p) > 0 {
				if p[0] == '%' {
					p = p[1:]
				} else if p[0] == '_' {
					if len(t) <= 0 {
						return likeAbort, nil
					}
					t = nextChar(t)
					p = p[1:]
				} else {
					break
				}
			}
			if len(p) <= 0 {
				return likeTrue, nil
			}
			firstpat := p[0]
			if p[0] == '\\' {
				if len(p) < 2 {
					return 0, errLikeEscape()
				}
				firstpat = p[1]
			}
			for len(t) > 0 {
				if t[0] == firstpat {
					m, err := matchText(t, p, depth+1)
					if err != nil || m != likeFalse {
						return m, err
					}
				}
				t = nextChar(t)
			}
			return likeAbort, nil
		case '_':
			t = nextChar(t)
			p = p[1:]
			continue
		case '\\':
			p = p[1:]
			if len(p) <= 0 {
				return 0, errLikeEscape()
			}
			if p[0] != t[0] {
				return likeFalse, nil
			}
		default:
			if p[0] != t[0] {
				return likeFalse, nil
			}
		}
		t, p = t[1:], p[1:]
	}
	if len(t) > 0 {
		return likeFalse, nil
	}
	p = strings.TrimLeft(p, "%")
	if len(p) <= 0 {
		return likeTrue, nil
	}
	return likeAbort, nil
}

// nextChar is NextChar of UTF8_MatchText: one byte, then the continuation bytes (10xxxxxx) that follow.
func nextChar(s string) string {
	s = s[1:]
	for len(s) > 0 && s[0]&0xC0 == 0x80 {
		s = s[1:]
	}
	return s
}
