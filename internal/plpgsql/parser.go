package plpgsql

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	omni "github.com/LeanFoundry/pqlite/third_party/omni/parser"
)

// Options controls parsing behavior.
type Options struct {
	// CheckSQLSyntax validates embedded SQL expressions, SQL statements (after
	// redacting INTO clauses), PERFORM queries, and DECLARE SQL type names
	// using the omni SQL parser, matching PostgreSQL's plpgsql_check_syntax.
	CheckSQLSyntax bool
	// FuncName is the name of the function, which labels the namespace of its parameters: EXIT can name it.
	FuncName string
	// RetSet and OutParams say that the function returns a set and that it has OUT, INOUT or TABLE parameters, which
	// decide what RETURN may be followed by (make_return_stmt).
	RetSet, OutParams bool
}

// Parse parses a PL/pgSQL function body or DO block with SQL syntax validation
// enabled (matching PostgreSQL's CREATE FUNCTION validator).
func Parse(src string) (*BlockStmt, error) {
	return ParseWithOptions(src, Options{CheckSQLSyntax: true})
}

// ParseWithOptions parses a PL/pgSQL function body or DO block using opts.
func ParseWithOptions(src string, opts Options) (*BlockStmt, error) {
	p := &parser{
		sc:   newScanner(src),
		opts: opts,
	}
	if opts.FuncName != "" {
		p.labels = []labelEnt{{name: opts.FuncName}}
	}
	return p.parseFunction()
}

const maxNestingDepth = 1000

type parser struct {
	sc     *scanner
	opts   Options
	depth  int
	labels []labelEnt // the labels of the blocks and loops that enclose the statement being read, outermost first
	inArgs bool       // reading the parameters of a cursor: a datatype ends at ',' and ')' as well
}

// labelEnt is a block or a loop, with its label if it has one, as EXIT and CONTINUE see it.
type labelEnt struct {
	name string
	loop bool
}

func (p *parser) enterNesting(loc int) error {
	p.depth++
	if p.depth > maxNestingDepth {
		return &pgerr.Error{
			Severity: "ERROR",
			Code:     pgerr.StatementTooComplex,
			Message:  "stack depth limit exceeded",
			Hint:     pgerr.StackDepthHint,
			Position: p.sc.charPos(loc),
		}
	}
	return nil
}

func (p *parser) leaveNesting() {
	p.depth--
}

// --- Error helpers ---

func (p *parser) syntaxErrAt(tok token, msg string) *pgerr.Error {
	text := tok.rawText(p.sc.src)
	var full string
	if text == "" {
		full = msg + " at end of input"
	} else {
		full = fmt.Sprintf("%s at or near %q", msg, text)
	}
	return &pgerr.Error{
		Severity: "ERROR",
		Code:     pgerr.SyntaxError,
		Message:  full,
		Position: p.sc.charPos(tok.loc),
	}
}

func (p *parser) syntaxErrMsg(loc int, msg string) *pgerr.Error {
	return &pgerr.Error{
		Severity: "ERROR",
		Code:     pgerr.SyntaxError,
		Message:  msg,
		Position: p.sc.charPos(loc),
	}
}

// SemanticError is an error of a grammar action of PL/pgSQL, which PostgreSQL reports without a position: the function
// that is compiling adds the line it is near as the CONTEXT of the error (CompileError). Err keeps the position of the
// statement for the callers that want it.
type SemanticError struct {
	Err  *pgerr.Error
	Line int
}

func (e *SemanticError) Error() string { return e.Err.Error() }
func (e *SemanticError) Unwrap() error { return e.Err }

// CompileError is err as the compilation of the function name reports it: a SemanticError loses its position and
// gets the CONTEXT line of plpgsql_compile_error_callback; any other error is as it was.
func CompileError(err error, name string) error {
	se, ok := err.(*SemanticError)
	if !ok {
		return err
	}
	e := *se.Err
	e.Position = 0
	e.Where = "compilation of PL/pgSQL function \"" + name + "\" near line " + strconv.Itoa(se.Line)
	return &e
}

func (p *parser) semanticErr(loc int, code, msg string) *SemanticError {
	return &SemanticError{Err: &pgerr.Error{Severity: "ERROR", Code: code, Message: msg, Position: p.sc.charPos(loc)}, Line: p.sc.lineOf(loc)}
}

// checkCondition is plpgsql_parse_err_condition for the name of a condition: OTHERS and the names of errcodes.txt.
func (p *parser) checkCondition(name string, loc int) error {
	if name == "others" {
		return nil
	}
	if _, ok := pgerr.ConditionCode(name); !ok {
		return p.semanticErr(loc, pgerr.UndefinedObject, fmt.Sprintf("unrecognized exception condition %q", name))
	}
	return nil
}

// --- Top-level grammar (pl_function) ---

func (p *parser) parseFunction() (*BlockStmt, error) {
	opts, err := p.parseCompOptions()
	if err != nil {
		return nil, err
	}

	tok, err := p.sc.peek(0)
	if err != nil {
		return nil, err
	}
	var label string
	if tok.kind == tokLessLess {
		label, err = p.parseLabel()
		if err != nil {
			return nil, err
		}
	}

	block, err := p.parseBlock(label)
	if err != nil {
		return nil, err
	}
	block.Options = opts

	// Optional trailing semicolon at top level (opt_semi).
	tok, err = p.sc.peek(0)
	if err != nil {
		return nil, err
	}
	if tok.kind == ';' {
		if _, err := p.sc.next(); err != nil {
			return nil, err
		}
		tok, err = p.sc.peek(0)
		if err != nil {
			return nil, err
		}
	}
	if tok.kind != tokEOF {
		return nil, p.syntaxErrAt(tok, "syntax error")
	}
	return block, nil
}

// parseCompOptions parses leading compiler directives (#option dump,
// #print_strict_params on|off, #variable_conflict error|use_variable|use_column).
func (p *parser) parseCompOptions() ([]CompOption, error) {
	var opts []CompOption
	for {
		tok, err := p.sc.peek(0)
		if err != nil {
			return nil, err
		}
		if tok.kind != '#' {
			return opts, nil
		}
		hashTok, _ := p.sc.next()
		nameTok, err := p.sc.next()
		if err != nil {
			return nil, err
		}
		valTok, err := p.sc.next()
		if err != nil {
			return nil, err
		}

		switch {
		case nameTok.isKeyword("option"):
			if !valTok.isKeyword("dump") {
				return nil, p.syntaxErrAt(valTok, "syntax error")
			}
			opts = append(opts, CompOption{
				Name: "option", Value: "dump",
				Offset: hashTok.loc, Line: p.sc.lineOf(hashTok.loc),
			})
		case nameTok.isKeyword("print_strict_params"):
			if !valTok.isIdentLike() {
				return nil, p.syntaxErrAt(valTok, "syntax error")
			}
			if valTok.str != "on" && valTok.str != "off" {
				return nil, p.syntaxErrMsg(valTok.loc, fmt.Sprintf("unrecognized print_strict_params option %s", valTok.rawText(p.sc.src)))
			}
			opts = append(opts, CompOption{
				Name: "print_strict_params", Value: valTok.str,
				Offset: hashTok.loc, Line: p.sc.lineOf(hashTok.loc),
			})
		case nameTok.isKeyword("variable_conflict"):
			if !valTok.isKeyword("error") && !valTok.isKeyword("use_variable") && !valTok.isKeyword("use_column") {
				return nil, p.syntaxErrAt(valTok, "syntax error")
			}
			opts = append(opts, CompOption{
				Name: "variable_conflict", Value: valTok.str,
				Offset: hashTok.loc, Line: p.sc.lineOf(hashTok.loc),
			})
		default:
			return nil, p.syntaxErrAt(nameTok, "syntax error")
		}
	}
}

// parseLabel parses "<< any_identifier >>".
func (p *parser) parseLabel() (string, error) {
	tok, err := p.sc.next()
	if err != nil {
		return "", err
	}
	if tok.kind != tokLessLess {
		return "", p.syntaxErrAt(tok, "syntax error")
	}
	idTok, err := p.sc.next()
	if err != nil {
		return "", err
	}
	if !idTok.isIdentLike() {
		return "", p.syntaxErrAt(idTok, "syntax error")
	}
	gtTok, err := p.sc.next()
	if err != nil {
		return "", err
	}
	if gtTok.kind != tokGreaterGreater {
		return "", p.syntaxErrAt(gtTok, "syntax error")
	}
	return idTok.str, nil
}

// --- Blocks & DECLARE section ---

func (p *parser) parseBlock(label string) (*BlockStmt, error) {
	var decls []*Decl

	tok, err := p.sc.peek(0)
	if err != nil {
		return nil, err
	}
	if err := p.enterNesting(tok.loc); err != nil {
		return nil, err
	}
	defer p.leaveNesting()
	p.labels = append(p.labels, labelEnt{name: label})
	defer func() { p.labels = p.labels[:len(p.labels)-1] }()

	if tok.isKeyword("declare") {
		decls, err = p.parseDeclSection()
		if err != nil {
			return nil, err
		}
	}

	beginTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if !beginTok.isKeyword("begin") {
		return nil, p.syntaxErrAt(beginTok, "syntax error")
	}

	body, err := p.parseStmts()
	if err != nil {
		return nil, err
	}

	var hasExc bool
	var exceptions []*ExceptionHandler
	tok, err = p.sc.peek(0)
	if err != nil {
		return nil, err
	}
	if tok.isKeyword("exception") {
		hasExc = true
		exceptions, err = p.parseExceptionSection()
		if err != nil {
			return nil, err
		}
	}

	endTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if !endTok.isKeyword("end") {
		return nil, p.syntaxErrAt(endTok, "syntax error")
	}

	// Optional end label (opt_label: any_identifier).
	tok, err = p.sc.peek(0)
	if err != nil {
		return nil, err
	}
	if tok.isIdentLike() {
		endLabelTok, _ := p.sc.next()
		if err := p.checkLabels(label, endLabelTok.str, endLabelTok.loc); err != nil {
			return nil, err
		}
	}

	return &BlockStmt{
		Label:        label,
		Decls:        decls,
		Body:         body,
		HasException: hasExc,
		Exceptions:   exceptions,
		Offset:       beginTok.loc,
		Line:         p.sc.lineOf(beginTok.loc),
	}, nil
}

func (p *parser) checkLabels(startLabel, endLabel string, endLoc int) error {
	if endLabel == "" {
		return nil
	}
	if startLabel == "" {
		return p.syntaxErrMsg(endLoc, fmt.Sprintf("end label %q specified for unlabeled block", endLabel))
	}
	if startLabel != endLabel {
		return p.syntaxErrMsg(endLoc, fmt.Sprintf("end label %q differs from block's label %q", endLabel, startLabel))
	}
	return nil
}

