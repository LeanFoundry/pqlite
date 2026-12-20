package analyze

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	omni "github.com/LeanFoundry/pqlite/third_party/omni/parser"
)

// errAt returns an ERROR with the given SQLSTATE and message, positioned at byte offset loc of src
// (parser_errposition): the position is a 1-based character offset, 0 when loc is negative or when
// there is no query string (ALTER TABLE cooks its defaults and checks without one, parse_node.c:111).
// The caller sets Detail and Hint.
func errAt(src, code string, loc int, format string, args ...any) *pgerr.Error {
	e := pgerr.New(code, format, args...)
	if loc >= 0 && src != "" {
		e.Position = utf8.RuneCountInString(src[:min(loc, len(src))]) + 1
	}
	return e
}

// formatTypeBE is format_type_be of format_type.c: the type's name as an error message shows it,
// without a typmod.
func (a *Analyzer) formatTypeBE(ctx context.Context, oid uint32) (string, error) {
	return a.formatTypeExtended(ctx, oid, -1, false)
}

// FormatType is format_type_be (format_type.c:343), which regtypeout (regproc.c:1247) prints a
// regtype with: the type's name as the search path of the Analyzer shows it, without a typmod.
func (a *Analyzer) FormatType(ctx context.Context, oid uint32) (string, error) {
	return a.formatTypeBE(ctx, oid)
}

// FormatTypeWithTypmod is format_type_with_typemod (format_type.c:352).
func (a *Analyzer) FormatTypeWithTypmod(ctx context.Context, oid uint32, typmod int32) (string, error) {
	return a.formatType(ctx, oid, typmod)
}

// formatType is format_type_with_typemod: the name with the typmod, if it is not -1.
func (a *Analyzer) formatType(ctx context.Context, oid uint32, typmod int32) (string, error) {
	return a.formatTypeExtended(ctx, oid, typmod, true)
}

