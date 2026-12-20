package session

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/ddl"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/plexec"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/wire"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// plHost is the session as a PL/pgSQL function sees it (plexec.Host): the connection and catalog snapshot that
// the call runs on, and the settings that its statements are analysed with.
type plHost struct {
	s      *Session
	conn   *sqlitex.Conn
	snap   *catalog.Snapshot
	path   *catalog.SearchPath
	envKey string
	// pathVal and pathVer are the search_path setting and the catalog version that path was resolved for.
	pathVal string
	pathVer int64
	a       *analyze.Analyzer // the analyzer that formats type names; every statement has one of its own
	fctx    *pgfunc.Ctx
	name    string // of the function, for the error of a nested DML in a statement that is in progress
}

// newPLHost is the host of a call on conn, whose catalog is snap.
func (s *Session) newPLHost(ctx context.Context, conn *sqlitex.Conn, snap *catalog.Snapshot, name string) (*plHost, error) {
	_, path, err := s.livePath(ctx, snap)
	if err != nil {
		return nil, err
	}
	env, envKey := s.env()
	h := &plHost{s: s, conn: conn, snap: snap, path: path, envKey: envKey, name: name, pathVal: s.vars[searchPath].val, pathVer: snap.Version()}
	h.a, h.fctx = s.newAnalyzer(ctx, snap, path, env)
	return h, nil
}

// sync brings the search path and the environment of the host up to what they are now: the function can change a
// setting with SET or set_config, and a CREATE TEMP TABLE of its own gives the session a temp schema that the path
// has to hold.
func (h *plHost) sync(ctx context.Context) error {
	s := h.s
	if v := s.vars[searchPath].val; v != h.pathVal || h.snap.Version() != h.pathVer {
		_, path, err := s.livePath(ctx, h.snap)
		if err != nil {
			return err
		}
		h.path, h.a.Path, h.pathVal, h.pathVer = path, path, v, h.snap.Version()
	}
	if env, key := s.env(); key != h.envKey {
		h.envKey, h.a.Env, h.fctx.Env = key, env, env
	}
	return nil
}

// Prepare analyses and plans one statement of the function, with the variables as its parameters: the plan that the
// cache holds under req.Key if there is one, else a new one, which the cache keeps if it can serve another call.
func (h *plHost) Prepare(ctx context.Context, req plexec.PrepareReq) (*plexec.Prepared, error) {
	s := h.s
	if err := h.sync(ctx); err != nil {
		return nil, err
	}
	var key rewrite.Key
	cacheable := req.Key != "" && (s.ctx == nil || !s.ctx.Changed())
	if cacheable {
		key = rewrite.Key{
			Src: req.Key, Index: s.callDepth, Database: s.database, Path: pathKey(h.path.Schemas, h.path.Creation, h.path.Temp),
			CatalogVersion: h.snap.Version(), Params: paramKey(req.ParamTypes), Env: h.envKey,
		}
		if plan, ok := s.plans.Get(key); ok {
			return preparedOf(plan), nil
		}
	}
	s.clock.Used = false
	plan, err := h.build(ctx, req)
	if err != nil {
		return nil, err
	}
	if cacheable && !s.clock.Used && len(s.notices) == 0 {
		s.plans.Put(key, plan)
	}
	return preparedOf(plan), nil
}

func preparedOf(plan *rewrite.Plan) *plexec.Prepared {
	cols := make([]plexec.Col, len(plan.Result))
	for i, c := range plan.Result {
		cols[i] = plexec.Col{Name: c.Name, Type: c.Type, TypMod: c.TypMod}
	}
	return &plexec.Prepared{Impl: plan, Cols: cols, Returns: plan.Tag == "SELECT" || len(plan.Result) > 0, Tag: plan.Tag, OutsideSPI: plan.OutsideSPI, Simple: plan.Simple}
}