func (p *parser) parseDeclSection() ([]*Decl, error) {
	// Consume initial DECLARE.
	if _, err := p.sc.next(); err != nil {
		return nil, err
	}

	var decls []*Decl
	seen := make(map[string]struct{})

	for {
		tok, err := p.sc.peek(0)
		if err != nil {
			return nil, err
		}
		if tok.isKeyword("begin") {
			return decls, nil
		}
		if tok.isKeyword("declare") {
			// Extra DECLARE keywords are allowed (pl_gram.y:489).
			if _, err := p.sc.next(); err != nil {
				return nil, err
			}
			continue
		}
		if tok.kind == tokLessLess {
			// Helpful error matching pl_gram.y:493-503.
			return nil, p.syntaxErrMsg(tok.loc, "block label must be placed before DECLARE, not after")
		}
		if tok.kind == tokEOF {
			return nil, p.syntaxErrAt(tok, "syntax error")
		}

		decl, err := p.parseDeclStmt(seen)
		if err != nil {
			return nil, err
		}
		decls = append(decls, decl)
	}
}

func (p *parser) parseDeclStmt(seen map[string]struct{}) (*Decl, error) {
	nameTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if !nameTok.isIdentLike() {
		return nil, p.syntaxErrAt(nameTok, "syntax error")
	}
	if _, dup := seen[nameTok.str]; dup {
		return nil, p.syntaxErrAt(nameTok, "duplicate declaration")
	}
	seen[nameTok.str] = struct{}{}

	decl := &Decl{
		Name:   nameTok.str,
		Offset: nameTok.loc,
		Line:   p.sc.lineOf(nameTok.loc),
	}

	nextTok, err := p.sc.peek(0)
	if err != nil {
		return nil, err
	}

	// Check ALIAS FOR ...;
	if nextTok.isKeyword("alias") {
		return p.parseDeclAlias(decl)
	}

	// Check [NO SCROLL | SCROLL] CURSOR ...;
	if isCursorStart, err := p.looksLikeCursorDecl(); err != nil {
		return nil, err
	} else if isCursorStart {
		return p.parseDeclCursor(decl)
	}

	// Standard variable declaration:
	// name [CONSTANT] datatype [COLLATE name] [NOT NULL] [(:= | = | DEFAULT) expr] ;
	decl.Kind = DeclVar

	if nextTok.isKeyword("constant") {
		if _, err := p.sc.next(); err != nil {
			return nil, err
		}
		decl.Constant = true
	}

	typ, err := p.readDatatype()
	if err != nil {
		return nil, err
	}
	decl.Type = typ

	// Optional COLLATE <ident[.ident[.ident]]>.
	tok, err := p.sc.peek(0)
	if err != nil {
		return nil, err
	}
	if tok.isKeyword("collate") {
		if _, err := p.sc.next(); err != nil {
			return nil, err
		}
		parts, err := p.parseDottedName(3)
		if err != nil {
			return nil, err
		}
		decl.Collate = parts
		tok, err = p.sc.peek(0)
		if err != nil {
			return nil, err
		}
	}

	// Optional NOT NULL.
	var notNullLoc int
	if tok.isKeyword("not") {
		notTok, _ := p.sc.next()
		notNullLoc = notTok.loc
		nullTok, err := p.sc.next()
		if err != nil {
			return nil, err
		}
		if !nullTok.isKeyword("null") {
			return nil, p.syntaxErrAt(nullTok, "syntax error")
		}
		decl.NotNull = true
		tok, err = p.sc.peek(0)
		if err != nil {
			return nil, err
		}
	}

	// Optional default value: ';' | (':=' | '=' | DEFAULT) expr ';'
	if tok.kind == ';' {
		if _, err := p.sc.next(); err != nil {
			return nil, err
		}
		if decl.NotNull {
			return nil, &pgerr.Error{
				Severity: "ERROR",
				Code:     pgerr.NullValueNotAllowed,
				Message:  fmt.Sprintf("variable %q must have a default value, since it's declared NOT NULL", decl.Name),
				Position: p.sc.charPos(notNullLoc),
			}
		}
		return decl, nil
	}

	if tok.kind == tokColonEquals || tok.kind == '=' || tok.isKeyword("default") {
		if _, err := p.sc.next(); err != nil {
			return nil, err
		}
		expr, err := p.readSQLExpr(';', ";")
		if err != nil {
			return nil, err
		}
		decl.Default = &expr
		return decl, nil
	}

	return nil, p.syntaxErrAt(tok, "syntax error")
}

func (p *parser) parseDeclAlias(decl *Decl) (*Decl, error) {
	decl.Kind = DeclAlias
	// Consume ALIAS.
	if _, err := p.sc.next(); err != nil {
		return nil, err
	}
	forTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if !forTok.isKeyword("for") {
		return nil, p.syntaxErrAt(forTok, "syntax error")
	}

	tok, err := p.sc.peek(0)
	if err != nil {
		return nil, err
	}
	if tok.kind == tokParam {
		paramTok, _ := p.sc.next()
		if paramTok.ival <= 0 {
			return nil, p.syntaxErrAt(paramTok, "syntax error")
		}
		decl.AliasFor = []string{paramTok.str}
		decl.AliasParam = int(paramTok.ival)
	} else {
		parts, err := p.parseDottedName(3)
		if err != nil {
			return nil, err
		}
		decl.AliasFor = parts
	}

	semiTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if semiTok.kind != ';' {
		return nil, p.syntaxErrAt(semiTok, "syntax error")
	}
	return decl, nil
}

func (p *parser) looksLikeCursorDecl() (bool, error) {
	t0, err := p.sc.peek(0)
	if err != nil {
		return false, err
	}
	if t0.isKeyword("cursor") {
		return true, nil
	}
	if t0.isKeyword("scroll") {
		t1, err := p.sc.peek(1)
		if err != nil {
			return false, err
		}
		return t1.isKeyword("cursor"), nil
	}
	if t0.isKeyword("no") {
		t1, err := p.sc.peek(1)
		if err != nil {
			return false, err
		}
		if t1.isKeyword("scroll") {
			t2, err := p.sc.peek(2)
			if err != nil {
				return false, err
			}
			return t2.isKeyword("cursor"), nil
		}
	}
	return false, nil
}

// parseDeclCursor is decl_statement of a cursor (pl_gram.y:540): name [[NO] SCROLL] CURSOR [(name type, ...)] IS|FOR query;
func (p *parser) parseDeclCursor(decl *Decl) (*Decl, error) {
	decl.Kind = DeclCursor
	tok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if tok.isKeyword("no") {
		decl.Scroll = ScrollNo
		if _, err := p.sc.next(); err != nil { // SCROLL
			return nil, err
		}
		tok, err = p.sc.next()
	} else if tok.isKeyword("scroll") {
		decl.Scroll = ScrollYes
		tok, err = p.sc.next()
	}
	if err != nil {
		return nil, err
	}
	if !tok.isKeyword("cursor") {
		return nil, p.syntaxErrAt(tok, "syntax error")
	}

	tok, err = p.sc.peek(0)
	if err != nil {
		return nil, err
	}
	if tok.kind == '(' {
		_, _ = p.sc.next()
		for {
			nameTok, err := p.sc.next()
			if err != nil {
				return nil, err
			}
			if !nameTok.isIdentLike() {
				return nil, p.syntaxErrAt(nameTok, "syntax error")
			}
			p.inArgs = true
			typ, err := p.readDatatype()
			p.inArgs = false
			if err != nil {
				return nil, err
			}
			decl.CursorArgs = append(decl.CursorArgs, CursorArg{Name: nameTok.str, Type: typ})
			end, err := p.sc.next()
			if err != nil {
				return nil, err
			}
			if end.kind == ')' {
				break
			}
			if end.kind != ',' {
				return nil, p.syntaxErrAt(end, "syntax error")
			}
		}
	}

	isFor, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if !isFor.isKeyword("is") && !isFor.isKeyword("for") {
		return nil, p.syntaxErrAt(isFor, "syntax error")
	}

	raw, startLoc, _, err := p.readSQLConstruct([]sqlTerm{{kind: ';'}}, ";", false)
	if err != nil {
		return nil, err
	}
	if p.opts.CheckSQLSyntax {
		if err := p.checkSQL(raw, startLoc, 0); err != nil {
			return nil, err
		}
	}
	decl.CursorQuery = Expr{Raw: raw, SQL: raw, Offset: startLoc, Line: p.sc.lineOf(startLoc)}
	return decl, nil
}

// readDatatype parses a variable datatype in DECLARE: either <ref>%TYPE,
// <ref>%ROWTYPE (with optional array suffix), or a SQL typename (pl_gram.y:2867).
func (p *parser) readDatatype() (TypeRef, error) {
	firstTok, err := p.sc.peek(0)
	if err != nil {
		return TypeRef{}, err
	}
	startLoc := firstTok.loc
	startLine := p.sc.lineOf(startLoc)

	// Check for %TYPE / %ROWTYPE: ident[.ident[.ident]] % (TYPE | ROWTYPE).
	if firstTok.isIdentLike() {
		if tr, ok, err := p.tryReadPercentType(startLoc, startLine); err != nil {
			return TypeRef{}, err
		} else if ok {
			return tr, nil
		}
	}

	// Standard SQL datatype: scan until terminator at paren depth 0.
	parenLevel := 0
	lastEnd := startLoc
	count := 0

	for {
		tok, err := p.sc.peek(0)
		if err != nil {
			return TypeRef{}, err
		}
		if tok.kind == tokEOF {
			if parenLevel != 0 {
				return TypeRef{}, p.syntaxErrAt(tok, "mismatched parentheses")
			}
			return TypeRef{}, p.syntaxErrAt(tok, "incomplete data type declaration")
		}
		if parenLevel == 0 {
			if tok.kind == ';' || tok.kind == '=' || tok.kind == tokColonEquals ||
				tok.isKeyword("collate") || tok.isKeyword("not") || tok.isKeyword("default") ||
				p.inArgs && (tok.kind == ',' || tok.kind == ')') {
				break
			}
		}
		tok, _ = p.sc.next()
		if tok.kind == '(' {
			parenLevel++
		} else if tok.kind == ')' {
			parenLevel--
			if parenLevel < 0 {
				return TypeRef{}, p.syntaxErrAt(tok, "mismatched parentheses")
			}
		}
		lastEnd = tok.end
		count++
	}

	if count == 0 {
		tok, _ := p.sc.peek(0)
		return TypeRef{}, p.syntaxErrAt(tok, "missing data type declaration")
	}

	typeText := strings.TrimSpace(p.sc.src[startLoc:lastEnd])
	if p.opts.CheckSQLSyntax {
		if err := p.checkTypeName(typeText, startLoc); err != nil {
			return TypeRef{}, err
		}
	}

	return TypeRef{
		Kind:   TypeSQL,
		Name:   typeText,
		Offset: startLoc,
		Line:   startLine,
	}, nil
}

