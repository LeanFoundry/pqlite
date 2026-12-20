package session

import (
	"context"
	"database/sql/driver"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/ddl"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// tempNumbers are the numbers that the temp schemas of the open sessions are named after,
// pg_temp_<n>. The handler hands out the lowest free one, so a number is never in use twice and
// the schema of a closed session can be reused (D3).
type tempNumbers struct {
	mu   sync.Mutex
	used []bool
	kept []bool // taken by reserve: no session has the number, but its schema could not be dropped
}

func (t *tempNumbers) alloc() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	for n, u := range t.used {
		if !u {
			t.used[n] = true
			return n
		}
	}
	t.used = append(t.used, true)
	return len(t.used) - 1
}

// reserve takes the number n for good: the schema pg_temp_<n> could not be dropped, and no session may
// name it.
func (t *tempNumbers) reserve(n int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for len(t.used) <= n {
		t.used = append(t.used, false)
	}
	for len(t.kept) <= n {
		t.kept = append(t.kept, false)
	}
	t.used[n], t.kept[n] = true, true
}

// claim takes the number n unless a session has it, and says whether it did.
func (t *tempNumbers) claim(n int) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if n < len(t.used) && t.used[n] && (n >= len(t.kept) || !t.kept[n]) {
		return false
	}
	for len(t.used) <= n {
		t.used = append(t.used, false)
	}
	t.used[n] = true
	return true
}

func (t *tempNumbers) release(n int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if n < len(t.used) {
		t.used[n] = false
	}
	if n < len(t.kept) {
		t.kept[n] = false
	}
}

// tempNumber returns the number of the session's temp schema, taking the lowest free one at the
// first call. The session keeps it until releaseTempNumber.
func (s *Session) tempNumber() int {
	if !s.hasTempNum {
		s.tempNum, s.hasTempNum = s.handler.temps.alloc(), true
	}
	return s.tempNum
}

// releaseTempNumber gives the number back, once the cleanup of the session's temp schema has ended.
// It does nothing for a session without one.
func (s *Session) releaseTempNumber() {
	if s.hasTempNum {
		s.handler.temps.release(s.tempNum)
		s.hasTempNum = false
	}
}

// tempNamespace returns the OID of the session's temp schema as snap has it, 0 if snap has none
// (D4): the transaction that created it was rolled back, or one that has dropped it has not ended. A
// statement then does not resolve pg_temp to a schema that is not there, but the session keeps the OID,
// because a ROLLBACK brings the row back with its tables. The number of the session is its own in
// the process, so a schema named after it is the session's, whatever its OID: a rolled-back DROP and
// CREATE TEMP leave the old one, which the session adopts.
func (s *Session) tempNamespace(ctx context.Context, snap *catalog.Snapshot) (uint32, error) {
	if s.tempNS != 0 {
		ns, err := snap.Namespace(ctx, s.tempNS)
		if err != nil || ns != nil {
			return s.tempNS, err
		}
	}
	if !s.hasTempNum {
		return 0, nil
	}
	ns, err := snap.NamespaceByName(ctx, catalog.TempSchemaName(s.tempNum))
	if err != nil || ns == nil {
		return 0, err
	}
	s.tempNS = ns.OID
	return ns.OID, nil
}

// MyTempSchema implements pgfunc.SessionInfo: pg_my_temp_schema, the OID of the session's temp
// schema as the statement's catalog has it, 0 if there is none.
func (s *Session) MyTempSchema() (uint32, error) {
	if s.analyzer == nil {
		return 0, nil
	}
	return s.tempNamespace(s.stmtCtx, s.analyzer.Cat)
}

// IsOtherTempSchema implements pgfunc.SessionInfo: pg_is_other_temp_schema, true for a temp
// schema that is not the session's own (isOtherTempNamespace, namespace.c:3713).
func (s *Session) IsOtherTempSchema(oid uint32) (bool, error) {
	if s.analyzer == nil {
		return false, nil
	}
	mine, err := s.tempNamespace(s.stmtCtx, s.analyzer.Cat)
	if err != nil || oid == mine {
		return false, err
	}
	ns, err := s.analyzer.Cat.Namespace(s.stmtCtx, oid)
	if err != nil || ns == nil {
		return false, err
	}
	return catalog.IsTempSchemaName(ns.Name), nil
}