// build is parse analysis, folding and the rewriter for one statement of a function.
func (h *plHost) build(ctx context.Context, req plexec.PrepareReq) (*rewrite.Plan, error) {
	s := h.s
	stmts, err := parseQuery(req.SQL)
	if err != nil {
		return nil, err
	}
	if len(stmts) != 1 {
		return nil, pgerr.New(pgerr.SyntaxError, "cannot insert multiple commands into a prepared statement")
	}
	a, _ := s.newAnalyzer(ctx, h.snap, h.path, h.a.Env)
	a.ParamTypes, a.VarParams = req.ParamTypes, false
	a.ColumnRefHook = h.hook(ctx, req)
	q, err := a.Statement(ctx, req.SQL, stmts[0].Node)
	if err != nil {
		return nil, err
	}
	if err := a.FoldQuery(ctx, q); err != nil {
		return nil, err
	}
	snap := h.snap
	simple, outside := outsideSPI(q)
	plan, err := (&rewrite.Rewriter{Cat: snap, Fold: a.Fold, ParamsAreValues: true, ConflictTargets: func(ctx context.Context, ix *catalog.Index, tbl *catalog.Class) ([][]string, string, error) {
		return ddl.PhysConflictTargets(ctx, snap, ix, tbl)
	}, Scratch: func(ctx context.Context, relid uint32, name string) (string, error) {
		return ddl.ScratchDDL(ctx, snap, relid, name)
	}, ScratchIndexes: func(ctx context.Context, relid uint32, name string) ([]string, error) {
		return ddl.ScratchIndexDDL(ctx, snap, relid, name)
	}, TempDepth: s.callDepth}).Query(ctx, q)
	if plan != nil {
		plan.OutsideSPI, plan.Simple = outside, simple
	}
	return plan, err
}

// outsideSPI says that q is a simple expression that reads a variable or a parameter of the function or calls a function that
// is not IMMUTABLE, which the planner does not fold, so that PL/pgSQL evaluates it outside SPI. A simple expression is what
// exec_is_simple_query (pl_exec.c) takes: a SELECT of one expression with no input table, sub-select, aggregate, window
// function, set-returning function or clause.
func outsideSPI(q *analyze.Query) (simple, outside bool) {
	if q.CommandType != analyze.CmdSelect || len(q.RTable) != 0 || len(q.TargetList) != 1 ||
		q.HasAggs || q.HasWindowFuncs || q.HasTargetSRFs || q.HasSubLinks || len(q.CTEList) != 0 ||
		len(q.JoinTree.FromList) != 0 || q.JoinTree.Quals != nil || len(q.GroupClause) != 0 || len(q.GroupingSets) != 0 ||
		q.HavingQual != nil || len(q.WindowClause) != 0 || len(q.DistinctClause) != 0 || len(q.SortClause) != 0 ||
		q.LimitOffset != nil || q.LimitCount != nil || q.SetOperations != nil {
		return false, false
	}
	return true, analyze.Volatility(q.TargetList[0].Expr) != 'i' // a Param counts as stable
}

// hook is the ColumnRefHook of a statement: a name of a variable of the function is the parameter of its slot. A name
// that is a column of the statement as well is ambiguous (plpgsql.variable_conflict = error, pl_comp.c:1300), unless
// #variable_conflict says which one wins.
func (h *plHost) hook(ctx context.Context, req plexec.PrepareReq) func([]string, int, analyze.Expr) (analyze.Expr, error) {
	return func(names []string, loc int, col analyze.Expr) (analyze.Expr, error) {
		ref, err := req.Resolve(names, loc)
		if err != nil {
			return nil, err
		}
		if ref == nil {
			return col, nil
		}
		if col != nil && req.Conflict == "use_column" {
			return col, nil
		}
		if col != nil && req.Conflict == "" {
			e := pgerr.New(pgerr.AmbiguousColumn, `column reference "%s" is ambiguous`, strings.Join(names, "."))
			e.Detail = "It could refer to either a PL/pgSQL variable or a table column."
			e.Position = utf8.RuneCountInString(req.SQL[:loc]) + 1
			return nil, e
		}
		if req.Used != nil {
			req.Used(ref)
		}
		var coll uint32
		t, err := h.snap.Type(ctx, ref.Type)
		if err != nil {
			return nil, err
		}
		if t != nil {
			coll = t.Collation
		}
		param := &analyze.Param{ID: ref.Slot, Type: ref.Type, TypMod: ref.TypMod, Coll: coll, Loc: loc}
		if f := ref.Field; f != nil {
			return &analyze.FieldSelect{Arg: param, FieldNum: f.AttNum, ResultType: f.OID, TypMod: f.TypMod, Coll: f.Coll}, nil
		}
		return param, nil
	}
}