func (p *parser) tryReadPercentType(startLoc, startLine int) (TypeRef, bool, error) {
	// Look ahead over ident (. ident){0,2} followed by '%'.
	n := 1 // index 0 is already known to be tokIdent
	for n < 5 {
		tDot, err := p.sc.peek(n)
		if err != nil {
			return TypeRef{}, false, err
		}
		if tDot.kind != '.' {
			break
		}
		tSeg, err := p.sc.peek(n + 1)
		if err != nil {
			return TypeRef{}, false, err
		}
		if !tSeg.isIdentLike() && tSeg.kind != tokReserved {
			return TypeRef{}, false, nil
		}
		n += 2
	}

	tPct, err := p.sc.peek(n)
	if err != nil {
		return TypeRef{}, false, err
	}
	if tPct.kind != '%' {
		return TypeRef{}, false, nil
	}

	// Consume the dotted parts.
	parts := make([]string, 0, (n+1)/2)
	for i := 0; i < n; i++ {
		tok, _ := p.sc.next()
		if i%2 == 0 {
			parts = append(parts, tok.str)
		}
	}
	// Consume '%'.
	_, _ = p.sc.next()

	kwTok, err := p.sc.next()
	if err != nil {
		return TypeRef{}, false, err
	}
	var kind TypeKind
	switch {
	case kwTok.isKeyword("type"):
		kind = TypePercent
	case kwTok.isKeyword("rowtype"):
		kind = TypeRowType
	default:
		return TypeRef{}, false, p.syntaxErrAt(kwTok, "syntax error")
	}

	// Optional array decoration: [ARRAY] ('[' [ICONST] ']')* (pl_gram.y:2950-2967).
	isArray := false
	tok, err := p.sc.peek(0)
	if err != nil {
		return TypeRef{}, false, err
	}
	if tok.isKeyword("array") {
		isArray = true
		_, _ = p.sc.next()
		tok, err = p.sc.peek(0)
		if err != nil {
			return TypeRef{}, false, err
		}
	}
	for tok.kind == '[' {
		isArray = true
		_, _ = p.sc.next()
		tok, err = p.sc.next()
		if err != nil {
			return TypeRef{}, false, err
		}
		if tok.kind == tokIConst {
			tok, err = p.sc.next()
			if err != nil {
				return TypeRef{}, false, err
			}
		}
		if tok.kind != ']' {
			return TypeRef{}, false, p.syntaxErrAt(tok, `syntax error, expected "]"`)
		}
		tok, err = p.sc.peek(0)
		if err != nil {
			return TypeRef{}, false, err
		}
	}

	return TypeRef{
		Kind:    kind,
		Parts:   parts,
		IsArray: isArray,
		Offset:  startLoc,
		Line:    startLine,
	}, true, nil
}

func (p *parser) parseDottedName(maxParts int) ([]string, error) {
	first, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if !first.isIdentLike() {
		return nil, p.syntaxErrAt(first, "syntax error")
	}
	parts := []string{first.str}
	for len(parts) < maxParts {
		tok, err := p.sc.peek(0)
		if err != nil {
			return nil, err
		}
		if tok.kind != '.' {
			break
		}
		_, _ = p.sc.next()
		seg, err := p.sc.next()
		if err != nil {
			return nil, err
		}
		if !seg.isIdentLike() && seg.kind != tokReserved {
			return nil, p.syntaxErrAt(seg, "syntax error")
		}
		parts = append(parts, seg.str)
	}
	return parts, nil
}

// --- Statements (proc_sect / proc_stmt) ---

func (p *parser) parseStmts() ([]Stmt, error) {
	var stmts []Stmt
	for {
		tok, err := p.sc.peek(0)
		if err != nil {
			return nil, err
		}
		if tok.kind == tokEOF {
			return stmts, nil
		}
		// Reserved clause terminators.
		if tok.isKeyword("end") || tok.isKeyword("else") || tok.isKeyword("when") {
			return stmts, nil
		}
		// Unreserved clause terminators (ELSIF/ELSEIF/EXCEPTION), unless they
		// start an assignment to a variable of the same name.
		if tok.isKeyword("elsif") || tok.isKeyword("elseif") || tok.isKeyword("exception") {
			isAssign, err := p.looksLikeAssign()
			if err != nil {
				return nil, err
			}
			if !isAssign {
				return stmts, nil
			}
		}

		stmt, err := p.parseStmt()
		if err != nil {
			return nil, err
		}
		stmts = append(stmts, stmt)
	}
}

func (p *parser) parseStmt() (Stmt, error) {
	tok, err := p.sc.peek(0)
	if err != nil {
		return nil, err
	}

	// Labeled block or loop.
	if tok.kind == tokLessLess {
		return p.parseLabeledStmt()
	}

	// Reserved PL/pgSQL statement starters.
	if tok.kind == tokReserved {
		switch tok.str {
		case "declare", "begin":
			blk, err := p.parseBlock("")
			if err != nil {
				return nil, err
			}
			semi, err := p.sc.next()
			if err != nil {
				return nil, err
			}
			if semi.kind != ';' {
				return nil, p.syntaxErrAt(semi, "syntax error")
			}
			return blk, nil
		case "if":
			return p.parseIf()
		case "null":
			return p.parseNull()
		case "case":
			return p.parseCase()
		case "loop":
			kw, _ := p.sc.next()
			return p.parseLoop("", kw)
		case "while":
			kw, _ := p.sc.next()
			return p.parseWhile("", kw)
		case "for":
			kw, _ := p.sc.next()
			return p.parseFor("", kw)
		case "foreach":
			kw, _ := p.sc.next()
			return p.parseUnsupportedForEach("", kw)
		case "execute":
			kw, _ := p.sc.next()
			return p.parseDynExecute(kw)
		default:
			return nil, p.syntaxErrAt(tok, "syntax error")
		}
	}

	// Assignment check before unreserved PL/pgSQL statement keywords, matching
	// pl_scanner.c:282-284 (a variable named e.g. "return" or "perform" can be
	// assigned to via "return := 1;").
	if tok.kind == tokIdent || tok.kind == tokParam {
		isAssign, err := p.looksLikeAssign()
		if err != nil {
			return nil, err
		}
		if isAssign {
			return p.parseAssign()
		}
	}

	// Unreserved PL/pgSQL statement starters (only when unquoted).
	if tok.kind == tokIdent && !tok.quoted {
		switch tok.str {
		case "perform":
			return p.parsePerform()
		case "return":
			return p.parseReturn()
		case "raise":
			return p.parseRaise()
		case "exit":
			return p.parseExit(false)
		case "continue":
			return p.parseExit(true)
		case "get":
			return p.parseUnsupportedGetDiag()
		case "open":
			kw, _ := p.sc.next()
			return p.parseOpen(kw)
		case "fetch":
			kw, _ := p.sc.next()
			return p.parseFetch(kw, false)
		case "move":
			kw, _ := p.sc.next()
			return p.parseFetch(kw, true)
		case "close":
			kw, _ := p.sc.next()
			return p.parseClose(kw)
		case "assert":
			kw, _ := p.sc.next()
			return p.parseSimpleUnsupported(StmtAssert, "ASSERT", kw)
		case "call":
			kw, _ := p.sc.next()
			return p.parseSimpleUnsupported(StmtCall, "CALL", kw)
		case "do":
			kw, _ := p.sc.next()
			return p.parseSimpleUnsupported(StmtDo, "DO", kw)
		case "commit":
			kw, _ := p.sc.next()
			return p.parseSimpleUnsupported(StmtCommit, "COMMIT", kw)
		case "rollback":
			kw, _ := p.sc.next()
			return p.parseSimpleUnsupported(StmtRollback, "ROLLBACK", kw)
		}
	}

	// Embedded SQL statement (SELECT, INSERT, UPDATE, DELETE, WITH, CREATE, ...). TABLE is not one, as in PL/pgSQL's grammar.
	if tok.isKeyword("table") {
		return nil, p.syntaxErrAt(tok, "syntax error")
	}
	if tok.kind == tokIdent {
		return p.parseExecSQL()
	}

	return nil, p.syntaxErrAt(tok, "syntax error")
}

func (p *parser) parseLabeledStmt() (Stmt, error) {
	label, err := p.parseLabel()
	if err != nil {
		return nil, err
	}
	tok, err := p.sc.peek(0)
	if err != nil {
		return nil, err
	}
	switch {
	case tok.isKeyword("declare") || tok.isKeyword("begin"):
		blk, err := p.parseBlock(label)
		if err != nil {
			return nil, err
		}
		semi, err := p.sc.next()
		if err != nil {
			return nil, err
		}
		if semi.kind != ';' {
			return nil, p.syntaxErrAt(semi, "syntax error")
		}
		return blk, nil
	case tok.isKeyword("loop"):
		kw, _ := p.sc.next()
		return p.parseLoop(label, kw)
	case tok.isKeyword("while"):
		kw, _ := p.sc.next()
		return p.parseWhile(label, kw)
	case tok.isKeyword("for"):
		kw, _ := p.sc.next()
		return p.parseFor(label, kw)
	case tok.isKeyword("foreach"):
		kw, _ := p.sc.next()
		return p.parseUnsupportedForEach(label, kw)
	default:
		return nil, p.syntaxErrAt(tok, "syntax error")
	}
}

// looksLikeAssign peeks ahead from an ident/param token to determine whether
// the statement begins with an assignment LHS:
//
//	ident ('.' word)* ('[' ... ']')* (':=' | '=')
//
// Note: no valid SQL statement in PostgreSQL starts with ident followed by
// ':=', '=', '[', or '.'.
func (p *parser) looksLikeAssign() (bool, error) {
	t1, err := p.sc.peek(1)
	if err != nil {
		return false, err
	}
	if t1.kind == tokColonEquals || t1.kind == '=' || t1.kind == '[' {
		return true, nil
	}
	if t1.kind != '.' {
		return false, nil
	}
	// Walk dotted chain: ident (. word)+
	i := 1
	for {
		td, err := p.sc.peek(i)
		if err != nil {
			return false, err
		}
		if td.kind != '.' {
			return td.kind == tokColonEquals || td.kind == '=' || td.kind == '[', nil
		}
		ts, err := p.sc.peek(i + 1)
		if err != nil {
			return false, err
		}
		if !ts.isIdentLike() && ts.kind != tokReserved {
			return false, nil
		}
		i += 2
	}
}

func (p *parser) parseAssign() (*AssignStmt, error) {
	first, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	target := Target{
		Names:  []string{first.str},
		Offset: first.loc,
		Line:   p.sc.lineOf(first.loc),
	}

	// Leading dotted field chain before any '['.
	for {
		tok, err := p.sc.peek(0)
		if err != nil {
			return nil, err
		}
		if tok.kind != '.' {
			break
		}
		_, _ = p.sc.next()
		seg, err := p.sc.next()
		if err != nil {
			return nil, err
		}
		if !seg.isIdentLike() && seg.kind != tokReserved {
			return nil, p.syntaxErrAt(seg, "syntax error")
		}
		target.Names = append(target.Names, seg.str)
	}

	// Optional subscript / post-subscript indirection: ('[' ... ']' | '.' field)*
	for {
		tok, err := p.sc.peek(0)
		if err != nil {
			return nil, err
		}
		if tok.kind == '[' {
			subStart := tok.loc
			subEnd, err := p.skipBalancedBrackets()
			if err != nil {
				return nil, err
			}
			target.HasSubscript = true
			target.Subscripts = append(target.Subscripts, p.sc.src[subStart:subEnd])
		} else if tok.kind == '.' && target.HasSubscript {
			_, _ = p.sc.next()
			seg, err := p.sc.next()
			if err != nil {
				return nil, err
			}
			if !seg.isIdentLike() && seg.kind != tokReserved {
				return nil, p.syntaxErrAt(seg, "syntax error")
			}
			target.Subscripts = append(target.Subscripts, "."+seg.str)
		} else {
			break
		}
	}

	opTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if opTok.kind != tokColonEquals && opTok.kind != '=' {
		return nil, p.syntaxErrAt(opTok, "syntax error")
	}

	expr, err := p.readSQLExpr(';', ";")
	if err != nil {
		return nil, err
	}
	return &AssignStmt{
		Target: target,
		Expr:   expr,
		Offset: first.loc,
		Line:   p.sc.lineOf(first.loc),
	}, nil
}

