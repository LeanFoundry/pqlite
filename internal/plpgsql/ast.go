// Package plpgsql implements a standalone scanner and recursive-descent parser
// for PostgreSQL's PL/pgSQL procedural language, following PostgreSQL 18.7's
// pl_scanner.c and pl_gram.y.
package plpgsql

import "strings"

// LineOf returns the 1-based line number of byte offset loc in src, matching
// PostgreSQL 18.7's plpgsql_location_to_lineno (pl_scanner.c:572-603).
//
// Line numbering starts at 1 at offset 0 of the raw function body (leading
// newlines are NOT stripped) and increments on each '\n' byte strictly before
// loc. A negative loc returns 0.
func LineOf(src string, loc int) int {
	if loc < 0 {
		return 0
	}
	if loc > len(src) {
		loc = len(src)
	}
	return 1 + strings.Count(src[:loc], "\n")
}

// LineOfCharPos returns the 1-based line number of 1-based rune (character)
// position pos in src (such as pgerr.Error.Position). A pos <= 0 returns 0.
func LineOfCharPos(src string, pos int) int {
	if pos <= 0 {
		return 0
	}
	line := 1
	charIdx := 1
	for _, r := range src {
		if charIdx >= pos {
			break
		}
		if r == '\n' {
			line++
		}
		charIdx++
	}
	return line
}

// StmtKind identifies every PL/pgSQL statement kind, including reserved kinds
// for out-of-scope statements parsed into *UnsupportedStmt.
type StmtKind int

const (
	StmtUnknown StmtKind = iota

	// In-scope statements.
	StmtBlock
	StmtAssign
	StmtIf
	StmtPerform
	StmtExecSQL
	StmtReturn
	StmtRaise
	StmtNull
	StmtCase
	StmtLoop
	StmtWhile
	StmtForI
	StmtForS
	StmtExit
	StmtContinue

	// Reserved out-of-scope statement kinds (represented by *UnsupportedStmt), except StmtFor, which is FOR over EXECUTE (*ForDynStmt).
	StmtFor
	StmtForEach
	StmtReturnNext
	StmtReturnQuery
	StmtDynExecute
	StmtGetDiag
	StmtOpen
	StmtFetch
	StmtMove
	StmtClose
	StmtAssert
	StmtCall
	StmtDo
	StmtCommit
	StmtRollback
	StmtForC
)

// String returns the PostgreSQL statement type name (matching
// plpgsql_stmt_typename in pl_funcs.c where applicable).
func (k StmtKind) String() string {
	switch k {
	case StmtBlock:
		return "statement block"
	case StmtAssign:
		return "assignment"
	case StmtIf:
		return "IF"
	case StmtPerform:
		return "PERFORM"
	case StmtExecSQL:
		return "SQL statement"
	case StmtReturn:
		return "RETURN"
	case StmtRaise:
		return "RAISE"
	case StmtNull:
		return "NULL"
	case StmtCase:
		return "CASE"
	case StmtLoop:
		return "LOOP"
	case StmtWhile:
		return "WHILE"
	case StmtForI:
		return "FOR with integer loop variable"
	case StmtForS:
		return "FOR over SELECT rows"
	case StmtForC:
		return "FOR over cursor"
	case StmtFor:
		return "FOR over EXECUTE statement"
	case StmtForEach:
		return "FOREACH"
	case StmtExit:
		return "EXIT"
	case StmtContinue:
		return "CONTINUE"
	case StmtReturnNext:
		return "RETURN NEXT"
	case StmtReturnQuery:
		return "RETURN QUERY"
	case StmtDynExecute:
		return "EXECUTE"
	case StmtGetDiag:
		return "GET DIAGNOSTICS"
	case StmtOpen:
		return "OPEN"
	case StmtFetch:
		return "FETCH"
	case StmtMove:
		return "MOVE"
	case StmtClose:
		return "CLOSE"
	case StmtAssert:
		return "ASSERT"
	case StmtCall:
		return "CALL"
	case StmtDo:
		return "DO"
	case StmtCommit:
		return "COMMIT"
	case StmtRollback:
		return "ROLLBACK"
	default:
		return "UNKNOWN"
	}
}