// Run runs a statement that Prepare made, as a statement of a function call is run (runNestedPlan), and keeps the
// first limit rows of its result: a SELECT is not read further than that.
func (h *plHost) Run(ctx context.Context, p *plexec.Prepared, params []plexec.Datum, limit int) (plexec.Result, error) {
	plan := p.Impl.(*rewrite.Plan)
	if err := h.allowed(plan); err != nil {
		return plexec.Result{}, err
	}
	res, err := h.s.runNestedPlan(ctx, h.conn, h.fctx, plan, params, limit, plan.Tag == "SELECT" && !plan.ModifyingCTE && !p.Whole)
	if err != nil {
		return plexec.Result{}, h.pgError(err)
	}
	return plexec.Result{Rows: res.Rows, N: res.N}, nil
}

// allowed refuses a statement that this call may not run: a write in a read-only transaction or a non-volatile
// function.
func (h *plHost) allowed(plan *rewrite.Plan) error {
	s := h.s
	if plan.Tag != "SELECT" || plan.ModifyingCTE {
		tag := plan.Tag
		if plan.ModifyingCTE {
			tag = "SELECT"
		}
		if s.nonVolatile {
			return pgerr.New(pgerr.FeatureNotSupported, "%s is not allowed in a non-volatile function", tag)
		}
		if err := s.refuseReadOnly(tag); err != nil {
			return err
		}
	}
	if (plan.Tag != "SELECT" || plan.ModifyingCTE || plan.Writes && s.vars[txReadOnly].val != "on") && s.write == nil {
		return s.noWriter()
	}
	return nil
}

// pgError is the error of a statement of the function as PL/pgSQL sees it.
func (h *plHost) pgError(err error) error {
	var ce *sqlitex.ConstraintError
	if errors.As(err, &ce) {
		err = sqlitex.MapError(ce) // a constraint that the replay found no better text for
	}
	return mapNestedSQLiteErr(err, "PL/pgSQL function", h.name)
}

// Open runs a statement that Prepare made for a loop. A SELECT keeps its rows in a temporary table that the loop reads
// from batch by batch, so that the loop does not hold them in Go, and the statements of its body can write to the
// tables that the query read. Any other statement, a DML with RETURNING, gives its rows in Go, which count against
// statement_mem until the cursor is closed.
func (h *plHost) Open(ctx context.Context, p *plexec.Prepared, params []plexec.Datum) (plexec.Cursor, error) {
	plan := p.Impl.(*rewrite.Plan)
	s := h.s
	if plan.Tag != "SELECT" || plan.ModifyingCTE {
		res, err := h.Run(ctx, p, params, 0)
		if err != nil {
			return nil, err
		}
		c := &rowCursor{rows: res.Rows, mem: h.fctx.Mem}
		for _, r := range res.Rows {
			c.size += rowBytes(r)
		}
		if err := c.mem.Reserve(c.size); err != nil {
			return nil, err
		}
		return c, nil
	}
	if err := h.allowed(plan); err != nil {
		return nil, err
	}
	if s.pin != nil && h.conn == s.pin.Conn {
		s.pinRead = true
	}
	s.cursors++
	name := "pqlite_c" + strconv.Itoa(s.cursors)
	c, err := exec.OpenCursor(&rewrite.ExecCtx{Ctx: ctx, Conn: h.conn, Fn: h.fctx, Params: params}, plan, name)
	if err != nil {
		return nil, h.pgError(err)
	}
	if c == nil {
		return &rowCursor{}, nil
	}
	return &sqlCursor{c: c, s: s, conn: h.conn, name: name}, nil
}

