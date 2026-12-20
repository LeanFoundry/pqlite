package plexec

import (
	"context"
	"sort"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/plpgsql"
)

// ctl is how a statement ended: normally, or with a RETURN, or with an EXIT or a CONTINUE that frame.label names.
type ctl int

const (
	ctlNone ctl = iota
	ctlReturn
	ctlExit
	ctlContinue
)

// frame is the state of one call of a function.
type frame struct {
	f    *Func
	h    Host
	td   *TriggerData
	vals []Datum   // the variables, by Slot-1; those that are records hold nil
	recs []*Record // the record variables, by Rec-1; nil until assigned

	emit     func([]Datum) error // gets the rows of RETURN QUERY
	ret      Ret
	cur      plpgsql.Stmt   // the statement that runs, for the CONTEXT line; nil after the last
	curErr   *pgerr.Error   // the error that the running exception handler caught, which RAISE without parameters raises again
	rethrown bool           // the error on its way up is curErr, which has the CONTEXT line of this function already
	retFrom  uint32         // the type of the returned value if it has to be cast to the result type, else 0
	errText  string         // what the function was doing when it was not running a statement, for the CONTEXT of an error
	errLine  int            // the line of the variable being initialized, which the CONTEXT of an error names, else 0 (err_var)
	label    string         // the label that the EXIT or CONTINUE on its way up names, empty for the innermost loop
	dyn      map[int]uint32 // the types of the variables that have the type of their value, by Slot
	shapeSet bool
	ptypes   []uint32 // the types of the parameters: the variables, then the fields of the records
	recBase  []int    // the number of fields before each record
	recWhole []int    // the number of parameters between the variables and each record as a whole
	shape    string

	resumed context.Context // the context that the rest of the function runs on after a handler caught a cancel, else nil
	release []func()        // what ends the contexts that Resume made
}

// Call runs the function with the values of its arguments. td is the data of a trigger call, nil for any other.
func (f *Func) Call(ctx context.Context, h Host, args []Datum, td *TriggerData) (Ret, error) {
	return f.call(ctx, h, args, td, nil)
}

// CallSet runs the function as a row source: emit gets each row of a function that returns a set as its
// RETURN QUERY statements give it, and the one row of any other function.
func (f *Func) CallSet(ctx context.Context, h Host, args []Datum, emit func([]Datum) error) error {
	r, err := f.call(ctx, h, args, nil, emit)
	if err != nil || f.def.RetSet {
		return err
	}
	if r.Row == nil {
		r.Row = []Datum{r.Val}
		if f.def.RetType == pgoid.VOIDOID {
			r.Row[0] = "" // the void value of a function is not NULL
		}
	}
	return emit(r.Row)
}

func (f *Func) call(ctx context.Context, h Host, args []Datum, td *TriggerData, emit func([]Datum) error) (Ret, error) {
	fr := &frame{f: f, h: h, td: td, emit: emit, vals: make([]Datum, len(f.vars)), recs: make([]*Record, f.nrec)}
	defer func() {
		for _, release := range fr.release {
			release()
		}
	}()
	for i, a := range args {
		fr.vals[f.ins[i]-1] = a
	}
	fr.setFound(false)
	if td != nil {
		fr.bindTrigger()
	}
	c, err := fr.execBlock(ctx, f.body)
	if err == nil && c != ctlReturn {
		switch {
		case f.def.RetType == pgoid.VOIDOID && !f.def.Trigger, f.def.RetSet, len(f.outs) > 0:
			// the function may end without a RETURN
		default:
			fr.cur = nil
			kind := "function"
			if f.def.Trigger {
				kind = "trigger procedure"
			}
			err = pgerr.New(pgerr.SREFunctionExecutedNoReturnStatement, "control reached end of %s without RETURN", kind)
		}
	}
	if err == nil && len(f.outs) > 0 && !f.def.RetSet {
		fr.ret = Ret{Row: make([]Datum, len(f.outs))}
		for i, v := range f.outs {
			fr.ret.Row[i] = fr.vals[v.Slot-1]
		}
		fr.ret.Val = fr.ret.Row[0]
		if len(f.outs) > 1 {
			fr.ret.Val, err = pgtypes.AppendRecord(f.outHead, fr.ret.Row)
		}
	}
	if err == nil && fr.retFrom != 0 {
		fr.cur, fr.errText = nil, "while casting return value to function's return type"
		fr.ret.Val, err = h.Cast(ctx, fr.ret.Val, fr.retFrom, f.def.RetType, -1)
	}
	if err == nil && td != nil && td.Level == "ROW" && fr.ret.Rec != nil && fr.ret.Rec.Type == 0 {
		fr.cur, fr.errText = nil, "during function exit"
		err = fr.checkTriggerRow(ctx, fr.ret.Rec)
	}
	if err != nil {
		return Ret{}, fr.addContext(err)
	}
	return fr.ret, nil
}

