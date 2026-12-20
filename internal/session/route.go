package session

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/advlock"
	"github.com/LeanFoundry/pqlite/internal/dml"
	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/wire"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// Backend is a session on the node that writes, which runs the transactions that a session of this node hands to it
// (Config.Route). A wire.Session is one.
type Backend interface {
	Simple(ctx context.Context, sql string, w wire.Results) error
	Parse(ctx context.Context, name, sql string, paramTypes []uint32) error
	Bind(ctx context.Context, portal, statement string, paramFormats []int16, params [][]byte, resultFormats []int16) error
	Execute(ctx context.Context, portal string, maxRows int, w wire.Results) (suspended bool, err error)
	ClosePortal(name string) error
	// DescribeStatement gives the parameter types and the result columns of a prepared statement, and whether it
	// returns rows, as the Backend's catalog has them.
	DescribeStatement(ctx context.Context, name string) ([]uint32, []wire.Column, bool, error)
	Sync(ctx context.Context) error
	TxStatus() byte
	// Keeps says that the Backend holds state of the session that only it has, a sequence value that currval
	// gives: the session keeps the Backend for good then.
	Keeps() bool
	// Fail says that the session met err in a message that the Backend did not get: a block there fails as it does
	// here, and an implicit transaction that has not synced yet is rolled back, so that COMMIT and Sync undo what
	// the transaction did there. It does nothing for a transaction that has failed or ended.
	Fail(err error)
	// Broken gives the error that ended the connection to the Backend, nil while it works.
	Broken() error
	// CatalogGen counts the catalog writes that the session on the Backend has made: a statement prepared there may
	// have another result once it has grown.
	CatalogGen() uint64
	Close()
}

// Route gives the Backend that runs a transaction from its first statement that needs the writer, or nil to run
// it here.
type Route func(ctx context.Context, info RouteInfo) (Backend, error)

// RouteInfo is what a Backend starts with: the session's user and database, and its settings that differ from the
// server's, in the text set_config accepts.
type RouteInfo struct {
	User, Database string
	Settings       map[string]string
	// PID is, with Config.ReplicateNotify only, the process ID of the session that moves. The Backend sends the
	// notifications
	// of the transaction as that session, and does not record its LISTEN and UNLISTEN: they stay with the session.
	PID uint32
}

// Broken implements Backend: a session in this process has no connection to break.
func (s *Session) Broken() error { return nil }

// CatalogGen implements Backend: the catalog writes of the transactions that have ended and of the one that runs.
func (s *Session) CatalogGen() uint64 {
	if s.ctx != nil {
		return s.catGen + uint64(s.ctx.Writes())
	}
	return s.catGen
}

// endCatalogTx ends the catalog Tx of the writer, after its transaction has ended.
func (s *Session) endCatalogTx() {
	s.catGen += uint64(s.ctx.Writes())
	s.ctx.End()
	s.ctx = nil
}

// notedThere counts a statement that is not a query once more when the Backend's catalog has changed since it last said:
// a function that the Backend ran may have changed the result of a statement prepared there.
func (s *Session) notedThere(b Backend) {
	if g := b.CatalogGen(); g != s.thereCat {
		s.thereCat = g
		s.thereGen++
	}
}

// errRouted is what writer returns when Config.Route gave the session a Backend: the statement that asked runs there.
var errRouted = errors.New("session: the statement runs on the Backend")