// sqlCursor is a plexec.Cursor over the temporary table of an exec.Cursor.
type sqlCursor struct {
	c    *exec.Cursor
	s    *Session
	conn *sqlitex.Conn
	name string
}

func (c *sqlCursor) Fetch(n int) ([][]plexec.Datum, error) { return c.c.Fetch(n) }

// Close drops the table of the cursor. If SQLite refuses, because a statement that scans rows calls the function,
// the session drops it when that statement ends: see dropStaleCursors.
func (c *sqlCursor) Close() {
	if c.c.Close() != nil {
		c.s.staleCursors = append(c.s.staleCursors, staleCursor{c.conn, c.name})
	}
}

// staleCursor is the table of a closed cursor that is still on its connection.
type staleCursor struct {
	conn *sqlitex.Conn
	name string
}

// dropStaleCursors drops the tables of the closed cursors that conn still has, which the end of the statement that
// refused their DROP lets it do. One that cannot be dropped yet, because the statement is nested in another, stays
// listed.
func (s *Session) dropStaleCursors(conn *sqlitex.Conn) {
	kept := s.staleCursors[:0]
	for _, c := range s.staleCursors {
		if c.conn == conn {
			if _, err := conn.Exec(context.Background(), "DROP TABLE IF EXISTS temp."+c.name); err == nil {
				continue
			}
		}
		kept = append(kept, c)
	}
	s.staleCursors = kept
}

// rowCursor is a plexec.Cursor over rows that are in Go.
type rowCursor struct {
	rows [][]plexec.Datum
	mem  *pgfunc.Accountant
	size int64
}

func (c *rowCursor) Fetch(n int) ([][]plexec.Datum, error) {
	n = min(n, len(c.rows))
	rows := c.rows[:n]
	c.rows = c.rows[n:]
	return rows, nil
}

func (c *rowCursor) Close() { c.mem.Release(c.size); c.size = 0 }

// rowBytes is about what a row holds in Go.
func rowBytes(row []plexec.Datum) int64 {
	n := int64(24 + 16*len(row))
	for _, v := range row {
		switch v := v.(type) {
		case string:
			n += int64(len(v))
		case []byte:
			n += int64(len(v))
		}
	}
	return n
}

// plResults is the output that a statement of a function is run with: nothing is sent to the client but notices. The rows
// that a statement such as SHOW sends are kept, as text, for EXECUTE ... INTO.
type plResults struct {
	s    *Session
	cols []plexec.Col
	rows [][]plexec.Datum
}

func (r *plResults) RowDescription(cols []wire.Column) {
	r.cols, r.rows = make([]plexec.Col, len(cols)), nil
	for i, c := range cols {
		r.cols[i] = plexec.Col{Name: string(c.Name), Type: pgoid.TEXTOID, TypMod: -1}
	}
}

func (r *plResults) DataRow(values [][]byte) error {
	row := make([]plexec.Datum, len(values))
	for i, v := range values {
		if v != nil {
			row[i] = string(v)
		}
	}
	r.rows = append(r.rows, row)
	return nil
}
func (*plResults) Complete(string)         {}
func (*plResults) Empty()                  {}
func (r *plResults) Notice(e *pgerr.Error) { r.s.notice(e) }

// Count is the number of statements in sql, 0 if it does not parse.
func (h *plHost) Count(sql string) int {
	stmts, err := parseQuery(sql)
	if err != nil {
		return -1
	}
	return len(stmts)
}