func (p *parser) parseIf() (*IfStmt, error) {
	ifTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if err := p.enterNesting(ifTok.loc); err != nil {
		return nil, err
	}
	defer p.leaveNesting()

	cond, err := p.readSQLExprKw("then", "THEN")
	if err != nil {
		return nil, err
	}
	thenBody, err := p.parseStmts()
	if err != nil {
		return nil, err
	}

	stmt := &IfStmt{
		Cond:   cond,
		Then:   thenBody,
		Offset: ifTok.loc,
		Line:   p.sc.lineOf(ifTok.loc),
	}

	for {
		tok, err := p.sc.peek(0)
		if err != nil {
			return nil, err
		}
		if !tok.isKeyword("elsif") && !tok.isKeyword("elseif") {
			break
		}
		elsifTok, _ := p.sc.next()
		eCond, err := p.readSQLExprKw("then", "THEN")
		if err != nil {
			return nil, err
		}
		eBody, err := p.parseStmts()
		if err != nil {
			return nil, err
		}
		stmt.ElsIfs = append(stmt.ElsIfs, ElsIf{
			Cond:   eCond,
			Body:   eBody,
			Offset: elsifTok.loc,
			Line:   p.sc.lineOf(elsifTok.loc),
		})
	}

	tok, err := p.sc.peek(0)
	if err != nil {
		return nil, err
	}
	if tok.isKeyword("else") {
		_, _ = p.sc.next()
		elseBody, err := p.parseStmts()
		if err != nil {
			return nil, err
		}
		stmt.Else = elseBody
	}

	endTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if !endTok.isKeyword("end") {
		return nil, p.syntaxErrAt(endTok, "syntax error")
	}
	endIfTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if !endIfTok.isKeyword("if") {
		return nil, p.syntaxErrAt(endIfTok, "syntax error")
	}
	semiTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if semiTok.kind != ';' {
		return nil, p.syntaxErrAt(semiTok, "syntax error")
	}
	return stmt, nil
}

func (p *parser) parsePerform() (*PerformStmt, error) {
	perfTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}

	raw, startLoc, _, err := p.readSQLConstruct(
		[]sqlTerm{{kind: ';'}},
		";",
		false, // isExpression
	)
	if err != nil {
		return nil, err
	}
	sqlText := "SELECT " + raw
	if p.opts.CheckSQLSyntax {
		if err := p.checkSQL(sqlText, startLoc, len("SELECT ")); err != nil {
			return nil, err
		}
	}
	return &PerformStmt{
		SQL:    sqlText,
		Offset: perfTok.loc,
		Line:   p.sc.lineOf(perfTok.loc),
	}, nil
}

func (p *parser) parseReturn() (Stmt, error) {
	retTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	nextTok, err := p.sc.peek(0)
	if err != nil {
		return nil, err
	}
	if nextTok.kind == tokEOF {
		return nil, p.syntaxErrAt(nextTok, "unexpected end of function definition")
	}
	if nextTok.isKeyword("next") {
		_, _ = p.sc.next()
		return p.parseSimpleUnsupported(StmtReturnNext, "RETURN NEXT", retTok)
	}
	if nextTok.isKeyword("query") {
		_, _ = p.sc.next()
		return p.parseReturnQuery(retTok)
	}
	if nextTok.kind == ';' {
		_, _ = p.sc.next()
		return &ReturnStmt{
			Offset: retTok.loc,
			Line:   p.sc.lineOf(retTok.loc),
		}, nil
	}

	if p.opts.RetSet {
		e := p.dataTypeMismatchAt(nextTok.loc, "RETURN cannot have a parameter in function returning set")
		e.Hint = "Use RETURN NEXT or RETURN QUERY."
		return nil, e
	}
	if p.opts.OutParams {
		return nil, p.dataTypeMismatchAt(nextTok.loc, "RETURN cannot have a parameter in function with OUT parameters")
	}
	expr, err := p.readSQLExpr(';', ";")
	if err != nil {
		return nil, err
	}
	return &ReturnStmt{
		Expr:   &expr,
		Offset: retTok.loc,
		Line:   p.sc.lineOf(retTok.loc),
	}, nil
}

// dataTypeMismatchAt is an error of a grammar action of PL/pgSQL that has a position, as parser_errposition makes it.
func (p *parser) dataTypeMismatchAt(loc int, msg string) *pgerr.Error {
	return &pgerr.Error{Severity: "ERROR", Code: pgerr.DatatypeMismatch, Message: msg, Position: p.sc.charPos(loc)}
}

// parseReturnQuery is make_return_query_stmt after RETURN QUERY: a static query. RETURN QUERY EXECUTE stays unsupported.
func (p *parser) parseReturnQuery(retTok token) (Stmt, error) {
	if !p.opts.RetSet {
		return nil, p.dataTypeMismatchAt(retTok.loc, "cannot use RETURN QUERY in a non-SETOF function")
	}
	first, err := p.sc.peek(0)
	if err != nil {
		return nil, err
	}
	if first.isKeyword("execute") {
		return p.parseSimpleUnsupported(StmtReturnQuery, "RETURN QUERY", retTok)
	}
	raw, startLoc, _, err := p.readSQLConstruct([]sqlTerm{{kind: ';'}}, ";", false)
	if err != nil {
		return nil, err
	}
	if p.opts.CheckSQLSyntax {
		if err := p.checkSQL(raw, startLoc, 0); err != nil {
			return nil, err
		}
	}
	return &ReturnQueryStmt{
		Query:  Expr{Raw: raw, SQL: raw, Offset: startLoc, Line: p.sc.lineOf(startLoc)},
		Offset: retTok.loc,
		Line:   p.sc.lineOf(retTok.loc),
	}, nil
}

func (p *parser) parseNull() (*NullStmt, error) {
	nullTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	semiTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if semiTok.kind != ';' {
		return nil, p.syntaxErrAt(semiTok, "syntax error")
	}
	return &NullStmt{
		Offset: nullTok.loc,
		Line:   p.sc.lineOf(nullTok.loc),
	}, nil
}

// --- RAISE statement (pl_gram.y:1810-1954, 4070-4163) ---

func (p *parser) parseRaise() (*RaiseStmt, error) {
	raiseTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	stmt := &RaiseStmt{
		Level:  RaiseException,
		Offset: raiseTok.loc,
		Line:   p.sc.lineOf(raiseTok.loc),
	}

	tok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if tok.kind == tokEOF {
		return nil, p.syntaxErrAt(tok, "unexpected end of function definition")
	}

	// Bare "RAISE;" re-throws the active exception.
	if tok.kind == ';' {
		stmt.Reraise = true
		return stmt, nil
	}

	// Optional severity level.
	switch {
	case tok.isKeyword("exception"):
		stmt.Level = RaiseException
		tok, err = p.sc.next()
	case tok.isKeyword("warning"):
		stmt.Level = RaiseWarning
		tok, err = p.sc.next()
	case tok.isKeyword("notice"):
		stmt.Level = RaiseNotice
		tok, err = p.sc.next()
	case tok.isKeyword("info"):
		stmt.Level = RaiseInfo
		tok, err = p.sc.next()
	case tok.isKeyword("log"):
		stmt.Level = RaiseLog
		tok, err = p.sc.next()
	case tok.isKeyword("debug"):
		stmt.Level = RaiseDebug
		tok, err = p.sc.next()
	}
	if err != nil {
		return nil, err
	}
	if tok.kind == tokEOF {
		return nil, p.syntaxErrAt(tok, "unexpected end of function definition")
	}

	// Format string, condition name / SQLSTATE, or USING immediately.
	if tok.kind == tokSConst {
		stmt.HasMessage = true
		stmt.Message = tok.str

		tok, err = p.sc.next()
		if err != nil {
			return nil, err
		}
		if tok.kind != ',' && tok.kind != ';' && !tok.isKeyword("using") {
			return nil, p.syntaxErrAt(tok, "syntax error")
		}

		for tok.kind == ',' {
			expr, termTok, err := p.readSQLExprMulti(
				[]sqlTerm{{kind: ','}, {kind: ';'}, {kw: "using"}},
				", or ; or USING",
			)
			if err != nil {
				return nil, err
			}
			stmt.Params = append(stmt.Params, expr)
			tok = termTok
		}
	} else if !tok.isKeyword("using") {
		if tok.isKeyword("sqlstate") {
			codeTok, err := p.sc.next()
			if err != nil {
				return nil, err
			}
			if codeTok.kind != tokSConst {
				return nil, p.syntaxErrAt(codeTok, "syntax error")
			}
			if !isValidSQLState(codeTok.str) {
				return nil, p.syntaxErrAt(codeTok, "invalid SQLSTATE code")
			}
			stmt.CondName = codeTok.str
			stmt.IsSQLState = true
		} else if tok.isIdentLike() {
			if err := p.checkCondition(tok.str, raiseTok.loc); err != nil {
				return nil, err
			}
			stmt.CondName = tok.str
		} else {
			return nil, p.syntaxErrAt(tok, "syntax error")
		}

		tok, err = p.sc.next()
		if err != nil {
			return nil, err
		}
		if tok.kind != ';' && !tok.isKeyword("using") {
			return nil, p.syntaxErrAt(tok, "syntax error")
		}
	}

	if tok.isKeyword("using") {
		opts, err := p.readRaiseOptions()
		if err != nil {
			return nil, err
		}
		stmt.Options = opts
	}

	if err := p.checkRaiseParameters(stmt); err != nil {
		return nil, err
	}
	return stmt, nil
}

func (p *parser) readRaiseOptions() ([]RaiseOption, error) {
	var opts []RaiseOption
	for {
		tok, err := p.sc.next()
		if err != nil {
			return nil, err
		}
		if tok.kind == tokEOF {
			return nil, p.syntaxErrAt(tok, "unexpected end of function definition")
		}

		var kind RaiseOptionKind
		switch {
		case tok.isKeyword("errcode"):
			kind = RaiseOptErrcode
		case tok.isKeyword("message"):
			kind = RaiseOptMessage
		case tok.isKeyword("detail"):
			kind = RaiseOptDetail
		case tok.isKeyword("hint"):
			kind = RaiseOptHint
		case tok.isKeyword("column"):
			kind = RaiseOptColumn
		case tok.isKeyword("constraint"):
			kind = RaiseOptConstraint
		case tok.isKeyword("datatype"):
			kind = RaiseOptDatatype
		case tok.isKeyword("table"):
			kind = RaiseOptTable
		case tok.isKeyword("schema"):
			kind = RaiseOptSchema
		default:
			return nil, p.syntaxErrAt(tok, "unrecognized RAISE statement option")
		}

		eqTok, err := p.sc.next()
		if err != nil {
			return nil, err
		}
		if eqTok.kind != '=' && eqTok.kind != tokColonEquals {
			return nil, p.syntaxErrAt(eqTok, `syntax error, expected "="`)
		}

		expr, termTok, err := p.readSQLExprMulti(
			[]sqlTerm{{kind: ','}, {kind: ';'}},
			", or ;",
		)
		if err != nil {
			return nil, err
		}
		opts = append(opts, RaiseOption{
			Kind:   kind,
			Expr:   expr,
			Offset: tok.loc,
			Line:   p.sc.lineOf(tok.loc),
		})
		if termTok.kind == ';' {
			break
		}
	}
	return opts, nil
}