// route asks Config.Route for a Backend when the session needs the writer. A nil Backend leaves the statement here.
// Only a query string or an Execute can move to a Backend: another message that needs one fails with 0A000.
func (s *Session) route(ctx context.Context) error {
	if s.handler.route == nil {
		return nil
	}
	if s.backend == nil {
		b, err := s.handler.route(ctx, s.routeInfo())
		if err != nil || b == nil {
			return err
		}
		if err := s.snapshotRefusal(); err != nil {
			b.Close()
			return err // before the Backend is bound: it would run the statements that follow the error
		}
		if s.lockedHere() {
			b.Close()
			fe := pgerr.New(pgerr.AdminShutdown, "terminating connection because this server no longer writes: the session's advisory locks are gone")
			fe.Severity = "FATAL"
			return fe
		}
		if s.hasTempNum {
			b.Close()
			fe := pgerr.New(pgerr.AdminShutdown, "terminating connection because this server no longer writes: the session's temporary objects are not on the server that does")
			fe.Severity = "FATAL"
			return fe
		}
		s.backend = b
	}
	if !s.routable {
		s.unbind()
		return pgerr.New(pgerr.FeatureNotSupported, "this message cannot write on this node")
	}
	return errRouted
}

// lockedHere says that the session holds a session advisory lock in this server's table. Once Route gives a Backend,
// this server no longer writes, and the lock is not the cluster's: the session ends, as PostgreSQL's connections to an
// old primary end at a failover.
func (s *Session) lockedHere() bool {
	for _, n := range s.handler.locks.Counts(&s.advisory) {
		if n[advlock.Share][advlock.Session]+n[advlock.Exclusive][advlock.Session] > 0 {
			return true
		}
	}
	return false
}

// routeInfo gives the settings as they are outside the transaction; the transaction's own changes go in the prefix.
func (s *Session) routeInfo() RouteInfo {
	set := map[string]string{}
	for i := range s.vars {
		v := &s.vars[i]
		if i == sessionAuth || i == txReadOnly || i == txIsolation || i == txDeferrable || v.def.ctx != ctxUser && v.def.ctx != ctxSuset {
			continue
		}
		if val := baseValue(v); val != s.handler.defaults[i].val {
			set[v.name] = val
		}
	}
	for _, v := range s.ph {
		set[v.name] = baseValue(v)
	}
	info := RouteInfo{User: s.user, Database: s.database, Settings: set}
	if s.handler.replicate {
		info.PID = s.notify.pid
	}
	return info
}

// baseValue is v's value before the transaction changed it.
func baseValue(v *gucVar) string {
	val := v.val
	for e := v.stack; e != nil; e = e.prev {
		val = e.prior
	}
	return val
}

// prefix is what the Backend runs before the statement that moved: BEGIN with the modes of the transaction, the
// savepoints, and between them the settings and the SET CONSTRAINTS state of each level, so that ROLLBACK TO and
// COMMIT on the Backend undo and keep what they would here.
func (s *Session) prefix(ctx context.Context) string {
	var b strings.Builder
	b.WriteString("BEGIN ISOLATION LEVEL " + strings.ToUpper(s.vars[txIsolation].val))
	if s.vars[txReadOnly].val == "on" {
		b.WriteString(" READ ONLY")
	}
	if s.vars[txDeferrable].val == "on" {
		b.WriteString(" DEFERRABLE")
	}
	b.WriteString(";")
	sets := s.levelSets()
	// The deferral of a level is the one the next frame saved, and the session's own for the last level.
	deferral := func(i int) *dml.Deferral {
		if i < len(s.frames) {
			return s.frames[i].deferral
		}
		return s.deferral
	}
	b.WriteString(sets[1] + s.setConstraints(ctx, deferral(0)) + s.levelNotes(0))
	for i, f := range s.frames {
		b.WriteString("SAVEPOINT " + quoteIdentifier(f.name) + ";" + sets[i+2] + s.setConstraints(ctx, deferral(i+1)) + s.levelNotes(i+1))
	}
	return b.String()
}

// levelNotes gives the statement that sends the notifications that the transaction noted at a nest level, so that the
// Backend has them at that level, where ROLLBACK TO drops them. Only a STABLE or IMMUTABLE function can have sent one
// here: a statement that sends one otherwise (NOTIFY, a DO block, a VOLATILE function) needs the writer, and runs on
// the Backend.
func (s *Session) levelNotes(level int) string {
	from, to := 0, len(s.notify.notes)
	if level > 0 {
		from = s.frames[level-1].notes
	}
	if level < len(s.frames) {
		to = s.frames[level].notes
	}
	if qs := s.carry(s.notify.notes[from:to]); len(qs) > 0 {
		return strings.Join(qs, ";") + ";"
	}
	return ""
}

