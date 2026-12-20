package session

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/spool"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

// portal is a statement bound to the values of its parameters (PostgreSQL's Portal). The first Execute runs the
// statement to its end (D5): with a row limit, the rows beyond it wait in the spool of a suspended portal.
type portal struct {
	stmt     *prepared
	params   []pgtypes.Datum // nil is NULL
	formats  []int16         // result formats as Bind sent them: none, one for every column, or one per column
	reserved int64           // what the values hold of the budget
	depth    int             // the savepoints that were open at Bind: ROLLBACK TO drops the portals made below it
	failed   bool            // the transaction failed: AtAbort_Portals marks the portal failed, and it cannot run
	ran      bool            // Execute ran the statement to its end
	tag      string          // the command tag of that run without its count, which a later Execute repeats with 0
	spool    *spool.Spool    // the rows that a suspended portal has not sent; nil when the portal is not suspended
	// raw and rawFormats are the values as Bind sent them, which a Backend binds again (forwardPortal); remote says
	// that it has. They are kept only with Config.Route.
	raw        [][]byte
	rawFormats []int16
	remote     bool
}

// Bytes that a portal reserves besides the length of its values: 16 per value for its Datum and 128 for the
// rest of it (D7).
const (
	valueBytes  = 16
	portalBytes = 128
)

// closeSpool closes the spool of a suspended portal: its file is removed and its budget released.
func (p *portal) closeSpool() {
	if p.spool != nil {
		p.spool.Close()
		p.spool = nil
	}
}

// format is the result format of column i.
func (p *portal) format(i int) int16 { return exec.ColumnFormat(p.formats, i) }

// lookupPortal finds the portal of a name that VerifyUTF8 has accepted.
func (s *Session) lookupPortal(name string) (*portal, error) {
	p := s.unnamedPortal
	if name != "" {
		p = s.portals[nameKey(name)]
	}
	if p == nil {
		return nil, pgerr.New(pgerr.UndefinedCursor, "portal \"%s\" does not exist", name)
	}
	return p, nil
}

// PortalText is the text of the statement of the portal name, "" if there is none.
func (s *Session) PortalText(name string) string {
	if p, err := s.lookupPortal(name); err == nil {
		return p.stmt.sql
	}
	return ""
}

// dropPortal drops *pp, if it holds one, and releases what it holds of the budget and the statement.
func (s *Session) dropPortal(pp **portal) {
	if p := *pp; p != nil {
		p.closeSpool()
		s.retain.release(p.reserved)
		s.drop(p.stmt)
		*pp = nil
	}
}

// failPortals frees the values of the portals made at the level depth or deeper and keeps the names, as
// AtAbort_Portals and AtSubAbort_Portals do: they live on until the ROLLBACK that ends the transaction, or the
// ROLLBACK TO that ends their level, and Execute and Describe of one give 25P02 until then (portalmem.c:830,
// 1043). A block without savepoints has only level 0.
func (s *Session) failPortals(depth int) {
	if p := s.unnamedPortal; p != nil && p.depth >= depth {
		s.failPortal(p)
	}
	for _, p := range s.portals {
		if p.depth >= depth {
			s.failPortal(p)
		}
	}
}

// failPortal frees the values of p and marks it failed (MarkPortalFailed, portalmem.c:442).
func (s *Session) failPortal(p *portal) {
	p.closeSpool()
	s.retain.release(p.reserved)
	p.reserved, p.params, p.failed = 0, nil, true
}

// failRunning marks the portal name, which p was found under and which has just failed to run, as failed
// whatever its level: a portal that errors cannot run again, even after ROLLBACK TO (PortalRun, pquery.c:810). A
// portal that the statement itself dropped, as COMMIT does, is gone and stays so.
func (s *Session) failRunning(name string, p *portal) {
	if cur, _ := s.lookupPortal(name); cur == p {
		s.failPortal(p)
	}
}

// dropPortals drops every portal of the session, as the end of a transaction does (PreCommit_Portals,
// AtAbort_Portals).
func (s *Session) dropPortals() {
	s.dropPortal(&s.unnamedPortal)
	for name, p := range s.portals {
		s.dropPortal(&p)
		delete(s.portals, name)
	}
}