// addContext is plpgsql_exec_error_callback: the line of the statement that was running.
func (fr *frame) addContext(err error) error {
	pe, ok := asPG(err)
	if !ok {
		return err
	}
	if fr.rethrown {
		fr.rethrown = false
		return pe
	}
	name := fr.f.sig
	if fr.f.def.Inline {
		name = fr.f.def.Name
	}
	line := "PL/pgSQL function " + name
	if fr.cur != nil {
		lineNo := fr.cur.StmtLine()
		if fr.errLine > 0 {
			lineNo = fr.errLine
		}
		line += " line " + strconv.Itoa(lineNo)
		if fr.errText == "" {
			line += " at " + fr.cur.StmtKind().String()
		}
	}
	if fr.errText != "" {
		line += " " + fr.errText
	}
	if pe.Where != "" {
		pe.Where += "\n" + line
	} else {
		pe.Where = line
	}
	return pe
}

func (fr *frame) execBlock(ctx context.Context, b *plpgsql.BlockStmt) (ctl, error) {
	sc := fr.f.scopes[b]
	saved := fr.cur
	fr.cur, fr.errText = b, "during statement block local variable initialization"
	for _, d := range b.Decls {
		if d.Kind == plpgsql.DeclCursor {
			fr.vals[sc.names[d.Name].Slot-1] = nil // a bound cursor has no name until it opens
		}
		if d.Kind != plpgsql.DeclVar {
			continue
		}
		fr.errLine = d.Line
		v := sc.names[d.Name]
		if v.Rec != 0 {
			fr.recs[v.Rec-1] = nil
			fr.shapeSet = false
			continue
		}
		fr.vals[v.Slot-1] = nil
		if v.Default == nil {
			// A variable of a domain starts with the NULL that the domain may refuse (exec_stmt_block, pl_exec.c:1711).
			if err := fr.h.CheckNull(ctx, v.Type, v.TypMod); err != nil {
				return ctlNone, err
			}
			continue
		}
		val, col, err := fr.eval(ctx, v.defScope, v.Default)
		if err != nil {
			return ctlNone, err
		}
		if err := fr.setVar(ctx, v, val, col.Type, col.TypMod); err != nil {
			return ctlNone, err
		}
	}
	fr.cur, fr.errText, fr.errLine = saved, "", 0
	var c ctl
	var err error
	if b.HasException {
		c, err = fr.execProtected(ctx, b)
	} else {
		c, err = fr.execStmts(ctx, b.Body)
	}
	if err == nil && c == ctlExit && fr.label != "" && fr.label == b.Label {
		fr.label, c = "", ctlNone // EXIT label leaves the block that has it
	}
	return c, err
}

func (fr *frame) execStmts(ctx context.Context, stmts []plpgsql.Stmt) (ctl, error) {
	for _, s := range stmts {
		if c, err := fr.execStmt(ctx, s); err != nil || c != ctlNone {
			return c, err
		}
	}
	return ctlNone, nil
}

// execStmt runs a statement. The statement that was running when it started is the one that an error in what follows
// belongs to again once it has ended, as PostgreSQL restores err_stmt.
func (fr *frame) execStmt(ctx context.Context, s plpgsql.Stmt) (ctl, error) {
	saved := fr.cur
	if fr.resumed != nil {
		ctx = fr.resumed
	}
	c, err := fr.runStmtKind(ctx, s)
	if err == nil {
		fr.cur = saved
	}
	return c, err
}

func (fr *frame) runStmtKind(ctx context.Context, s plpgsql.Stmt) (ctl, error) {
	fr.cur = s
	sc := fr.f.scopes[s]
	switch s := s.(type) {
	case *plpgsql.BlockStmt:
		return fr.execBlock(ctx, s)
	case *plpgsql.AssignStmt:
		return ctlNone, fr.execAssign(ctx, sc, s)
	case *plpgsql.IfStmt:
		return fr.execIf(ctx, sc, s)
	case *plpgsql.PerformStmt:
		return ctlNone, fr.execPerform(ctx, sc, s)
	case *plpgsql.ExecSQLStmt:
		return ctlNone, fr.execSQL(ctx, sc, s)
	case *plpgsql.DynExecStmt:
		return ctlNone, fr.execDynamic(ctx, sc, s)
	case *plpgsql.ReturnStmt:
		return fr.execReturn(ctx, sc, s)
	case *plpgsql.ReturnQueryStmt:
		return ctlNone, fr.execReturnQuery(ctx, sc, s)
	case *plpgsql.RaiseStmt:
		return ctlNone, fr.execRaise(ctx, sc, s)
	case *plpgsql.NullStmt:
		return ctlNone, nil
	case *plpgsql.LoopStmt:
		return fr.execLoop(ctx, s)
	case *plpgsql.WhileStmt:
		return fr.execWhile(ctx, sc, s)
	case *plpgsql.ForIntStmt:
		return fr.execForInt(ctx, sc, s)
	case *plpgsql.ForQueryStmt:
		return fr.execForQuery(ctx, sc, s)
	case *plpgsql.ForDynStmt:
		return fr.execForDyn(ctx, sc, s)
	case *plpgsql.OpenStmt:
		return ctlNone, fr.execOpen(ctx, sc, s)
	case *plpgsql.FetchStmt:
		return ctlNone, fr.execFetch(ctx, sc, s)
	case *plpgsql.CloseStmt:
		return ctlNone, fr.execClose(fr.f.cursors[s].v)
	case *plpgsql.ForCursorStmt:
		return fr.execForCursor(ctx, sc, s)
	case *plpgsql.ExitStmt:
		return fr.execExit(ctx, sc, s)
	case *plpgsql.CaseStmt:
		return fr.execCase(ctx, sc, s)
	}
	return ctlNone, notYet(s.StmtKind().String() + " statement")
}