// carry is notesSQL of the notifications that go to the Backend with the transaction, and none without ReplicateNotify:
// the session delivers them itself then, as it always did.
func (s *Session) carry(notes []pendingNote) []string {
	if !s.handler.replicate {
		return nil
	}
	return notesSQL(notes)
}

// A SELECT that sends notes has a column for each (at most 1664), and a query string is one message, which the
// connection to the Backend limits: notesSQL cuts them into statements of at most maxCarryCount notifications and
// maxCarryBytes, and the session fails with 54000 when the statements of a transaction together are over maxCarry.
const (
	maxCarryCount = 100
	maxCarryBytes = 256 << 10
	maxCarry      = 4 << 20
)

// notesSQL gives the SELECTs that send notes, in order, none for none.
func notesSQL(notes []pendingNote) []string {
	var out []string
	var calls []string
	size := 0
	flush := func() {
		if len(calls) > 0 {
			out = append(out, "SELECT "+strings.Join(calls, ", "))
			calls, size = nil, 0
		}
	}
	for _, n := range notes {
		c := "pg_notify(" + quoteLiteral(n.channel) + ", " + quoteLiteral(n.payload) + ")"
		if len(calls) >= maxCarryCount || size+len(c) > maxCarryBytes {
			flush()
		}
		calls = append(calls, c)
		size += len(c)
	}
	flush()
	return out
}

// checkCarry is 54000 for notifications that are too many to send to the Backend with the transaction.
func (s *Session) checkCarry() error {
	if !s.handler.replicate {
		return nil
	}
	total := 0
	for _, q := range notesSQL(s.notify.notes) {
		total += len(q)
	}
	if total > maxCarry {
		return pgerr.New(pgerr.ProgramLimitExceeded, "too many notifications to send to the server that writes in one transaction")
	}
	return nil
}

// clearNotes forgets the notifications of the transaction, once the Backend has them.
func (s *Session) clearNotes() {
	if !s.handler.replicate {
		return
	}
	s.notify.notes = nil
	clear(s.notify.noteSet)
	for i := range s.frames {
		s.frames[i].notes = 0
	}
}

// setConstraints gives the SET CONSTRAINTS statements that make the state d from none; a constraint dropped since
// is left out, as it no longer has a state.
func (s *Session) setConstraints(ctx context.Context, d *dml.Deferral) string {
	if !d.Active() {
		return ""
	}
	mode := func(deferred bool) string {
		if deferred {
			return " DEFERRED;"
		}
		return " IMMEDIATE;"
	}
	var b strings.Builder
	if d.All != nil {
		b.WriteString("SET CONSTRAINTS ALL" + mode(*d.All))
	}
	s.withSnapshot(ctx, func(x *stmtEnv) error {
		for _, oid := range slices.Sorted(maps.Keys(d.Keys)) {
			c, err := x.snap.Constraint(ctx, oid)
			if err != nil || c == nil {
				continue
			}
			ns, err := x.snap.Namespace(ctx, c.Namespace)
			if err != nil || ns == nil {
				continue
			}
			b.WriteString("SET CONSTRAINTS " + quoteIdentifier(ns.Name) + "." + quoteIdentifier(c.Name) + mode(d.Keys[oid]))
		}
		return nil
	})
	return b.String()
}