// checkRaiseParameters matches check_raise_parameters in pl_gram.y:4135-4163.
func (p *parser) checkRaiseParameters(stmt *RaiseStmt) error {
	if !stmt.HasMessage {
		return nil
	}
	expected := 0
	msg := stmt.Message
	for i := 0; i < len(msg); i++ {
		if msg[i] == '%' {
			if i+1 < len(msg) && msg[i+1] == '%' {
				i++ // literal "%%"
			} else {
				expected++
			}
		}
	}
	if expected < len(stmt.Params) {
		return p.semanticErr(stmt.Offset, pgerr.SyntaxError, "too many parameters specified for RAISE")
	}
	if expected > len(stmt.Params) {
		return p.semanticErr(stmt.Offset, pgerr.SyntaxError, "too few parameters specified for RAISE")
	}
	return nil
}

// isValidSQLState checks PostgreSQL's 5-char [0-9A-Z] SQLSTATE rule
// (pl_gram.y:1924-1927, 2416-2419).
func isValidSQLState(s string) bool {
	if len(s) != 5 {
		return false
	}
	for i := 0; i < 5; i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z')) {
			return false
		}
	}
	return true
}

// --- EXCEPTION section (pl_gram.y:2316-2434) ---

func (p *parser) parseExceptionSection() ([]*ExceptionHandler, error) {
	// Consume EXCEPTION.
	if _, err := p.sc.next(); err != nil {
		return nil, err
	}

	var handlers []*ExceptionHandler
	for {
		tok, err := p.sc.peek(0)
		if err != nil {
			return nil, err
		}
		if !tok.isKeyword("when") {
			if len(handlers) == 0 {
				return nil, p.syntaxErrAt(tok, "syntax error")
			}
			return handlers, nil
		}
		whenTok, _ := p.sc.next()

		var conds []Condition
		for {
			cond, err := p.parseExceptionCondition()
			if err != nil {
				return nil, err
			}
			conds = append(conds, cond)

			sep, err := p.sc.peek(0)
			if err != nil {
				return nil, err
			}
			if sep.isKeyword("or") {
				_, _ = p.sc.next()
				continue
			}
			break
		}

		thenTok, err := p.sc.next()
		if err != nil {
			return nil, err
		}
		if !thenTok.isKeyword("then") {
			return nil, p.syntaxErrAt(thenTok, "syntax error")
		}

		body, err := p.parseStmts()
		if err != nil {
			return nil, err
		}

		handlers = append(handlers, &ExceptionHandler{
			Conditions: conds,
			Body:       body,
			Offset:     whenTok.loc,
			Line:       p.sc.lineOf(whenTok.loc),
		})
	}
}

func (p *parser) parseExceptionCondition() (Condition, error) {
	tok, err := p.sc.next()
	if err != nil {
		return Condition{}, err
	}
	if !tok.isIdentLike() {
		return Condition{}, p.syntaxErrAt(tok, "syntax error")
	}
	if tok.isKeyword("sqlstate") {
		codeTok, err := p.sc.next()
		if err != nil {
			return Condition{}, err
		}
		if codeTok.kind != tokSConst {
			return Condition{}, p.syntaxErrAt(codeTok, "syntax error")
		}
		if !isValidSQLState(codeTok.str) {
			return Condition{}, p.syntaxErrAt(codeTok, "invalid SQLSTATE code")
		}
		return Condition{
			Name:       codeTok.str,
			IsSQLState: true,
			Offset:     tok.loc,
			Line:       p.sc.lineOf(tok.loc),
		}, nil
	}
	if err := p.checkCondition(tok.str, tok.loc); err != nil {
		return Condition{}, err
	}
	return Condition{
		Name:   tok.str,
		Offset: tok.loc,
		Line:   p.sc.lineOf(tok.loc),
	}, nil
}

// --- Embedded SQL statements (make_execsql_stmt, pl_gram.y:3028-3190) ---

func (p *parser) parseExecSQL() (*ExecSQLStmt, error) {
	firstTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	startLoc := firstTok.loc
	firstKw := ""
	if !firstTok.quoted {
		firstKw = firstTok.str
	}

	var (
		haveInto     bool
		haveStrict   bool
		targets      []Target
		intoStartLoc = -1
		intoEndLoc   = -1
		parenDepth   int
		beginDepth   int
		inRoutineDef bool
		headerTokens [4]byte
		tokenCount   = 1
		prevTok      = firstTok
		semiTok      token
	)

	if firstKw == "create" {
		headerTokens[0] = 'c'
	}

	for {
		tok, err := p.sc.next()
		if err != nil {
			return nil, err
		}

		// Detect CREATE [OR REPLACE] {FUNCTION|PROCEDURE} so semicolons inside
		// BEGIN ATOMIC ... END do not prematurely end the statement (pl_gram.y:3101).
		if headerTokens[0] == 'c' && tokenCount < len(headerTokens) {
			switch {
			case tok.isKeyword("or"):
				headerTokens[tokenCount] = 'o'
			case !tok.quoted && tok.kind == tokIdent && tok.str == "replace":
				headerTokens[tokenCount] = 'r'
			case !tok.quoted && tok.kind == tokIdent && (tok.str == "function" || tok.str == "procedure"):
				headerTokens[tokenCount] = 'f'
			}
			if headerTokens[1] == 'f' || (headerTokens[1] == 'o' && headerTokens[2] == 'r' && headerTokens[3] == 'f') {
				inRoutineDef = true
			}
			tokenCount++
		}

		if tok.kind == '(' {
			parenDepth++
		} else if tok.kind == ')' && parenDepth > 0 {
			parenDepth--
		}

		if inRoutineDef && parenDepth == 0 {
			if tok.isKeyword("begin") || tok.isKeyword("case") {
				beginDepth++
			} else if tok.isKeyword("end") && beginDepth > 0 {
				beginDepth--
			}
		}

		if tok.kind == ';' && parenDepth == 0 && beginDepth == 0 {
			semiTok = tok
			break
		}
		if tok.kind == tokEOF {
			return nil, p.syntaxErrAt(tok, "unexpected end of function definition")
		}

		if tok.isKeyword("into") {
			// Skip SQL-grammar uses of INTO (pl_gram.y:3139-3144).
			if prevTok.isKeyword("insert") || prevTok.isKeyword("merge") || firstKw == "import" {
				prevTok = tok
				continue
			}
			if haveInto {
				return nil, p.syntaxErrAt(tok, "INTO specified more than once")
			}
			haveInto = true
			intoStartLoc = tok.loc
			var lastEnd int
			var lastTok token
			targets, haveStrict, lastEnd, lastTok, err = p.readIntoTargets()
			if err != nil {
				return nil, err
			}
			intoEndLoc = lastEnd
			prevTok = lastTok
			continue
		}

		prevTok = tok
	}

	var sqlText string
	if haveInto {
		var b strings.Builder
		b.Grow(semiTok.loc - startLoc)
		b.WriteString(p.sc.src[startLoc:intoStartLoc])
		// Replace the INTO [STRICT] target slice with equal-length spaces,
		// preserving '\n' so both byte offsets and line numbers stay aligned.
		redacted := p.sc.src[intoStartLoc:intoEndLoc]
		for i := 0; i < len(redacted); i++ {
			if redacted[i] == '\n' {
				b.WriteByte('\n')
			} else {
				b.WriteByte(' ')
			}
		}
		b.WriteString(p.sc.src[intoEndLoc:semiTok.loc])
		sqlText = b.String()
	} else {
		sqlText = p.sc.src[startLoc:semiTok.loc]
	}

	sqlText = strings.TrimRight(sqlText, " \t\r\n\f\v")

	if p.opts.CheckSQLSyntax {
		if err := p.checkSQL(sqlText, startLoc, 0); err != nil {
			return nil, err
		}
	}

	return &ExecSQLStmt{
		SQL:          sqlText,
		FirstKeyword: firstKw,
		Into:         haveInto,
		Strict:       haveStrict,
		Targets:      targets,
		Offset:       startLoc,
		Line:         p.sc.lineOf(startLoc),
	}, nil
}

// readIntoTargets parses `[STRICT] target [, target ...]` after INTO.
func (p *parser) readIntoTargets() (targets []Target, strict bool, endLoc int, lastTok token, err error) {
	tok, err := p.sc.peek(0)
	if err != nil {
		return nil, false, 0, token{}, err
	}
	if tok.isKeyword("strict") {
		strict = true
		_, _ = p.sc.next()
	}

	for {
		t, end, lt, err := p.readOneIntoTarget()
		if err != nil {
			return nil, false, 0, token{}, err
		}
		targets = append(targets, t)
		endLoc = end
		lastTok = lt

		nextTok, err := p.sc.peek(0)
		if err != nil {
			return nil, false, 0, token{}, err
		}
		if nextTok.kind != ',' {
			break
		}
		_, _ = p.sc.next()
	}
	return targets, strict, endLoc, lastTok, nil
}

func (p *parser) readOneIntoTarget() (Target, int, token, error) {
	first, err := p.sc.next()
	if err != nil {
		return Target{}, 0, token{}, err
	}
	if !first.isIdentLike() && first.kind != tokParam {
		return Target{}, 0, token{}, p.syntaxErrAt(first, "syntax error")
	}
	t := Target{
		Names:  []string{first.str},
		Offset: first.loc,
		Line:   p.sc.lineOf(first.loc),
	}
	lastTok := first
	for {
		tok, err := p.sc.peek(0)
		if err != nil {
			return Target{}, 0, token{}, err
		}
		if tok.kind != '.' {
			break
		}
		_, _ = p.sc.next()
		seg, err := p.sc.next()
		if err != nil {
			return Target{}, 0, token{}, err
		}
		if !seg.isIdentLike() && seg.kind != tokReserved {
			return Target{}, 0, token{}, p.syntaxErrAt(seg, "syntax error")
		}
		t.Names = append(t.Names, seg.str)
		lastTok = seg
	}
	return t, lastTok.end, lastTok, nil
}

