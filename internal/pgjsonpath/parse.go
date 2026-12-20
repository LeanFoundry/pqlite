package pgjsonpath

import (
	"errors"
	"math/big"
	"strings"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgnum"
)

// bisonStackLimit is YYMAXDEPTH of the generated parser: a parse that needs more states than that fails with
// "memory exhausted".
const bisonStackLimit = 10000

// parser is the parser of jsonpath_gram.y, written as a recursive descent that reads the same tokens as the LALR(1)
// parser does and fails at the same one, so that the text of a syntax error is that of PostgreSQL.
//
// The grammar has expressions (the operands of operators and accessor_expr) and predicates (comparisons, and, or,
// not, exists, starts with, like_regex, is unknown). An opening parenthesis may start either, so the contents of
// parentheses are parsed as "expression or predicate" and the one after the closing parenthesis decides.
type parser struct {
	sc   scanner
	tok  token
	open int // the symbols that the LALR stack holds below the construct being parsed, for the stack limit
}

// Parse is jsonpath_in: it parses the text of a jsonpath and checks what the binary form does (flattenJsonPathParseItem).
// The error is a *pgerr.Error.
func Parse(text string) (*Path, error) {
	p := &parser{sc: scanner{in: text}}
	path, err := p.parse(text)
	if err != nil {
		return nil, err
	}
	f := flattener{}
	if err := f.check(path.Expr, 0, false); err != nil {
		return nil, err
	}
	return path, nil
}

func (p *parser) parse(text string) (*Path, error) {
	if err := p.advance(); err != nil {
		return nil, err
	}
	if p.tok.kind == tEOF {
		return nil, softErr(pgerr.InvalidTextRepresentation, "invalid input syntax for type jsonpath: \"%s\"", text)
	}
	path := &Path{Lax: true}
	switch p.tok.kind {
	case tStrict:
		path.Lax = false
		fallthrough
	case tLax:
		if err := p.shift(false); err != nil {
			return nil, err
		}
	}
	e, _, err := p.exprOrPredicate()
	if err != nil {
		return nil, err
	}
	if p.tok.kind != tEOF {
		return nil, p.syntaxError()
	}
	path.Expr = e
	return path, nil
}

// advance reads the next token.
func (p *parser) advance() error {
	t, err := p.sc.next()
	p.tok = t
	return err
}

// syntaxError is the error of the current token, which the grammar does not allow here.
func (p *parser) syntaxError() error { return syntaxErr("syntax error", p.tok.text) }

// shift consumes the current token and reads the next one. afterOperand says that a complete operand sits on the
// parser stack under the token, which only counts for the stack limit.
func (p *parser) shift(afterOperand bool) error {
	n := 2 + p.open + 1
	if afterOperand {
		n++
	}
	if n >= bisonStackLimit {
		return syntaxErr("memory exhausted", p.tok.text)
	}
	return p.advance()
}

// shiftIn consumes the current token like shift, at a place that has already counted the token and the operand
// under it in p.open.
func (p *parser) shiftIn() error {
	if 2+p.open >= bisonStackLimit {
		return syntaxErr("memory exhausted", p.tok.text)
	}
	return p.advance()
}

// expect consumes a token of the kind, which ends an operand if afterOperand.
func (p *parser) expect(kind tok, afterOperand bool) error {
	if p.tok.kind != kind {
		return p.syntaxError()
	}
	return p.shift(afterOperand)
}

// exprOrPredicate parses expr_or_predicate: the result says whether it is a predicate. It is the whole of a path,
// the contents of parentheses and, for a predicate, the argument of a filter.
func (p *parser) exprOrPredicate() (*Item, bool, error) {
	left, isPred, err := p.unit()
	if err != nil || !isPred {
		return left, isPred, err
	}
	for {
		switch p.tok.kind {
		case tAnd:
			p.open += 2
			if err := p.shiftIn(); err != nil {
				return nil, false, err
			}
			right, err := p.predicate()
			p.open -= 2
			if err != nil {
				return nil, false, err
			}
			left = &Item{Type: And, Left: left, Right: right}
		case tOr:
			p.open += 2
			if err := p.shiftIn(); err != nil {
				return nil, false, err
			}
			right, err := p.andPredicate()
			p.open -= 2
			if err != nil {
				return nil, false, err
			}
			left = &Item{Type: Or, Left: left, Right: right}
		default:
			return left, true, nil
		}
	}
}