// Tag is the command tag of the statement sql, "" if it does not parse or holds none.
func (h *plHost) Tag(sql string) string {
	stmts, _ := parseQuery(sql)
	if len(stmts) != 1 {
		return ""
	}
	switch n := stmts[0].Node.(type) {
	case *nodes.SelectStmt:
		if n.IntoClause != nil {
			return "SELECT INTO"
		}
		return "SELECT"
	case *nodes.InsertStmt:
		return "INSERT"
	case *nodes.UpdateStmt:
		return "UPDATE"
	case *nodes.DeleteStmt:
		return "DELETE"
	case *nodes.MergeStmt:
		return "MERGE"
	case *nodes.VariableShowStmt:
		return "SHOW"
	case *nodes.VariableSetStmt:
		return setTag(n)
	case *nodes.FetchStmt:
		if n.Ismove {
			return "MOVE"
		}
		return "FETCH"
	case *nodes.TransactionStmt:
		return [...]string{"BEGIN", "START TRANSACTION", "COMMIT", "ROLLBACK", "SAVEPOINT", "RELEASE", "ROLLBACK", "PREPARE TRANSACTION",
			"COMMIT PREPARED", "ROLLBACK PREPARED"}[n.Kind]
	}
	if tag := ddl.CommandTag(stmts[0].Node); tag != "???" {
		return tag
	}
	return stmtName(stmts[0].Node)
}

// Utility runs the statements of a string as SPI_execute does, each in turn, and gives what the last returned. A query
// is prepared and run as the statements of a function are, with the values params; any other statement is run on the
// writer of the session, and what it sends, as SHOW does, comes back as text.
func (h *plHost) Utility(ctx context.Context, req plexec.PrepareReq, params []plexec.Datum) (plexec.UtilityResult, error) {
	stmts, err := parseQuery(req.SQL)
	if err != nil {
		return plexec.UtilityResult{}, err
	}
	var out plexec.UtilityResult
	for _, st := range stmts {
		sql := req.SQL
		if len(stmts) > 1 {
			sql = req.SQL[st.Offset : st.Offset+st.Length]
		}
		switch n := st.Node.(type) {
		case *nodes.TransactionStmt:
			return out, pgerr.Unsupported("transaction control in PL/pgSQL")
		case *nodes.CopyStmt:
			if n.Filename == "" && !n.IsProgram {
				return out, pgerr.New(pgerr.FeatureNotSupported, "cannot COPY to/from client in PL/pgSQL")
			}
		case *nodes.SelectStmt, *nodes.InsertStmt, *nodes.UpdateStmt, *nodes.DeleteStmt, *nodes.MergeStmt:
			if sel, ok := n.(*nodes.SelectStmt); !ok || sel.IntoClause == nil {
				q := req
				q.SQL = sql
				p, err := h.Prepare(ctx, q)
				if err != nil {
					if pe, ok := err.(*pgerr.Error); ok && pe.Position > 0 {
						pe.Position += utf8.RuneCountInString(req.SQL[:st.Offset])
					}
					return out, err
				}
				p.Whole = true
				res, err := h.Run(ctx, p, params, 1)
				if err != nil {
					return out, err
				}
				out = plexec.UtilityResult{Cols: p.Cols, Rows: res.Rows, N: res.N, Returns: p.Returns}
				continue
			}
		}
		h.s.nestedWrites++
		h.s.plCTAS = &plCTAS{req.ParamTypes, params, h.hook(ctx, plexec.PrepareReq{SQL: sql, Resolve: req.Resolve, Conflict: req.Conflict})}
		res := &plResults{s: h.s}
		_, err = h.s.exec(ctx, stmt{sql, 0, st.Node}, false, res)
		h.s.plCTAS = nil
		if err != nil {
			return out, err
		}
		out = plexec.UtilityResult{Cols: res.cols, Rows: res.rows, N: int64(len(res.rows)), Returns: res.cols != nil}
	}
	return out, nil
}