// tempSchemas lists the names of the temp schemas in the committed catalog, on a reader: it takes no
// writer.
func (h *Handler) tempSchemas(ctx context.Context) ([]string, error) {
	l, err := h.sched.AcquireRead(ctx, h.sched.NewBudget(0))
	if err != nil {
		return nil, err
	}
	defer h.sched.Release(l)
	r, err := l.Conn.Query(ctx, "SELECT nspname FROM pg_namespace")
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var names []string
	dest := make([]driver.Value, 1)
	for {
		if err := r.Next(dest); err == io.EOF {
			return names, nil
		} else if err != nil {
			return nil, err
		}
		if name := dest[0].(string); catalog.IsTempSchemaName(name) {
			names = append(names, name)
		}
	}
}

// dropTemp drops the temp schema name, if it is there, with everything in it, in a write transaction of its
// own that waits for the writer without limit and commits through the Commit hook (D10, D11). The caller is not a statement: no search path, no
// notices, and the schema belongs to the bootstrap superuser (U2: the cleanup needs only Tx and Conn of a
// ddl.Ctx). It must not run after the scheduler is closed; the server ends every session first (U4).
func (h *Handler) dropTemp(ctx context.Context, name string) error {
	l, err := h.sched.AcquireWrite(ctx, h.sched.NewBudget(0))
	if err != nil {
		return err
	}
	conn := l.Conn
	if _, err := conn.Exec(ctx, "BEGIN IMMEDIATE"); err != nil {
		h.sched.Release(l)
		return err
	}
	if h.commit != nil {
		if err := conn.StartCapture(h.cat.IsTemp); err != nil {
			conn.Exec(context.Background(), "ROLLBACK")
			h.sched.Release(l)
			return err
		}
	}
	tx, err := h.cat.BeginWrite(ctx, conn)
	if err != nil {
		conn.DropCapture()
		conn.Exec(context.Background(), "ROLLBACK")
		h.sched.Release(l)
		return err
	}
	committed := false
	defer func() {
		if !committed {
			conn.DropCapture()
			conn.Exec(context.Background(), "ROLLBACK")
		}
		tx.End()
		if conn.InTransaction() {
			conn.Reopen()
		}
		h.sched.Release(l)
	}()
	ns, err := tx.NamespaceByName(ctx, name)
	if err != nil || ns == nil {
		return err
	}
	x := &ddl.Ctx{Tx: tx, Conn: conn, User: "postgres", Owner: pgoid.BOOTSTRAP_SUPERUSERID, TopLevel: true}
	if err := ddl.DropTempNamespaces(ctx, x, []uint32{ns.OID}); err != nil {
		return err
	}
	commit := func() error {
		_, err := conn.Exec(ctx, "COMMIT")
		return err
	}
	if h.commit == nil {
		err = commit()
		committed = err == nil
	} else if segs, cerr := conn.EndCapture(); cerr != nil {
		err = cerr
	} else {
		committed, err = h.callCommit(ctx, conn, segs, nil, commit)
	}
	if committed {
		h.sched.NoteCommit()
	}
	return err
}

// CleanTemp drops every temp schema of the database, left by sessions of an earlier server that did not
// end (D11), each in a transaction of its own. The server calls it after SetCaches and before it listens, so
// no session has a schema of its own yet. A schema that cannot be dropped is logged and its number reserved,
// so that no session names it; it does not stop the start. An error is a failure to list the schemas.
func (h *Handler) CleanTemp(ctx context.Context) error {
	names, err := h.tempSchemas(ctx)
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := h.dropTemp(ctx, name); err != nil {
			h.logf("dropping the temp schema %s: %v", name, err)
			n, _ := strconv.Atoi(strings.TrimPrefix(name, "pg_temp_"))
			h.temps.reserve(n)
		}
	}
	return nil
}