// predicate parses a predicate that is not a conjunction or a disjunction, as the operand of AND: if what comes is
// an expression, the token that ends it is the syntax error.
func (p *parser) predicate() (*Item, error) {
	item, isPred, err := p.unit()
	if err != nil {
		return nil, err
	}
	if !isPred {
		return nil, p.syntaxError()
	}
	return item, nil
}

// andPredicate parses a predicate with its conjunctions: the right operand of OR, which AND binds tighter than.
func (p *parser) andPredicate() (*Item, error) {
	left, err := p.predicate()
	if err != nil {
		return nil, err
	}
	for p.tok.kind == tAnd {
		p.open += 2
		if err := p.shiftIn(); err != nil {
			return nil, err
		}
		right, err := p.predicate()
		p.open -= 2
		if err != nil {
			return nil, err
		}
		left = &Item{Type: And, Left: left, Right: right}
	}
	return left, nil
}

// requiredPredicate parses the predicate of a filter and of NOT: exprOrPredicate that must be a predicate.
func (p *parser) requiredPredicate() (*Item, error) {
	item, isPred, err := p.exprOrPredicate()
	if err != nil {
		return nil, err
	}
	if !isPred {
		return nil, p.syntaxError()
	}
	return item, nil
}

// unit parses an expression, or a predicate that is not a conjunction or a disjunction: a delimited predicate, NOT,
// or an expression with the comparison, starts with or like_regex that makes it a predicate.
func (p *parser) unit() (*Item, bool, error) {
	switch p.tok.kind {
	case tNot:
		p.open++
		if err := p.shiftIn(); err != nil {
			return nil, false, err
		}
		item, err := p.delimited()
		p.open--
		if err != nil {
			return nil, false, err
		}
		return &Item{Type: Not, Left: item}, true, nil
	case tExists:
		item, err := p.delimited()
		return item, err == nil, err
	case '(':
		return p.parenthesized()
	}
	left, err := p.expr()
	if err != nil {
		return nil, false, err
	}
	return p.afterExpr(left)
}

// afterExpr makes an expression a predicate if what follows is a comparison, starts with or like_regex.
func (p *parser) afterExpr(left *Item) (*Item, bool, error) {
	typ := ItemType(0)
	switch p.tok.kind {
	case tEqual:
		typ = Equal
	case tNotEqual:
		typ = NotEqual
	case tLess:
		typ = Less
	case tGreater:
		typ = Greater
	case tLessEqual:
		typ = LessOrEqual
	case tGreaterEqual:
		typ = GreaterOrEqual
	case tStarts:
		return p.startsWith(left)
	case tLikeRegex:
		return p.likeRegex(left)
	default:
		return left, false, nil
	}
	p.open += 2
	if err := p.shiftIn(); err != nil {
		return nil, false, err
	}
	right, err := p.expr()
	p.open -= 2
	if err != nil {
		return nil, false, err
	}
	return &Item{Type: typ, Left: left, Right: right}, true, nil
}

func (p *parser) startsWith(left *Item) (*Item, bool, error) {
	p.open += 2
	defer func() { p.open -= 2 }()
	if err := p.shiftIn(); err != nil {
		return nil, false, err
	}
	if err := p.expect(tWith, false); err != nil {
		return nil, false, err
	}
	var right *Item
	switch p.tok.kind {
	case tString:
		right = &Item{Type: String, Str: p.tok.str}
	case tVariable:
		right = &Item{Type: Variable, Str: p.tok.str}
	default:
		return nil, false, p.syntaxError()
	}
	if err := p.shift(false); err != nil {
		return nil, false, err
	}
	return &Item{Type: StartsWith, Left: left, Right: right}, true, nil
}

func (p *parser) likeRegex(left *Item) (*Item, bool, error) {
	p.open += 2
	defer func() { p.open -= 2 }()
	if err := p.shiftIn(); err != nil {
		return nil, false, err
	}
	if p.tok.kind != tString {
		return nil, false, p.syntaxError()
	}
	pattern := p.tok.str
	if err := p.shift(false); err != nil {
		return nil, false, err
	}
	flags := ""
	if p.tok.kind == tFlag {
		if err := p.shift(false); err != nil {
			return nil, false, err
		}
		if p.tok.kind != tString {
			return nil, false, p.syntaxError()
		}
		flags = p.tok.str
		// The rule is reduced before the next token is read.
		item, err := makeLikeRegex(left, pattern, flags)
		if err != nil {
			return nil, false, err
		}
		if err := p.shift(false); err != nil {
			return nil, false, err
		}
		return item, true, nil
	}
	item, err := makeLikeRegex(left, pattern, flags)
	if err != nil {
		return nil, false, err
	}
	return item, true, nil
}