// Stmt is implemented by all PL/pgSQL statement AST nodes.
type Stmt interface {
	stmtNode()
	StmtKind() StmtKind
	StmtLine() int
	StmtOffset() int
}

// Expr is an embedded SQL expression cut from the PL/pgSQL source.
// Raw is the original expression text; SQL is "SELECT " + Raw.
type Expr struct {
	Raw    string
	SQL    string
	Offset int // byte offset of the first token of Raw in the body source
	Line   int // 1-based line number of Offset
}

// Target is an assignment LHS or INTO target variable reference, such as
// "v", "r.col", "NEW.updated_at", "lbl.r.col", or "arr[i]".
type Target struct {
	Names        []string // dotted identifier chain before any subscript
	HasSubscript bool     // true if any '[' ... ']' subscript indirection was present
	Subscripts   []string // raw indirection fragments starting at the first '['
	Offset       int
	Line         int
}

// CompOption represents a leading PL/pgSQL compiler directive (#option,
// #print_strict_params, #variable_conflict).
type CompOption struct {
	Name   string // "option", "print_strict_params", "variable_conflict"
	Value  string // e.g. "dump", "on", "off", "error", "use_variable", "use_column"
	Offset int
	Line   int
}

// DeclKind classifies a declaration in a DECLARE section.
type DeclKind int

const (
	DeclVar DeclKind = iota
	DeclAlias
	DeclCursor // out-of-scope cursor declaration; parsed to ';'
)

// TypeKind classifies a variable's declared type.
type TypeKind int

const (
	TypeSQL     TypeKind = iota // standard SQL type name (including "record", composites, arrays)
	TypePercent                 // <ref>%TYPE
	TypeRowType                 // <ref>%ROWTYPE
)

// TypeRef is the type specification in a variable declaration.
type TypeRef struct {
	Kind    TypeKind
	Name    string   // raw SQL type text for TypeSQL (e.g. "integer", "varchar(20)", "record")
	Parts   []string // identifier parts for TypePercent / TypeRowType (e.g. ["tbl", "col"])
	IsArray bool     // true if %TYPE or %ROWTYPE has trailing ARRAY or [...] decoration
	Offset  int
	Line    int
}

// IsRecord reports whether t declares an untyped PL/pgSQL record variable.
func (t TypeRef) IsRecord() bool {
	return t.Kind == TypeSQL && strings.EqualFold(strings.TrimSpace(t.Name), "record")
}

// Decl is one declaration item in a DECLARE section.
type Decl struct {
	Kind       DeclKind
	Name       string   // declared identifier
	Constant   bool     // CONSTANT modifier
	Type       TypeRef  // for DeclVar
	Collate    []string // optional COLLATE name parts
	NotNull    bool     // NOT NULL modifier
	Default    *Expr    // optional initializer (:=, =, or DEFAULT)
	AliasFor   []string // for DeclAlias: target name parts (e.g. ["$1"] or ["var"] or ["lbl", "var"])
	AliasParam int      // for DeclAlias: >0 when ALIAS FOR $n, else 0

	// For DeclCursor, a bound cursor: its scroll option, its parameters and its query.
	Scroll      Scroll
	CursorArgs  []CursorArg
	CursorQuery Expr
	Offset      int
	Line        int
}

// Scroll is the SCROLL option of a cursor.
type Scroll int

const (
	ScrollDefault Scroll = iota // neither SCROLL nor NO SCROLL
	ScrollYes
	ScrollNo
)

// CursorArg is a parameter of a bound cursor: name datatype.
type CursorArg struct {
	Name string
	Type TypeRef
}

// BlockStmt is a PL/pgSQL block: [<<label>>] [DECLARE ...] BEGIN ... [EXCEPTION ...] END [label].
type BlockStmt struct {
	Options      []CompOption        // top-level #... directives (only on outermost block)
	Label        string              // optional <<label>>
	Decls        []*Decl             // declarations from DECLARE section
	Body         []Stmt              // statements in BEGIN ... section
	HasException bool                // true if an EXCEPTION section is present
	Exceptions   []*ExceptionHandler // WHEN clauses of EXCEPTION section
	Offset       int                 // byte offset of BEGIN (matching pl_gram.y @2)
	Line         int                 // 1-based line number of BEGIN
}

