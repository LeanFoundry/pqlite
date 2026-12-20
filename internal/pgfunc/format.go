package pgfunc

import (
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	omni "github.com/LeanFoundry/pqlite/third_party/omni/parser"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func init() {
	RegisterNonStrict(pgoid.F_FORMAT_TEXT, formatText)
	RegisterNonStrict(pgoid.F_FORMAT_TEXT_ANY, formatText)
	Register(pgoid.F_QUOTE_IDENT, strFunc(func(s string) (pgtypes.Datum, error) { return quoteIdentifier(s), nil })) // quote.c:30
}

// maxStringBuffer is the largest string that PostgreSQL's string buffer holds (MaxAllocSize).
const maxStringBuffer = 0x3fffffff

// formatSpec is the parsed part of a conversion specifier of format() (text_format_parse_format).
type formatSpec struct {
	argpos   int  // the argument position, -1 if unspecified
	widthpos int  // the position of the width argument: 0 for the next one, -1 for none
	minus    bool // the "-" flag
	width    int  // the width that the specifier gives, 0 if omitted
}

func errUnterminatedFormat() error {
	e := pgerr.New(pgerr.InvalidParameterValue, "unterminated format() type specifier")
	e.Hint = `For a single "%" use "%%".`
	return e
}

// formatParser walks the format string. advance is ADVANCE_PARSE_POINTER: the string must not end after the
// character it moves over.
type formatParser struct {
	s string
	i int
}

func (p *formatParser) advance() error {
	if p.i++; p.i >= len(p.s) {
		return errUnterminatedFormat()
	}
	return nil
}

// digits is text_format_parse_digits.
func (p *formatParser) digits() (n int, found bool, err error) {
	for p.s[p.i] >= '0' && p.s[p.i] <= '9' {
		d := int(p.s[p.i] - '0')
		if n > (math.MaxInt32-d)/10 {
			return 0, false, pgerr.New(pgerr.NumericValueOutOfRange, "number is out of range")
		}
		n = n*10 + d
		if err = p.advance(); err != nil {
			return 0, false, err
		}
		found = true
	}
	return n, found, nil
}

func errArgZero() error {
	return pgerr.New(pgerr.InvalidParameterValue, "format specifies argument 0, but arguments are numbered from 1")
}

// spec is text_format_parse_format: [argpos$][flags][width] after the "%". It leaves p on the type character.
func (p *formatParser) spec() (sp formatSpec, err error) {
	sp = formatSpec{argpos: -1, widthpos: -1}
	n, found, err := p.digits()
	if err != nil {
		return sp, err
	}
	if found {
		if p.s[p.i] != '$' {
			sp.width = n
			return sp, nil
		}
		sp.argpos = n
		if n == 0 {
			return sp, errArgZero()
		}
		if err = p.advance(); err != nil {
			return sp, err
		}
	}
	for p.s[p.i] == '-' {
		sp.minus = true
		if err = p.advance(); err != nil {
			return sp, err
		}
	}
	if p.s[p.i] != '*' {
		n, found, err = p.digits()
		if found {
			sp.width = n
		}
		return sp, err
	}
	if err = p.advance(); err != nil {
		return sp, err
	}
	if n, found, err = p.digits(); err != nil {
		return sp, err
	}
	if !found {
		sp.widthpos = 0
		return sp, nil
	}
	if p.s[p.i] != '$' {
		return sp, pgerr.New(pgerr.InvalidParameterValue, `width argument position must be ended by "$"`)
	}
	sp.widthpos = n
	if n == 0 {
		return sp, errArgZero()
	}
	return sp, p.advance()
}

// formatArgs are the arguments of one call: the format is args[0], and each later argument is a type OID and
// its value, as for json_build_object (get_fn_expr_argtype is not visible to the callback).
type formatArgs struct {
	c    *Ctx
	args []pgtypes.Datum
}

// n is PG_NARGS.
func (a formatArgs) n() int { return 1 + (len(a.args)-1)/2 }

// get is the value and type of argument i, which is at least 1.
func (a formatArgs) get(i int) (v pgtypes.Datum, oid uint32, err error) {
	t, err := argInt(a.args, 2*i-1)
	if err != nil {
		return nil, 0, err
	}
	if t == 0 {
		return nil, 0, pgerr.New(pgerr.InternalError, "could not determine data type of format() input")
	}
	return a.args[2*i], uint32(t), nil
}

// text is the output function of the value.
func (a formatArgs) text(v pgtypes.Datum, oid uint32) (string, error) {
	if n, isInt := v.(int64); isInt && pgtypes.IsReg(oid) && n != 0 && a.c.Session != nil {
		s, named, err := a.c.Session.RegOut(oid, uint32(n))
		if err != nil || named {
			return s, err
		}
	}
	t, err := lookupType(oid, a.c.Env)
	if err != nil {
		return "", err
	}
	return t.Out(v, a.c.Env)
}

// formatVariadic is the argument list of a call with VARIADIC, the format and an array, as the one without it: the
// format, then the type and the value of each element, which a multidimensional array gives in storage order.
func formatVariadic(args []pgtypes.Datum) ([]pgtypes.Datum, error) {
	out := []pgtypes.Datum{args[0]}
	if args[1] == nil {
		return out, nil
	}
	raw, err := argBytes(args, 1)
	if err != nil {
		return nil, err
	}
	r, err := pgtypes.NewArrayReader(raw)
	if err != nil {
		return nil, err
	}
	for {
		d, _, ok := r.Next()
		if !ok {
			return out, r.Err()
		}
		out = append(out, int64(r.ElemOID), d)
	}
}

// formatText is format (varlena.c:6032 text_format).
func formatText(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) == 0 || args[0] == nil {
		return nil, nil
	}
	if len(args) == 2 {
		// VARIADIC: the arguments are the elements of the array, none for a NULL array (text_format, varlena.c:6061).
		var err error
		if args, err = formatVariadic(args); err != nil {
			return nil, err
		}
	}
	if len(args)%2 == 0 {
		return nil, badArgs(pgoid.F_FORMAT_TEXT_ANY, "the format and then a type before each value")
	}
	fmtStr, err := argString(args, 0)
	if err != nil {
		return nil, err
	}
	fa := formatArgs{c, args}
	nargs := fa.n()
	var out strings.Builder
	// What the buffer holds is reserved from Ctx.Mem as it grows and given back when format returns.
	var held int64
	defer func() { c.Mem.Release(held) }()
	// grow is enlargeStringInfo (stringinfo.c:357): n more bytes must leave the buffer below the largest allocation.
	grow := func(n int) error {
		if int64(n) >= maxStringBuffer-int64(out.Len()) {
			e := pgerr.New(pgerr.ProgramLimitExceeded, "string buffer exceeds maximum allowed length (%d bytes)", maxStringBuffer)
			e.Detail = "Cannot enlarge string buffer containing " + strconv.Itoa(out.Len()) + " bytes by " + strconv.Itoa(n) + " more bytes."
			return e
		}
		if err := c.Mem.Reserve(int64(n)); err != nil {
			return err
		}
		held += int64(n)
		return nil
	}
	spaces := func(n int) error {
		if n <= 0 {
			return nil
		}
		if err := grow(n); err != nil {
			return err
		}
		out.WriteString(strings.Repeat(" ", n))
		return nil
	}
	str := func(s string) error {
		if err := grow(len(s)); err != nil {
			return err
		}
		out.WriteString(s)
		return nil
	}
	// appendStr is text_format_append_string: the padding and the string are enlarged one after the other.
	appendStr := func(s string, sp formatSpec) error {
		width, left := sp.width, sp.minus
		if width == 0 {
			return str(s)
		}
		if width < 0 {
			if width == math.MinInt32 {
				return pgerr.New(pgerr.NumericValueOutOfRange, "number is out of range")
			}
			width, left = -width, true
		}
		pad := max(0, width-utf8.RuneCountInString(s))
		if left {
			if err := str(s); err != nil {
				return err
			}
			return spaces(pad)
		}
		if err := spaces(pad); err != nil {
			return err
		}
		return str(s)
	}
	p := &formatParser{s: fmtStr}
	arg := 1 // the next argument position to print
	for ; p.i < len(fmtStr); p.i++ {
		if fmtStr[p.i] != '%' {
			start := p.i
			for p.i+1 < len(fmtStr) && fmtStr[p.i+1] != '%' {
				p.i++
			}
			if err := str(fmtStr[start : p.i+1]); err != nil {
				return nil, err
			}
			continue
		}
		if err := p.advance(); err != nil {
			return nil, err
		}
		if fmtStr[p.i] == '%' {
			if err := str("%"); err != nil {
				return nil, err
			}
			continue
		}
		sp, err := p.spec()
		if err != nil {
			return nil, err
		}
		conv := fmtStr[p.i]
		if conv != 's' && conv != 'I' && conv != 'L' {
			_, size := utf8.DecodeRuneInString(fmtStr[p.i:])
			e := pgerr.New(pgerr.InvalidParameterValue, "unrecognized format() type specifier \"%s\"", fmtStr[p.i:p.i+size])
			e.Hint = `For a single "%" use "%%".`
			return nil, e
		}
		if sp.widthpos >= 0 {
			if sp.widthpos > 0 {
				arg = sp.widthpos
			}
			if arg >= nargs {
				return nil, pgerr.New(pgerr.InvalidParameterValue, "too few arguments for format()")
			}
			v, oid, err := fa.get(arg)
			if err != nil {
				return nil, err
			}
			arg++
			switch {
			case v == nil:
				sp.width = 0
			case oid == pgoid.INT4OID || oid == pgoid.INT2OID:
				sp.width = int(v.(int64))
			default:
				// A less usual type goes through its text, and pg_strtoint32 complains about bad data or overflow.
				s, err := fa.text(v, oid)
				if err != nil {
					return nil, err
				}
				t, err := lookupType(pgoid.INT4OID, c.Env)
				if err != nil {
					return nil, err
				}
				w, err := t.In(s, -1, c.Env)
				if err != nil {
					return nil, err
				}
				sp.width = int(w.(int64))
			}
		}
		if sp.argpos > 0 {
			arg = sp.argpos
		}
		if arg >= nargs {
			return nil, pgerr.New(pgerr.InvalidParameterValue, "too few arguments for format()")
		}
		v, oid, err := fa.get(arg)
		if err != nil {
			return nil, err
		}
		arg++
		if v == nil {
			switch conv {
			case 's':
				err = appendStr("", sp)
			case 'L':
				err = appendStr("NULL", sp)
			default:
				err = pgerr.New(pgerr.NullValueNotAllowed, "null values cannot be formatted as an SQL identifier")
			}
		} else {
			var s string
			if s, err = fa.text(v, oid); err == nil {
				switch conv {
				case 'I':
					s = quoteIdentifier(s)
				case 'L':
					s = quoteLiteral(s)
				}
				err = appendStr(s, sp)
			}
		}
		if err != nil {
			return nil, err
		}
	}
	return out.String(), nil
}

// quoteIdentifier is quote_identifier (ruleutils.c): the name in double quotes unless it is all lower-case
// letters, digits and underscores starting with a letter or underscore, and is no keyword other than an unreserved one.
func quoteIdentifier(s string) string {
	safe := s != "" && (s[0] >= 'a' && s[0] <= 'z' || s[0] == '_')
	for i := 1; safe && i < len(s); i++ {
		safe = s[i] >= 'a' && s[i] <= 'z' || s[i] >= '0' && s[i] <= '9' || s[i] == '_'
	}
	if safe {
		if k := omni.LookupKeyword(s); k == nil || k.Category == omni.UnreservedKeyword {
			return s
		}
	}
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// quoteLiteral is quote_literal_cstr (quote.c): single quotes doubled, and a backslash doubled with an E before the
// opening quote.
func quoteLiteral(s string) string {
	q := strings.ReplaceAll(s, "'", "''")
	if strings.Contains(s, `\`) {
		return `E'` + strings.ReplaceAll(q, `\`, `\\`) + `'`
	}
	return `'` + q + `'`
}
