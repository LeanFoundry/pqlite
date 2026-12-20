package pgfunc

import (
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// varhdrsz is VARHDRSZ: the typmod of varchar(n) and char(n) is n + varhdrsz.
const varhdrsz = 4

func init() {
	Register(pgoid.F_TEXT_BPCHAR, strFunc(func(s string) (pgtypes.Datum, error) { // text(bpchar), rtrim1, oracle_compat.c:787
		return strings.TrimRight(s, " "), nil
	}))
	// text(name), varchar(name) and bpchar(name): name_text (varlena.c:3513) and name_bpchar
	// (varchar.c:407) copy the string.
	for _, oid := range []int32{pgoid.F_TEXT_NAME, pgoid.F_VARCHAR_NAME, pgoid.F_BPCHAR_NAME} {
		Register(oid, strFunc(func(s string) (pgtypes.Datum, error) { return s, nil }))
	}
	// name(text) and name(varchar), text_name (varlena.c:3490): the input of name cuts the string to
	// 63 bytes at a character boundary. char(text), text_char (char.c:204): the input of "char".
	Register(pgoid.F_NAME_TEXT, input(pgoid.NAMEOID))
	Register(pgoid.F_NAME_VARCHAR, input(pgoid.NAMEOID))
	Register(pgoid.F_CHAR_TEXT, input(pgoid.CHAROID))
	// text(char), char_text (char.c:228): the output of "char".
	Register(pgoid.F_TEXT_CHAR, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		t, err := lookupType(pgoid.CHAROID, c.Env)
		if err != nil {
			return nil, err
		}
		return t.Out(args[0], c.Env)
	})
	// name(bpchar), bpchar_name (varchar.c:371): cut to 63 bytes, then the trailing blanks.
	Register(pgoid.F_NAME_BPCHAR, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		d, err := input(pgoid.NAMEOID)(c, args)
		if err != nil {
			return nil, err
		}
		return strings.TrimRight(d.(string), " "), nil
	})
	// bpchar(char), char_bpchar (varchar.c:353): the byte itself, also the byte 0.
	Register(pgoid.F_BPCHAR_CHAR, strFunc(func(s string) (pgtypes.Datum, error) {
		if s == "" {
			return "\x00", nil
		}
		return s, nil
	}))

	Register(pgoid.F_VARCHAR_VARCHAR_INT4_BOOL, varcharTypmod)
	Register(pgoid.F_BPCHAR_BPCHAR_INT4_BOOL, bpcharTypmod)
}

// input is the input function of the type with the given OID, with no typmod, applied to a string.
func input(typ uint32) Func {
	return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		s, err := argStr(args, 0)
		if err != nil {
			return nil, err
		}
		t, err := lookupType(typ, c.Env)
		if err != nil {
			return nil, err
		}
		return t.In(s, -1, c.Env)
	}
}

// typmodArgs returns the arguments of varchar(varchar, int4, bool) and bpchar(bpchar, int4, bool):
// the string, the length limit in characters (a typmod below VARHDRSZ is -1: none) and whether the
// cast is explicit.
func typmodArgs(args []pgtypes.Datum) (s string, maxlen int, explicit bool, err error) {
	if s, err = argStr(args, 0); err != nil {
		return
	}
	typmod, err := argInt(args, 1)
	if err != nil {
		return
	}
	isExplicit, err := argInt(args, 2)
	if err != nil {
		return
	}
	maxlen = -1
	if typmod >= varhdrsz {
		maxlen = int(typmod) - varhdrsz
	}
	return s, maxlen, isExplicit != 0, nil
}

// varcharTypmod is varchar(varchar, int4, bool), varchar.c:609. A longer string is cut to the limit
// when the cast is explicit; for an implicit cast the characters over the limit must be blanks,
// else 22001.
func varcharTypmod(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	s, maxlen, explicit, err := typmodArgs(args)
	if err != nil {
		return nil, err
	}
	if maxlen < 0 || len(s) <= maxlen {
		return s, nil
	}
	clip, err := pgtypes.MbCharCliplen(s, maxlen)
	if err != nil {
		return nil, err
	}
	if !explicit && strings.TrimLeft(s[clip:], " ") != "" {
		return nil, pgerr.New(pgerr.StringDataRightTruncation, "value too long for type character varying(%d)", maxlen)
	}
	return s[:clip], nil
}

// bpcharTypmod is bpchar(bpchar, int4, bool), varchar.c:271: cut as varcharTypmod does, or padded
// with blanks to the limit in characters.
func bpcharTypmod(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	s, maxlen, explicit, err := typmodArgs(args)
	if err != nil {
		return nil, err
	}
	if maxlen < 0 {
		return s, nil
	}
	n, err := pgtypes.MbStrlen(s)
	if err != nil {
		return nil, err
	}
	switch {
	case n == maxlen:
		return s, nil
	case n > maxlen:
		clip, err := pgtypes.MbCharCliplen(s, maxlen)
		if err != nil {
			return nil, err
		}
		if !explicit && strings.TrimLeft(s[clip:], " ") != "" {
			return nil, pgerr.New(pgerr.StringDataRightTruncation, "value too long for type character(%d)", maxlen)
		}
		return s[:clip], nil
	}
	return s + strings.Repeat(" ", maxlen-n), nil
}