// reassignPortals moves the portals made below level depth to it, as RELEASE of the savepoint that opened them
// does (AtSubCommit_Portals, portalmem.c:1007).
func (s *Session) reassignPortals(depth int) {
	if p := s.unnamedPortal; p != nil {
		p.depth = min(p.depth, depth)
	}
	for _, p := range s.portals {
		p.depth = min(p.depth, depth)
	}
}

// dropPortalsAbove drops the portals made below level depth, as ROLLBACK TO the savepoint that opened level
// depth+1 does (AtSubAbort_Portals and AtSubCleanup_Portals, portalmem.c:1043-1190).
func (s *Session) dropPortalsAbove(depth int) {
	if p := s.unnamedPortal; p != nil && p.depth > depth {
		s.dropPortal(&s.unnamedPortal)
	}
	for name, p := range s.portals {
		if p.depth > depth {
			s.dropPortal(&p)
			delete(s.portals, name)
		}
	}
}

// Bind is exec_bind_message (postgres.c:1625): it makes the portal name from statement and the values, which it
// converts with the input functions of the parameter types, or with the receive functions for the format code 1.
func (s *Session) Bind(ctx context.Context, name, statement string, paramFormats []int16, params [][]byte, resultFormats []int16) error {
	s.stamp()
	return s.endOnError(s.bind(ctx, name, statement, paramFormats, params, resultFormats))
}

func (s *Session) bind(ctx context.Context, name, statement string, pformats []int16, params [][]byte, rformats []int16) (err error) {
	defer s.recoverStmt(&err)
	if err := s.checkTxTimeout(); err != nil {
		return err
	}
	if err := verifyNames(name, statement); err != nil {
		return err
	}
	s.begin()
	st, err := s.lookup(statement)
	if err != nil {
		return err
	}
	if len(pformats) > 1 && len(pformats) != len(params) {
		return pgerr.New(pgerr.ProtocolViolation, "bind message has %d parameter formats but %d parameters", len(pformats), len(params))
	}
	if len(params) != len(st.types) {
		return pgerr.New(pgerr.ProtocolViolation, "bind message supplies %d parameters, but prepared statement \"%s\" requires %d", len(params), statement, len(st.types))
	}
	// A failed transaction binds only COMMIT and ROLLBACK, and no parameters (postgres.c:1741).
	if s.tx == txFailed && (!st.exit || len(params) != 0) {
		return errFailedTx()
	}
	if name == "" {
		s.dropPortal(&s.unnamedPortal) // replaced silently, also when this Bind fails
	} else if s.portals[nameKey(name)] != nil || s.sqlCursors[name] != nil {
		return pgerr.New(pgerr.DuplicateCursor, "cursor \"%s\" already exists", name)
	}
	if len(params) > 0 || st.kind == kindQuery { // postgres.c:1786: the input functions may need it, and the plan may be redone
		s.snapshotSet = true
	}
	sctx, cancel := s.stmtContext(ctx)
	defer cancel()
	s.startWait()
	p := &portal{stmt: st, depth: len(s.frames), formats: append([]int16(nil), rformats...), reserved: portalBytes + valueBytes*int64(len(params))}
	// The values convert first, so that an invalid one is reported at once and not after a wait for the budget. A type
	// that this node has no codec for (an enum that the transaction made on the Backend) is left to the Backend.
	if !(st.there && s.backend != nil && !builtinTypes(st.types)) {
		if p.params, err = s.bindValues(sctx, name, st.types, pformats, params); err != nil {
			return err
		}
	}
	if s.handler.route != nil {
		p.rawFormats = slices.Clone(pformats)
		for _, v := range params {
			p.raw = append(p.raw, slices.Clone(v))
		}
	}
	// GetCachedPlan (postgres.c:2010) revalidates the statement: DDL since Parse may have changed its result. The
	// result formats are checked after it.
	if err = s.revalidate(sctx, st); err != nil {
		return err
	}
	if err = s.setResultFormats(p, rformats); err != nil {
		return err
	}
	for _, v := range params {
		p.reserved += int64(len(v))
	}
	if !s.retain.reserveWait(sctx, p.reserved, time.Duration(s.intVal(recvTimeout))*time.Millisecond) {
		if sctx.Err() != nil {
			return sqlitex.MapError(context.Cause(sctx))
		}
		return pgerr.New(pgerr.OutOfMemory, "out of memory")
	}
	st.refs++
	if name == "" {
		s.unnamedPortal = p
		return nil
	}
	if s.portals == nil {
		s.portals = map[string]*portal{}
	}
	s.portals[nameKey(name)] = p
	return nil
}

