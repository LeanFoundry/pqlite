// Package plexec is the interpreter of PL/pgSQL functions: it compiles the AST of package plpgsql into
// scopes and variable slots, and runs the statements of a function body against a Host, which is the
// session. It follows pl_comp.c and pl_exec.c of PostgreSQL 18.7.
//
// Embedded SQL is prepared by the Host with the variables of the function as extern parameters: the
// arguments are $1..$n, the other variables follow, and then the fields of the record variables (as they
// are shaped when the statement is prepared) and each of those records as a whole. A variable that has the name of a column of the statement
// is refused (plpgsql.variable_conflict = error).
package plexec

import (
	"context"
	"errors"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/plpgsql"
)

// asPG is the *pgerr.Error that err is or wraps.
func asPG(err error) (*pgerr.Error, bool) {
	var pe *pgerr.Error
	return pe, errors.As(err, &pe)
}

// Datum is a value in the form SQLite holds it (pgtypes.Datum).
type Datum = pgtypes.Datum

// Col is a column of a result: name, type OID and type modifier.
type Col struct {
	Name   string
	Type   uint32
	TypMod int32
}

// Result is what a prepared statement gave: its rows (all of them, read once the statement has ended) and
// the number of rows it returned or, for an INSERT, UPDATE or DELETE without RETURNING, changed.
type Result struct {
	Rows [][]Datum
	N    int64
}

// UtilityResult is what the last statement of a Utility call returned: Rows is the first row of what it returned when it
// returns data (SHOW and EXPLAIN return text), N the number of rows that it returned or changed.
type UtilityResult struct {
	Cols    []Col
	Rows    [][]Datum
	N       int64
	Returns bool
}

// Ref is a variable of the function that an embedded statement refers to: its parameter number and type. Field is
// set if the statement means a field of that variable, which is of a composite type.
type Ref struct {
	Slot   int
	Type   uint32
	TypMod int32
	Field  *pgtypes.CompositeField
}

// Resolver maps a (possibly qualified) name of an embedded statement to a variable of the function. It
// returns nil if the name is not one. loc is the byte offset of the name in the statement text.
type Resolver func(names []string, loc int) (*Ref, error)

// Prepared is a statement that the Host has analyzed and planned. Impl is the Host's.
type Prepared struct {
	Impl    any
	Cols    []Col
	Returns bool // the statement gives rows (SELECT, or DML with RETURNING)
	Tag     string
	// Whole makes Run read a query to its end though it keeps only limit rows, as a dynamic EXECUTE does.
	Whole bool
	// OutsideSPI says that the statement is a simple expression (exec_is_simple_query: a SELECT of one expression with no
	// FROM and no sub-select) that reads a variable or a parameter or calls a function that is not IMMUTABLE. PostgreSQL does
	// not fold it and evaluates it outside SPI, so an error of it has no CONTEXT line of SPI.
	OutsideSPI bool
	// Simple says that the statement is a simple expression, folded or not.
	Simple bool
}

// PrepareReq asks the Host to analyze one SQL statement. Key names the plan in the plan cache (empty: not
// cached). ParamTypes are the types of $1, $2 and so on.
type PrepareReq struct {
	Key        string
	SQL        string
	ParamTypes []uint32
	Resolve    Resolver
	// Conflict is the #variable_conflict option of the function, "use_variable" or "use_column"; empty is "error".
	Conflict string
	// Used, if not nil, is called for each variable that the statement reads, once the hook has made it a parameter.
	Used func(*Ref)
}

