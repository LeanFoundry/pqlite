package pgfunc

import (
	"math"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// text, varchar, bpchar and name are string Datums. A bpchar is stored padded with blanks to its
// length. Every collation orders bytewise (the reference database is initialised with
// --locale=C), so the comparisons are those of the C collation: memcmp, then the length.

func init() {
	// texteq, textne, text_lt, text_le, text_gt, text_ge (varlena.c:1739-1888).
	registerOrder([6]int32{pgoid.F_TEXTEQ, pgoid.F_TEXTNE, pgoid.F_TEXT_LT, pgoid.F_TEXT_LE, pgoid.F_TEXT_GT, pgoid.F_TEXT_GE}, strOrder(false))
	// bpchareq, bpcharne, bpcharlt, bpcharle, bpchargt, bpcharge (varchar.c:743-888): the trailing
	// blanks do not count (bcTruelen).
	registerOrder([6]int32{pgoid.F_BPCHAREQ, pgoid.F_BPCHARNE, pgoid.F_BPCHARLT, pgoid.F_BPCHARLE, pgoid.F_BPCHARGT, pgoid.F_BPCHARGE}, strOrder(true))

	Register(pgoid.F_TEXTCAT, strFunc2(func(a, b string) (pgtypes.Datum, error) { return a + b, nil })) // textcat, varlena.c:759

	// The lengths. textlen (varlena.c:702) and bpcharlen (varchar.c:693) count characters with
	// pg_mbstrlen_with_len; textoctetlen (varlena.c:740) and bpcharoctetlen (varchar.c:709) count
	// bytes. Each name of length is its own pg_proc row.
	for _, oid := range []int32{pgoid.F_TEXTLEN, pgoid.F_LENGTH_TEXT, pgoid.F_CHARACTER_LENGTH_TEXT, pgoid.F_CHAR_LENGTH_TEXT} {
		Register(oid, strFunc(func(s string) (pgtypes.Datum, error) { return charCount(s) }))
	}
	for _, oid := range []int32{pgoid.F_LENGTH_BPCHAR, pgoid.F_CHARACTER_LENGTH_BPCHAR, pgoid.F_CHAR_LENGTH_BPCHAR} {
		Register(oid, strFunc(func(s string) (pgtypes.Datum, error) { return charCount(strings.TrimRight(s, " ")) }))
	}
	for _, oid := range []int32{pgoid.F_OCTET_LENGTH_TEXT, pgoid.F_OCTET_LENGTH_BPCHAR} {
		Register(oid, strFunc(func(s string) (pgtypes.Datum, error) { return int64(len(s)), nil }))
	}

	// text_substr_no_len, varlena.c:878: substr and substring without a length.
	for _, oid := range []int32{pgoid.F_SUBSTR_TEXT_INT4, pgoid.F_SUBSTRING_TEXT_INT4} {
		Register(oid, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
			s, err := argStr(args, 0)
			if err != nil {
				return nil, err
			}
			start, err := argInt(args, 1)
			if err != nil {
				return nil, err
			}
			return textSubstring(s, start, 0, true)
		})
	}
	// text_substr, varlena.c:864: substr and substring with a length are the same C function.
	for _, oid := range []int32{pgoid.F_SUBSTR_TEXT_INT4_INT4, pgoid.F_SUBSTRING_TEXT_INT4_INT4} {
		Register(oid, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
			s, err := argStr(args, 0)
			if err != nil {
				return nil, err
			}
			start, err := argInt(args, 1)
			if err != nil {
				return nil, err
			}
			length, err := argInt(args, 2)
			if err != nil {
				return nil, err
			}
			return textSubstring(s, start, length, false)
		})
	}

	// lpad and rpad, oracle_compat.c:163 and :261; the two-argument forms are SQL functions of system_functions.sql
	// that pad with a space.
	Register(pgoid.F_LPAD_TEXT_INT4, pad(true))
	Register(pgoid.F_LPAD_TEXT_INT4_TEXT, pad(true))
	Register(pgoid.F_RPAD_TEXT_INT4, pad(false))
	Register(pgoid.F_RPAD_TEXT_INT4_TEXT, pad(false))
	// bit_length(text) and bit_length(bytea), system_functions.sql: octet_length($1) * 8, an int4 product.
	Register(pgoid.F_BIT_LENGTH_TEXT, strFunc(func(s string) (pgtypes.Datum, error) { return bitLength(len(s)) }))
	Register(pgoid.F_BIT_LENGTH_BYTEA, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		b, err := argBytes(args, 0)
		if err != nil {
			return nil, err
		}
		return bitLength(len(b))
	})

	Register(pgoid.F_REPEAT, repeat)                        // repeat, oracle_compat.c:1161
	Register(pgoid.F_UPPER_TEXT, strFunc(asciiCase(true)))  // upper, oracle_compat.c:80
	Register(pgoid.F_LOWER_TEXT, strFunc(asciiCase(false))) // lower, oracle_compat.c:49
	Register(pgoid.F_SPLIT_PART, splitPart)                 // split_part, varlena.c:4037

	// md5_text, cryptohashfuncs.c:34.
	Register(pgoid.F_MD5_TEXT, strFunc(func(s string) (pgtypes.Datum, error) { return md5Hex([]byte(s)), nil }))
}