// builtinTypes tells whether every type of types has a codec that does not need the catalog.
func builtinTypes(types []uint32) bool {
	for _, oid := range types {
		if _, ok := pgtypes.Lookup(oid); !ok {
			return false
		}
	}
	return true
}

// setResultFormats checks the result format codes against the statement, as PortalSetResultFormat does
// (pquery.c:640) for a statement that returns rows. A code that is neither 0 nor 1 is accepted: the first row
// that is sent in that format fails (R10).
func (s *Session) setResultFormats(p *portal, formats []int16) error {
	cols, rows := s.result(p.stmt)
	if !rows {
		return nil
	}
	if len(formats) > 1 && len(formats) != len(cols) {
		return pgerr.New(pgerr.ProtocolViolation, "bind message has %d result formats but query has %d columns", len(formats), len(cols))
	}
	return nil
}

// bindValues converts the values of a Bind. An error carries the CONTEXT of bind_param_error_callback
// (postgres.c:2597): the portal and the parameter, and for an error of the input function the value too,
// which the server shows as '...' (log_parameter_max_length_on_error is 0) and as two quotes when it is empty (R7).
// A binary value has no value in its CONTEXT.
func (s *Session) bindValues(ctx context.Context, portalName string, types []uint32, pformats []int16, params [][]byte) ([]pgtypes.Datum, error) {
	// An enum type has its labels in the catalog: one snapshot serves every parameter of the Bind.
	for _, oid := range types {
		if _, ok := pgtypes.Lookup(oid); !ok {
			var values []pgtypes.Datum
			err := s.withSnapshot(ctx, func(x *stmtEnv) (err error) {
				values, err = s.bindValuesOn(ctx, x, portalName, types, pformats, params)
				return err
			})
			return values, err
		}
	}
	return s.bindValuesOn(ctx, nil, portalName, types, pformats, params)
}

// bindValuesOn is bindValues with the snapshot x for the types that are not built in, nil if there is none.
func (s *Session) bindValuesOn(ctx context.Context, x *stmtEnv, portalName string, types []uint32, pformats []int16, params [][]byte) ([]pgtypes.Datum, error) {
	values := make([]pgtypes.Datum, len(params))
	var env *pgtypes.Env
	for i, v := range params {
		fail := func(err error, shown bool, text string) ([]pgtypes.Datum, error) {
			where := "unnamed portal parameter $" + strconv.Itoa(i+1)
			if portalName != "" {
				where = "portal \"" + portalName + "\" parameter $" + strconv.Itoa(i+1)
			}
			switch {
			case shown && text == "":
				where += " = ''"
			case shown:
				where += " = '...'"
			}
			return nil, withContext(err, where)
		}
		format := int16(0)
		switch {
		case len(pformats) > 1:
			format = pformats[i]
		case len(pformats) == 1:
			format = pformats[0]
		}
		switch format {
		case 0:
			t, ok, err := codecOf(ctx, x, types[i])
			if err != nil {
				return fail(err, false, "")
			}
			if !ok {
				return fail(unsupportedType(types[i]), false, "")
			}
			if v == nil {
				continue
			}
			text := string(v)
			if err := pgtypes.VerifyUTF8(text); err != nil {
				return fail(err, false, "")
			}
			if env == nil {
				env, _ = s.env()
			}
			d, err := t.In(text, -1, env)
			var nl *pgtypes.NameLookup
			if errors.As(err, &nl) {
				d, err = s.regNameOn(ctx, x, nl)
			}
			if err != nil {
				return fail(err, true, text)
			}
			values[i] = d
		case 1:
			t, ok, err := codecOf(ctx, x, types[i])
			if err != nil {
				return fail(err, false, "")
			}
			if !ok {
				return fail(unsupportedType(types[i]), false, "")
			}
			if env == nil {
				env, _ = s.env()
			}
			if v == nil { // no receive function is called for NULL, but a type without one is refused (postgres.c:1933)
				if recv, _ := t.Binary(); !recv {
					_, err := t.Recv(nil, -1, env) // the error of the type
					return fail(err, false, "")
				}
				continue
			}
			d, err := t.Recv(v, -1, env)
			if err != nil {
				return fail(leftover(err, i+1), false, "")
			}
			values[i] = d
		default:
			return fail(pgerr.New(pgerr.InvalidParameterValue, "unsupported format code: %d", format), false, "")
		}
	}
	return values, nil
}