func (*BlockStmt) stmtNode()          {}
func (*BlockStmt) StmtKind() StmtKind { return StmtBlock }
func (s *BlockStmt) StmtLine() int    { return s.Line }
func (s *BlockStmt) StmtOffset() int  { return s.Offset }

// ExceptionHandler is one WHEN cond [OR cond ...] THEN stmts clause.
type ExceptionHandler struct {
	Conditions []Condition
	Body       []Stmt
	Offset     int // byte offset of WHEN
	Line       int // 1-based line number of WHEN
}

// Condition is a single condition in an EXCEPTION WHEN clause.
type Condition struct {
	Name       string // condition name (lowercased) or 5-char SQLSTATE code
	IsSQLState bool   // true if written as SQLSTATE 'xxxxx'
	Offset     int
	Line       int
}

// AssignStmt is target := expr; or target = expr;.
type AssignStmt struct {
	Target Target
	Expr   Expr
	Offset int
	Line   int
}

func (*AssignStmt) stmtNode()          {}
func (*AssignStmt) StmtKind() StmtKind { return StmtAssign }
func (s *AssignStmt) StmtLine() int    { return s.Line }
func (s *AssignStmt) StmtOffset() int  { return s.Offset }

// ElsIf is one ELSIF / ELSEIF branch of an IfStmt.
type ElsIf struct {
	Cond   Expr
	Body   []Stmt
	Offset int
	Line   int
}

// IfStmt is IF cond THEN stmts [ELSIF cond THEN stmts]... [ELSE stmts] END IF;.
type IfStmt struct {
	Cond   Expr
	Then   []Stmt
	ElsIfs []ElsIf
	Else   []Stmt
	Offset int
	Line   int
}

func (*IfStmt) stmtNode()          {}
func (*IfStmt) StmtKind() StmtKind { return StmtIf }
func (s *IfStmt) StmtLine() int    { return s.Line }
func (s *IfStmt) StmtOffset() int  { return s.Offset }

// PerformStmt is PERFORM query;, stored with "SELECT " substituted for "PERFORM".
type PerformStmt struct {
	SQL    string // "SELECT " + query text
	Offset int    // byte offset of PERFORM
	Line   int    // 1-based line number of PERFORM
}

func (*PerformStmt) stmtNode()          {}
func (*PerformStmt) StmtKind() StmtKind { return StmtPerform }
func (s *PerformStmt) StmtLine() int    { return s.Line }
func (s *PerformStmt) StmtOffset() int  { return s.Offset }

// ExecSQLStmt is an embedded SQL statement with optional INTO [STRICT] targets.
// SQL has any PL/pgSQL INTO [STRICT] target list redacted to spaces so byte
// offsets and line numbers remain aligned with the original source.
type ExecSQLStmt struct {
	SQL          string
	FirstKeyword string   // lowercased first token (e.g. "select", "insert", "update", "delete", "with", "create")
	Into         bool     // true if an INTO target clause was present
	Strict       bool     // true if INTO STRICT was specified
	Targets      []Target // INTO target variable(s)
	Offset       int      // byte offset of the first token of the SQL statement
	Line         int      // 1-based line number of Offset
}

func (*ExecSQLStmt) stmtNode()          {}
func (*ExecSQLStmt) StmtKind() StmtKind { return StmtExecSQL }
func (s *ExecSQLStmt) StmtLine() int    { return s.Line }
func (s *ExecSQLStmt) StmtOffset() int  { return s.Offset }

// DynExecStmt is EXECUTE query-string [INTO [STRICT] targets] [USING expressions], whose clauses come in either order.
type DynExecStmt struct {
	Query   Expr
	Into    bool
	Strict  bool
	Targets []Target
	Params  []Expr // the values of $1, $2 and so on
	Offset  int
	Line    int
}

func (*DynExecStmt) stmtNode()          {}
func (*DynExecStmt) StmtKind() StmtKind { return StmtDynExecute }
func (s *DynExecStmt) StmtLine() int    { return s.Line }
func (s *DynExecStmt) StmtOffset() int  { return s.Offset }

// ReturnStmt is RETURN; (Expr == nil) or RETURN expr; (Expr != nil).
type ReturnStmt struct {
	Expr   *Expr
	Offset int
	Line   int
}