// argStr returns args[i] as a string; any other Go type is a caller's bug.
func argStr(args []pgtypes.Datum, i int) (string, error) {
	v, ok := args[i].(string)
	if !ok {
		return "", pgerr.New(pgerr.InternalError, "pgfunc: argument %d is %T, not a string", i+1, args[i])
	}
	return v, nil
}

// strFunc is a function of one string.
func strFunc(f func(s string) (pgtypes.Datum, error)) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, err := argStr(args, 0)
		if err != nil {
			return nil, err
		}
		return f(a)
	}
}

// strFunc2 is a function of two strings.
func strFunc2(f func(a, b string) (pgtypes.Datum, error)) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, err := argStr(args, 0)
		if err != nil {
			return nil, err
		}
		b, err := argStr(args, 1)
		if err != nil {
			return nil, err
		}
		return f(a, b)
	}
}

// strOrder is the three-way comparison of two strings, bytewise; with rtrim the trailing blanks
// are left out first.
func strOrder(rtrim bool) func(args []pgtypes.Datum) (int, error) {
	return func(args []pgtypes.Datum) (int, error) {
		a, err := argStr(args, 0)
		if err != nil {
			return 0, err
		}
		b, err := argStr(args, 1)
		if err != nil {
			return 0, err
		}
		if rtrim {
			a, b = strings.TrimRight(a, " "), strings.TrimRight(b, " ")
		}
		return strings.Compare(a, b), nil
	}
}

// registerOrder registers the six comparison functions of one type, in the order of intOps, over a
// three-way comparison of the arguments.
func registerOrder(oids [6]int32, order func(args []pgtypes.Datum) (int, error)) {
	for i, oid := range oids {
		op := intOps[i]
		Register(oid, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
			c, err := order(args)
			if err != nil {
				return nil, err
			}
			return boolDatum(op(int64(c), 0)), nil
		})
	}
}

// charCount is pg_mbstrlen_with_len for a Datum.
func charCount(s string) (pgtypes.Datum, error) {
	n, err := pgtypes.MbStrlen(s)
	return int64(n), err
}

// asciiCase is upper (asc_toupper, formatting.c:1924) or lower (asc_tolower, formatting.c:1901)
// in a database with ctype C: only the ASCII letters change. The result is a C string made into
// text again (cstring_to_text, oracle_compat.c:89 and 58), so it ends at the first byte 0.
func asciiCase(upper bool) func(s string) (pgtypes.Datum, error) {
	from, to := byte('A'), byte('a')
	if upper {
		from, to = 'a', 'A'
	}
	return func(s string) (pgtypes.Datum, error) {
		s, _, _ = strings.Cut(s, "\x00")
		b := []byte(s)
		for i, c := range b {
			if from <= c && c <= from+25 {
				b[i] = c - from + to
			}
		}
		return string(b), nil
	}
}

// textSubstring is text_substring (varlena.c:897) for UTF8: the characters from position start
// (counted from 1; less than 1 is 1) up to, but not including, start + length, or to the end when
// noLength is set or the sum is over the int4 range. A negative length is 22011; an end up to 1 or
// a start past the end gives "". The characters are counted as pg_mbstrlen_with_len does for the
// whole string, and as pg_mbcharcliplen_chars (varlena.c:1119) does up to the end position, so the
// count stops at a byte 0 and a cut-off character that it reads is 22021.
func textSubstring(s string, start, length int64, noLength bool) (string, error) {
	s1 := max(start, 1)
	l1, limit := int64(-1), -1 // limit -1: all the string is counted (slice_size is -1)
	if !noLength {
		if length < 0 {
			return "", pgerr.New(pgerr.SubstringError, "negative substring length not allowed")
		}
		if e := start + length; e <= math.MaxInt32 {
			if e <= 1 {
				return "", nil
			}
			l1 = e - s1
			if (e-1)*4 <= math.MaxInt32 { // pg_mul_s32_overflow(E - 1, eml)
				limit = int(e - 1)
			}
		}
	}
	if s == "" {
		return "", nil
	}
	var n int
	var err error
	if limit == -1 {
		n, err = pgtypes.MbStrlen(s)
	} else {
		n, err = pgtypes.MbCharCliplenChars(s, limit)
	}
	if err != nil || s1 > int64(n) {
		return "", err
	}
	e1 := int64(n) + 1
	if l1 > -1 {
		e1 = min(s1+l1, e1)
	}
	from := pgtypes.MbOffset(s, int(s1-1))
	return s[from : from+pgtypes.MbOffset(s[from:], int(e1-s1))], nil
}