// levelSets gives, for each nest level, the set_config calls that redo what the level did to the settings.
func (s *Session) levelSets() map[int]string {
	sets := map[int]string{}
	add := func(v *gucVar) {
		after := v.val
		for e := v.stack; e != nil; e = e.prev {
			var calls string
			switch e.state {
			case stSet:
				calls = setConfig(v.name, after, false)
			case stLocal:
				calls = setConfig(v.name, after, true)
			case stSetLocal:
				calls = setConfig(v.name, e.masked, false) + setConfig(v.name, after, true)
			}
			sets[e.level] = calls + sets[e.level]
			after = e.prior
		}
	}
	for _, v := range s.stacked {
		add(v)
	}
	return sets
}

func setConfig(name, val string, local bool) string {
	l := "false"
	if local {
		l = "true"
	}
	return "SELECT set_config(" + quoteLiteral(name) + ", " + quoteLiteral(val) + ", " + l + ");"
}

func quoteLiteral(v string) string { return "'" + strings.ReplaceAll(v, "'", "''") + "'" }

// forward runs stmts, the rest of the query string sql, on the Backend. A statement that changes the transaction or
// the settings runs here too once the Backend has run it, so that the session agrees with the Backend after it.
// The session keeps the Backend until its transaction ends, or for good once the Backend holds something of the
// session's: a temp table or a LISTEN.
func (s *Session) forward(ctx context.Context, sql string, stmts []parser.Stmt, w wire.Results) error {
	b := s.backend
	for _, st := range stmts {
		if err := s.heldName(st.Node); err != nil {
			return err
		}
	}
	if err := s.handOver(ctx); err != nil {
		return err
	}
	if err := s.prepareThere(ctx, stmts); err != nil {
		return err
	}
	for _, st := range stmts {
		switch st.Node.(type) {
		case *nodes.SelectStmt, *nodes.InsertStmt, *nodes.UpdateStmt, *nodes.DeleteStmt:
		default:
			s.thereGen++
		}
	}
	m := &mirror{Results: w, s: s, ctx: ctx, stmts: stmts}
	s.listenBefore(stmts, m)
	send := sql[stmts[0].Offset:]
	if notes := s.carry(s.notify.notes); len(notes) > 0 && !s.block {
		// The notifications of the implicit transaction so far go first, in the same one; the block's went in its prefix.
		send, m.skip = strings.Join(notes, ";")+";"+send, len(notes)
		s.clearNotes()
	}
	err := b.Simple(ctx, send, m)
	if err == nil {
		err = m.err
	}
	if err == nil && s.tx == txOpen && !s.block {
		err = s.finish(context.WithoutCancel(ctx), true)
	}
	s.endedThere(b, err)
	s.notedThere(b)
	s.sticky = s.sticky || b.Keeps()
	if b.TxStatus() == 'I' && !s.sticky {
		s.unbind()
	}
	return s.lost(b, err)
}

// lost is err, or the FATAL error that ends the connection of the client when the connection to a Backend that the
// session keeps for good has broken: what only the Backend held (temp tables, sequence values, LISTEN) is gone, and
// PostgreSQL ends the connection too when its backend dies. A Backend that the session does not keep is dropped, and
// the next statement that needs the writer gets another.
func (s *Session) lost(b Backend, err error) error {
	be := b.Broken()
	if be == nil || !s.sticky {
		return err
	}
	var pe *pgerr.Error
	if errors.As(be, &pe) && pe.Code == "08007" {
		fe := *pe
		fe.Severity = "FATAL"
		return &fe
	}
	fe := pgerr.New("08006", "the connection to the server that holds this session's state ended: %v", be)
	fe.Severity = "FATAL"
	return fe
}

// snapshotRefusal is the 40001 of a transaction that cannot move to the Backend: see handOver.
func (s *Session) snapshotRefusal() error {
	if s.pin != nil && s.pinRead {
		return pgerr.New(pgerr.TRSerializationFailure, "could not serialize access due to concurrent update")
	}
	return nil
}