// makeLikeRegex is makeItemLikeRegex: the flags, then the regular expression.
func makeLikeRegex(expr *Item, pattern, flags string) (*Item, error) {
	v := &Item{Type: LikeRegex, Left: expr, Str: pattern}
	for i := 0; i < len(flags); i++ {
		switch flags[i] {
		case 'i':
			v.Flags |= RegexIcase
		case 's':
			v.Flags |= RegexDotall
		case 'm':
			v.Flags |= RegexMline
		case 'x':
			v.Flags |= RegexWspace
		case 'q':
			v.Flags |= RegexQuote
		default:
			e := softErr(pgerr.SyntaxError, "invalid input syntax for type %s", "jsonpath")
			_, n := utf8.DecodeRuneInString(flags[i:])
			e.Detail = "Unrecognized flag character \"" + flags[i:i+n] + "\" in LIKE_REGEX predicate."
			return nil, e
		}
	}
	if _, err := compileRegex(pattern, v.Flags); err != nil {
		return nil, err
	}
	return v, nil
}

// delimited parses delimited_predicate after NOT, or at the start of a unit with EXISTS: "(" predicate ")" or
// EXISTS "(" expr ")".
func (p *parser) delimited() (*Item, error) {
	switch p.tok.kind {
	case tExists:
		if err := p.shift(false); err != nil {
			return nil, err
		}
		if p.tok.kind != '(' {
			return nil, p.syntaxError()
		}
		p.open += 2
		defer func() { p.open -= 2 }()
		if err := p.shiftIn(); err != nil {
			return nil, err
		}
		e, err := p.expr()
		if err != nil {
			return nil, err
		}
		if err := p.expect(')', true); err != nil {
			return nil, err
		}
		return &Item{Type: Exists, Left: e}, nil
	case '(':
		p.open++
		defer func() { p.open-- }()
		if err := p.shiftIn(); err != nil {
			return nil, err
		}
		item, err := p.requiredPredicate()
		if err != nil {
			return nil, err
		}
		if err := p.expect(')', true); err != nil {
			return nil, err
		}
		return item, nil
	}
	return nil, p.syntaxError()
}

// parenthesized parses what starts with a parenthesis where a predicate may be: (predicate), (predicate) is unknown,
// or (expr), either with accessors after it and then an expression that may become a predicate.
func (p *parser) parenthesized() (*Item, bool, error) {
	p.open++
	if err := p.shiftIn(); err != nil {
		return nil, false, err
	}
	inner, isPred, err := p.exprOrPredicate()
	if err != nil {
		return nil, false, err
	}
	if err := p.expect(')', true); err != nil {
		return nil, false, err
	}
	p.open--
	if isPred {
		if p.tok.kind == tIs {
			if err := p.shift(true); err != nil {
				return nil, false, err
			}
			if err := p.expect(tUnknown, false); err != nil {
				return nil, false, err
			}
			return &Item{Type: IsUnknown, Left: inner}, true, nil
		}
		if !isAccessorStart(p.tok.kind) {
			return inner, true, nil
		}
	}
	left, err := p.accessors(inner)
	if err != nil {
		return nil, false, err
	}
	left, err = p.binaryTail(left, 0)
	if err != nil {
		return nil, false, err
	}
	return p.afterExpr(left)
}

func isAccessorStart(k tok) bool { return k == '.' || k == '[' || k == '?' }

// expr parses expr: operands with the binary operators + - * / %, the unary + and -, and parentheses.
func (p *parser) expr() (*Item, error) {
	left, err := p.unary()
	if err != nil {
		return nil, err
	}
	return p.binaryTail(left, 0)
}

// precedence is that of the binary operators of the grammar (%left '+' '-' and %left '*' '/' '%'), 0 for a token
// that is not one.
func precedence(k tok) (ItemType, int) {
	switch k {
	case '+':
		return Add, 1
	case '-':
		return Sub, 1
	case '*':
		return Mul, 2
	case '/':
		return Div, 2
	case '%':
		return Mod, 2
	}
	return 0, 0
}