func (fr *frame) execIf(ctx context.Context, sc *scope, s *plpgsql.IfStmt) (ctl, error) {
	ok, err := fr.evalBool(ctx, sc, &s.Cond)
	if err != nil {
		return ctlNone, err
	}
	if ok {
		return fr.execStmts(ctx, s.Then)
	}
	for i := range s.ElsIfs {
		e := &s.ElsIfs[i]
		if ok, err = fr.evalBool(ctx, sc, &e.Cond); err != nil {
			return ctlNone, err
		}
		if ok {
			return fr.execStmts(ctx, e.Body)
		}
	}
	return fr.execStmts(ctx, s.Else)
}

// execPerform is exec_stmt_perform: the query runs and its rows are dropped.
func (fr *frame) execPerform(ctx context.Context, sc *scope, s *plpgsql.PerformStmt) error {
	_, res, err := fr.runPrepared(ctx, sc, s.SQL, s.Offset, func(*Prepared) int { return 1 })
	if err != nil {
		return err
	}
	fr.setFound(res.N > 0)
	return nil
}

// isQuery says that the first keyword of an embedded statement starts one that the planner handles.
func isQuery(first string) bool {
	switch first {
	case "select", "insert", "update", "delete", "with", "values", "merge":
		return true
	}
	return false
}

// execSQL is exec_stmt_execsql.
func (fr *frame) execSQL(ctx context.Context, sc *scope, s *plpgsql.ExecSQLStmt) error {
	if !isQuery(s.FirstKeyword) {
		if s.Into {
			return pgerr.New(pgerr.SyntaxError, "INTO used with a command that cannot return data")
		}
		sql := strings.TrimRight(s.SQL, " \t\r\n")
		fr.layout()
		req := PrepareReq{SQL: sql, ParamTypes: fr.ptypes, Resolve: fr.resolver(sc), Conflict: fr.f.conflict}
		res, err := fr.h.Utility(ctx, req, fr.params())
		if err != nil {
			return fr.sqlError(atQuery(err, sql, 0), sql)
		}
		if res.Returns {
			return fr.sqlContext(pgerr.New(pgerr.SyntaxError, "query has no destination for result data"), s.SQL)
		}
		return nil
	}
	// A query with INTO is asked for one row, or two to tell that there are too many (exec_stmt_execsql, pl_exec.c:4195).
	p, res, err := fr.runPrepared(ctx, sc, s.SQL, s.Offset, func(p *Prepared) int {
		if s.Into && (s.Strict || p.Tag == "INSERT" || p.Tag == "UPDATE" || p.Tag == "DELETE" || p.Tag == "MERGE") {
			return 2
		}
		return 1
	})
	if err != nil {
		return err
	}
	if !s.Into {
		if p.Returns {
			e := pgerr.New(pgerr.SyntaxError, "query has no destination for result data")
			if s.FirstKeyword == "select" {
				e.Hint = "If you want to discard the results of a SELECT, use PERFORM instead."
			}
			return e
		}
		fr.setFound(res.N > 0)
		return nil
	}
	if !p.Returns {
		return pgerr.New(pgerr.SyntaxError, "INTO used with a command that cannot return data")
	}
	n := len(res.Rows)
	mod := p.Tag == "INSERT" || p.Tag == "UPDATE" || p.Tag == "DELETE" || p.Tag == "MERGE"
	switch {
	case n == 0 && s.Strict:
		return fr.strictError(pgerr.New(pgerr.NoDataFound, "query returned no rows"), fr.exprParams(ctx, sc, s.SQL))
	case n > 1 && (s.Strict || mod):
		e := fr.strictError(pgerr.New(pgerr.TooManyRows, "query returned more than one row"), fr.exprParams(ctx, sc, s.SQL))
		e.Hint = "Make sure the query returns a single row, or use LIMIT 1."
		return e
	}
	fr.setFound(n > 0)
	var row []Datum
	if n > 0 {
		row = res.Rows[0]
	}
	return fr.assignRow(ctx, sc, s.Targets, p.Cols, row)
}