// parseDynExecute is stmt_dynexecute (pl_gram.y:2034): the query string ends at INTO, USING or ';', and the clauses may
// come in either order, each once.
func (p *parser) parseDynExecute(kwTok token) (*DynExecStmt, error) {
	q, end, err := p.readSQLExprMulti([]sqlTerm{{kw: "into"}, {kw: "using"}, {kind: ';'}}, "INTO or USING or ;")
	if err != nil {
		return nil, err
	}
	d := &DynExecStmt{Query: q, Offset: kwTok.loc, Line: p.sc.lineOf(kwTok.loc)}
	for end.kind != ';' {
		switch {
		case end.isKeyword("into") && !d.Into:
			d.Into = true
			if d.Targets, d.Strict, _, _, err = p.readIntoTargets(); err != nil {
				return nil, err
			}
			if end, err = p.sc.next(); err != nil {
				return nil, err
			}
		case end.isKeyword("using") && d.Params == nil:
			for {
				var e Expr
				if e, end, err = p.readSQLExprMulti([]sqlTerm{{kind: ','}, {kind: ';'}, {kw: "into"}}, ", or ; or INTO"); err != nil {
					return nil, err
				}
				d.Params = append(d.Params, e)
				if end.kind != ',' {
					break
				}
			}
		default:
			return nil, p.syntaxErrAt(end, "syntax error")
		}
	}
	return d, nil
}

// --- Out-of-scope statements (parsed far enough to find their end cleanly) ---

func (p *parser) parseSimpleUnsupported(kind StmtKind, name string, kwTok token) (*UnsupportedStmt, error) {
	if err := p.skipUntilSemi(); err != nil {
		return nil, err
	}
	return &UnsupportedStmt{
		Kind:   kind,
		Name:   name,
		Offset: kwTok.loc,
		Line:   p.sc.lineOf(kwTok.loc),
	}, nil
}

func (p *parser) parseUnsupportedGetDiag() (*UnsupportedStmt, error) {
	getTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	tok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if tok.isKeyword("current") || tok.isKeyword("stacked") {
		tok, err = p.sc.next()
		if err != nil {
			return nil, err
		}
	}
	if !tok.isKeyword("diagnostics") {
		return nil, p.syntaxErrAt(tok, "syntax error")
	}
	if err := p.skipUntilSemi(); err != nil {
		return nil, err
	}
	return &UnsupportedStmt{
		Kind:   StmtGetDiag,
		Name:   "GET DIAGNOSTICS",
		Offset: getTok.loc,
		Line:   p.sc.lineOf(getTok.loc),
	}, nil
}

// parseLoopBody reads the statements of a loop and END LOOP [label]; that closes it. kwTok is the keyword that starts
// the loop.
func (p *parser) parseLoopBody(label string, kwTok token) ([]Stmt, error) {
	if err := p.enterNesting(kwTok.loc); err != nil {
		return nil, err
	}
	defer p.leaveNesting()
	p.labels = append(p.labels, labelEnt{name: label, loop: true})
	body, err := p.parseStmts()
	p.labels = p.labels[:len(p.labels)-1]
	if err != nil {
		return nil, err
	}
	endTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if !endTok.isKeyword("end") {
		return nil, p.syntaxErrAt(endTok, "syntax error")
	}
	loopTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if !loopTok.isKeyword("loop") {
		return nil, p.syntaxErrAt(loopTok, "syntax error")
	}
	tok, err := p.sc.peek(0)
	if err != nil {
		return nil, err
	}
	if tok.isIdentLike() {
		endLabelTok, _ := p.sc.next()
		if err := p.checkLabels(label, endLabelTok.str, endLabelTok.loc); err != nil {
			return nil, err
		}
	}
	semiTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if semiTok.kind != ';' {
		return nil, p.syntaxErrAt(semiTok, "syntax error")
	}
	return body, nil
}

func (p *parser) parseUnsupportedLoop(kind StmtKind, name, label string, kwTok token) (*UnsupportedStmt, error) {
	if _, err := p.parseLoopBody(label, kwTok); err != nil {
		return nil, err
	}
	return &UnsupportedStmt{
		Kind:   kind,
		Name:   name,
		Label:  label,
		Offset: kwTok.loc,
		Line:   p.sc.lineOf(kwTok.loc),
	}, nil
}

func (p *parser) parseLoop(label string, kwTok token) (*LoopStmt, error) {
	body, err := p.parseLoopBody(label, kwTok)
	if err != nil {
		return nil, err
	}
	return &LoopStmt{Label: label, Body: body, Offset: kwTok.loc, Line: p.sc.lineOf(kwTok.loc)}, nil
}

func (p *parser) parseWhile(label string, kwTok token) (*WhileStmt, error) {
	cond, err := p.readSQLExprKw("loop", "LOOP")
	if err != nil {
		return nil, err
	}
	body, err := p.parseLoopBody(label, kwTok)
	if err != nil {
		return nil, err
	}
	return &WhileStmt{Label: label, Cond: cond, Body: body, Offset: kwTok.loc, Line: p.sc.lineOf(kwTok.loc)}, nil
}

// makeExpr is an expression that was read as raw text, which stands at startLoc, with its syntax checked.
func (p *parser) makeExpr(raw string, startLoc int) (Expr, error) {
	sqlText := "SELECT " + raw
	if p.opts.CheckSQLSyntax {
		if err := p.checkSQL(sqlText, startLoc, len("SELECT ")); err != nil {
			return Expr{}, err
		}
	}
	return Expr{Raw: raw, SQL: sqlText, Offset: startLoc, Line: p.sc.lineOf(startLoc)}, nil
}

// parseFor reads what follows FOR: an integer loop, or a loop over the rows of a query (for_control, pl_gram.y:1400).
// A loop over EXECUTE is out of scope.
func (p *parser) parseFor(label string, kwTok token) (Stmt, error) {
	var targets []Target
	for {
		t, _, _, err := p.readOneIntoTarget()
		if err != nil {
			return nil, err
		}
		targets = append(targets, t)
		tok, err := p.sc.next()
		if err != nil {
			return nil, err
		}
		if tok.isKeyword("in") {
			break
		}
		if tok.kind != ',' {
			return nil, p.syntaxErrAt(tok, "syntax error")
		}
	}
	first, err := p.sc.peek(0)
	if err != nil {
		return nil, err
	}
	line := p.sc.lineOf(kwTok.loc)
	if first.isKeyword("execute") {
		_, _ = p.sc.next()
		return p.parseForDyn(label, kwTok, targets)
	}
	if ok, err := p.looksLikeForCursor(); err != nil {
		return nil, err
	} else if ok {
		return p.parseForCursor(label, kwTok, targets)
	}
	if first.isKeyword("reverse") {
		_, _ = p.sc.next()
		lower, err := p.readSQLExpr(tokDotDot, "..")
		if err != nil {
			return nil, err
		}
		return p.parseForInt(label, kwTok, targets, true, lower)
	}
	raw, startLoc, term, err := p.readSQLConstruct([]sqlTerm{{kind: tokDotDot}, {kw: "loop"}}, "LOOP", true)
	if err != nil {
		return nil, err
	}
	if term.kind == tokDotDot {
		lower, err := p.makeExpr(raw, startLoc)
		if err != nil {
			return nil, err
		}
		return p.parseForInt(label, kwTok, targets, false, lower)
	}
	if p.opts.CheckSQLSyntax {
		if err := p.checkSQL(raw, startLoc, 0); err != nil {
			return nil, err
		}
	}
	body, err := p.parseLoopBody(label, kwTok)
	if err != nil {
		return nil, err
	}
	return &ForQueryStmt{
		Label: label, Targets: targets, Body: body, Offset: kwTok.loc, Line: line,
		Query: Expr{Raw: raw, SQL: raw, Offset: startLoc, Line: p.sc.lineOf(startLoc)},
	}, nil
}

// looksLikeForCursor tells FOR target IN cursor [(arguments)] LOOP from the other loops: a name, then LOOP, or then an
// argument list that LOOP follows. PostgreSQL asks the namespace whether the name is a cursor variable; the text does not.
func (p *parser) looksLikeForCursor() (bool, error) {
	t0, err := p.sc.peek(0)
	if err != nil || !t0.isIdentLike() {
		return false, err
	}
	t1, err := p.sc.peek(1)
	if err != nil {
		return false, err
	}
	if t1.isKeyword("loop") {
		return true, nil
	}
	if t1.kind != '(' {
		return false, nil
	}
	for i, depth := 1, 0; ; i++ {
		t, err := p.sc.peek(i)
		if err != nil {
			return false, err
		}
		switch t.kind {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				t, err := p.sc.peek(i + 1)
				return err == nil && t.isKeyword("loop"), err
			}
		case tokEOF, ';':
			return false, nil
		}
	}
}

// parseForCursor reads the rest of a loop over a cursor, from the name of the cursor.
func (p *parser) parseForCursor(label string, kwTok token, targets []Target) (Stmt, error) {
	ref, err := p.readCursorRef()
	if err != nil {
		return nil, err
	}
	call, err := p.readCursorCall(sqlTerm{kw: "loop"}, "LOOP")
	if err != nil {
		return nil, err
	}
	body, err := p.parseLoopBody(label, kwTok)
	if err != nil {
		return nil, err
	}
	return &ForCursorStmt{Label: label, Targets: targets, Cursor: ref, Call: call, Body: body, Offset: kwTok.loc, Line: p.sc.lineOf(kwTok.loc)}, nil
}

// readCursorRef reads the name of a cursor variable.
func (p *parser) readCursorRef() (CursorRef, error) {
	tok, err := p.sc.next()
	if err != nil {
		return CursorRef{}, err
	}
	if !tok.isIdentLike() {
		return CursorRef{}, p.syntaxErrAt(tok, "syntax error")
	}
	return CursorRef{Name: tok.str, Offset: tok.loc, Line: p.sc.lineOf(tok.loc)}, nil
}

// readCursorCall is read_cursor_args (pl_gram.y:3908) up to the check against the parameters of the cursor, which the
// compiler makes: the optional parenthesized values, each positional or named (name := value, name => value), and then
// the token end, which it consumes. It gives nil for no parentheses.
func (p *parser) readCursorCall(end sqlTerm, expected string) (*CursorCall, error) {
	tok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if end.matches(tok) {
		return nil, nil
	}
	if tok.kind != '(' {
		return nil, p.syntaxErrAt(tok, "syntax error")
	}
	call := &CursorCall{Offset: tok.loc, Line: p.sc.lineOf(tok.loc)}
	for {
		var v CursorValue
		t0, err := p.sc.peek(0)
		if err != nil {
			return nil, err
		}
		t1, err := p.sc.peek(1)
		if err != nil {
			return nil, err
		}
		if t0.isIdentLike() && (t1.kind == tokColonEquals || t1.kind == tokEqualsGreater) {
			v.Name = t0.str
			_, _ = p.sc.next()
			_, _ = p.sc.next()
		}
		v.Line = p.sc.lineOf(t0.loc)
		var term token
		if v.Expr, term, err = p.readSQLExprMulti([]sqlTerm{{kind: ','}, {kind: ')'}}, `," or ")`); err != nil {
			return nil, err
		}
		call.Values = append(call.Values, v)
		if term.kind == ')' {
			break
		}
	}
	if tok, err = p.sc.next(); err != nil {
		return nil, err
	}
	if !end.matches(tok) {
		return nil, p.syntaxErrAt(tok, "syntax error")
	}
	return call, nil
}