// leftover adds the parameter number to the 22P03 that Recv returns for a value with bytes left over, as Bind's own
// message does (postgres.c:1943). Any other error is returned as it is.
func leftover(err error, param int) error {
	if pe, ok := err.(*pgerr.Error); ok && pe.Code == pgerr.InvalidBinaryRepresentation && pe.Message == "incorrect binary data format" {
		c := *pe
		c.Message += " in bind parameter " + strconv.Itoa(param)
		return &c
	}
	return err
}

func unsupportedType(oid uint32) error {
	return pgerr.Unsupported("type with OID %d", oid)
}

// codecOf is the codec of the type oid: a built-in one, else one that the catalog snapshot of x makes for an enum or a composite type
// or an array of one. ok is false for a type with none.
func codecOf(ctx context.Context, x *stmtEnv, oid uint32) (pgtypes.Type, bool, error) {
	if t, ok := pgtypes.Lookup(oid); ok || x == nil {
		return t, ok, nil
	}
	return x.a.Cat.ValueCodec(ctx, oid)
}

// regNameOn is regName on the snapshot of x, which is nil when there is none yet.
func (s *Session) regNameOn(ctx context.Context, x *stmtEnv, nl *pgtypes.NameLookup) (pgtypes.Datum, error) {
	if x == nil {
		return s.regName(ctx, nl)
	}
	oid, err := regNameIn(ctx, x.a, nl)
	return int64(oid), err
}

// regName resolves the name of a reg* value on a catalog snapshot, as the input function of the type does. A name
// of regoper, regoperator, regcollation, regconfig or regdictionary is not supported yet, as in the analyzer.
func (s *Session) regName(ctx context.Context, nl *pgtypes.NameLookup) (d pgtypes.Datum, err error) {
	err = s.withSnapshot(ctx, func(x *stmtEnv) error {
		oid, err := regNameIn(ctx, x.a, nl)
		d = int64(oid)
		return err
	})
	return d, err
}

// regNameIn is the input function of the reg* type of nl for its name, on the analyzer a.
func regNameIn(ctx context.Context, a *analyze.Analyzer, nl *pgtypes.NameLookup) (uint32, error) {
	if nl.Type == pgoid.REGCLASSOID {
		return a.TextRegclass(ctx, nl.Text)
	}
	oid, _, err := a.RegIn(ctx, nl.Type, nl.Text, false)
	return oid, err
}

// withContext returns err with where as its CONTEXT, after the CONTEXT it has. A *pgerr.Error is copied: the
// error may be shared.
func withContext(err error, where string) error {
	pe, ok := err.(*pgerr.Error)
	if !ok {
		return err
	}
	c := *pe
	if c.Where != "" {
		where = c.Where + "\n" + where
	}
	c.Where = where
	return &c
}

// DescribePortal is exec_describe_portal_message (postgres.c:2740): the columns of the portal's result with its
// result formats. In a failed transaction a portal that returns rows is refused.
func (s *Session) DescribePortal(ctx context.Context, name string) ([]wire.Column, bool, error) {
	s.stamp()
	cols, rows, err := s.describePortal(name)
	return cols, rows, s.endOnError(err)
}

func (s *Session) describePortal(name string) ([]wire.Column, bool, error) {
	if err := verifyNames(name); err != nil {
		return nil, false, err
	}
	p, err := s.lookupPortal(name)
	if err != nil {
		return nil, false, err
	}
	stmtCols, rows := s.result(p.stmt)
	if s.tx == txFailed && rows {
		return nil, false, errFailedTx()
	}
	cols := exec.RowDescription(stmtCols)
	for i := range cols {
		cols[i].Format = p.format(i)
	}
	return cols, rows, nil
}

// ClosePortal drops a portal; one that does not exist is not an error (postgres.c:4908).
func (s *Session) ClosePortal(name string) error {
	if err := verifyNames(name); err != nil {
		return s.endOnError(err)
	}
	if s.backend != nil {
		s.backend.ClosePortal(name)
	}
	if name == "" {
		s.dropPortal(&s.unnamedPortal)
	} else if p := s.portals[nameKey(name)]; p != nil {
		s.dropPortal(&p)
		delete(s.portals, nameKey(name))
	}
	return nil
}