// DropOtherTemp drops the temp schemas that no open session of this handler has, each in a transaction of its own:
// those that the sessions of another server made while it wrote the database, and those that a session here could
// not drop. The number of each stays taken while its schema is dropped, and after a failure, which is logged.
func (h *Handler) DropOtherTemp(ctx context.Context) error {
	names, err := h.tempSchemas(ctx)
	if err != nil {
		return err
	}
	for _, name := range names {
		n, err := strconv.Atoi(strings.TrimPrefix(name, "pg_temp_"))
		if err != nil || !h.temps.claim(n) {
			continue
		}
		if err := h.dropTemp(ctx, name); err != nil {
			h.logf("dropping the temp schema %s: %v", name, err)
			h.temps.reserve(n)
			continue
		}
		h.temps.release(n)
	}
	return nil
}

// dropTempSchema is the end of the session's temp schema (D10). A number without a schema in the committed
// catalog is freed at once, with no writer. Otherwise the schema goes with its tables in a write transaction
// that waits for the writer as long as it takes, and then the number is free. If the drop fails the error is
// logged and the number stays taken, so that no session names the schema that is still there; the next start
// removes it.
func (s *Session) dropTempSchema() {
	if !s.hasTempNum || s.handler == nil || s.sched == nil || s.cat == nil {
		return
	}
	name := catalog.TempSchemaName(s.tempNum)
	names, err := s.handler.tempSchemas(context.Background())
	if err == nil && slices.Contains(names, name) {
		err = s.handler.dropTemp(context.Background(), name)
	}
	if err != nil {
		s.handler.logf("dropping the temp schema %s: %v", name, err)
		s.handler.temps.reserve(s.tempNum) // DropOtherTemp may drop it
		return
	}
	s.tempNS = 0
	s.releaseTempNumber()
}

// onCommit is an ON COMMIT action of a temp table that the session has to run at each commit. The list
// is not kept in step with the transactions (PostgreSQL's creating_subid and deleting_subid): an entry
// whose table is not in the catalog of the committing transaction, because a rollback undid its CREATE
// or a DROP removed it, is skipped there and removed once the commit has gone through (D16).
type onCommit struct {
	relid  uint32
	action nodes.OnCommitAction
}

// registerOnCommit is register_on_commit_action (tablecmds.c:20011).
func (s *Session) registerOnCommit(relid uint32, action nodes.OnCommitAction) {
	s.onCommits = append(s.onCommits, onCommit{relid, action})
}

// runOnCommit is PreCommit_on_commit_actions (tablecmds.c:20070) for the writer's transaction, just before
// its COMMIT: the tables with ON COMMIT DELETE ROWS are emptied, then those with ON COMMIT DROP dropped, the
// latest registered first. A table that is not there is left out, and gone lists it and the tables dropped,
// for forget once the commit has succeeded. A session whose transaction holds no writer does not call it: the
// rows of a DELETE ROWS table come from a transaction that wrote, and a DROP table was made by one.
func (s *Session) runOnCommit(ctx context.Context) (gone []uint32, err error) {
	var truncate, drop []uint32
	for i := len(s.onCommits) - 1; i >= 0; i-- {
		oc := s.onCommits[i]
		cl, err := s.ctx.Class(ctx, oc.relid)
		if err != nil {
			return nil, err
		}
		switch {
		case cl == nil:
			gone = append(gone, oc.relid)
		case oc.action == nodes.ONCOMMIT_DELETE_ROWS:
			truncate = append(truncate, oc.relid)
		case oc.action == nodes.ONCOMMIT_DROP:
			drop = append(drop, oc.relid)
		}
	}
	// The row by row DELETE of a table in a foreign key calls pgi for each index entry, which needs the function context.
	env, _ := s.env()
	_, fctx := s.newAnalyzer(ctx, s.ctx.Snapshot, nil, env)
	x := &ddl.Ctx{Tx: s.ctx, Conn: s.write.Conn, Fn: fctx, TopLevel: true}
	if len(truncate) > 0 {
		if err := ddl.TruncateOnCommit(ctx, x, truncate); err != nil {
			return nil, err
		}
	}
	if len(drop) > 0 {
		if err := ddl.DropOnCommit(ctx, x, drop); err != nil {
			return nil, err
		}
	}
	return append(gone, drop...), nil
}

// forgetOnCommit removes the actions of the tables gone, after the transaction that dropped them has committed.
func (s *Session) forgetOnCommit(gone []uint32) {
	s.onCommits = slices.DeleteFunc(s.onCommits, func(oc onCommit) bool { return slices.Contains(gone, oc.relid) })
}
