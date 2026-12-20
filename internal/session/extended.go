package session

import (
	"context"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/ddl"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/wire"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// stmtKind is what Execute does with a prepared statement.
type stmtKind int

const (
	kindEmpty   stmtKind = iota // an empty query string
	kindQuery                   // SELECT, VALUES, INSERT, UPDATE or DELETE: planned and run by the rewriter
	kindShow                    // SHOW
	kindUtility                 // SET, RESET, BEGIN, COMMIT, ROLLBACK and DDL: parsed again and run by exec
)

// prepared is a statement of the extended protocol. It holds no plan and no tree (D2): the text, the
// types of its parameters, and the columns of its result as analysis found them. Execute finds the plan in
// the plan cache by the text and these types, and makes it when it is not there.
type prepared struct {
	sql      string // shared with every statement of the same text, see retained.intern
	types    []uint32
	cols     []rewrite.Column
	rows     bool   // the statement returns rows, which may have no columns
	executes string // for an EXECUTE, the key of the statement it names, whose result it has: see result
	kind     stmtKind
	exit     bool  // COMMIT, ROLLBACK, PREPARE TRANSACTION or ROLLBACK TO, the only statements that a failed transaction runs
	checked  int64 // the catalog high-water mark at which the columns were last known to be right, see revalidate
	undone   int   // Session.undone then: a ROLLBACK TO since has taken catalog changes back, which the mark does not show
	reserved int64 // what the statement holds of the budget besides its text
	there    bool  // the types and columns are the Backend's (describeThere); the next analysis here replaces them
	thereGen int   // Session.thereGen when the Backend described the statement
	refs     int   // the statement itself and every portal bound to it: the last one to go releases the budget
}

// Bytes that a statement reserves besides its text: 64 per result column, 4 per parameter and 128 for
// the rest of it (D7).
const (
	columnBytes    = 64
	paramBytes     = 4
	statementBytes = 128
)

var (
	maxPrepared = index("pqlite.max_prepared_statements")
	recvTimeout = index("pqlite.recv_timeout")
)

// errNoStatement is the 26000 of a statement name that does not exist, as PostgreSQL words it for the
// unnamed statement (postgres.c:1671) and for a named one (prepare.c:452).
func errNoStatement(name string) *pgerr.Error {
	if name == "" {
		return pgerr.New(pgerr.UndefinedPstatement, "unnamed prepared statement does not exist")
	}
	return pgerr.New(pgerr.UndefinedPstatement, "prepared statement \"%s\" does not exist", name)
}

// nameKey is the key of a statement name: its first 63 bytes, as the hash table of prepared statements
// keeps them (prepare.c:376, NAMEDATALEN). Messages show the whole name. A longer name is copied, so that
// the key does not hold the message it came from.
func nameKey(name string) string {
	if len(name) > 63 {
		return strings.Clone(name[:63])
	}
	return name
}

// lookup finds the statement of a name that VerifyUTF8 has accepted.
func (s *Session) lookup(name string) (*prepared, error) {
	p := s.unnamed
	if name != "" {
		p = s.stmts[nameKey(name)]
	}
	if p == nil {
		return nil, errNoStatement(name)
	}
	return p, nil
}

// StatementText is the text of the statement name, "" if there is none.
func (s *Session) StatementText(name string) string {
	if p, err := s.lookup(name); err == nil {
		return p.sql
	}
	return ""
}

// drop gives up one reference to a statement, which a portal that was bound to it may outlive; the last
// one releases what the statement holds of the budget.
func (s *Session) drop(p *prepared) {
	if p.refs--; p.refs > 0 {
		return
	}
	s.retain.release(p.reserved)
	s.retain.unintern(p.sql)
}

func (s *Session) dropUnnamed() {
	if s.unnamed != nil {
		s.drop(s.unnamed)
		s.unnamed = nil
	}
}

// dropStatements drops every statement of the session, as Close does.
func (s *Session) dropStatements() {
	s.dropUnnamed()
	s.dropNamed()
}

// dropNamed drops the statements that have a name, which is all that DEALLOCATE ALL and DISCARD ALL drop
// (DropAllPreparedStatements, prepare.c:540).
func (s *Session) dropNamed() {
	for name, p := range s.stmts {
		s.drop(p)
		delete(s.stmts, name)
	}
}

// Parse is exec_parse_message (postgres.c:1390): it analyses sql with the parameter types that the client
// declared, 0 for one that is inferred, and stores the statement under name. It does not plan it: Execute
// does (R1).
func (s *Session) Parse(ctx context.Context, name, sql string, declared []uint32) error {
	s.stamp()
	return s.endOnError(s.parse(ctx, name, sql, declared))
}

func (s *Session) parse(ctx context.Context, name, sql string, declared []uint32) (err error) {
	defer s.recoverStmt(&err)
	if err := s.checkTxTimeout(); err != nil {
		return err
	}
	if err := verifyNames(name, sql); err != nil {
		return err
	}
	s.begin() // the implicit transaction, which Sync ends
	if name == "" {
		s.dropUnnamed() // before parsing: a Parse that fails leaves no unnamed statement (postgres.c:1452)
	}
	stmts, err := parseQuery(sql)
	if err != nil {
		return err
	}
	if len(stmts) > 1 {
		return pgerr.New(pgerr.SyntaxError, "cannot insert multiple commands into a prepared statement")
	}
	// Statement writes the types it finds into the slice that it is given and leaves it half done on an error.
	p := &prepared{types: append([]uint32{}, declared...)}
	if len(stmts) == 1 {
		node := stmts[0].Node
		tx, isTx := node.(*nodes.TransactionStmt)
		if p.exit = isTx && isEnd(tx); s.tx == txFailed && !p.exit {
			return errFailedTx()
		}
		if p.kind, err = kindOf(node); err != nil {
			return err
		}
		_, ctas := node.(*nodes.CreateTableAsStmt)
		if sel, ok := node.(*nodes.SelectStmt); ok && sel.IntoClause != nil {
			ctas = true
		}
		if p.kind != kindQuery && !ctas { // analysis checks a query's own
			if err := checkDeclared(p.types); err != nil {
				return err
			}
		}
		sctx, cancel := s.stmtContext(ctx)
		defer cancel()
		s.startWait()
		switch p.kind {
		case kindQuery:
			if s.backend != nil {
				err = s.describeThere(sctx, sql, p)
				break
			}
			err = s.analyzeQuery(sctx, stmt{sql, 0, node}, p)
		case kindShow:
			p.rows = true
			p.cols, err = s.showColumns(node.(*nodes.VariableShowStmt))
		case kindUtility:
			if ctas && s.backend != nil {
				err = s.describeThere(sctx, sql, p)
				break
			}
			if ctas { // the parameters of its query, which Bind gives values
				err = s.analyzeCTAS(sctx, stmt{sql, 0, node}, p)
				break
			}
			if ex, ok := node.(*nodes.ExecuteStmt); ok {
				p.executes = nameKey(ex.Name)
			}
			if f, ok := node.(*nodes.FetchStmt); ok && !f.Ismove && s.sqlCursors[f.Portalname] != nil { // FetchStmtTupleDescriptor
				p.rows, p.cols = true, s.sqlCursors[f.Portalname].desc
			}
		}
		if err != nil {
			return err
		}
	}
	return s.store(name, sql, p)
}

// result is the columns of the result of p and whether it returns rows. An EXECUTE has those of the statement that it
// names now, none when there is none (UtilityTupleDescriptor, utility.c:2210, which does not raise an error for one that
// does not exist), as a DEALLOCATE and a new PREPARE of the name change them.
func (s *Session) result(p *prepared) ([]rewrite.Column, bool) {
	if p.executes == "" {
		return p.cols, p.rows
	}
	if t := s.stmts[p.executes]; t != nil {
		return t.cols, t.rows
	}
	return nil, false
}

// verifyNames checks that what a message holds as text is valid UTF-8 (22021): pq_getmsgstring does it before
// any statement runs.
func verifyNames(texts ...string) error {
	for _, t := range texts {
		if err := pgtypes.VerifyUTF8(t); err != nil {
			return err
		}
	}
	return nil
}

// checkDeclared is the 42P18 for a declared parameter type that is 0 or unknown, which a statement that has no
// parameters of its own cannot settle (postgres.c:728).
func checkDeclared(types []uint32) error {
	for i, t := range types {
		if t == 0 || t == pgoid.UNKNOWNOID {
			return pgerr.New(pgerr.IndeterminateDatatype, "could not determine data type of parameter $%d", i+1)
		}
	}
	return nil
}

// kindOf is the kind of a statement that exec runs, or 0A000 for one that it does not.
func kindOf(n nodes.Node) (stmtKind, error) {
	if sel, ok := n.(*nodes.SelectStmt); ok && sel.IntoClause != nil {
		return kindUtility, nil // SELECT INTO is CREATE TABLE AS, and returns no rows
	}
	switch n.(type) {
	case *nodes.SelectStmt, *nodes.InsertStmt, *nodes.UpdateStmt, *nodes.DeleteStmt, *nodes.MergeStmt:
		return kindQuery, nil
	case *nodes.VariableShowStmt:
		return kindShow, nil
	case *nodes.VariableSetStmt, *nodes.TransactionStmt, *nodes.PrepareStmt, *nodes.ExecuteStmt, *nodes.DeallocateStmt, *nodes.ConstraintsSetStmt, *nodes.CreateTableAsStmt, *nodes.LockStmt, *nodes.NotifyStmt, *nodes.ListenStmt, *nodes.UnlistenStmt, *nodes.DoStmt, *nodes.DeclareCursorStmt, *nodes.FetchStmt, *nodes.ClosePortalStmt:
		return kindUtility, nil
	}
	if _, ok := n.(*nodes.CopyStmt); ok {
		return kindUtility, nil
	}
	if ddl.Handles(n) {
		return kindUtility, nil
	}
	return 0, unsupportedStmt(n)
}

// analyzeQuery is parse analysis of a SELECT, INSERT, UPDATE, DELETE or MERGE with variable parameters
// (pg_analyze_and_rewrite_varparams, postgres.c:696): it puts the resolved parameter types and the result
// columns in p. No plan is made.
func (s *Session) analyzeQuery(ctx context.Context, st stmt, p *prepared) error {
	hw, busy := s.cat.HighWater(), s.cat.Writing() // read before the snapshot: a change after it moves the mark
	return s.withSnapshot(ctx, func(x *stmtEnv) error {
		x.a.VarParams, x.a.ParamTypes = true, p.types
		q, err := x.a.Statement(ctx, st.sql, st.node)
		if err != nil {
			return err
		}
		if p.cols, err = (&rewrite.Rewriter{Cat: x.snap}).Columns(ctx, q); err != nil {
			return err
		}
		p.checked, p.undone = s.markOf(hw, busy, x), s.undone
		p.types = x.a.ParamTypes
		p.rows = q.CommandType == analyze.CmdSelect || len(q.ReturningList) > 0
		return nil
	})
}

// revalidate is RevalidateCachedQuery (plancache.c:675) for a statement whose result type is fixed (R4). When
// the catalog may have changed since the statement was last checked, it analyses the text again on a snapshot
// with the types that Parse settled, and returns the analysis error, or 0A000 if the columns are no longer the
// described ones. A statement that fails stays unchecked, so that it fails again until it is dropped. The
// catalog Tx keeps one version for all its changes, so the mark does not move when ROLLBACK TO takes some back:
// that is what Session.undone counts. The caller has started the wait budget and made ctx.
func (s *Session) revalidate(ctx context.Context, p *prepared) error {
	hw, busy := s.cat.HighWater(), s.cat.Writing()
	if p.kind != kindQuery || hw == p.checked && p.undone == s.undone {
		return nil
	}
	if p.there && s.backend != nil {
		return s.redescribeThere(ctx, p)
	}
	node, err := reparse(p.sql)
	if err != nil {
		return err
	}
	return s.withSnapshot(ctx, func(x *stmtEnv) error {
		x.a.ParamTypes = p.types
		q, err := x.a.Statement(ctx, p.sql, node)
		if err != nil {
			return err
		}
		cols, err := (&rewrite.Rewriter{Cat: x.snap}).Columns(ctx, q)
		if err != nil {
			return err
		}
		if err := checkResult(p, cols); err != nil {
			return err
		}
		if p.there { // the Backend's columns have no collation: these are the ones to keep
			p.cols, p.there = cols, false
		}
		p.checked, p.undone = s.markOf(hw, busy, x), s.undone
		return nil
	})
}

// markOf is the high-water mark that a statement analysed on x is right at: hw, the mark read before the
// snapshot, or the version of the snapshot when that is newer, which a catalog that no session had read yet is.
// A pinned snapshot is older than the catalog by whatever has committed since: it is right at its own version.
// While a transaction has a catalog change that is not committed (busy), hw may be its version, which the snapshot does
// not show and a rollback undoes, or a commit gives the same number: the statement is right at no mark then, and the next
// Describe or Bind analyses it again.
func (s *Session) markOf(hw int64, busy bool, x *stmtEnv) int64 {
	if x.snap == s.pinSnap {
		return x.snap.Version()
	}
	if busy {
		return -1
	}
	return max(hw, x.snap.Version())
}

// reparse is the tree of the text of a prepared statement, which holds no tree (D2).
func reparse(sql string) (nodes.Node, error) {
	stmts, err := parseQuery(sql)
	if err != nil || len(stmts) != 1 {
		return nil, pgerr.New(pgerr.InternalError, "the text of a prepared statement does not parse to one statement")
	}
	return stmts[0].Node, nil
}

// checkResult is the check of RevalidateCachedQuery (plancache.c:861) that the columns of a statement are those
// that Describe sent: the same number, and for each the name, type, type modifier and collation
// (equalRowTypes, tupdesc.c:1034).
func checkResult(p *prepared, cols []rewrite.Column) error {
	same := len(cols) == len(p.cols)
	for i := 0; same && i < len(cols); i++ {
		a, b := cols[i], p.cols[i]
		same = a.Name == b.Name && a.Type == b.Type && a.TypMod == b.TypMod && (a.Coll == b.Coll || p.there)
	}
	if !same {
		return pgerr.New(pgerr.FeatureNotSupported, "cached plan must not change result type")
	}
	return nil
}

// showColumns are the columns of a SHOW, which execShow sends: GetPGVariableResultDesc (guc_funcs.c:896)
// refuses an unknown setting when the statement is prepared.
func (s *Session) showColumns(n *nodes.VariableShowStmt) ([]rewrite.Column, error) {
	text := func(name string) rewrite.Column { return rewrite.Column{Name: name, Type: 25, TypMod: -1, TypLen: -1} }
	if lower(n.Name) == "all" {
		return []rewrite.Column{text("name"), text("setting"), text("description")}, nil
	}
	v, err := s.find(n.Name, false)
	if err != nil {
		return nil, err
	}
	return []rewrite.Column{text(v.name)}, nil
}

// store keeps p under name, which is "" for the unnamed statement, as StorePreparedStatement does
// (prepare.c:392) once analysis has succeeded: a name that exists is 42P05, and a session that holds
// pqlite.max_prepared_statements named statements gets 53400 (D8). The unnamed statement is not counted.
// A statement that does not fit the budget of the handler is 53200 (D7).
func (s *Session) store(name, sql string, p *prepared) error {
	key := nameKey(name)
	if name != "" {
		if s.stmts[key] != nil {
			return pgerr.New(pgerr.DuplicatePstatement, "prepared statement \"%s\" already exists", name)
		}
		if int64(len(s.stmts)) >= s.intVal(maxPrepared) {
			e := pgerr.New(pgerr.ConfigurationLimitExceeded, "too many prepared statements")
			e.Hint = "Close one or increase \"pqlite.max_prepared_statements\"."
			return e
		}
	}
	text, ok := s.retain.intern(sql)
	if ok {
		p.reserved = int64(columnBytes*len(p.cols)+paramBytes*len(p.types)) + statementBytes
		if ok = s.retain.reserve(p.reserved); !ok {
			s.retain.unintern(text)
		}
	}
	if !ok {
		return pgerr.New(pgerr.OutOfMemory, "out of memory")
	}
	p.sql, p.refs = text, 1
	if name == "" {
		s.unnamed = p
		return nil
	}
	if s.stmts == nil {
		s.stmts = map[string]*prepared{}
	}
	s.stmts[key] = p
	return nil
}

// DescribeStatement is exec_describe_statement_message (postgres.c:2646): the parameter types, and the
// columns of the result. In a failed transaction a statement that returns rows is refused before its
// parameters are described.
func (s *Session) DescribeStatement(ctx context.Context, name string) ([]uint32, []wire.Column, bool, error) {
	s.stamp()
	types, cols, rows, err := s.describeStatement(ctx, name)
	return types, cols, rows, s.endOnError(err)
}

func (s *Session) describeStatement(ctx context.Context, name string) (_ []uint32, _ []wire.Column, _ bool, err error) {
	defer s.recoverStmt(&err)
	if err := verifyNames(name); err != nil {
		return nil, nil, false, err
	}
	s.begin() // start_xact_command (postgres.c:2654): the implicit transaction, which Sync ends
	p, err := s.lookup(name)
	if err != nil {
		return nil, nil, false, err
	}
	cols, rows := s.result(p)
	if s.tx == txFailed && rows {
		return nil, nil, false, errFailedTx()
	}
	if p.rows { // a statement without rows is not revalidated (plancache.c:1776)
		sctx, cancel := s.stmtContext(ctx)
		defer cancel()
		s.startWait()
		if err := s.revalidate(sctx, p); err != nil {
			return p.types, nil, false, err // the parameters are described before the error, as postgres.c:2717 does
		}
	}
	return p.types, exec.RowDescription(cols), rows, nil
}

// CloseStatement drops a statement; one that does not exist is not an error (postgres.c:4897).
func (s *Session) CloseStatement(name string) error {
	if err := verifyNames(name); err != nil {
		return s.endOnError(err)
	}
	if name == "" {
		s.dropUnnamed()
	} else if key := nameKey(name); s.stmts[key] != nil {
		s.drop(s.stmts[key])
		delete(s.stmts, key)
	}
	return nil
}

// Sync ends the implicit transaction, as the Sync message ends the transaction command (postgres.c:4976). A
// transaction block is left open.
func (s *Session) Sync(ctx context.Context) error {
	if s.backend != nil {
		return s.syncBackend(ctx)
	}
	if s.tx == txOpen && !s.block {
		if err := s.readyCommit(ctx); err != nil {
			return err
		}
		return s.finish(context.WithoutCancel(ctx), true)
	}
	return nil
}