// Execute is exec_execute_message (postgres.c:2112). maxRows is the row limit of the message: 0 or less means all
// rows. The first Execute of a portal that returns rows runs its statement to the end and sends the first maxRows
// rows; the rest goes to the spool, and the portal is suspended when maxRows rows were sent (P7). Later Executes
// read the spool. A statement that returns no rows ignores the limit.
func (s *Session) Execute(ctx context.Context, name string, maxRows int, w wire.Results) (bool, error) {
	s.stamp()
	s.routable = true
	defer func() { s.routable = false }()
	suspended, err := s.execute(ctx, name, maxRows, w)
	return suspended, s.endOnError(err)
}

func (s *Session) execute(ctx context.Context, name string, maxRows int, w wire.Results) (_ bool, err error) {
	defer s.recoverStmt(&err)
	if err := s.checkTxTimeout(); err != nil {
		return false, err
	}
	if err := verifyNames(name); err != nil {
		return false, err
	}
	p, err := s.lookupPortal(name)
	if err != nil {
		return false, err
	}
	if p.stmt.kind == kindEmpty {
		w.Empty()
		return false, nil
	}
	if s.tx == txFailed && !p.stmt.exit { // the only portals that run are COMMIT, ROLLBACK and PREPARE TRANSACTION (postgres.c:2252)
		return false, errFailedTx()
	}
	if p.failed { // MarkPortalActive (portalmem.c:398): not even COMMIT or ROLLBACK
		return false, pgerr.New(pgerr.ObjectNotInPrerequisiteState, "portal \"%s\" cannot be run", name)
	}
	if s.backend != nil && !s.localPortal(p) {
		return s.forwardPortal(ctx, name, p, maxRows, w)
	}
	_, rows := s.result(p.stmt)
	if p.ran { // a portal that returned its rows has none left; one that did not cannot run again (portalmem.c:398)
		if !rows {
			return false, pgerr.New(pgerr.ObjectNotInPrerequisiteState, "portal \"%s\" cannot be run", name)
		}
		if p.spool != nil {
			suspended, err := s.fetch(ctx, p, maxRows, w)
			if err != nil {
				s.failRunning(name, p)
			}
			return suspended, err
		}
		w.Complete(countTag(p.tag, 0))
		return false, nil
	}
	sctx, cancel := s.stmtContext(ctx)
	defer cancel()
	s.startWait()
	run := s.runPortal
	if p.stmt.kind != kindQuery {
		run = s.runUtilityPortal
	}
	out := formatCheck(p, w)
	var sink *limitSink
	if maxRows > 0 && rows {
		sink = &limitSink{Results: out, limit: int64(maxRows), spool: spool.New(s.spoolDir, s.retain)}
		out = sink
	}
	tag, err := run(sctx, p, out)
	if err != nil {
		if sink != nil {
			sink.spool.Close()
		}
		if errors.Is(err, errRouted) {
			return s.forwardPortal(ctx, name, p, maxRows, w)
		}
		s.failRunning(name, p)
		return false, err
	}
	p.ran = true // a COMMIT has dropped p by now: it is not read again
	p.tag, _, _ = strings.Cut(tag, " ")
	if s.tx == txOpen && !s.block {
		s.piped = true // XACT_FLAGS_PIPELINING (postgres.c:2322): what follows sees an implicit transaction block (D16)
	}
	if sink != nil {
		// The portal is at its end only when fewer rows than the limit were fetched (pquery.c:934): one that sent
		// exactly the limit is suspended, and its next Execute sends no row and completes.
		if sink.sent == sink.limit {
			if err := sink.spool.Rewind(); err != nil {
				sink.spool.Close()
				s.failRunning(name, p)
				return false, err
			}
			p.spool = sink.spool
			return true, nil
		}
		sink.spool.Close() // nothing was spooled
	}
	w.Complete(tag)
	return false, nil
}

// limitSink is the Results of the first Execute that has a row limit: the first limit rows go on to the client, the
// rest to the spool, which holds them in the format that the client asked for.
type limitSink struct {
	wire.Results
	limit, sent int64
	spool       *spool.Spool
}

func (l *limitSink) DataRow(values [][]byte) error {
	if l.sent < l.limit {
		l.sent++
		return l.Results.DataRow(values)
	}
	return l.spool.Append(values)
}