// Cast converts a value as PL/pgSQL assigns it (see analyze.CastQuery).
func (h *plHost) Cast(ctx context.Context, v plexec.Datum, from, to uint32, typmod int32) (plexec.Datum, error) {
	s := h.s
	if err := h.sync(ctx); err != nil {
		return nil, err
	}
	key := rewrite.Key{
		Src: "plcast:" + strconv.FormatUint(uint64(to), 10) + ":" + strconv.Itoa(int(typmod)), Database: s.database,
		Path: pathKey(h.path.Schemas, h.path.Creation, h.path.Temp), CatalogVersion: h.snap.Version(),
		Params: paramKey([]uint32{from}), Env: h.envKey,
	}
	cacheable := s.ctx == nil || !s.ctx.Changed()
	var plan *rewrite.Plan
	if cacheable {
		plan, _ = s.plans.Get(key)
	}
	if plan == nil {
		a, _ := s.newAnalyzer(ctx, h.snap, h.path, h.a.Env)
		q, err := a.CastQuery(ctx, from, to, typmod)
		if err != nil {
			return nil, err
		}
		if err := a.FoldQuery(ctx, q); err != nil {
			return nil, err
		}
		if plan, err = (&rewrite.Rewriter{Cat: h.snap, Fold: a.Fold, ParamsAreValues: true, TempDepth: s.callDepth}).Query(ctx, q); err != nil {
			return nil, err
		}
		if cacheable {
			s.plans.Put(key, plan)
		}
	}
	res, err := s.runNestedPlan(ctx, h.conn, h.fctx, plan, []pgtypes.Datum{v}, 1, false)
	if err != nil {
		return nil, err
	}
	return res.First()[0], nil
}

// ParseType resolves the type name of a declaration.
func (h *plHost) ParseType(ctx context.Context, text string) (uint32, int32, error) {
	const prefix = "SELECT NULL::"
	stmts, err := parseQuery(prefix + text)
	if err != nil {
		return 0, 0, err
	}
	tc := stmts[0].Node.(*nodes.SelectStmt).TargetList.Items[0].(*nodes.ResTarget).Val.(*nodes.TypeCast)
	if tc.TypeName.Setof { // typeStringToTypeName, parse_type.c:766
		return 0, 0, pgerr.New(pgerr.SyntaxError, `invalid type name "%s"`, text)
	}
	return h.a.TypenameType(ctx, prefix+text, tc.TypeName)
}

// ColumnType is the type of table.column or schema.table.column, for %TYPE.
func (h *plHost) ColumnType(ctx context.Context, parts []string) (uint32, int32, bool, error) {
	if err := h.sync(ctx); err != nil {
		return 0, 0, false, err
	}
	var schema string
	rel, col := parts[len(parts)-2], parts[len(parts)-1]
	if len(parts) == 3 {
		schema = parts[0]
	}
	relid, err := h.snap.RelationID(ctx, h.path, schema, rel)
	if err != nil {
		return 0, 0, false, err
	}
	if relid == 0 {
		return 0, 0, false, pgerr.New(pgerr.UndefinedTable, `relation "%s" does not exist`, strings.Join(parts[:len(parts)-1], "."))
	}
	atts, err := h.snap.Attributes(ctx, relid)
	if err != nil {
		return 0, 0, false, err
	}
	for _, a := range atts {
		if a.Name == col && !a.IsDropped && a.Num > 0 {
			return a.TypeID, a.TypMod, true, nil
		}
	}
	return 0, 0, false, nil
}

// TypeName is format_type_be, or format_type with the modifier.
func (h *plHost) TypeName(ctx context.Context, typ uint32, typmod int32) (string, error) {
	if typmod != -1 {
		return h.a.FormatTypeWithTypmod(ctx, typ, typmod)
	}
	return h.a.FormatType(ctx, typ)
}

// CompositeFields are the fields of the composite type typ.
func (h *plHost) CompositeFields(ctx context.Context, typ uint32) ([]pgtypes.CompositeField, error) {
	return h.snap.CompositeFields(ctx, typ)
}