// parseOpen is stmt_open (pl_gram.y:2100). A cursor that is bound has no FOR, which the text shows; the compiler
// checks it against the declaration.
func (p *parser) parseOpen(kwTok token) (Stmt, error) {
	ref, err := p.readCursorRef()
	if err != nil {
		return nil, err
	}
	st := &OpenStmt{Cursor: ref, Offset: kwTok.loc, Line: p.sc.lineOf(kwTok.loc)}
	tok, err := p.sc.peek(0)
	if err != nil {
		return nil, err
	}
	if tok.kind == '(' || tok.kind == ';' {
		st.Bound = true
		st.Call, err = p.readCursorCall(sqlTerm{kind: ';'}, ";")
		return st, err
	}
	tok, _ = p.sc.next()
	if tok.isKeyword("no") {
		if tok, err = p.sc.next(); err != nil {
			return nil, err
		}
		if tok.isKeyword("scroll") {
			st.Scroll = ScrollNo
			tok, err = p.sc.next()
		}
	} else if tok.isKeyword("scroll") {
		st.Scroll = ScrollYes
		tok, err = p.sc.next()
	}
	if err != nil {
		return nil, err
	}
	if !tok.isKeyword("for") {
		return nil, p.syntaxErrAt(tok, `syntax error, expected "FOR"`)
	}
	first, err := p.sc.peek(0)
	if err != nil {
		return nil, err
	}
	if first.isKeyword("execute") {
		_, _ = p.sc.next()
		q, term, err := p.readSQLExprMulti([]sqlTerm{{kw: "using"}, {kind: ';'}}, "USING or ;")
		if err != nil {
			return nil, err
		}
		st.Dyn = &q
		for term.isKeyword("using") || term.kind == ',' {
			var e Expr
			if e, term, err = p.readSQLExprMulti([]sqlTerm{{kind: ','}, {kind: ';'}}, ", or ;"); err != nil {
				return nil, err
			}
			st.Params = append(st.Params, e)
		}
		return st, nil
	}
	raw, startLoc, _, err := p.readSQLConstruct([]sqlTerm{{kind: ';'}}, ";", false)
	if err != nil {
		return nil, err
	}
	if p.opts.CheckSQLSyntax {
		if err := p.checkSQL(raw, startLoc, 0); err != nil {
			return nil, err
		}
	}
	st.Query = &Expr{Raw: raw, SQL: raw, Offset: startLoc, Line: p.sc.lineOf(startLoc)}
	return st, nil
}

// parseClose is stmt_close.
func (p *parser) parseClose(kwTok token) (Stmt, error) {
	ref, err := p.readCursorRef()
	if err != nil {
		return nil, err
	}
	if tok, err := p.sc.next(); err != nil {
		return nil, err
	} else if tok.kind != ';' {
		return nil, p.syntaxErrAt(tok, "syntax error")
	}
	return &CloseStmt{Cursor: ref, Offset: kwTok.loc, Line: p.sc.lineOf(kwTok.loc)}, nil
}

// parseFetch is stmt_fetch and stmt_move, with read_fetch_direction and complete_direction (pl_gram.y:2178, 3700). A name
// where the direction goes is the cursor, as T_DATUM is there.
func (p *parser) parseFetch(kwTok token, move bool) (Stmt, error) {
	st := &FetchStmt{Move: move, Dir: FetchForward, Count: 1, Offset: kwTok.loc, Line: p.sc.lineOf(kwTok.loc)}
	multiple := false
	fromIn := []sqlTerm{{kw: "from"}, {kw: "in"}}
	tok, err := p.sc.peek(0)
	if err != nil {
		return nil, err
	}
	if tok.kind == tokEOF {
		return nil, p.syntaxErrMsg(tok.loc, "unexpected end of function definition")
	}
	needFrom := true
	readExpr := func() error {
		e, _, err := p.readSQLExprMulti(fromIn, "FROM or IN")
		st.Expr, needFrom, multiple = &e, false, true
		return err
	}
	complete := func() error { // complete_direction: after FORWARD or BACKWARD
		t, err := p.sc.peek(0)
		if err != nil {
			return err
		}
		switch {
		case t.kind == tokEOF:
			return p.syntaxErrMsg(t.loc, "unexpected end of function definition")
		case t.isKeyword("from") || t.isKeyword("in"):
			_, _ = p.sc.next()
			needFrom = false
		case t.isKeyword("all"):
			_, _ = p.sc.next()
			st.Count, multiple = FetchAll, true
		default:
			return readExpr()
		}
		return nil
	}
	switch {
	case tok.isKeyword("next"):
		_, _ = p.sc.next()
	case tok.isKeyword("prior"):
		_, _ = p.sc.next()
		st.Dir = FetchBackward
	case tok.isKeyword("first"):
		_, _ = p.sc.next()
		st.Dir = FetchAbsolute
	case tok.isKeyword("last"):
		_, _ = p.sc.next()
		st.Dir, st.Count = FetchAbsolute, -1
	case tok.isKeyword("absolute"), tok.isKeyword("relative"):
		_, _ = p.sc.next()
		st.Dir = FetchAbsolute
		if tok.isKeyword("relative") {
			st.Dir = FetchRelative
		}
		if err := readExpr(); err != nil {
			return nil, err
		}
		multiple = false
	case tok.isKeyword("all"):
		_, _ = p.sc.next()
		st.Count, multiple = FetchAll, true
	case tok.isKeyword("forward"):
		_, _ = p.sc.next()
		if err := complete(); err != nil {
			return nil, err
		}
	case tok.isKeyword("backward"):
		_, _ = p.sc.next()
		st.Dir = FetchBackward
		if err := complete(); err != nil {
			return nil, err
		}
	case tok.isKeyword("from") || tok.isKeyword("in"):
		_, _ = p.sc.next()
		needFrom = false
	case tok.isIdentLike():
		needFrom = false // no direction: this is the cursor
	default:
		if err := readExpr(); err != nil {
			return nil, err
		}
	}
	if needFrom {
		if t, err := p.sc.next(); err != nil {
			return nil, err
		} else if !t.isKeyword("from") && !t.isKeyword("in") {
			return nil, p.syntaxErrAt(t, "expected FROM or IN")
		}
	}
	if st.Cursor, err = p.readCursorRef(); err != nil {
		return nil, err
	}
	if move {
		if t, err := p.sc.next(); err != nil {
			return nil, err
		} else if t.kind != ';' {
			return nil, p.syntaxErrAt(t, "syntax error")
		}
		return st, nil
	}
	if t, err := p.sc.next(); err != nil {
		return nil, err
	} else if !t.isKeyword("into") {
		return nil, p.syntaxErrAt(t, "syntax error")
	}
	for {
		t, _, _, err := p.readOneIntoTarget()
		if err != nil {
			return nil, err
		}
		st.Targets = append(st.Targets, t)
		end, err := p.sc.next()
		if err != nil {
			return nil, err
		}
		if end.kind == ';' {
			break
		}
		if end.kind != ',' {
			return nil, p.syntaxErrAt(end, "syntax error")
		}
	}
	if multiple {
		e := pgerr.New(pgerr.FeatureNotSupported, "FETCH statement cannot return multiple rows")
		e.Position = p.sc.charPos(kwTok.loc)
		return nil, e
	}
	return st, nil
}

// parseForDyn reads the rest of a loop over EXECUTE, after the EXECUTE: the query string, the USING values, and the
// body (for_control, pl_gram.y:1420).
func (p *parser) parseForDyn(label string, kwTok token, targets []Target) (Stmt, error) {
	q, term, err := p.readSQLExprMulti([]sqlTerm{{kw: "loop"}, {kw: "using"}}, "LOOP or USING")
	if err != nil {
		return nil, err
	}
	var params []Expr
	if term.isKeyword("using") {
		for {
			var e Expr
			if e, term, err = p.readSQLExprMulti([]sqlTerm{{kind: ','}, {kw: "loop"}}, ", or LOOP"); err != nil {
				return nil, err
			}
			params = append(params, e)
			if term.kind != ',' {
				break
			}
		}
	}
	body, err := p.parseLoopBody(label, kwTok)
	if err != nil {
		return nil, err
	}
	return &ForDynStmt{
		Label: label, Targets: targets, Query: q, Params: params, Body: body, Offset: kwTok.loc, Line: p.sc.lineOf(kwTok.loc),
	}, nil
}

// parseForInt reads the rest of an integer loop, after its lower bound and the "..".
func (p *parser) parseForInt(label string, kwTok token, targets []Target, reverse bool, lower Expr) (Stmt, error) {
	if len(targets) != 1 || len(targets[0].Names) != 1 {
		return nil, p.syntaxErrMsg(targets[0].Offset, "syntax error")
	}
	upper, term, err := p.readSQLExprMulti([]sqlTerm{{kw: "loop"}, {kw: "by"}}, "LOOP")
	if err != nil {
		return nil, err
	}
	var step *Expr
	if term.isKeyword("by") {
		e, err := p.readSQLExprKw("loop", "LOOP")
		if err != nil {
			return nil, err
		}
		step = &e
	}
	// The terminator LOOP is consumed, so the body starts here.
	body, err := p.parseLoopBody(label, kwTok)
	if err != nil {
		return nil, err
	}
	return &ForIntStmt{
		Label: label, Var: targets[0].Names[0], Reverse: reverse, Lower: lower, Upper: upper, Step: step,
		Body: body, Offset: kwTok.loc, Line: p.sc.lineOf(kwTok.loc),
	}, nil
}

func (p *parser) parseUnsupportedForEach(label string, kwTok token) (*UnsupportedStmt, error) {
	if _, err := p.skipUntilKeyword("loop", "LOOP", true); err != nil {
		return nil, err
	}
	return p.parseUnsupportedLoop(StmtForEach, "FOREACH", label, kwTok)
}

// parseExit reads EXIT or CONTINUE (stmt_exit, pl_gram.y:1721) and checks that what it names is there to leave.
func (p *parser) parseExit(isContinue bool) (*ExitStmt, error) {
	kwTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	stmt := &ExitStmt{Continue: isContinue, Offset: kwTok.loc, Line: p.sc.lineOf(kwTok.loc)}
	var labelTok token
	tok, err := p.sc.peek(0)
	if err != nil {
		return nil, err
	}
	if tok.kind != ';' && !tok.isKeyword("when") {
		if !tok.isIdentLike() {
			return nil, p.syntaxErrAt(tok, "syntax error")
		}
		labelTok, _ = p.sc.next()
		stmt.Label = labelTok.str
	}
	tok, err = p.sc.next()
	if err != nil {
		return nil, err
	}
	switch {
	case tok.kind == ';':
	case tok.isKeyword("when"):
		cond, err := p.readSQLExpr(';', ";")
		if err != nil {
			return nil, err
		}
		stmt.Cond = &cond
	default:
		return nil, p.syntaxErrAt(tok, "syntax error")
	}

	if stmt.Label != "" {
		found := -1
		for i := len(p.labels) - 1; i >= 0 && found < 0; i-- {
			if p.labels[i].name == stmt.Label {
				found = i
			}
		}
		if found < 0 {
			return nil, p.syntaxErrMsg(labelTok.loc, fmt.Sprintf("there is no label %q attached to any block or loop enclosing this statement", stmt.Label))
		}
		if isContinue && !p.labels[found].loop {
			return nil, p.syntaxErrMsg(labelTok.loc, fmt.Sprintf("block label %q cannot be used in CONTINUE", stmt.Label))
		}
		return stmt, nil
	}
	for _, l := range p.labels {
		if l.loop {
			return stmt, nil
		}
	}
	if isContinue {
		return nil, p.syntaxErrMsg(kwTok.loc, "CONTINUE cannot be used outside a loop")
	}
	return nil, p.syntaxErrMsg(kwTok.loc, "EXIT cannot be used outside a loop, unless it has a label")
}