func (*ReturnStmt) stmtNode()          {}
func (*ReturnStmt) StmtKind() StmtKind { return StmtReturn }
func (s *ReturnStmt) StmtLine() int    { return s.Line }
func (s *ReturnStmt) StmtOffset() int  { return s.Offset }

// RaiseLevel is the severity level of a RAISE statement.
type RaiseLevel int

const (
	RaiseDebug RaiseLevel = iota + 1
	RaiseLog
	RaiseInfo
	RaiseNotice
	RaiseWarning
	RaiseException
)

// String returns the PostgreSQL severity name for l.
func (l RaiseLevel) String() string {
	switch l {
	case RaiseDebug:
		return "DEBUG"
	case RaiseLog:
		return "LOG"
	case RaiseInfo:
		return "INFO"
	case RaiseNotice:
		return "NOTICE"
	case RaiseWarning:
		return "WARNING"
	case RaiseException:
		return "EXCEPTION"
	default:
		return "EXCEPTION"
	}
}

// RaiseOptionKind identifies a RAISE ... USING option.
type RaiseOptionKind string

const (
	RaiseOptMessage    RaiseOptionKind = "message"
	RaiseOptDetail     RaiseOptionKind = "detail"
	RaiseOptHint       RaiseOptionKind = "hint"
	RaiseOptErrcode    RaiseOptionKind = "errcode"
	RaiseOptColumn     RaiseOptionKind = "column"
	RaiseOptConstraint RaiseOptionKind = "constraint"
	RaiseOptDatatype   RaiseOptionKind = "datatype"
	RaiseOptTable      RaiseOptionKind = "table"
	RaiseOptSchema     RaiseOptionKind = "schema"
)

// RaiseOption is one option = expr entry in RAISE ... USING.
type RaiseOption struct {
	Kind   RaiseOptionKind
	Expr   Expr
	Offset int
	Line   int
}

// RaiseStmt represents all forms of PL/pgSQL RAISE.
type RaiseStmt struct {
	Level      RaiseLevel    // default RaiseException
	Reraise    bool          // true for bare "RAISE;"
	CondName   string        // condition name or 5-char SQLSTATE code
	IsSQLState bool          // true if specified as SQLSTATE 'xxxxx'
	HasMessage bool          // true if a format string literal was supplied
	Message    string        // decoded format string literal
	Params     []Expr        // format arguments corresponding to '%' placeholders
	Options    []RaiseOption // USING options
	Offset     int
	Line       int
}

func (*RaiseStmt) stmtNode()          {}
func (*RaiseStmt) StmtKind() StmtKind { return StmtRaise }
func (s *RaiseStmt) StmtLine() int    { return s.Line }
func (s *RaiseStmt) StmtOffset() int  { return s.Offset }

// NullStmt is the no-op PL/pgSQL NULL; statement.
type NullStmt struct {
	Offset int
	Line   int
}

func (*NullStmt) stmtNode()          {}
func (*NullStmt) StmtKind() StmtKind { return StmtNull }
func (s *NullStmt) StmtLine() int    { return s.Line }
func (s *NullStmt) StmtOffset() int  { return s.Offset }

// UnsupportedStmt represents an out-of-scope PL/pgSQL statement parsed far
// enough to find its end cleanly so subsequent statements remain intact and
// the compiler/executor can raise 0A000 with the statement name and line.
type UnsupportedStmt struct {
	Kind   StmtKind // specific reserved StmtKind (e.g. StmtLoop, StmtFor, StmtCase)
	Name   string   // statement name (e.g. "LOOP", "FOR", "CASE", "EXECUTE")
	Label  string   // optional <<label>> for labeled loops
	Offset int
	Line   int
}

func (*UnsupportedStmt) stmtNode()            {}
func (s *UnsupportedStmt) StmtKind() StmtKind { return s.Kind }
func (s *UnsupportedStmt) StmtLine() int      { return s.Line }
func (s *UnsupportedStmt) StmtOffset() int    { return s.Offset }

// LoopStmt is [<<label>>] LOOP stmts END LOOP [label];.
type LoopStmt struct {
	Label  string
	Body   []Stmt
	Offset int // byte offset of LOOP
	Line   int
}