// strictError gives the error of a STRICT statement the DETAIL "parameters: ..." that params is, if the function asks for
// it (#print_strict_params) and the statement has parameters.
func (fr *frame) strictError(e *pgerr.Error, params string) *pgerr.Error {
	if fr.f.strict && params != "" {
		e.Detail = "parameters: " + params
	}
	return e
}

// exprParams is format_expr_params (pl_exec.c:9121): the variables that the statement sql reads and their values,
// in the order that they were declared, then the fields of records and the records as a whole as the statement read them.
// A statement that could not be analysed again, or reads none, has none.
func (fr *frame) exprParams(ctx context.Context, sc *scope, sql string) string {
	if !fr.f.strict {
		return ""
	}
	var refs []*Ref
	seen := map[string]bool{}
	_, err := fr.h.Prepare(ctx, PrepareReq{SQL: strings.TrimRight(sql, " \t\r\n"), ParamTypes: fr.ptypes, Resolve: fr.resolver(sc), Conflict: fr.f.conflict,
		Used: func(r *Ref) {
			key := strconv.Itoa(r.Slot)
			if r.Field != nil {
				key += "." + r.Field.Name
			}
			if !seen[key] {
				seen[key] = true
				refs = append(refs, r)
			}
		}})
	if err != nil {
		return ""
	}
	nvars := len(fr.f.vars)
	plain := func(r *Ref) bool { return r.Slot <= nvars && r.Field == nil }
	sort.SliceStable(refs, func(i, j int) bool {
		if pi, pj := plain(refs[i]), plain(refs[j]); pi != pj {
			return pi
		} else if pi {
			return refs[i].Slot < refs[j].Slot
		}
		return false
	})
	vals := fr.params()
	var b strings.Builder
	for i, r := range refs {
		name, typ, val := fr.paramOf(r, vals)
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(name + " = ")
		fr.quoted(ctx, &b, val, typ)
	}
	return b.String()
}

// paramOf is the name that format_expr_params gives the variable that r is, its type and its value: the name of a
// variable, of a field, or of a record.
func (fr *frame) paramOf(r *Ref, vals []Datum) (string, uint32, Datum) {
	nvars := len(fr.f.vars)
	if f := r.Field; f != nil {
		return f.Name, f.OID, compField(vals[r.Slot-1], fr.f.vars[r.Slot-1], f)
	}
	if r.Slot <= nvars {
		return fr.f.vars[r.Slot-1].Name, fr.ptypes[r.Slot-1], vals[r.Slot-1]
	}
	i := r.Slot - 1 - nvars
	for k, rec := range fr.recs {
		if fr.recWhole[k] == i {
			for _, v := range fr.f.vars {
				if v.Rec == k+1 {
					return v.Name, pgoid.RECORDOID, vals[r.Slot-1]
				}
			}
		}
		if rec != nil && i >= fr.recBase[k] && i < fr.recBase[k]+len(rec.Cols) {
			return rec.Cols[i-fr.recBase[k]].Name, rec.Cols[i-fr.recBase[k]].Type, vals[r.Slot-1]
		}
	}
	return "", pgoid.UNKNOWNOID, nil
}

// compField is the value of the field f of the composite variable v that holds the record value blob.
func compField(blob Datum, v *Var, f *pgtypes.CompositeField) Datum {
	b, ok := blob.([]byte)
	if !ok {
		return nil
	}
	rd, err := pgtypes.NewRecordReader(b)
	if err != nil {
		return nil
	}
	for i := range v.Fields {
		d, ok := rd.Next()
		if !ok {
			return nil
		}
		if &v.Fields[i] == f {
			return d
		}
	}
	return nil
}

// quoted writes a value as format_expr_params does: NULL, or its text between single quotes, which it doubles inside.
func (fr *frame) quoted(ctx context.Context, b *strings.Builder, v Datum, typ uint32) {
	if v == nil {
		b.WriteString("NULL")
		return
	}
	s, err := fr.h.Output(ctx, v, typ)
	if err != nil {
		s = ""
	}
	b.WriteString("'" + strings.ReplaceAll(s, "'", "''") + "'")
}

// setFound is the value of FOUND after a statement.
func (fr *frame) setFound(b bool) {
	v := int64(0)
	if b {
		v = 1
	}
	fr.vals[fr.f.found.Slot-1] = v
}