// formatTypeExtended is format_type_extended without the ALLOW_INVALID, INVALID_AS_NULL and
// FORCE_QUALIFY flags; typmodGiven is FORMAT_TYPE_TYPEMOD_GIVEN.
func (a *Analyzer) formatTypeExtended(ctx context.Context, oid uint32, typmod int32, typmodGiven bool) (string, error) {
	missing := func() error { return pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", oid) }
	t, err := a.Cat.Type(ctx, oid)
	if err != nil {
		return "", err
	}
	if t == nil {
		return "", missing()
	}
	// Only a true array whose storage is not plain is shown as element[]: not name, not oidvector.
	isArray := false
	if t.Elem != 0 && t.Subscript == pgoid.F_ARRAY_SUBSCRIPT_HANDLER && t.Storage != 'p' {
		if t, err = a.Cat.Type(ctx, t.Elem); err != nil {
			return "", err
		}
		if t == nil {
			return "", missing()
		}
		isArray = true
	}
	withTypmod := typmodGiven && typmod >= 0
	// A name that gram.y has a production for must print as that production, or the parser
	// would take it for a user type of the same name.
	var buf string
	var base string
	switch t.OID {
	case pgoid.BITOID:
		if withTypmod {
			base = "bit"
		} else if !typmodGiven {
			buf = "bit"
		}
	case pgoid.BOOLOID:
		buf = "boolean"
	case pgoid.BPCHAROID:
		if withTypmod {
			base = "character"
		} else if !typmodGiven {
			buf = "character"
		}
	case pgoid.FLOAT4OID:
		buf = "real"
	case pgoid.FLOAT8OID:
		buf = "double precision"
	case pgoid.INT2OID:
		buf = "smallint"
	case pgoid.INT4OID:
		buf = "integer"
	case pgoid.INT8OID:
		buf = "bigint"
	case pgoid.NUMERICOID:
		base, buf = "numeric", "numeric"
	case pgoid.INTERVALOID:
		base, buf = "interval", "interval"
	case pgoid.TIMEOID:
		base, buf = "time", "time without time zone"
	case pgoid.TIMETZOID:
		base, buf = "time", "time with time zone"
	case pgoid.TIMESTAMPOID:
		base, buf = "timestamp", "timestamp without time zone"
	case pgoid.TIMESTAMPTZOID:
		base, buf = "timestamp", "timestamp with time zone"
	case pgoid.VARBITOID:
		base, buf = "bit varying", "bit varying"
	case pgoid.VARCHAROID:
		base, buf = "character varying", "character varying"
	case pgoid.JSONOID:
		buf = "json"
	}
	switch {
	case withTypmod && base != "":
		if buf, err = a.printTypmod(ctx, base, typmod, t.ModOut); err != nil {
			return "", err
		}
	case buf != "":
	default:
		// The name as the catalog has it, qualified if it is not visible on the search path,
		// quoted if it is not a plain identifier or is a keyword.
		visible, err := a.Cat.TypeID(ctx, a.Path, "", t.Name)
		if err != nil {
			return "", err
		}
		buf = quoteIdentifier(t.Name)
		if visible != t.OID {
			nsp := "pg_temp"
			if t.Namespace != a.Path.Temp {
				n, err := a.Cat.Namespace(ctx, t.Namespace)
				if err != nil {
					return "", err
				}
				nsp = n.Name
			}
			buf = quoteIdentifier(nsp) + "." + buf
		}
		if withTypmod {
			if buf, err = a.printTypmod(ctx, buf, typmod, t.ModOut); err != nil {
				return "", err
			}
		}
	}
	if isArray {
		buf += "[]"
	}
	return buf, nil
}

// printTypmod is printTypmod of format_type.c: the name followed by the typmod as the type's
// typmodout function prints it.
func (a *Analyzer) printTypmod(ctx context.Context, name string, typmod int32, modout uint32) (string, error) {
	if modout == 0 {
		return fmt.Sprintf("%s(%d)", name, typmod), nil
	}
	p, err := a.Cat.Proc(ctx, modout)
	if err != nil {
		return "", err
	}
	if p == nil {
		return "", pgerr.New(pgerr.InternalError, "cache lookup failed for function %d", modout)
	}
	switch p.Name {
	case "varchartypmodout", "bpchartypmodout": // anychar_typmodout
		if typmod > 4 {
			return fmt.Sprintf("%s(%d)", name, typmod-4), nil
		}
		return name, nil
	case "numerictypmodout":
		if typmod >= 4 {
			return fmt.Sprintf("%s(%d,%d)", name, ((typmod-4)>>16)&0xffff, (((typmod-4)&0x7ff)^1024)-1024), nil
		}
		return name, nil
	case "bittypmodout", "varbittypmodout": // anybit_typmodout
		return fmt.Sprintf("%s(%d)", name, typmod), nil
	case "timetypmodout", "timestamptypmodout": // anytime_typmodout, anytimestamp_typmodout
		return fmt.Sprintf("%s(%d) without time zone", name, typmod), nil
	case "timetztypmodout", "timestamptztypmodout":
		return fmt.Sprintf("%s(%d) with time zone", name, typmod), nil
	case "intervaltypmodout":
		return name + intervalTypmodOut(typmod), nil
	}
	return "", pgerr.New(pgerr.InternalError, "unsupported typmodout function %s", p.Name)
}

// intervalTypmodOut is intervaltypmodout of timestamp.c, for typmod >= 0.
func intervalTypmodOut(typmod int32) string {
	fields := (typmod >> 16) & 0x7fff
	precision := typmod & 0xffff
	// INTERVAL_MASK(b) is 1<<b with MONTH 1, YEAR 2, DAY 3, HOUR 10, MINUTE 11, SECOND 12.
	const month, year, day, hour, minute, second = 1 << 1, 1 << 2, 1 << 3, 1 << 10, 1 << 11, 1 << 12
	var s string
	switch fields {
	case year:
		s = " year"
	case month:
		s = " month"
	case day:
		s = " day"
	case hour:
		s = " hour"
	case minute:
		s = " minute"
	case second:
		s = " second"
	case year | month:
		s = " year to month"
	case day | hour:
		s = " day to hour"
	case day | hour | minute:
		s = " day to minute"
	case day | hour | minute | second:
		s = " day to second"
	case hour | minute:
		s = " hour to minute"
	case hour | minute | second:
		s = " hour to second"
	case minute | second:
		s = " minute to second"
	}
	if precision != 0xffff {
		return fmt.Sprintf("%s(%d)", s, precision)
	}
	return s
}

// quoteIdentifier is quote_identifier of ruleutils.c: it quotes a name that is not all lower-case
// letters, digits and underscores starting with a letter or underscore, or is a keyword other
// than an unreserved one.
func quoteIdentifier(s string) string {
	safe := s != "" && (s[0] >= 'a' && s[0] <= 'z' || s[0] == '_')
	for i := 0; i < len(s) && safe; i++ {
		c := s[i]
		safe = c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_'
	}
	if safe {
		if kw := omni.LookupKeyword(s); kw == nil || kw.Category == omni.UnreservedKeyword {
			return s
		}
	}
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// QuoteIdentifier is quote_identifier for the packages that print object names: the analyzer
// quotes type names with it.
func QuoteIdentifier(s string) string { return quoteIdentifier(s) }

// funcSignature is funcname_signature_string of parse_func.c: foo(integer, unknown). The last
// len(argnames) arguments are named: foo(integer, x => unknown).
func (a *Analyzer) funcSignature(ctx context.Context, name string, argnames []string, argtypes []uint32) (string, error) {
	var b strings.Builder
	b.WriteString(name + "(")
	numposargs := len(argtypes) - len(argnames)
	for i, t := range argtypes {
		if i > 0 {
			b.WriteString(", ")
		}
		if i >= numposargs {
			b.WriteString(argnames[i-numposargs] + " => ")
		}
		s, err := a.formatTypeBE(ctx, t)
		if err != nil {
			return "", err
		}
		b.WriteString(s)
	}
	b.WriteByte(')')
	return b.String(), nil
}

// opSignature is op_signature_string of parse_oper.c: "integer + text", or "- text" with no left
// argument (arg1 is 0).
func (a *Analyzer) opSignature(ctx context.Context, op string, arg1, arg2 uint32) (string, error) {
	var b strings.Builder
	if arg1 != 0 {
		s, err := a.formatTypeBE(ctx, arg1)
		if err != nil {
			return "", err
		}
		b.WriteString(s + " ")
	}
	b.WriteString(op)
	s, err := a.formatTypeBE(ctx, arg2)
	if err != nil {
		return "", err
	}
	b.WriteString(" " + s)
	return b.String(), nil
}