// forwardUpTo forwards stmts[i:j] where j is the first statement after i that is on a cursor of this session, or the end,
// and gives j. Those run here, so that what comes after the write in a transaction block still finds the cursor; a query
// string that is not a block runs as one transaction on the Backend and cannot be split.
func (s *Session) forwardUpTo(ctx context.Context, sql string, stmts []parser.Stmt, i int, w wire.Results) (int, error) {
	j := i + 1
	for j < len(stmts) && !s.localCursorOp(stmts[j].Node) {
		j++
	}
	if j == len(stmts) {
		return j, s.forward(ctx, sql, stmts[i:], w)
	}
	if !s.block {
		return j, pgerr.New(pgerr.FeatureNotSupported, "a cursor of this session cannot be read after a statement ran on the leader in a query string that is not a transaction block")
	}
	return j, s.forward(ctx, sql[:stmts[j-1].Offset+stmts[j-1].Length], stmts[i:j], w)
}

// localCursorOp says whether n is a FETCH, MOVE or CLOSE of a cursor that this session holds, which the Backend does not
// know: it runs here even when the transaction is on the Backend.
func (s *Session) localCursorOp(n nodes.Node) bool {
	switch n := n.(type) {
	case *nodes.FetchStmt:
		return s.sqlCursors[n.Portalname] != nil
	case *nodes.ClosePortalStmt:
		return n.Portalname != "" && s.sqlCursors[n.Portalname] != nil
	}
	return false
}

// heldName is the 42P03 of a DECLARE that would run on the Backend with the name of a cursor that this session holds:
// FETCH of the name reads the one here, so the two must not exist together.
func (s *Session) heldName(n nodes.Node) error {
	if d, ok := n.(*nodes.DeclareCursorStmt); ok && s.sqlCursors[d.Portalname] != nil {
		return pgerr.New(pgerr.DuplicateCursor, `cursor "%s" already exists`, d.Portalname)
	}
	return nil
}

// localPortal says whether p is a FETCH, MOVE or CLOSE of a cursor that this session holds (localCursorOp).
func (s *Session) localPortal(p *portal) bool {
	if p.remote || p.stmt.kind != kindUtility || len(s.sqlCursors) == 0 {
		return false
	}
	node, err := reparse(p.stmt.sql)
	return err == nil && s.localCursorOp(node)
}

// handOver starts the transaction on the Backend when it has none: an explicit one gets the prefix. A transaction
// whose snapshot is pinned and has shown data to the client cannot move: the Backend runs on the newest state, which
// the snapshot may not be, and the transaction would write on rows it has not seen as they are. It fails as a write
// of a row that another transaction has changed does (writer); one that has read nothing has no snapshot to keep.
func (s *Session) handOver(ctx context.Context) error {
	if err := s.snapshotRefusal(); err != nil {
		return err
	}
	if err := s.checkCarry(); err != nil {
		return err
	}
	s.releasePin()
	if s.block && s.backend.TxStatus() == 'I' {
		if err := s.backend.Simple(ctx, s.prefix(ctx), discard{}); err != nil {
			return err
		}
		s.clearNotes()
	}
	return nil
}