// Host is what the interpreter needs of the session.
type Host interface {
	Prepare(ctx context.Context, req PrepareReq) (*Prepared, error)
	// Run runs p and returns its first limit rows, and N, the number of rows that it gave or changed. A query is read
	// no further than the rows that are kept.
	Run(ctx context.Context, p *Prepared, params []Datum, limit int) (Result, error)
	// Open runs p for a loop, whose rows Fetch gives in batches. The cursor is closed whether or not the loop ends.
	Open(ctx context.Context, p *Prepared, params []Datum) (Cursor, error)
	// Utility runs the statements of req.SQL that are not prepared and run as a query (CREATE, DROP, SET and so on; a
	// query among them is prepared with req and run with params) and gives what the last one returned.
	Utility(ctx context.Context, req PrepareReq, params []Datum) (UtilityResult, error)
	// Count is the number of statements in sql, -1 if it does not parse.
	Count(sql string) int
	// Tag is the command tag of sql, which is one statement: "SELECT INTO" for a SELECT with INTO, "" if it does not parse.
	Tag(sql string) string
	// Cast is the assignment cast of a value of type from to type to with the type modifier typmod, which falls
	// back to a conversion through the text form when the catalog has no cast.
	Cast(ctx context.Context, v Datum, from, to uint32, typmod int32) (Datum, error)
	// ParseType resolves a type name as written in a declaration.
	ParseType(ctx context.Context, text string) (typ uint32, typmod int32, err error)
	// ColumnType resolves table.column or schema.table.column for %TYPE; ok is false if there is no such column.
	ColumnType(ctx context.Context, parts []string) (typ uint32, typmod int32, ok bool, err error)
	TypeName(ctx context.Context, typ uint32, typmod int32) (string, error)
	// CompositeFields are the live fields of the composite type typ, in order; nil if it is not a composite type.
	CompositeFields(ctx context.Context, typ uint32) ([]pgtypes.CompositeField, error)
	// CheckNull gives the error of the domain typ for a NULL that becomes a value of it, and nil for any other type.
	CheckNull(ctx context.Context, typ uint32, typmod int32) error
	// ArrayElem is the element type of the array type typ and the class its elements are stored in; ok is false if
	// typ is not an array type.
	ArrayElem(ctx context.Context, typ uint32) (elem uint32, class pgtypes.ElemClass, ok bool, err error)
	// Output is the text of a value of type typ as the output function of the type gives it, the text of a RAISE
	// parameter.
	Output(ctx context.Context, v Datum, typ uint32) (string, error)
	Notice(e *pgerr.Error)
	// OpenPortal runs p with params and keeps the rows as a cursor that FETCH, MOVE and CLOSE of SQL and of PL/pgSQL read,
	// the name of which it gives: name, or one of its own if that is empty (SPI_cursor_open). A cursor goes with the
	// transaction or the subtransaction that opened it.
	OpenPortal(ctx context.Context, name string, p *Prepared, params []Datum, scroll plpgsql.Scroll) (string, error)
	// PortalExists says whether there is a cursor called name (SPI_cursor_find).
	PortalExists(name string) bool
	// FetchPortal is FETCH or, for move, MOVE (SPI_scroll_cursor_fetch and SPI_scroll_cursor_move): the rows that it gave,
	// the columns of the cursor and the number of rows that it moved over.
	FetchPortal(ctx context.Context, name string, dir plpgsql.FetchDir, count int64, move bool) (cols []Col, rows [][]Datum, n int64, err error)
	// ClosePortal is SPI_cursor_close.
	ClosePortal(name string)
	// Begin starts a subtransaction, which is what a block with an EXCEPTION section runs in. Release ends it and
	// keeps its work; Rollback undoes its work and ends it, and fails when the transaction cannot go on, in which
	// case the error that made the block fail is not caught.
	Begin(ctx context.Context) (id int, err error)
	Release(ctx context.Context, id int) error
	Rollback(ctx context.Context, id int) error
	// Resume is the context for the rest of a function that caught a cancel, which has had its effect: the next cancel
	// request, the closing of the connection and a deadline that has not passed still end it. release ends it.
	Resume(ctx context.Context) (resumed context.Context, release func())
}

// Cursor is the rows of a query that a loop reads a batch at a time.
type Cursor interface {
	// Fetch gives the next n rows, and none when they are all read.
	Fetch(n int) ([][]Datum, error)
	Close()
}

// Record is the value of a record variable: the row it was last assigned. Empty is the OLD of an INSERT trigger and
// the like: it has the columns of the table, reads as NULL, and is the NULL that RETURN gives. Type is the row type of the
// table for NEW and OLD of a trigger, 0 for any other record.
type Record struct {
	Cols  []Col
	Vals  []Datum
	Empty bool
	Type  uint32
	// Anon says that the row is the value of a ROW expression or another record, whose columns have no type modifiers
	// that pqlite knows; the check of a trigger's row leaves them out.
	Anon bool
}

// blob is the row as a record value.
func (r *Record) blob() Datum {
	names := make([]string, len(r.Cols))
	oids := make([]uint32, len(r.Cols))
	for i, c := range r.Cols {
		names[i], oids[i] = c.Name, c.Type
	}
	b, _ := pgtypes.AppendRecord(pgtypes.RecordHeader(names, oids), r.Vals) // the values are storage values, which it takes
	return b
}

// TriggerData is what a trigger call binds to the implicit variables of a trigger function.
type TriggerData struct {
	Name, When, Level, Op string
	RelID                 uint32
	RelName, Schema       string
	Args                  []string
	New, Old              *Record
}

// Ret is what a function returned: Val for a scalar function (nil for NULL and for void), Rec for a trigger
// function, which returns the row NEW or OLD, or nil for NULL. A function with OUT parameters returns their values
// as Row, which Val holds as a record if there are two or more.
type Ret struct {
	Val Datum
	Rec *Record
	Row []Datum
}
