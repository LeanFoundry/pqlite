package session

import (
	"context"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/ddl"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/wire"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// execUtility runs a statement that ddl handles, as standard_ProcessUtility (utility.c:543) does: on
// the writer, inside the transaction of the session. Outside a block the query string's implicit
// transaction commits it (see run); inside a block it commits with the block, and an error fails the
// block.
func (s *Session) execUtility(ctx context.Context, st stmt, single bool, w wire.Results) (string, error) {
	return s.withDDL(ctx, st, single, w, func(x *ddl.Ctx) (string, error) {
		var truncated []uint32
		x.Truncated = func(relids []uint32) { truncated = relids }
		tag, err := ddl.Exec(ctx, x, st.node)
		if err == nil && len(truncated) > 0 {
			prevW := s.runW
			s.runW = w // the notices of the triggers go to the client as they are raised
			err = s.fireTruncate(ctx, x.Conn, x.Fn, truncated)
			s.runW = prevW
		}
		return tag, err
	})
}

// withDDL does what execUtility does before the statement runs, and calls run with the context that ddl runs it in.
func (s *Session) withDDL(ctx context.Context, st stmt, single bool, w wire.Results, run func(*ddl.Ctx) (string, error)) (string, error) {
	s.snapshotSet = true
	// PreventCommandIfReadOnly (utility.c:404) comes first: a refused statement takes no writer. VACUUM and
	// ANALYZE are COMMAND_OK_IN_READ_ONLY_TXN (utility.c:282) and take the writer as in any transaction: the
	// statistics that SQLite's ANALYZE writes are derived data, as PostgreSQL's pg_statistic rows are, and
	// every check they have runs. DISCARD is too: it drops the temp tables, which a read-only transaction may write.
	_, vacuum := st.node.(*nodes.VacuumStmt)
	_, discard := st.node.(*nodes.DiscardStmt)
	if !vacuum && !discard && s.vars[txReadOnly].val == "on" {
		return "", pgerr.New(pgerr.ReadOnlySqlTransaction, "cannot execute %s in a read-only transaction", ddl.CommandTag(st.node))
	}
	// The writer fails with 40001 when the pin of the transaction is stale, which must not hide the error of a
	// statement that cannot run in a block (PreventInTransactionBlock, xact.c:3667, comes first in PostgreSQL).
	inBlock, topLevel := s.preventLevel(single)
	if s.pin != nil {
		if err := ddl.PreventIn(st.node, inBlock, topLevel); err != nil {
			return "", err
		}
	}
	conn, err := s.writer(ctx)
	if err != nil {
		return "", err
	}
	names, path, err := s.livePath(ctx, s.ctx.Snapshot)
	if err != nil {
		return "", err
	}
	owner, err := ddl.RoleOID(ctx, conn, s.user)
	if err != nil {
		return "", err
	}
	env, _ := s.env()
	a, fctx := s.newAnalyzer(ctx, s.ctx.Snapshot, path, env)
	a.Notice = s.noticeTo(w)
	fctx.Sink = s.noticeTo(w) // the warnings of a function that a default calls
	// The sequence functions of a default that the statement evaluates (ADD COLUMN ... DEFAULT nextval())
	// read the catalog of the running statement, as in runQuery.
	prevA, prevCtx, prevConn := s.analyzer, s.stmtCtx, s.stmtConn
	s.analyzer, s.stmtCtx, s.stmtConn = a, ctx, conn
	defer func() { s.analyzer, s.stmtCtx, s.stmtConn = prevA, prevCtx, prevConn }()
	x := &ddl.Ctx{
		Tx: s.ctx, Conn: conn, Path: path, Names: names, User: s.user, Owner: owner, Fn: fctx, TopLevel: topLevel,
		Analyzer: func() *analyze.Analyzer { c := *a; return &c },
		Notice:   s.noticeTo(w),
		InBlock:  inBlock,
		SubDepth: len(s.frames),
		SQL:      st.sql,

		SeqAltered: s.seqAltered,

		AllowInPlaceTablespaces: s.vars[allowInPlace].val == "on",
		AllowSystemTableMods:    s.allowSystemTableMods,
		NoCheckFunctionBodies:   s.vars[checkFunctionBodies].val != "on",
	}
	x.OnCommit = s.registerOnCommit
	x.InitTemp = func(ctx context.Context) (uint32, error) {
		nsp, err := ddl.CreateTempNamespace(ctx, x, catalog.TempSchemaName(s.tempNumber()))
		if err == nil {
			s.tempNS = nsp
		}
		return nsp, err
	}
	// A row of the statement's table that another session holds and that the statement changed was waited for (rowHook); a
	// wait that failed fails the statement, as the lock does in PostgreSQL.
	tag, err := run(x)
	return tag, s.lockWins(err)
}

// inBlock reports whether a statement is in a transaction block as PreventInTransactionBlock
// (xact.c:3667) sees it: an explicit block, or a query string of several statements. single is
// true if the statement is the only one of its query string.
func (s *Session) inBlock(single bool) bool { return s.block || !single }

// preventLevel is what PreventInTransactionBlock looks at for a statement: whether it is in a transaction block, and
// whether it is top level. A statement that a function runs is not, and is in a block only if the client opened one.
func (s *Session) preventLevel(single bool) (inBlock, topLevel bool) {
	if s.callDepth > 0 {
		return s.block, false
	}
	return s.inBlock(single), true
}

// logLevels orders the message levels of client_min_messages and of the severity of a notice.
var logLevels = map[string]int{
	"debug5": 1, "debug4": 2, "debug3": 3, "debug2": 4, "debug1": 5, "log": 6, "info": 7,
	"notice": 8, "warning": 9, "error": 10,
}

// shows reports whether the client gets a message of the given severity, in lower case:
// client_min_messages must not be above it (should_output_to_client, elog.c:248). INFO always goes.
func (s *Session) shows(severity string) bool {
	return severity == "info" || logLevels[severity] >= logLevels[s.vars[clientMinMessages].val]
}

// noticeTo returns the function that sends a notice to the client of w if shows says so.
func (s *Session) noticeTo(w wire.Results) func(*pgerr.Error) {
	return func(e *pgerr.Error) {
		if !s.replay && s.shows(lower(e.Severity)) {
			w.Notice(e)
		}
	}
}