// binaryTail continues an expression whose first operand is left with the operators of at least minPrec+1.
func (p *parser) binaryTail(left *Item, minPrec int) (*Item, error) {
	for {
		typ, prec := precedence(p.tok.kind)
		if prec == 0 || prec <= minPrec {
			return left, nil
		}
		p.open += 2
		if err := p.shiftIn(); err != nil {
			return nil, err
		}
		right, err := p.unary()
		if err != nil {
			return nil, err
		}
		right, err = p.binaryTail(right, prec)
		p.open -= 2
		if err != nil {
			return nil, err
		}
		left = &Item{Type: typ, Left: left, Right: right}
	}
}

// unary parses an operand: a primary with its accessors, or a unary + or - and its operand.
func (p *parser) unary() (*Item, error) {
	if k := p.tok.kind; k == '+' || k == '-' {
		p.open++
		if err := p.shiftIn(); err != nil {
			return nil, err
		}
		arg, err := p.unary()
		p.open--
		if err != nil {
			return nil, err
		}
		return makeUnary(k, arg), nil
	}
	return p.operand()
}

// makeUnary is makeItemUnary for + and -: a number that stands alone absorbs the sign.
func makeUnary(sign tok, arg *Item) *Item {
	if arg.Type == Numeric && arg.Next == nil {
		if sign == '-' {
			return &Item{Type: Numeric, Num: pgnum.Neg(arg.Num)}
		}
		return arg
	}
	if sign == '-' {
		return &Item{Type: Minus, Left: arg}
	}
	return &Item{Type: Plus, Left: arg}
}

// operand parses accessor_expr or "(" expr ")".
func (p *parser) operand() (*Item, error) {
	var first *Item
	switch p.tok.kind {
	case '(':
		p.open++
		if err := p.shiftIn(); err != nil {
			return nil, err
		}
		inner, isPred, err := p.exprOrPredicate()
		if err != nil {
			return nil, err
		}
		if err := p.expect(')', true); err != nil {
			return nil, err
		}
		p.open--
		if isPred && !isAccessorStart(p.tok.kind) {
			return nil, p.syntaxError()
		}
		if !isAccessorStart(p.tok.kind) {
			return inner, nil
		}
		return p.accessors(inner)
	case tString, tNull, tTrue, tFalse, tNumeric, tInt, tVariable, '$', '@', tLast:
		var err error
		first, err = p.primary()
		if err != nil {
			return nil, err
		}
	default:
		return nil, p.syntaxError()
	}
	return p.accessors(first)
}

// primary consumes a path_primary. A number is made before the next token is read, as the parser reduces scalar_value
// without a lookahead.
func (p *parser) primary() (*Item, error) {
	var item *Item
	switch t := p.tok; t.kind {
	case tString:
		item = &Item{Type: String, Str: t.str}
	case tNull:
		item = &Item{Type: Null}
	case tTrue:
		item = &Item{Type: Bool, Bool: true}
	case tFalse:
		item = &Item{Type: Bool}
	case tNumeric, tInt:
		n, err := numericIn(t.str)
		if err != nil {
			return nil, err
		}
		item = &Item{Type: Numeric, Num: n}
	case tVariable:
		item = &Item{Type: Variable, Str: t.str}
	case '$':
		item = &Item{Type: Root}
	case '@':
		item = &Item{Type: Current}
	case tLast:
		item = &Item{Type: Last}
	}
	return item, p.shift(false)
}

// numericIn is numeric_in on the text of a number token. Its errors are raised even by pg_input_is_valid.
func numericIn(s string) (pgnum.Var, error) {
	n, err := pgnum.Parse(s)
	return n, hardError(err)
}

// hardError marks an error of a function that the parser calls without an error context.
func hardError(err error) error {
	var pe *pgerr.Error
	if errors.As(err, &pe) {
		c := *pe
		c.Input = pgerr.HardInput
		return &c
	}
	return err
}

// strtoint32 is pg_strtoint32 on the text of an INT_P token (decimal, 0x, 0o or 0b, with underscores).
func strtoint32(s string) (int64, error) {
	t := strings.ReplaceAll(s, "_", "")
	base := 10
	if len(t) > 2 && t[0] == '0' {
		switch t[1] | 0x20 {
		case 'x':
			base, t = 16, t[2:]
		case 'o':
			base, t = 8, t[2:]
		case 'b':
			base, t = 2, t[2:]
		}
	}
	n, ok := new(big.Int).SetString(t, base)
	if !ok || !n.IsInt64() || n.Int64() > 1<<31-1 {
		return 0, hardError(pgerr.New(pgerr.NumericValueOutOfRange, "value \"%s\" is out of range for type integer", s))
	}
	return n.Int64(), nil
}

