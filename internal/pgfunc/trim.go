package pgfunc

import (
	"bytes"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func init() {
	// btrim, ltrim and rtrim of text, oracle_compat.c:359-800: btrim1, ltrim1 and rtrim1 are the forms with one
	// argument, which trim spaces; byteatrim, byteatrim_ltrim and byteatrim_rtrim are those of bytea.
	Register(pgoid.F_BTRIM_TEXT, trimText(true, true, false))
	Register(pgoid.F_LTRIM_TEXT, trimText(true, false, false))
	Register(pgoid.F_RTRIM_TEXT, trimText(false, true, false))
	Register(pgoid.F_BTRIM_TEXT_TEXT, trimText(true, true, true))
	Register(pgoid.F_LTRIM_TEXT_TEXT, trimText(true, false, true))
	Register(pgoid.F_RTRIM_TEXT_TEXT, trimText(false, true, true))
	Register(pgoid.F_BTRIM_BYTEA_BYTEA, trimBytea(true, true))
	Register(pgoid.F_LTRIM_BYTEA_BYTEA, trimBytea(true, false))
	Register(pgoid.F_RTRIM_BYTEA_BYTEA, trimBytea(false, true))
}

// trimText is dotrim (oracle_compat.c:395) in a multibyte encoding: the set is a set of characters, and
// the string loses characters from the left (left) and the right (right) while they are in the set. With
// withSet false the set is one space.
func trimText(left, right, withSet bool) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		s, err := argStr(args, 0)
		if err != nil {
			return nil, err
		}
		set := " "
		if withSet {
			if set, err = argStr(args, 1); err != nil {
				return nil, err
			}
		}
		if s == "" || set == "" {
			return s, nil
		}
		var chars []string
		for rest := set; rest != ""; {
			n := min(pgtypes.MbOffset(rest, 1), len(rest))
			chars = append(chars, rest[:n])
			rest = rest[n:]
		}
		inSet := func(c string) bool {
			for _, x := range chars {
				if x == c {
					return true
				}
			}
			return false
		}
		if left {
			for s != "" {
				n := min(pgtypes.MbOffset(s, 1), len(s))
				if !inSet(s[:n]) {
					break
				}
				s = s[n:]
			}
		}
		if right {
			// the characters are found from the left: the start of the last one is not known from the end
			var starts []int
			for i := 0; i < len(s); i += min(pgtypes.MbOffset(s[i:], 1), len(s)-i) {
				starts = append(starts, i)
			}
			end := len(s)
			for k := len(starts) - 1; k >= 0 && inSet(s[starts[k]:end]); k-- {
				end = starts[k]
			}
			s = s[:end]
		}
		return s, nil
	}
}

// trimBytea is dobyteatrim (oracle_compat.c:555): the set is a set of bytes.
func trimBytea(left, right bool) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		s, err := argBytes(args, 0)
		if err != nil {
			return nil, err
		}
		set, err := argBytes(args, 1)
		if err != nil {
			return nil, err
		}
		if len(s) == 0 || len(set) == 0 {
			return s, nil
		}
		if left {
			for len(s) > 0 && bytes.IndexByte(set, s[0]) >= 0 {
				s = s[1:]
			}
		}
		if right {
			for len(s) > 0 && bytes.IndexByte(set, s[len(s)-1]) >= 0 {
				s = s[:len(s)-1]
			}
		}
		return s, nil
	}
}