// forwardPortal runs portal p on the Backend: the first time, its statement and the values that Bind sent are
// bound there under the same name, so that a later Execute of a suspended portal fetches the rest there.
func (s *Session) forwardPortal(ctx context.Context, name string, p *portal, maxRows int, w wire.Results) (_ bool, err error) {
	b := s.backend
	defer func() {
		s.endedThere(b, err)
		s.notedThere(b)
		err = s.lost(b, err)
	}()
	if !p.remote {
		if stmts, err := parseQuery(p.stmt.sql); err == nil {
			for _, st := range stmts {
				if err := s.heldName(st.Node); err != nil {
					return false, err
				}
			}
		}
		if err := s.handOver(ctx); err != nil {
			return false, err
		}
		if s.piped && !s.block && b.TxStatus() == 'I' {
			// An Execute has completed here in the implicit transaction: one completes there first, so that what moves
			// sees the implicit transaction block too (XACT_FLAGS_PIPELINING). If it noted notifications, that one sends
			// them.
			sqls := s.carry(s.notify.notes)
			if len(sqls) == 0 {
				sqls = []string{"SELECT 1"}
			}
			s.clearNotes()
			for _, sql := range sqls {
				if err := b.Parse(ctx, "", sql, nil); err != nil {
					return false, err
				}
				if err := b.Bind(ctx, "", "", nil, nil, nil); err != nil {
					return false, err
				}
				if _, err := b.Execute(ctx, "", 0, discard{}); err != nil {
					return false, err
				}
			}
		}
		if stmts, err := parseQuery(p.stmt.sql); err == nil {
			if err := s.prepareThere(ctx, stmts); err != nil {
				return false, err
			}
		}
		if err := b.Parse(ctx, "", p.stmt.sql, p.stmt.types); err != nil {
			return false, err
		}
		if err := b.Bind(ctx, name, "", p.rawFormats, p.raw, p.formats); err != nil {
			return false, err
		}
		p.remote = true
	}
	m := &mirror{Results: w, s: s, ctx: ctx}
	if p.stmt.kind != kindQuery {
		m.stmts, _ = parseQuery(p.stmt.sql)
	}
	if p.stmt.kind != kindQuery {
		s.thereGen++
	}
	s.listenBefore(m.stmts, m)
	suspended, err := b.Execute(ctx, name, maxRows, m)
	if err == nil {
		err = m.err
	}
	return suspended, err
}

// describeThere settles the parameter types and the result columns of p, a query that Parse got while a Backend runs the
// session's statements, on the Backend: a table that the transaction made there is not in this node's catalog, which
// analysis would use. p is marked there, which revalidate takes as a statement to analyse here once the Backend is
// gone. The Backend's own statement is the unnamed one, which every use of a prepared statement there replaces.
func (s *Session) describeThere(ctx context.Context, sql string, p *prepared) (err error) {
	b := s.backend
	defer func() { s.endedThere(b, err) }()
	if err := s.handOver(ctx); err != nil {
		return err
	}
	if err := b.Parse(ctx, "", sql, p.types); err != nil {
		return err
	}
	types, cols, rows, err := b.DescribeStatement(ctx, "")
	if err != nil {
		return err
	}
	p.types, p.rows, p.there, p.checked, p.thereGen = types, rows, true, -1, s.thereGen
	p.cols = make([]rewrite.Column, len(cols))
	for i, c := range cols {
		p.cols[i] = rewrite.Column{Name: string(c.Name), Type: c.DataTypeOID, TypMod: c.TypeModifier, TypLen: c.DataTypeSize, TableOID: c.TableOID, AttNum: int16(c.TableAttributeNumber)}
	}
	return nil
}

// redescribeThere is revalidate for a statement that the Backend described, while it runs the transaction: when a
// statement that is not a query has gone there since, the Backend describes it again, and a result that is not the
// described one is 0A000.
func (s *Session) redescribeThere(ctx context.Context, p *prepared) error {
	if p.thereGen == s.thereGen {
		return nil
	}
	q := &prepared{types: p.types}
	if err := s.describeThere(ctx, p.sql, q); err != nil {
		return err
	}
	if err := checkResult(p, q.cols); err != nil {
		return err
	}
	p.thereGen = s.thereGen
	return nil
}

// syncBackend is Sync while a Backend runs the transaction: the Backend ends its implicit transaction, then this
// session ends its own.
func (s *Session) syncBackend(ctx context.Context) error {
	err := s.backend.Sync(ctx)
	s.endedThere(s.backend, err)
	s.notedThere(s.backend)
	if s.tx == txOpen && !s.block {
		if e := s.finish(context.WithoutCancel(ctx), err == nil); err == nil {
			err = e
		}
	}
	s.sticky = s.sticky || s.backend.Keeps()
	b := s.backend
	if b.TxStatus() == 'I' && !s.sticky {
		s.unbind()
	}
	return s.lost(b, err)
}

