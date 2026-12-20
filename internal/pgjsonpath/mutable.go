package pgjsonpath

import (
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgfmt"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// The datetime status of an item, JsonPathDatatypeStatus (jsonpath.c:1252).
type dtStatus uint8

const (
	dsNonDateTime      dtStatus = iota // null, bool, numeric, string, array, object
	dsUnknownDateTime                  // unknown datetime type
	dsDateTimeZoned                    // timetz, timestamptz
	dsDateTimeNonZoned                 // time, timestamp, date
)

type mutableCtx struct {
	names   []string
	types   []uint32
	current dtStatus
	lax     bool
	mutable bool
}

// IsMutable is jspIsMutable (jsonpath.c:1273): whether running the path gives a result that depends on a setting, as
// a comparison of a date or time with another that has a different time zone status does. varNames and varTypes are
// the PASSING arguments, by name and type.
func IsMutable(p *Path, varNames []string, varTypes []uint32) bool {
	cx := &mutableCtx{names: varNames, types: varTypes, lax: p.Lax}
	cx.walk(p.Expr)
	return cx.mutable
}

// walk is jspIsMutableWalker (jsonpath.c:1301).
func (cx *mutableCtx) walk(jpi *Item) dtStatus {
	status := dsNonDateTime
	for ; jpi != nil && !cx.mutable; jpi = jpi.Next {
		switch jpi.Type {
		case Root:
		case Current:
			status = cx.current
		case Filter:
			prev := cx.current
			cx.current = status
			cx.walk(jpi.Left)
			cx.current = prev
		case Variable:
			for i, n := range cx.names {
				// strncmp(varname, name, len(name)): the variable name is a prefix of the argument's
				if !strings.HasPrefix(n, jpi.Str) {
					continue
				}
				switch cx.types[i] {
				case pgoid.DATEOID, pgoid.TIMEOID, pgoid.TIMESTAMPOID:
					status = dsDateTimeNonZoned
				case pgoid.TIMETZOID, pgoid.TIMESTAMPTZOID:
					status = dsDateTimeZoned
				default:
					status = dsNonDateTime
				}
				break
			}
		case Equal, NotEqual, Less, Greater, LessOrEqual, GreaterOrEqual:
			l := cx.walk(jpi.Left)
			r := cx.walk(jpi.Right)
			// Comparison of datetime types with different time zone status is mutable.
			if l != dsNonDateTime && r != dsNonDateTime && (l == dsUnknownDateTime || r == dsUnknownDateTime || l != r) {
				cx.mutable = true
			}
		case Not, IsUnknown, Exists, Plus, Minus:
			cx.walk(jpi.Left)
		case And, Or, Add, Sub, Mul, Div, Mod, StartsWith:
			cx.walk(jpi.Left)
			cx.walk(jpi.Right)
		case IndexArray:
			for _, e := range jpi.Elems {
				if e.To != nil {
					cx.walk(e.To)
				}
				cx.walk(e.From)
			}
			if !cx.lax {
				status = dsNonDateTime
			}
		case AnyArray:
			if !cx.lax {
				status = dsNonDateTime
			}
		case Any:
			if jpi.AnyFirst > 0 {
				status = dsNonDateTime
			}
		case Datetime:
			switch {
			case jpi.Left == nil:
				status = dsUnknownDateTime
			case jpi.Left.Type != String:
				status = dsNonDateTime // there will be a runtime error
			default:
				zoned, err := pgfmt.DatetimeFormatHasTZ(jpi.Left.Str)
				switch {
				case err != nil:
					// datetime_format_has_tz raises the error of the template; the path is called mutable and
					// the function that runs it raises the error
					cx.mutable = true
				case zoned:
					status = dsDateTimeZoned
				default:
					status = dsDateTimeNonZoned
				}
			}
		case LikeRegex:
			cx.walk(jpi.Left)
		case Null, String, Numeric, Bool:
		case Key, AnyKey, Subscript, Last, TypeMethod, Size, Abs, Floor, Ceiling, Double, KeyValue, Bigint, Boolean,
			Decimal, Integer, Number, StringMethod:
			status = dsNonDateTime
		case Time, Date, Timestamp, TimeTz, TimestampTz:
			status = dsDateTimeNonZoned
			cx.mutable = true
		}
	}
	return status
}