// fetch is an Execute of a suspended portal after the first: it sends up to maxRows rows from the spool, and the
// portal stays suspended if it sent that many. Its tag counts the rows of this Execute only (pquery.c:776).
func (s *Session) fetch(ctx context.Context, p *portal, maxRows int, w wire.Results) (bool, error) {
	sctx, cancel := s.stmtContext(ctx)
	defer cancel()
	n := 0
	for maxRows <= 0 || n < maxRows {
		if err := sctx.Err(); err != nil {
			p.spool.Suspend()
			return false, sqlitex.MapError(context.Cause(sctx))
		}
		row, ok, err := p.spool.Next()
		if err != nil {
			p.spool.Suspend()
			return false, err
		}
		if !ok {
			break
		}
		if err := w.DataRow(row); err != nil {
			p.spool.Suspend()
			return false, err
		}
		n++
	}
	if maxRows > 0 && n == maxRows {
		p.spool.Suspend()
		return true, nil
	}
	p.closeSpool()
	w.Complete(countTag(p.tag, int64(n)))
	return false, nil
}

// countTag is the tag of an Execute that sent n rows of a portal whose statement ended with the tag word kind:
// "SELECT n" and the like for a statement whose tag has a count, else the word as it is (SHOW).
func countTag(kind string, n int64) string {
	switch kind {
	case "SELECT", "INSERT", "UPDATE", "DELETE", "MERGE":
		return exec.Tag(kind, n)
	}
	return kind
}

// runUtilityPortal runs a statement that exec runs, SET, SHOW, BEGIN, COMMIT, ROLLBACK or DDL, by parsing
// its text again (D15). It is the only statement of its query string until an Execute has completed in the
// implicit transaction; then it runs as in a transaction block, so that VACUUM and the like are refused as
// they are for the second statement of a pipeline (D16).
func (s *Session) runUtilityPortal(ctx context.Context, p *portal, w wire.Results) (string, error) {
	node, err := reparse(p.stmt.sql)
	if err != nil {
		return "", err
	}
	s.running = p
	defer func() { s.running = nil }()
	return s.exec(ctx, stmt{sql: p.stmt.sql, node: node}, !s.piped, w)
}

// runningFormats is the result formats of the portal that runs a statement through exec, none for a simple query.
func (s *Session) runningFormats() []int16 {
	if s.running == nil {
		return nil
	}
	return s.running.formats
}

// runPortal plans and runs the statement of p with its values, as execQuery does for a simple query: the plan
// comes from the cache by the statement's text and the types of its parameters, and is made when it is not there.
func (s *Session) runPortal(ctx context.Context, p *portal, w wire.Results) (string, error) {
	run := func() (tag string, err error) {
		err = s.withSnapshot(ctx, func(x *stmtEnv) error {
			plan, err := s.plan(ctx, x, stmt{sql: p.stmt.sql}, p.stmt.types)
			if err != nil {
				return err
			}
			if err := checkResult(p.stmt, plan.Described); err != nil { // R4: cached or rebuilt, the plan must give the described columns
				return err
			}
			tag, err = s.runPlan(ctx, x.conn, x.fctx, plan, p.params, p.formats, w)
			return err
		})
		if err != nil && err != errNeedWriter {
			s.flushNotices(w) // the warnings of an analysis that failed after them
		}
		return tag, err
	}
	return s.runWithWriter(ctx, run)
}

// badFormat is a Results whose first DataRow fails with 22023 when a column has a format code that is neither 0
// nor 1, whatever the values are: printtup_prepare_info (printtup.c:250) checks the columns at the first row.
type badFormat struct {
	wire.Results
	p *portal
}

// formatCheck is w, or a Results that checks the result formats of p when one of them is unknown.
func formatCheck(p *portal, w wire.Results) wire.Results {
	for _, f := range p.formats {
		if f != 0 && f != 1 {
			return badFormat{w, p}
		}
	}
	return w
}

// Unwrap gives COPY the Results underneath, which have the wire.Copier.
func (b badFormat) Unwrap() wire.Results { return b.Results }

func (b badFormat) DataRow(values [][]byte) error {
	for i := range values {
		if f := b.p.format(i); f != 0 && f != 1 {
			return pgerr.New(pgerr.InvalidParameterValue, "unsupported format code: %d", f)
		}
	}
	return b.Results.DataRow(values)
}