// endedThere ends the session's block when err left the Backend without a transaction, as a COMMIT that failed there
// or a broken connection to it does; endOnError then rolls the session's transaction back instead of marking it
// failed, as PostgreSQL does after a COMMIT that fails. A cancel is an error of the statement, not the end of the
// block: the block fails, and since the transaction there went with the link, no ROLLBACK TO revives it (spLost).
func (s *Session) endedThere(b Backend, err error) {
	s.keepListenIfUnknown(err)
	if err == nil {
		return
	}
	if b.TxStatus() != 'I' {
		s.undoListen() // the block is still open, and may end with a rollback to a savepoint: the LISTEN waits for its COMMIT
		return
	}
	if errors.Is(err, context.Canceled) {
		s.spLost = s.spLost || len(s.frames) > 0
		return
	}
	s.block = false
}

func (s *Session) unbind() {
	s.backend.Close()
	s.backend = nil
	s.sentPrepared = nil
	s.thereCat = 0
}

// prepareThere gives the Backend the prepared statements of this session that an EXECUTE of stmts names, once each:
// the Backend runs the EXECUTE as text. A name this session does not know is left to fail there as it would here.
func (s *Session) prepareThere(ctx context.Context, stmts []parser.Stmt) error {
	for _, st := range stmts {
		n, ok := st.Node.(*nodes.ExecuteStmt)
		if !ok || s.sentPrepared[nameKey(n.Name)] {
			continue
		}
		p, err := s.lookup(n.Name)
		if err != nil || p.kind != kindQuery {
			continue
		}
		types := make([]string, len(p.types))
		if err := s.withSnapshot(ctx, func(x *stmtEnv) error {
			for i, oid := range p.types {
				if types[i], err = x.a.FormatType(ctx, oid); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		sql := "PREPARE " + quoteIdentifier(n.Name)
		if len(types) > 0 {
			sql += " (" + strings.Join(types, ", ") + ")"
		}
		if err := s.backend.Simple(ctx, sql+" AS "+p.sql, discard{}); err != nil {
			return err
		}
		if s.sentPrepared == nil {
			s.sentPrepared = map[string]bool{}
		}
		s.sentPrepared[nameKey(n.Name)] = true
	}
	return nil
}

// mirror passes the results of the Backend on and runs here each statement that changes the transaction or the
// settings, after the Backend did.
type mirror struct {
	wire.Results
	s     *Session
	ctx   context.Context
	stmts []parser.Stmt
	n     int
	err   error
	skip  int          // statements that the session put before the client's: their results stay here
	pre   map[int]bool // the LISTEN and UNLISTEN of stmts that listenBefore has run
}

func (m *mirror) RowDescription(cols []wire.Column) {
	if m.skip == 0 {
		m.Results.RowDescription(cols)
	}
}

func (m *mirror) DataRow(values [][]byte) error {
	if m.skip > 0 {
		return nil
	}
	return m.Results.DataRow(values)
}

func (m *mirror) Complete(tag string) {
	if m.skip > 0 {
		m.skip--
		return
	}
	if m.n < len(m.stmts) && m.err == nil {
		st := m.stmts[m.n]
		switch n := st.Node.(type) {
		case *nodes.TransactionStmt:
			if n.Kind != nodes.TRANS_STMT_COMMIT_PREPARED && n.Kind != nodes.TRANS_STMT_ROLLBACK_PREPARED {
				_, m.err = m.s.execTransaction(m.ctx, n, len(m.stmts) == 1, discard{})
			}
		case *nodes.VariableSetStmt:
			m.err = m.s.execSet(m.ctx, n)
		case *nodes.ListenStmt:
			// With ReplicateNotify the session listens where it is, and the Backend need not keep it.
			if !m.s.handler.replicate {
				m.s.sticky = true
			} else if !m.pre[m.n] {
				m.s.execListen(n)
			}
		case *nodes.UnlistenStmt:
			if m.s.handler.replicate && !m.pre[m.n] {
				m.s.execUnlisten(n)
			}
		case *nodes.DiscardStmt:
			if m.s.handler.replicate && n.Target == nodes.DISCARD_ALL {
				m.s.execUnlisten(&nodes.UnlistenStmt{})
			}
		case *nodes.ClosePortalStmt:
			if n.Portalname == "" { // CLOSE ALL closes the cursors of this session too
				_, m.err = m.s.execClose(n)
			}
		case *nodes.DeclareCursorStmt:
			m.s.sticky = m.s.sticky || n.Options&nodes.CURSOR_OPT_HOLD != 0 // the cursor outlives the transaction there
		case *nodes.CreateStmt:
			m.s.sticky = m.s.sticky || n.Relation.Relpersistence == nodes.RELPERSISTENCE_TEMP
		case *nodes.CreateTableAsStmt:
			m.s.sticky = m.s.sticky || n.Into.Rel.Relpersistence == nodes.RELPERSISTENCE_TEMP
		case *nodes.CreateSeqStmt:
			m.s.sticky = m.s.sticky || n.Sequence.Relpersistence == nodes.RELPERSISTENCE_TEMP
		case *nodes.ViewStmt:
			m.s.sticky = m.s.sticky || n.View.Relpersistence == nodes.RELPERSISTENCE_TEMP
		}
	}
	m.n++
	m.Results.Complete(tag)
}

// listenBefore is PreCommit_Notify for a string that the Backend may commit: its leader's hook delivers the notifications
// of the transaction when it commits, which is before the results come back to the mirror, so the session must listen
// by then, for a notification that the transaction itself sends to reach it. The LISTEN and UNLISTEN of the string
// run here first (the mirror skips them), up to a savepoint statement, whose undo they could not follow; then those
// of the transaction take effect. A failure undoes them (AbortTx, undoListen), unless its outcome is unknown.
func (s *Session) listenBefore(stmts []parser.Stmt, m *mirror) {
	if !s.handler.replicate || !s.mayCommit(stmts) {
		return
	}
scan:
	for i, st := range stmts {
		switch n := st.Node.(type) {
		case *nodes.ListenStmt:
			s.execListen(n)
		case *nodes.UnlistenStmt:
			s.execUnlisten(n)
		case *nodes.TransactionStmt:
			if n.Kind == nodes.TRANS_STMT_SAVEPOINT || n.Kind == nodes.TRANS_STMT_RELEASE || n.Kind == nodes.TRANS_STMT_ROLLBACK_TO {
				break scan
			}
			continue
		default:
			continue
		}
		if m.pre == nil {
			m.pre = map[int]bool{}
		}
		m.pre[i] = true
	}
	s.preCommitNotify()
}

// mayCommit says that the transaction may end with a commit on the Backend when it has run stmts: one of them is a
// COMMIT, or it is an implicit transaction that they end. A ROLLBACK means that it does not.
func (s *Session) mayCommit(stmts []parser.Stmt) bool {
	block := s.block
	for _, st := range stmts {
		if n, ok := st.Node.(*nodes.TransactionStmt); ok {
			switch n.Kind {
			case nodes.TRANS_STMT_BEGIN, nodes.TRANS_STMT_START:
				block = true
			case nodes.TRANS_STMT_COMMIT:
				return true
			case nodes.TRANS_STMT_ROLLBACK:
				return false
			}
		}
	}
	return !block
}

// Unwrap lets COPY FROM STDIN on the Backend read the client's data (copier).
func (m *mirror) Unwrap() wire.Results { return m.Results }

// discard drops the results of the prefix.
type discard struct{}

func (discard) RowDescription([]wire.Column) {}
func (discard) DataRow([][]byte) error       { return nil }
func (discard) Complete(string)              {}
func (discard) Empty()                       {}
func (discard) Notice(*pgerr.Error)          {}