// accessors parses the accessor_ops after first, if any, and appends them to the end of its chain.
func (p *parser) accessors(first *Item) (*Item, error) {
	end := first
	for end.Next != nil {
		end = end.Next
	}
	for isAccessorStart(p.tok.kind) {
		op, err := p.accessor()
		if err != nil {
			return nil, err
		}
		end.Next = op
		end = op
	}
	return first, nil
}

// methods are the keywords that name a method without arguments, which are keys unless "(" follows.
var methods = map[tok]ItemType{
	tAbs: Abs, tSize: Size, tType: TypeMethod, tFloor: Floor, tDouble: Double, tCeiling: Ceiling, tKeyValue: KeyValue,
	tBigint: Bigint, tBoolean: Boolean, tDate: Date, tInteger: Integer, tNumber: Number, tStringFunc: StringMethod,
}

// isKeyName says that the token is a key_name: a word, a string, or any of the keywords.
func isKeyName(k tok) bool {
	return k == tIdent || k == tString || (k >= tTo && k <= tTimestampTz && k != tNumeric && k != tInt &&
		k != tVariable && k != tOr && k != tAnd && k != tNot && k != tLess && k != tLessEqual && k != tEqual &&
		k != tNotEqual && k != tGreaterEqual && k != tGreater && k != tAny)
}

// accessor parses one accessor_op.
func (p *parser) accessor() (*Item, error) {
	p.open++ // the accessor_expr that it follows
	defer func() { p.open-- }()
	switch p.tok.kind {
	case '[':
		return p.arrayAccessor()
	case '?':
		p.open++
		defer func() { p.open-- }()
		if err := p.shift(true); err != nil {
			return nil, err
		}
		if p.tok.kind != '(' {
			return nil, p.syntaxError()
		}
		p.open++
		defer func() { p.open-- }()
		if err := p.shift(false); err != nil {
			return nil, err
		}
		pred, err := p.requiredPredicate()
		if err != nil {
			return nil, err
		}
		if err := p.expect(')', true); err != nil {
			return nil, err
		}
		return &Item{Type: Filter, Left: pred}, nil
	}
	// '.'
	if err := p.shift(true); err != nil {
		return nil, err
	}
	switch k := p.tok.kind; {
	case k == '*':
		return &Item{Type: AnyKey}, p.shift(false)
	case k == tAny:
		return p.anyPath()
	case isKeyName(k):
		kw := p.tok
		if err := p.shift(false); err != nil {
			return nil, err
		}
		if p.tok.kind == '(' {
			if typ, ok := methods[kw.kind]; ok {
				return p.method(typ)
			}
			switch kw.kind {
			case tDecimal:
				return p.decimal()
			case tDatetime:
				return p.datetime(Datetime, true)
			case tTime:
				return p.datetime(Time, false)
			case tTimeTz:
				return p.datetime(TimeTz, false)
			case tTimestamp:
				return p.datetime(Timestamp, false)
			case tTimestampTz:
				return p.datetime(TimestampTz, false)
			}
		}
		return &Item{Type: Key, Str: kw.str}, nil
	}
	return nil, p.syntaxError()
}

// method parses the "()" of a method without arguments.
func (p *parser) method(typ ItemType) (*Item, error) {
	if err := p.shift(false); err != nil {
		return nil, err
	}
	if p.tok.kind != ')' {
		return nil, p.syntaxError()
	}
	return &Item{Type: typ}, p.shift(false)
}

// anyPath parses the rest of .** : the optional levels.
func (p *parser) anyPath() (*Item, error) {
	if err := p.shift(false); err != nil {
		return nil, err
	}
	if p.tok.kind != '{' {
		return &Item{Type: Any, AnyFirst: 0, AnyLast: AnyMax}, nil
	}
	p.open += 2
	defer func() { p.open -= 2 }()
	if err := p.shift(false); err != nil {
		return nil, err
	}
	first, err := p.anyLevel()
	if err != nil {
		return nil, err
	}
	last := first
	if p.tok.kind == tTo {
		if err := p.shift(true); err != nil {
			return nil, err
		}
		if last, err = p.anyLevel(); err != nil {
			return nil, err
		}
	}
	if err := p.expect('}', true); err != nil {
		return nil, err
	}
	return &Item{Type: Any, AnyFirst: first, AnyLast: last}, nil
}