// CheckNull casts a NULL of the base type of the domain typ to it, which tests the NULL; a type that is not a domain with a
// constraint passes.
func (h *plHost) CheckNull(ctx context.Context, typ uint32, typmod int32) error {
	if dom, err := h.snap.DomainConstrained(ctx, typ); err != nil || !dom {
		return err
	}
	base := typ
	for {
		t, err := h.snap.Type(ctx, base)
		if err != nil {
			return err
		}
		if t.Typtype != 'd' {
			break
		}
		base = t.BaseType
	}
	_, err := h.Cast(ctx, nil, base, typ, typmod)
	return err
}

// ArrayElem is the element type of an array type and the class of the stored elements.
func (h *plHost) ArrayElem(ctx context.Context, typ uint32) (uint32, pgtypes.ElemClass, bool, error) {
	t, err := h.snap.Type(ctx, typ)
	if err != nil || t == nil || t.Elem == 0 || t.Subscript != pgoid.F_ARRAY_SUBSCRIPT_HANDLER {
		return 0, 0, false, err
	}
	et, ok, err := pgtypes.Resolve(t.Elem, h.a.Env)
	if err != nil || !ok {
		return 0, 0, false, err
	}
	return t.Elem, pgtypes.ElemClassOf(et.Storage()), true, nil
}

func (h *plHost) Notice(e *pgerr.Error) { h.s.notice(e) }

// Output is the text of v by the output function of its type.
func (h *plHost) Output(ctx context.Context, v pgtypes.Datum, typ uint32) (string, error) {
	t, ok, err := pgtypes.Resolve(typ, h.a.Env)
	if err != nil {
		return "", err
	}
	if typ == pgoid.RECORDOID {
		t, ok = pgtypes.RecordType(typ), true // a record is not in the registry
	}
	if !ok {
		return "", pgerr.Unsupported("type with OID %d", typ)
	}
	return t.Out(v, h.a.Env)
}

// Begin, Release and Rollback are the subtransaction of a block with an EXCEPTION section: a frame of the transaction
// block without a name, which no ROLLBACK TO or RELEASE of the client can name (BeginInternalSubTransaction,
// xact.c:4721). Rollback ends the frame as well, as RollbackAndReleaseCurrentSubTransaction does.
func (h *plHost) Begin(ctx context.Context) (int, error) {
	if err := h.s.defineSavepoint(ctx, ""); err != nil {
		return 0, err
	}
	return len(h.s.frames) - 1, nil
}

func (h *plHost) Release(ctx context.Context, id int) error { return h.s.releaseSavepoint(ctx, id) }

func (h *plHost) Rollback(ctx context.Context, id int) error {
	ctx = context.WithoutCancel(ctx) // the frame has to end even if the statement was cancelled
	if err := h.s.rollbackToSavepoint(ctx, id); err != nil {
		return err
	}
	return h.s.releaseSavepoint(ctx, id)
}

// Resume is the context of a function that caught a cancel. The connection hands out the one that the next cancel
// request ends. The statement timeout stays if it has not fired (a user's cancel does not use it up), and the
// deadline of the transaction does.
func (h *plHost) Resume(ctx context.Context) (context.Context, func()) {
	var cancels []context.CancelFunc
	next := wire.Rearm(ctx)
	txd := h.s.txTimer()
	if dl, ok := ctx.Deadline(); ok && time.Now().Before(dl) && !dl.Equal(txd) {
		var cancel context.CancelFunc
		next, cancel = context.WithDeadline(next, dl)
		cancels = append(cancels, cancel)
	}
	if !txd.IsZero() {
		var cancel context.CancelFunc
		next, cancel = context.WithDeadlineCause(next, txd, errTransactionTimeout())
		cancels = append(cancels, cancel)
	}
	return next, func() {
		for _, cancel := range cancels {
			cancel()
		}
	}
}

var _ plexec.Host = (*plHost)(nil)
