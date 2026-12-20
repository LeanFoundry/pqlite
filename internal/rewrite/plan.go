// Package rewrite turns an analyzed and folded query (package analyze) into a Plan: the SQLite text
// to run and the Go steps around it (plan WP2.5, section 7). Every PostgreSQL operator and function
// becomes a pgi, pgv or pga callback unless the native allowlist covers it.
package rewrite

import (
	"context"
	"database/sql/driver"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// Plan is how one statement runs. A Plan is read-only once built, so a cache can hand it to many
// sessions. ParamTypes holds the type OID of each extern parameter, $1 first, 0 for one that does
// not occur. Writes says that the statement needs the writer connection. Replay, if set, is how the statement
// runs again row by row when SQLite rejects a row for a constraint, to find the error that PostgreSQL reports.
// ModifyingCTE says that the statement has a WITH item that is an INSERT, UPDATE or DELETE, whose steps come before those
// of the main statement; Tag and the rows are the main statement's, and such a plan has no Replay.
type Plan struct {
	Steps      []Step
	Result     []Column
	Described  []Column // the columns of the analysed statement before folding, which Describe sent: what Execute compares
	ParamTypes []uint32
	Tag        string
	Writes     bool
	// Leader says that the statement calls an advisory lock function or pg_notify, whose locks and listeners are the
	// cluster's: session.Route moves it.
	Leader bool
	// CallsUser says that the statement calls a user function (LANGUAGE sql or plpgsql). If it is STABLE or IMMUTABLE the
	// plan does not write (Writes), but the function may call nextval or a VOLATILE function that writes, which needs the
	// writer: the session holds what the statement sends until it is sure that no call has asked for the writer.
	CallsUser bool
	// OutsideSPI says that the plan is a statement of a PL function that PL/pgSQL evaluates as a simple expression that the
	// planner does not fold, as it reads a variable or a parameter of the function or calls a function that is not IMMUTABLE:
	// exec_eval_simple_expr runs it outside SPI.
	OutsideSPI bool
	// Simple says that the plan is a simple expression of a PL function, whatever the planner folds of it (exec_is_simple_query).
	Simple bool
	// RowLock is the tag that a read-only transaction refuses the plan with, "SELECT FOR UPDATE" and the like, for a query that
	// locks rows of a table that is not temporary.
	RowLock string
	// RowLocks are the relations whose rows a locking SELECT returns the rowids of, in the hidden columns after the
	// visible ones of its ExecSQL (ExecSQL.Hidden); the plan then does not write, and the session takes the locks.
	RowLocks []RowLockRef
	Replay   *Replay

	ModifyingCTE bool
	// DeferKeys says that the parts of the statement change tables that a foreign key relates. Each part is a statement of
	// SQLite, which tests the keys at its end, where PostgreSQL tests them at the end of the whole statement: the
	// statement runs with SQLite deferring the keys, and tests those that are immediate after its last part. Changes
	// says what the statement did to each table, for the error of a key that is broken then.
	DeferKeys bool
	Changes   []Change
	// Driven is set for an INSERT, UPDATE or DELETE on a table that has triggers that fire for it.
	Driven *Driven
	// Parts are the WITH items of the statement that do so (PartRun).
	Parts []*DrivenPart
	// Merge is set for a MERGE, which dml.Merge runs row by row in Go; the plan has no Steps.
	Merge *Merge
}

// Merge is the run of a MERGE (dml.Merge). Fill is the INSERT of the worklist
// temp.pqlite_r, which Create makes: a row for each row of the join of the target and the source, with the rowid of the
// target row (tid, NULL for a source row that matched none), the number of the WHEN clause that takes the row (act, 1 for the
// first, 0 for none) and the columns of the source that the clauses read, v<k>. The worklist is read before any row is
// written. Acts holds a clause each: for an INSERT or an UPDATE Row computes the new row in temp.pqlite_x from the row ?1 of
// the worklist, as the Row of a Replay does, and Apply writes it; a DELETE has Apply only, which takes the rowid ?1 of the
// target row. An UPDATE's and DELETE's Apply has the target rowid as ?1, an INSERT's none; the arguments of a text
// follow its own. Keys says that the table has a foreign key or is referenced, which are tested after the last row.
//
// With RETURNING a clause also has Return, the SELECT of the list over the row ?1 of the worklist and the target row as the
// clause has written it (Cols columns), which runs after Apply; the rows of the statement are those that it gives, in the order
// of the clauses' rows. An UPDATE's and DELETE's Save first copies the target row ?1 as it is into the row 1 of temp.pqlite_o,
// which Old says is made, for the columns of OLD (and a DELETE's plain ones). An UPDATE's Return has the rowid of the target row as
// ?2 after the worklist row, which an INSERT reads as last_insert_rowid().
type Merge struct {
	Rel                  uint32
	Part                 uint32 // Rel if it is a partition: the row of an action has to meet its partition constraint
	Create, Fill         string
	FillArgs             []ArgRef
	Unmatched            string // for a FULL join: the INSERT of the target rows that Fill did not take, which no source row matched
	UnmatchedArgs        []ArgRef
	Acts                 []MergeAct
	Keys                 bool
	Tables               []uint32 // the tables that the actions change: the target, and those that the cascades of its keys reach
	KeyRel               uint32   // the table whose keys the target has: the target, or the table of the tree of a partition
	Insert, Update, Drop bool     // the kinds of action that the statement has
	Cols                 int      // the number of columns of RETURNING, 0 without it
	Old                  bool     // an action saves the row that it changes for RETURNING
	// Triggers says that a trigger fires for a kind of action (not DO NOTHING), which dml.Merge then runs a row at a time with
	// the code of the triggers between the rows. Set are the attnums that the UPDATE actions assign, together (the UPDATE OF
	// triggers), and KeyCols those that the foreign keys of the table use, whose old values the tests of the keys of a row need.
	Triggers bool
	Set      []int16
	KeyCols  []int16
	// Init are the steps that dml.Merge runs before the first row when a BEFORE ROW trigger fires (beforeRow): the sub-selects
	// of the actions that read no row, and the copies of the tables that the others read, as Driven.Init.
	Init      []Materialize
	beforeRow bool
}

// MergeAct is one WHEN clause of a Merge: Cmd is CmdInsert, CmdUpdate, CmdDelete or CmdNothing.
type MergeAct struct {
	Cmd                analyze.CmdType
	Row, Apply         string
	RowArgs, ApplyArgs []ArgRef
	Save, Return       string
	ReturnArgs         []ArgRef
}

// Driven is what the session needs to fire the triggers of the table Rel around a statement. Row says that a row trigger
// fires too, so that the statement does not run as the Steps say: dml.Driven runs the rows of Replay one at a time, in Go, and
// the code of a trigger runs between them, where no write statement of SQLite is open. Returning is the SELECT
// of the RETURNING list over the row of the table with the rowid ?1, with ReturnArgs numbered from ?2, and ReturningCols is its
// list, which names the columns of the table as <table>.<column>; the rows of
// the statement are held until its AFTER triggers have run. Init are the sub-selects of the RETURNING list that do not use
// the row, evaluated into their temporary tables once before the first row, so that they do not see what the triggers write.
type Driven struct {
	Rel           uint32
	Row           bool
	Upsert        bool // an INSERT ... ON CONFLICT DO UPDATE, which fires the triggers of the UPDATE too
	Returning     string
	ReturningCols string
	ReturnArgs    []ArgRef
	Init          []Materialize
}

// Change is what the parts of a statement did to a table. Enters is the number, in the order the parts run, of the first
// that brought rows with new key values into it (an INSERT or an UPDATE), Leaves that of the first that took rows with
// their old keys from it (an UPDATE or a DELETE); -1 for none.
type Change struct {
	Rel            uint32
	Enters, Leaves int
}

// Replay is the row-by-row run of an INSERT, UPDATE or DELETE that dml.Replay does after its steps failed for a
// constraint (WP2.6 Parts E and F). Source is the SELECT of the source rows, with the columns that Row and Apply read
// and a last column tid, which Cols names with the others, for temp.pqlite_r, which holds the rows. Source is empty for
// one row of VALUES, which has no source.
//
// For an INSERT the columns are the v<k>, the Vars that the target expressions use, and tid is NULL: the replay
// fills it with the rowid of the row that it inserts. Row is "INSERT OR REPLACE INTO temp.pqlite_x (rowid, ...)
// ..." and computes the target row, as row 1, from the row ?1 of temp.pqlite_r, or from nothing when Source is
// empty. Apply is the single-row INSERT that reads temp.pqlite_x. A streamed replay keeps one row in
// temp.pqlite_r, as row 1 too. Materialize says that Source reads the target table: its rows are all read before
// the first is inserted, and otherwise they are read one at a time.
//
// For an UPDATE or DELETE Source is the worklist of the target rows: tid is the target rowid, the v<k> are the values
// of the SET list, and o<attnum> is the old value of each column that a foreign key references. Materialize is
// always set. An UPDATE's Row computes the new row in temp.pqlite_x from the row ?1 of temp.pqlite_r and the target
// row, and its Apply assigns the SET columns, and those of a NOT VALID CHECK, from there at the rowid ?1; a DELETE
// has no Row, and its Apply deletes the rowid ?1.
//
// An INSERT with ON CONFLICT has the clauses in its Apply. Arbiters are the OIDs of the unique indexes that the diagnosis
// of a failing row leaves out, because ON CONFLICT handles a conflict on them (R9): those that the clause names, or all
// of them for DO NOTHING without a target. OnConflict says that Apply ends in RETURNING rowid, which gives the rowid that
// it wrote and no row if it wrote none. Upsert says that it is a DO UPDATE, which needs rewrite.StartUpsert first;
// Apply then keeps the old value of each column in Old (attnums, the columns that a foreign key uses) as the arguments
// of -45 after the rowid (pgfunc.UpsertState.Hit), and Updated, run with the rowid ?1 of the existing row, replaces
// temp.pqlite_x, the proposed row, by that row as DO UPDATE makes it, for the diagnosis of a row that DO UPDATE breaks.
//
// A statement with parameters has a Replay too. Each text has the ArgRefs of the extern parameters that it holds, in
// SourceArgs, RowArgs, ApplyArgs and UpdatedArgs. A text that the replay runs with the row id ?1 (Row of a statement with
// a Source, an UPDATE's or DELETE's Apply, Updated) numbers its parameters from ?2, so that the replay binds the row id
// and then the values of the ArgRefs; the others number them from ?1.
//
// An INSERT whose source calls PL/pgSQL functions reads the rows of a Spool, which the failed statement's rollback
// takes away: Spool names its table and SpoolCols its columns, and whoever runs the replay makes the table again
// from the rows that exec.SpoolRows kept. Source then reads that table. An UPDATE or DELETE that reads user functions
// in FROM reads the tables of their FuncScan steps, Temps, which are kept and made again the same way.
type Replay struct {
	Rel         uint32 // pg_class OID of the target: the root of the tree for a partition
	Part        uint32 // the partition that the statement names, whose partition constraint the row has to meet; 0 if none
	Cmd         analyze.CmdType
	Source      string
	Cols        string
	Row         string
	Apply       string
	Materialize bool
	Set         []int16 // the attnums of the SET list of an UPDATE, for the UPDATE OF columns of a trigger
	Spool       string
	SpoolCols   int
	Temps       []TempTable
	Arbiters    []uint32
	OnConflict  bool
	Upsert      bool
	Updated     string
	Old         []int16
	SourceArgs  []ArgRef
	RowArgs     []ArgRef
	ApplyArgs   []ArgRef
	UpdatedArgs []ArgRef
	Conflict    *Conflict // of a DO UPDATE, for the triggers that fire for it (dml.Driven)
}

// Conflict is what dml.Driven needs of a DO UPDATE to run it a row at a time: Probe is an INSERT of the row of
// temp.pqlite_x that gives its rowid if it is written and updates nothing when the row conflicts (it keeps the rowid of
// the existing row in pgfunc.UpsertState.Probe); Update, run with the rowid of the existing row as ?1, replaces the
// row of temp.pqlite_x by the row that DO UPDATE makes, and changes nothing if the WHERE of the clause is false. Its
// arguments are UpdateArgs, after the rowid. Replay.Set holds the columns of the SET list.
type Conflict struct {
	Probe, Update string
	UpdateArgs    []ArgRef
}

// TempTable is a temporary table of a statement, by its name and its number of columns.
type TempTable struct {
	Name  string
	NCols int
}

// Step is one step of a Plan: an ExecSQL, a Materialize, a Spool, a FuncScan, a RowLoop or a GoStep, as values.
type Step interface{ step() }

// RowLockRef is a relation of a locking SELECT: Phys is its SQLite table, Rel its name, Strength the strength of the
// clause (1 FOR KEY SHARE to 4 FOR UPDATE) and Wait its policy (0 block, 1 SKIP LOCKED, 2 NOWAIT).
type RowLockRef struct {
	Phys, Rel      string
	Strength, Wait uint8
}

// ExecSQL is one SQLite statement. Args[i] is bound to the parameter ?(i+1) of SQL. Returns says
// that the rows go to the client. Counts says that its affected-row count (the rows sent, if Returns
// is set too) goes into the command tag of INSERT, UPDATE and DELETE.
type ExecSQL struct {
	SQL     string
	Args    []ArgRef
	Returns bool
	Counts  bool
	// Hidden is the number of columns at the end of a returned row that the client does not get: the rowids of
	// Plan.RowLocks.
	Hidden int
}

// Materialize runs SQL into a temporary table named Into. Into is a plain identifier that the
// rewriter generates, with a prefix that no user table has (for example pqlite_m<n>): the executor
// writes it unquoted, and a user table of the same name must not be shadowed by the temporary one.
// With Cols (a column list, "rid INTEGER PRIMARY KEY, v1") the table is made with those columns and
// filled with INSERT OR IGNORE, so that of rows with the same key the first stays. With Create (the CREATE TEMP TABLE
// statement of Into) the table is made by it and filled with INSERT INTO ... SQL, whose SELECT gives every column.
type Materialize struct {
	SQL    string
	Args   []ArgRef
	Into   string
	Cols   string
	Create string
	// Indexes are the statements that make the indexes of the table Into, after Create and the copy.
	Indexes []string
}

// Spool runs Source, an INSERT, UPDATE or DELETE with RETURNING of a WITH item, and writes each row that it returns to
// the temporary table Into, which it makes with the NCols untyped columns c1 to c<NCols>. SQLite cannot put the
// RETURNING of a statement into a table itself. The main statement reads Into where it names the WITH item.
type Spool struct {
	Source ExecSQL
	Into   string
	NCols  int
}

// FuncScan calls the user function Func, a LANGUAGE sql or plpgsql one in FROM, with the values of the one row that
// Select gives (none, if Select is empty), and writes the rows that it returns to the temporary table Into, which it
// makes with the NCols untyped columns c1 to c<NCols>. The statement that reads the function reads Into. Reads says that
// the statement reads a table: it would see what the function wrote, which PostgreSQL's snapshot does not, so a function
// that writes is 0A000.
type FuncScan struct {
	Func   uint32
	Select string
	Args   []ArgRef
	Into   string
	NCols  int
	Reads  bool
}

// RowLoop runs Source and calls Each for each of its rows.
type RowLoop struct {
	Source ExecSQL
	Each   func(x *ExecCtx, row []pgtypes.Datum) error
}

// GoStep runs Go code.
type GoStep struct {
	Run func(x *ExecCtx) error
}

// DrivenPart is a WITH item that changes a table whose triggers fire for it (Part 12). Plan is the item as a statement
// of its own, with the Replay that runs it row by row, the Driven that says which triggers fire and the columns of its
// RETURNING list as Result. PartRun runs it, the BEFORE triggers with it, and puts the rows of its RETURNING into the
// table Into ("" for none) as a Spool does; PartEnd, the last step of the statement, runs its AFTER triggers, which
// PostgreSQL fires when the whole statement is done (AfterTriggerEndQuery, called by standard_ExecutorFinish).
type DrivenPart struct {
	Plan *Plan
	Into string
}

type PartRun struct{ Part *DrivenPart }
type PartEnd struct{ Part *DrivenPart }

// PartRunner runs the PartRun and PartEnd steps, which need the triggers of the session: Run gives the rows of the
// RETURNING list of the item, End runs what must follow the last step.
type PartRunner interface {
	Run(x *ExecCtx, p *DrivenPart) ([][]pgtypes.Datum, error)
	End(x *ExecCtx, p *DrivenPart) error
}

func (ExecSQL) step()     {}
func (Materialize) step() {}
func (Spool) step()       {}
func (FuncScan) step()    {}
func (RowLoop) step()     {}
func (GoStep) step()      {}
func (PartRun) step()     {}
func (PartEnd) step()     {}

// ArgRef names the value of an extern parameter: Param is the number $n, counted from 1.
type ArgRef struct{ Param int }

// Column describes one column of the result, as RowDescription needs it.
type Column struct {
	Name     string
	Type     uint32
	TypMod   int32
	Coll     uint32 // the collation of the column, 0 for none
	TypLen   int16
	TableOID uint32
	AttNum   int16
	Row      bool // a whole row: the column holds a record, Type is its row type or RECORD, and the client gets record_out text
	// Base and BaseMod are the type and the type modifier that the client is told for a column of a domain type, which Type is: the base type
	// (printtup.c:208). Base is 0 for any other column.
	Base    uint32
	BaseMod int32
}

// WireType is the type and type modifier of the column as the client sees it: those of the base type for a domain.
func (c Column) WireType() (uint32, int32) {
	if c.Base != 0 {
		return c.Base, c.BaseMod
	}
	return c.Type, c.TypMod
}

// ExecCtx is what a step runs with: the connection that holds the lease, the function context
// that the callbacks find in Conn.Data, and the values of the extern parameters.
type ExecCtx struct {
	Ctx    context.Context
	Conn   *sqlitex.Conn
	Fn     *pgfunc.Ctx
	Params []pgtypes.Datum
	// Formats are the result format codes of a Bind: none, one for every column, or one per column. Code 1 is
	// binary; every other code is text.
	Formats []int16
	// KeepSpool asks for the rows of a Spool table that a statement with a Replay read when it failed on a constraint
	// (exec.SpoolRows), for the caller that runs the replay.
	KeepSpool bool
	// Early lets exec.Collect stop reading a query once it has the rows that it keeps.
	Early bool
	// Account makes exec.Collect count the rows that it keeps against Fn.Mem while it reads them (statement_mem).
	Account bool
	// Parts runs the PartRun and PartEnd steps of a plan that has them; nil for a caller that cannot.
	Parts PartRunner
	// Tap, if set, takes the values of each row that a SELECT returns, as SQLite gives them, in place of the DataRow that
	// would carry them: a cursor keeps the rows to encode them when they are fetched. The slice is the same for every row.
	Tap func(row []driver.Value) error
	// LockRow, if set, is called with the rowids of Plan.RowLocks of each row of a locking SELECT before the row is
	// used. An error ends the statement.
	LockRow func(refs []RowLockRef, rowids []driver.Value) error
}