// anyLevel parses any_level: an integer, or last (the bound that is PG_UINT32_MAX).
func (p *parser) anyLevel() (uint32, error) {
	switch p.tok.kind {
	case tInt:
		n, err := strtoint32(p.tok.str)
		if err != nil {
			return 0, err
		}
		return uint32(n), p.shift(false)
	case tLast:
		return AnyMax, p.shift(false)
	}
	return 0, p.syntaxError()
}

// arrayAccessor parses array_accessor: [*] or [index, ...].
func (p *parser) arrayAccessor() (*Item, error) {
	p.open++ // the "["
	defer func() { p.open-- }()
	if err := p.shift(true); err != nil {
		return nil, err
	}
	if p.tok.kind == '*' {
		if err := p.shift(false); err != nil {
			return nil, err
		}
		if err := p.expect(']', false); err != nil {
			return nil, err
		}
		return &Item{Type: AnyArray}, nil
	}
	item := &Item{Type: IndexArray}
	for {
		from, err := p.expr()
		if err != nil {
			return nil, err
		}
		el := Elem{From: from}
		if p.tok.kind == tTo {
			p.open++
			if err := p.shift(true); err != nil {
				return nil, err
			}
			el.To, err = p.expr()
			p.open--
			if err != nil {
				return nil, err
			}
		}
		item.Elems = append(item.Elems, el)
		if p.tok.kind != ',' {
			break
		}
		if err := p.shift(true); err != nil {
			return nil, err
		}
	}
	return item, p.expect(']', true)
}

// decimal parses the arguments of .decimal(precision[, scale]) after the keyword, at the "(".
func (p *parser) decimal() (*Item, error) {
	p.open += 2
	defer func() { p.open -= 2 }()
	if err := p.shift(false); err != nil {
		return nil, err
	}
	var args []*Item
	if p.tok.kind != ')' {
		for {
			arg, err := p.csvElem()
			if err != nil {
				return nil, err
			}
			args = append(args, arg)
			if p.tok.kind != ',' {
				break
			}
			if err := p.shift(true); err != nil {
				return nil, err
			}
		}
	}
	if p.tok.kind != ')' {
		return nil, p.syntaxError()
	}
	if len(args) > 2 {
		e := softErr(pgerr.SyntaxError, "invalid input syntax for type %s", "jsonpath")
		e.Detail = ".decimal() can only have an optional precision[,scale]."
		return nil, e
	}
	item := &Item{Type: Decimal}
	if len(args) > 0 {
		item.Left = args[0]
	}
	if len(args) > 1 {
		item.Right = args[1]
	}
	return item, p.shift(true)
}

// csvElem parses csv_elem: an integer, with an optional sign.
func (p *parser) csvElem() (*Item, error) {
	sign := tok(0)
	if k := p.tok.kind; k == '+' || k == '-' {
		sign = k
		if err := p.shift(false); err != nil {
			return nil, err
		}
	}
	if p.tok.kind != tInt {
		return nil, p.syntaxError()
	}
	n, err := numericIn(p.tok.str)
	if err != nil {
		return nil, err
	}
	item := &Item{Type: Numeric, Num: n}
	if sign != 0 {
		item = makeUnary(sign, item)
	}
	return item, p.shift(true)
}

// datetime parses the argument of .datetime(), .time(), .time_tz(), .timestamp() and .timestamp_tz() at the "(": a
// template string for the first, a precision for the others, in both cases optional.
func (p *parser) datetime(typ ItemType, template bool) (*Item, error) {
	p.open += 2
	defer func() { p.open -= 2 }()
	if err := p.shift(false); err != nil {
		return nil, err
	}
	item := &Item{Type: typ}
	switch {
	case template && p.tok.kind == tString:
		item.Left = &Item{Type: String, Str: p.tok.str}
		if err := p.shift(false); err != nil {
			return nil, err
		}
	case !template && p.tok.kind == tInt:
		n, err := numericIn(p.tok.str)
		if err != nil {
			return nil, err
		}
		item.Left = &Item{Type: Numeric, Num: n}
		if err := p.shift(false); err != nil {
			return nil, err
		}
	}
	if p.tok.kind != ')' {
		return nil, p.syntaxError()
	}
	return item, p.shift(true)
}