// parseCase reads a CASE statement, simple or searched (case_control, pl_gram.y:1620).
func (p *parser) parseCase() (*CaseStmt, error) {
	caseTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if err := p.enterNesting(caseTok.loc); err != nil {
		return nil, err
	}
	defer p.leaveNesting()

	stmt := &CaseStmt{Offset: caseTok.loc, Line: p.sc.lineOf(caseTok.loc)}
	tok, err := p.sc.peek(0)
	if err != nil {
		return nil, err
	}
	if !tok.isKeyword("when") {
		e, whenTok, err := p.readSQLExprMulti([]sqlTerm{{kw: "when"}}, "WHEN")
		if err != nil {
			return nil, err
		}
		stmt.Expr = &e
		// Put WHEN back so the WHEN loop below consumes it.
		p.sc.unread(whenTok)
	}

	for {
		tok, err := p.sc.peek(0)
		if err != nil {
			return nil, err
		}
		if !tok.isKeyword("when") {
			break
		}
		_, _ = p.sc.next()
		cond, err := p.readSQLExprKw("then", "THEN")
		if err != nil {
			return nil, err
		}
		body, err := p.parseStmts()
		if err != nil {
			return nil, err
		}
		stmt.Whens = append(stmt.Whens, CaseWhen{Expr: cond, Body: body, Offset: tok.loc, Line: p.sc.lineOf(tok.loc)})
	}
	if len(stmt.Whens) == 0 {
		tok, _ := p.sc.peek(0)
		return nil, p.syntaxErrAt(tok, "syntax error")
	}

	tok, err = p.sc.peek(0)
	if err != nil {
		return nil, err
	}
	if tok.isKeyword("else") {
		_, _ = p.sc.next()
		stmt.HasElse = true
		if stmt.Else, err = p.parseStmts(); err != nil {
			return nil, err
		}
	}

	endTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if !endTok.isKeyword("end") {
		return nil, p.syntaxErrAt(endTok, "syntax error")
	}
	endCaseTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if !endCaseTok.isKeyword("case") {
		return nil, p.syntaxErrAt(endCaseTok, "syntax error")
	}
	semiTok, err := p.sc.next()
	if err != nil {
		return nil, err
	}
	if semiTok.kind != ';' {
		return nil, p.syntaxErrAt(semiTok, "syntax error")
	}
	return stmt, nil
}

// --- SQL fragment readers (read_sql_construct, pl_gram.y:2756-2860) ---

type sqlTerm struct {
	kind tokKind // non-zero to match exact token kind
	kw   string  // non-empty to match unquoted keyword
}

func (t sqlTerm) matches(tok token) bool {
	if t.kw != "" {
		return tok.isKeyword(t.kw)
	}
	return t.kind != 0 && tok.kind == t.kind
}

func (p *parser) readSQLExpr(untilKind tokKind, expected string) (Expr, error) {
	expr, _, err := p.readSQLExprMulti([]sqlTerm{{kind: untilKind}}, expected)
	return expr, err
}

func (p *parser) readSQLExprKw(untilKw, expected string) (Expr, error) {
	expr, _, err := p.readSQLExprMulti([]sqlTerm{{kw: untilKw}}, expected)
	return expr, err
}

func (p *parser) readSQLExprMulti(terms []sqlTerm, expected string) (Expr, token, error) {
	raw, startLoc, termTok, err := p.readSQLConstruct(terms, expected, true)
	if err != nil {
		return Expr{}, token{}, err
	}
	sqlText := "SELECT " + raw
	if p.opts.CheckSQLSyntax {
		if err := p.checkSQL(sqlText, startLoc, len("SELECT ")); err != nil {
			return Expr{}, token{}, err
		}
	}
	return Expr{
		Raw:    raw,
		SQL:    sqlText,
		Offset: startLoc,
		Line:   p.sc.lineOf(startLoc),
	}, termTok, nil
}

func (p *parser) readSQLConstruct(terms []sqlTerm, expected string, isExpr bool) (string, int, token, error) {
	startLoc := -1
	endLoc := -1
	parenLevel := 0

	for {
		tok, err := p.sc.next()
		if err != nil {
			return "", 0, token{}, err
		}
		if startLoc < 0 {
			startLoc = tok.loc
		}
		if parenLevel == 0 {
			for _, term := range terms {
				if term.matches(tok) {
					if startLoc >= endLoc {
						if isExpr {
							return "", 0, token{}, p.syntaxErrAt(tok, "missing expression")
						}
						return "", 0, token{}, p.syntaxErrAt(tok, "missing SQL statement")
					}
					return p.sc.src[startLoc:endLoc], startLoc, tok, nil
				}
			}
		}

		if tok.kind == '(' || tok.kind == '[' {
			parenLevel++
		} else if tok.kind == ')' || tok.kind == ']' {
			parenLevel--
			if parenLevel < 0 {
				return "", 0, token{}, p.syntaxErrAt(tok, "mismatched parentheses")
			}
		}

		if tok.kind == tokEOF || tok.kind == ';' {
			if parenLevel != 0 {
				return "", 0, token{}, p.syntaxErrAt(tok, "mismatched parentheses")
			}
			if isExpr {
				return "", 0, token{}, p.syntaxErrMsg(tok.loc, fmt.Sprintf("missing %q at end of SQL expression", expected))
			}
			return "", 0, token{}, p.syntaxErrMsg(tok.loc, fmt.Sprintf("missing %q at end of SQL statement", expected))
		}

		endLoc = tok.end
	}
}

func (p *parser) skipUntilSemi() error {
	parenLevel := 0
	for {
		tok, err := p.sc.next()
		if err != nil {
			return err
		}
		if tok.kind == ';' && parenLevel == 0 {
			return nil
		}
		if tok.kind == '(' || tok.kind == '[' {
			parenLevel++
		} else if tok.kind == ')' || tok.kind == ']' {
			parenLevel--
			if parenLevel < 0 {
				return p.syntaxErrAt(tok, "mismatched parentheses")
			}
		}
		if tok.kind == tokEOF {
			if parenLevel != 0 {
				return p.syntaxErrAt(tok, "mismatched parentheses")
			}
			return p.syntaxErrAt(tok, "unexpected end of function definition")
		}
	}
}

func (p *parser) skipUntilKeyword(kw, expected string, isExpr bool) (token, error) {
	parenLevel := 0
	sawToken := false
	for {
		tok, err := p.sc.next()
		if err != nil {
			return token{}, err
		}
		if parenLevel == 0 && tok.isKeyword(kw) {
			if !sawToken {
				if isExpr {
					return token{}, p.syntaxErrAt(tok, "missing expression")
				}
				return token{}, p.syntaxErrAt(tok, "missing SQL statement")
			}
			return tok, nil
		}
		if tok.kind == '(' || tok.kind == '[' {
			parenLevel++
		} else if tok.kind == ')' || tok.kind == ']' {
			parenLevel--
			if parenLevel < 0 {
				return token{}, p.syntaxErrAt(tok, "mismatched parentheses")
			}
		}
		if tok.kind == tokEOF || tok.kind == ';' {
			if parenLevel != 0 {
				return token{}, p.syntaxErrAt(tok, "mismatched parentheses")
			}
			if isExpr {
				return token{}, p.syntaxErrMsg(tok.loc, fmt.Sprintf("missing %q at end of SQL expression", expected))
			}
			return token{}, p.syntaxErrMsg(tok.loc, fmt.Sprintf("missing %q at end of SQL statement", expected))
		}
		sawToken = true
	}
}

func (p *parser) skipBalancedParens() error {
	openTok, err := p.sc.next()
	if err != nil {
		return err
	}
	if openTok.kind != '(' {
		return p.syntaxErrAt(openTok, "syntax error")
	}
	depth := 1
	for depth > 0 {
		tok, err := p.sc.next()
		if err != nil {
			return err
		}
		if tok.kind == tokEOF {
			return p.syntaxErrAt(tok, "mismatched parentheses")
		}
		if tok.kind == '(' {
			depth++
		} else if tok.kind == ')' {
			depth--
		}
	}
	return nil
}

func (p *parser) skipBalancedBrackets() (int, error) {
	openTok, err := p.sc.next()
	if err != nil {
		return 0, err
	}
	if openTok.kind != '[' {
		return 0, p.syntaxErrAt(openTok, "syntax error")
	}
	stack := []tokKind{']'}
	for {
		tok, err := p.sc.next()
		if err != nil {
			return 0, err
		}
		if tok.kind == tokEOF || tok.kind == ';' {
			return 0, p.syntaxErrAt(tok, "mismatched parentheses")
		}
		switch tok.kind {
		case '[':
			stack = append(stack, ']')
		case '(':
			stack = append(stack, ')')
		case ']', ')':
			if stack[len(stack)-1] != tok.kind {
				return 0, p.syntaxErrAt(tok, "mismatched parentheses")
			}
			stack = stack[:len(stack)-1]
			if len(stack) == 0 {
				return tok.end, nil
			}
		}
	}
}

// --- Embedded SQL syntax checks (omni) ---

func (p *parser) checkSQL(sqlText string, baseOffset, prefixLen int) (retErr error) {
	defer func() {
		if r := recover(); r != nil {
			retErr = pgerr.New(pgerr.SyntaxError, "%v", r)
		}
	}()
	_, err := omni.ParseServer(sqlText)
	if err == nil {
		return nil
	}
	return p.transposeOmniErr(err, baseOffset, prefixLen)
}

func (p *parser) checkTypeName(typeText string, baseOffset int) (retErr error) {
	defer func() {
		if r := recover(); r != nil {
			retErr = pgerr.New(pgerr.SyntaxError, "%v", r)
		}
	}()
	_, err := omni.ParseTypeName(typeText)
	if err == nil {
		return nil
	}
	return p.transposeOmniErr(err, baseOffset, 0)
}

func (p *parser) transposeOmniErr(err error, baseOffset, prefixLen int) *pgerr.Error {
	var pe *omni.ParseError
	if !errors.As(err, &pe) {
		return &pgerr.Error{
			Severity: "ERROR",
			Code:     pgerr.SyntaxError,
			Message:  err.Error(),
			Position: p.sc.charPos(baseOffset),
		}
	}
	code := pe.Code
	if code == "" {
		code = pgerr.SyntaxError
	}
	off := baseOffset
	if pe.Position >= prefixLen {
		off = baseOffset + (pe.Position - prefixLen)
	}
	if off > len(p.sc.src) {
		off = len(p.sc.src)
	}
	return &pgerr.Error{
		Severity: "ERROR",
		Code:     code,
		Message:  pe.Message,
		Position: utf8.RuneCountInString(p.sc.src[:off]) + 1,
	}
}