func (*LoopStmt) stmtNode()          {}
func (*LoopStmt) StmtKind() StmtKind { return StmtLoop }
func (s *LoopStmt) StmtLine() int    { return s.Line }
func (s *LoopStmt) StmtOffset() int  { return s.Offset }

// WhileStmt is [<<label>>] WHILE cond LOOP stmts END LOOP [label];.
type WhileStmt struct {
	Label  string
	Cond   Expr
	Body   []Stmt
	Offset int // byte offset of WHILE
	Line   int
}

func (*WhileStmt) stmtNode()          {}
func (*WhileStmt) StmtKind() StmtKind { return StmtWhile }
func (s *WhileStmt) StmtLine() int    { return s.Line }
func (s *WhileStmt) StmtOffset() int  { return s.Offset }

// ForIntStmt is [<<label>>] FOR var IN [REVERSE] lower..upper [BY step] LOOP stmts END LOOP [label];.
type ForIntStmt struct {
	Label        string
	Var          string
	Reverse      bool
	Lower, Upper Expr
	Step         *Expr
	Body         []Stmt
	Offset       int // byte offset of FOR
	Line         int
}

func (*ForIntStmt) stmtNode()          {}
func (*ForIntStmt) StmtKind() StmtKind { return StmtForI }
func (s *ForIntStmt) StmtLine() int    { return s.Line }
func (s *ForIntStmt) StmtOffset() int  { return s.Offset }

// ForQueryStmt is [<<label>>] FOR target[, target...] IN query LOOP stmts END LOOP [label];. Query is the query
// itself, without the "SELECT " that the other expressions carry.
type ForQueryStmt struct {
	Label   string
	Targets []Target
	Query   Expr
	Body    []Stmt
	Offset  int // byte offset of FOR
	Line    int
}

func (*ForQueryStmt) stmtNode()          {}
func (*ForQueryStmt) StmtKind() StmtKind { return StmtForS }
func (s *ForQueryStmt) StmtLine() int    { return s.Line }
func (s *ForQueryStmt) StmtOffset() int  { return s.Offset }

// ForDynStmt is [<<label>>] FOR target[, target...] IN EXECUTE query-string [USING expressions] LOOP stmts END LOOP
// [label];.
type ForDynStmt struct {
	Label   string
	Targets []Target
	Query   Expr
	Params  []Expr // the values of $1, $2 and so on
	Body    []Stmt
	Offset  int // byte offset of FOR
	Line    int
}

func (*ForDynStmt) stmtNode()          {}
func (*ForDynStmt) StmtKind() StmtKind { return StmtFor }
func (s *ForDynStmt) StmtLine() int    { return s.Line }
func (s *ForDynStmt) StmtOffset() int  { return s.Offset }

// CursorValue is an argument of a bound cursor: an expression, with the name of the parameter in named notation.
type CursorValue struct {
	Name string // "name := value" and "name => value"; empty for a positional value
	Expr Expr
	Line int
}

// CursorCall is the argument list of a bound cursor, in OPEN and in FOR ... IN.
type CursorCall struct {
	Values []CursorValue
	Offset int // byte offset of the opening parenthesis
	Line   int
}

// CursorRef is a cursor variable, which the statement names.
type CursorRef struct {
	Name   string
	Offset int
	Line   int
}

// OpenStmt is OPEN cursor [(arguments)] for a bound cursor, and OPEN cursor [[NO] SCROLL] FOR query or FOR EXECUTE
// query-string [USING values] for any other: exactly one of Call, Query and Dyn is set, Call when there is no FOR (and
// so also for a bound cursor without arguments, with Values nil).
type OpenStmt struct {
	Cursor CursorRef
	Scroll Scroll
	Bound  bool        // no FOR: the cursor has a query of its own
	Call   *CursorCall // the arguments of a bound cursor
	Query  *Expr       // FOR query
	Dyn    *Expr       // FOR EXECUTE query-string
	Params []Expr      // USING values of FOR EXECUTE
	Offset int
	Line   int
}

func (*OpenStmt) stmtNode()          {}
func (*OpenStmt) StmtKind() StmtKind { return StmtOpen }
func (s *OpenStmt) StmtLine() int    { return s.Line }
func (s *OpenStmt) StmtOffset() int  { return s.Offset }