// splitPart is split_part(text, text, int4) (varlena.c:4037) for a byte-wise match, which the default
// collation of pqlite is: the field fldnum of the input split at the separator, counted from the end if
// negative. A field that is not there is the empty string, and an empty input or separator is one field.
func splitPart(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	s, err := argStr(args, 0)
	if err != nil {
		return nil, err
	}
	sep, err := argStr(args, 1)
	if err != nil {
		return nil, err
	}
	n, err := argInt(args, 2)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, pgerr.New(pgerr.InvalidParameterValue, "field position must not be zero")
	}
	if s == "" {
		return "", nil
	}
	if sep == "" {
		if n == 1 || n == -1 {
			return s, nil
		}
		return "", nil
	}
	// The text is scanned up to the field and no list of fields is built, as in PostgreSQL: a list costs 16 bytes
	// for each separator of the input.
	if n < 0 {
		n += int64(strings.Count(s, sep)) + 2
		if n < 1 {
			return "", nil
		}
	}
	for ; n > 1; n-- {
		i := strings.Index(s, sep)
		if i < 0 {
			return "", nil
		}
		s = s[i+len(sep):]
	}
	if i := strings.Index(s, sep); i >= 0 {
		s = s[:i]
	}
	return s, nil
}

// bitLength is the int4 product octet_length * 8 of bit_length(text) and bit_length(bytea).
func bitLength(octets int) (pgtypes.Datum, error) {
	if octets > math.MaxInt32/8 {
		return nil, errInt4Range()
	}
	return int64(octets) * 8, nil
}

// pad is lpad and rpad (oracle_compat.c:163, 261): the string cut to its first n characters, or padded with the
// characters of the fill, repeated, to n; a negative n is 0 and an empty fill pads nothing. The result is reserved
// from Ctx.Mem while pad runs. The worst case of PostgreSQL, 4 bytes for each character, must fit MaxAllocSize.
func pad(left bool) Func {
	return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		s, err := argStr(args, 0)
		if err != nil {
			return nil, err
		}
		n, err := argInt(args, 1)
		if err != nil {
			return nil, err
		}
		fill := " "
		if len(args) == 3 {
			if fill, err = argStr(args, 2); err != nil {
				return nil, err
			}
		}
		n = max(n, 0)
		slen, err := pgtypes.MbStrlen(s)
		if err != nil {
			return nil, err
		}
		slen = int(min(int64(slen), n))
		if fill == "" {
			n = int64(slen)
		}
		if 4*n+4 > 0x3fffffff {
			return nil, pgerr.New(pgerr.ProgramLimitExceeded, "requested length too large")
		}
		s = s[:pgtypes.MbOffset(s, slen)]
		var padding string
		if m := int(n) - slen; m > 0 {
			flen, err := pgtypes.MbStrlen(fill)
			if err != nil {
				return nil, err
			}
			size := int64(m/flen)*int64(len(fill)) + int64(pgtypes.MbOffset(fill, m%flen))
			if err := c.Mem.Reserve(size + int64(len(s))); err != nil {
				return nil, err
			}
			defer c.Mem.Release(size + int64(len(s)))
			padding = strings.Repeat(fill, m/flen) + fill[:pgtypes.MbOffset(fill, m%flen)]
		}
		if left {
			return padding + s, nil
		}
		return s + padding, nil
	}
}

// repeat is repeat(text, int4): a negative count is 0, and the result with its 4-byte header must
// fit the largest allocation of PostgreSQL (MaxAllocSize, 0x3fffffff). As in PostgreSQL the result
// can be up to 1 GiB; its length is taken from Ctx.Mem before it is built and given back when repeat returns.
func repeat(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	s, err := argStr(args, 0)
	if err != nil {
		return nil, err
	}
	count, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	count = max(count, 0)
	if count*int64(len(s))+4 > 0x3fffffff {
		return nil, pgerr.New(pgerr.ProgramLimitExceeded, "requested length too large")
	}
	n := count * int64(len(s))
	if err := c.Mem.Reserve(n); err != nil {
		return nil, err
	}
	defer c.Mem.Release(n)
	return strings.Repeat(s, int(count)), nil
}
