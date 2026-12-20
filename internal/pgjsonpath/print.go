package pgjsonpath

import (
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgjson"
)

// flattenDepth is the depth of nested items at which flattenJsonPathParseItem hits check_stack_depth with the default
// max_stack_depth of 2MB: measured on PostgreSQL 18.7 (x86-64) as the input function alone, where $ with 14521
// accessors is accepted and with 14522 is not (a later reading found the edge higher: true up to 14,524, 54001 from 14,526). The limit depends
// on the stack frame of the build. A cast that prints the value as well fails sooner in PostgreSQL, from about
// 13,075 accessors, in jsonpath_out; this port has no such limit.
const flattenDepth = 14522

// flattener checks the tree as flattenJsonPathParseItem does while it writes the binary form.
type flattener struct{}

// check walks the item and what hangs off it in the order of flattenJsonPathParseItem, and returns its first error:
// "@" outside a filter, "last" outside an array subscript, and a tree too deep for the stack.
func (f *flattener) check(item *Item, depth int, inSubscript bool) error {
	return f.item(item, 0, depth, inSubscript)
}

func (f *flattener) item(item *Item, nesting, depth int, inSubscript bool) error {
	for ; item != nil; item = item.Next {
		depth++
		if depth > flattenDepth {
			e := pgerr.New(pgerr.StatementTooComplex, "stack depth limit exceeded")
			e.Hint = pgerr.StackDepthHint
			e.Input = pgerr.HardInput
			return e
		}
		switch item.Type {
		case And, Or, Equal, NotEqual, Less, Greater, LessOrEqual, GreaterOrEqual, Add, Sub, Mul, Div, Mod,
			StartsWith, Decimal:
			if err := f.item(item.Left, nesting, depth, inSubscript); err != nil {
				return err
			}
			if err := f.item(item.Right, nesting, depth, inSubscript); err != nil {
				return err
			}
		case LikeRegex:
			if err := f.item(item.Left, nesting, depth, inSubscript); err != nil {
				return err
			}
		case Filter:
			if err := f.item(item.Left, nesting+1, depth, inSubscript); err != nil {
				return err
			}
		case IsUnknown, Not, Plus, Minus, Exists, Datetime, Time, TimeTz, Timestamp, TimestampTz:
			if err := f.item(item.Left, nesting, depth, inSubscript); err != nil {
				return err
			}
		case Current:
			if nesting <= 0 {
				return softErr(pgerr.SyntaxError, "@ is not allowed in root expressions")
			}
		case Last:
			if !inSubscript {
				return softErr(pgerr.SyntaxError, "LAST is allowed only in array subscripts")
			}
		case IndexArray:
			for _, el := range item.Elems {
				if err := f.item(el.From, nesting, depth, true); err != nil {
					return err
				}
				if err := f.item(el.To, nesting, depth, true); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// String is jsonpath_out: the canonical text of the path.
func (p *Path) String() string {
	var b strings.Builder
	if !p.Lax {
		b.WriteString("strict ")
	}
	printItem(&b, p.Expr, false, true)
	return b.String()
}

// priority is operationPriority: how tightly an operator binds, which says where the output needs parentheses.
func priority(t ItemType) int {
	switch t {
	case Or:
		return 0
	case And:
		return 1
	case Equal, NotEqual, Less, Greater, LessOrEqual, GreaterOrEqual, StartsWith:
		return 2
	case Add, Sub:
		return 3
	case Mul, Div, Mod:
		return 4
	case Plus, Minus:
		return 5
	}
	return 6
}

// operatorNames is jspOperationName for the infix operators.
var operatorNames = map[ItemType]string{
	And: "&&", Or: "||", Equal: "==", NotEqual: "!=", Less: "<", Greater: ">", LessOrEqual: "<=", GreaterOrEqual: ">=",
	Add: "+", Sub: "-", Mul: "*", Div: "/", Mod: "%", StartsWith: "starts with",
}

// methodNames is the text of the accessors that take no arguments.
var methodNames = map[ItemType]string{
	TypeMethod: ".type()", Size: ".size()", Abs: ".abs()", Floor: ".floor()", Ceiling: ".ceiling()",
	Double: ".double()", KeyValue: ".keyvalue()", Bigint: ".bigint()", Boolean: ".boolean()", Date: ".date()",
	Integer: ".integer()", Number: ".number()", StringMethod: ".string()",
}

// argMethodNames is the text before the optional argument of the accessors that have one.
var argMethodNames = map[ItemType]string{
	Datetime: ".datetime(", Time: ".time(", TimeTz: ".time_tz(", Timestamp: ".timestamp(", TimestampTz: ".timestamp_tz(",
}

// printItem is printJsonPathItem: the item and what follows it. inKey is set for an item that follows another in
// the chain, which a key or a wildcard prints with a dot; brackets say whether an operator is enclosed in parentheses.
func printItem(b *strings.Builder, v *Item, inKey, brackets bool) {
	switch v.Type {
	case Null:
		b.WriteString("null")
	case String:
		b.Write(pgjson.AppendEscaped(nil, v.Str))
	case Numeric:
		if v.Next != nil {
			b.WriteByte('(')
		}
		b.WriteString(v.Num.String())
		if v.Next != nil {
			b.WriteByte(')')
		}
	case Bool:
		b.WriteString(strconv.FormatBool(v.Bool))
	case And, Or, Equal, NotEqual, Less, Greater, LessOrEqual, GreaterOrEqual, Add, Sub, Mul, Div, Mod, StartsWith:
		if brackets {
			b.WriteByte('(')
		}
		printItem(b, v.Left, false, priority(v.Left.Type) <= priority(v.Type))
		b.WriteByte(' ')
		b.WriteString(operatorNames[v.Type])
		b.WriteByte(' ')
		printItem(b, v.Right, false, priority(v.Right.Type) <= priority(v.Type))
		if brackets {
			b.WriteByte(')')
		}
	case Not:
		b.WriteString("!(")
		printItem(b, v.Left, false, false)
		b.WriteByte(')')
	case IsUnknown:
		b.WriteByte('(')
		printItem(b, v.Left, false, false)
		b.WriteString(") is unknown")
	case Plus, Minus:
		if brackets {
			b.WriteByte('(')
		}
		if v.Type == Plus {
			b.WriteByte('+')
		} else {
			b.WriteByte('-')
		}
		printItem(b, v.Left, false, priority(v.Left.Type) <= priority(v.Type))
		if brackets {
			b.WriteByte(')')
		}
	case AnyArray:
		b.WriteString("[*]")
	case AnyKey:
		if inKey {
			b.WriteByte('.')
		}
		b.WriteByte('*')
	case IndexArray:
		b.WriteByte('[')
		for i, el := range v.Elems {
			if i > 0 {
				b.WriteByte(',')
			}
			printItem(b, el.From, false, false)
			if el.To != nil {
				b.WriteString(" to ")
				printItem(b, el.To, false, false)
			}
		}
		b.WriteByte(']')
	case Any:
		if inKey {
			b.WriteByte('.')
		}
		first, last := v.AnyFirst, v.AnyLast
		switch {
		case first == 0 && last == AnyMax:
			b.WriteString("**")
		case first == last && first == AnyMax:
			b.WriteString("**{last}")
		case first == last:
			b.WriteString("**{" + strconv.FormatUint(uint64(first), 10) + "}")
		case first == AnyMax:
			b.WriteString("**{last to " + strconv.FormatUint(uint64(last), 10) + "}")
		case last == AnyMax:
			b.WriteString("**{" + strconv.FormatUint(uint64(first), 10) + " to last}")
		default:
			b.WriteString("**{" + strconv.FormatUint(uint64(first), 10) + " to " + strconv.FormatUint(uint64(last), 10) + "}")
		}
	case Key:
		if inKey {
			b.WriteByte('.')
		}
		b.Write(pgjson.AppendEscaped(nil, v.Str))
	case Current:
		b.WriteByte('@')
	case Root:
		b.WriteByte('$')
	case Variable:
		b.WriteByte('$')
		b.Write(pgjson.AppendEscaped(nil, v.Str))
	case Filter:
		b.WriteString("?(")
		printItem(b, v.Left, false, false)
		b.WriteByte(')')
	case Exists:
		b.WriteString("exists (")
		printItem(b, v.Left, false, false)
		b.WriteByte(')')
	case Last:
		b.WriteString("last")
	case LikeRegex:
		if brackets {
			b.WriteByte('(')
		}
		printItem(b, v.Left, false, priority(v.Left.Type) <= priority(v.Type))
		b.WriteString(" like_regex ")
		b.Write(pgjson.AppendEscaped(nil, v.Str))
		if v.Flags != 0 {
			b.WriteString(" flag \"")
			for _, f := range []struct {
				bit uint32
				c   byte
			}{{RegexIcase, 'i'}, {RegexDotall, 's'}, {RegexMline, 'm'}, {RegexWspace, 'x'}, {RegexQuote, 'q'}} {
				if v.Flags&f.bit != 0 {
					b.WriteByte(f.c)
				}
			}
			b.WriteByte('"')
		}
		if brackets {
			b.WriteByte(')')
		}
	case Decimal:
		b.WriteString(".decimal(")
		if v.Left != nil {
			printItem(b, v.Left, false, false)
		}
		if v.Right != nil {
			b.WriteByte(',')
			printItem(b, v.Right, false, false)
		}
		b.WriteByte(')')
	default:
		if s, ok := methodNames[v.Type]; ok {
			b.WriteString(s)
			break
		}
		b.WriteString(argMethodNames[v.Type])
		if v.Left != nil {
			printItem(b, v.Left, false, false)
		}
		b.WriteByte(')')
	}
	if v.Next != nil {
		printItem(b, v.Next, true, true)
	}
}