// FetchDir is the direction of a FETCH or MOVE (FETCH_FORWARD and the like of parsenodes.h).
type FetchDir int

const (
	FetchForward FetchDir = iota
	FetchBackward
	FetchAbsolute
	FetchRelative
)

// FetchAll is the count of FETCH ALL and of FORWARD or BACKWARD ALL (FETCH_ALL, LONG_MAX).
const FetchAll = int64(1<<63 - 1)

// FetchStmt is FETCH [direction] [FROM | IN] cursor INTO targets, and MOVE [direction] [FROM | IN] cursor. The count is
// Count, or the value of Expr when there is one (read_fetch_direction, pl_gram.y).
type FetchStmt struct {
	Cursor  CursorRef
	Move    bool
	Dir     FetchDir
	Count   int64
	Expr    *Expr
	Targets []Target // INTO, for FETCH
	Offset  int
	Line    int
}

func (*FetchStmt) stmtNode() {}
func (s *FetchStmt) StmtKind() StmtKind {
	if s.Move {
		return StmtMove
	}
	return StmtFetch
}
func (s *FetchStmt) StmtLine() int   { return s.Line }
func (s *FetchStmt) StmtOffset() int { return s.Offset }

// CloseStmt is CLOSE cursor.
type CloseStmt struct {
	Cursor CursorRef
	Offset int
	Line   int
}

func (*CloseStmt) stmtNode()          {}
func (*CloseStmt) StmtKind() StmtKind { return StmtClose }
func (s *CloseStmt) StmtLine() int    { return s.Line }
func (s *CloseStmt) StmtOffset() int  { return s.Offset }

// ForCursorStmt is [<<label>>] FOR target IN cursor [(arguments)] LOOP stmts END LOOP, a loop over the rows of a
// bound cursor.
type ForCursorStmt struct {
	Label   string
	Targets []Target
	Cursor  CursorRef
	Call    *CursorCall
	Body    []Stmt
	Offset  int // byte offset of FOR
	Line    int
}

func (*ForCursorStmt) stmtNode()          {}
func (*ForCursorStmt) StmtKind() StmtKind { return StmtForC }
func (s *ForCursorStmt) StmtLine() int    { return s.Line }
func (s *ForCursorStmt) StmtOffset() int  { return s.Offset }

// ReturnQueryStmt is RETURN QUERY query;, whose rows are rows of the result of a function that returns a set. Query is
// the query itself, without the "SELECT " that the other expressions carry.
type ReturnQueryStmt struct {
	Query  Expr
	Offset int // byte offset of RETURN
	Line   int
}

func (*ReturnQueryStmt) stmtNode()          {}
func (*ReturnQueryStmt) StmtKind() StmtKind { return StmtReturnQuery }
func (s *ReturnQueryStmt) StmtLine() int    { return s.Line }
func (s *ReturnQueryStmt) StmtOffset() int  { return s.Offset }

// ExitStmt is EXIT or CONTINUE [label] [WHEN cond];.
type ExitStmt struct {
	Continue bool
	Label    string
	Cond     *Expr
	Offset   int // byte offset of EXIT or CONTINUE
	Line     int
}

func (*ExitStmt) stmtNode() {}
func (s *ExitStmt) StmtKind() StmtKind {
	if s.Continue {
		return StmtContinue
	}
	return StmtExit
}
func (s *ExitStmt) StmtLine() int   { return s.Line }
func (s *ExitStmt) StmtOffset() int { return s.Offset }

// CaseWhen is one WHEN clause of a CASE statement. Expr is the condition of a searched CASE, and the list of values
// of a simple one.
type CaseWhen struct {
	Expr   Expr
	Body   []Stmt
	Offset int
	Line   int
}

// CaseStmt is CASE [expr] WHEN ... THEN stmts ... [ELSE stmts] END CASE;.
type CaseStmt struct {
	Expr    *Expr // nil for a searched CASE
	Whens   []CaseWhen
	Else    []Stmt
	HasElse bool
	Offset  int // byte offset of CASE
	Line    int
}

func (*CaseStmt) stmtNode()          {}
func (*CaseStmt) StmtKind() StmtKind { return StmtCase }
func (s *CaseStmt) StmtLine() int    { return s.Line }
func (s *CaseStmt) StmtOffset() int  { return s.Offset }
