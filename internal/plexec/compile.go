package plexec

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/plpgsql"
)

// FuncDef is what a function is compiled from: pg_proc as plexec needs it. Inline is a DO block, which
// is a function called inline_code_block that takes nothing and returns void.
//
// ArgTypes are the types of the input parameters, the values that a call gives. If the function has OUT parameters,
// AllArgTypes are the types of all of them, ArgModes their modes (pg_proc.proargmodes) and ArgNames their names. RetSet
// says that the function returns a set.
type FuncDef struct {
	OID         uint32
	Name        string
	Schema      string // the schema name as an identifier and a dot, if the search path does not show the function, for its context lines
	ArgNames    []string
	ArgTypes    []uint32
	AllArgTypes []uint32
	ArgModes    []byte
	RetType     uint32
	RetSet      bool
	Src         string
	Trigger     bool
	Inline      bool
	// PrintStrict is plpgsql.print_strict_params as it is when the function is compiled.
	PrintStrict bool
}

// Var is a variable of a function: an argument, a declared variable, or an implicit one of a trigger function.
type Var struct {
	Name     string
	Slot     int // the number of the parameter that stands for it, from 1
	Type     uint32
	TypMod   int32
	Const    bool
	NotNull  bool
	Default  *plpgsql.Expr
	Rec      int    // 1 + the number of the record variable among those of the function, 0 for a variable that is not a record
	defScope *scope // what a default sees: the scope of the block as it was when the variable was declared
	Dyn      bool   // the type is that of the value that the variable gets when the function runs (the value of a simple CASE)

	Fields []pgtypes.CompositeField // the fields of a variable of a composite type, which holds a record value; nil for any other

	// Cursor is the declaration of a bound cursor variable, nil for any other variable.
	Cursor *boundCursor
}

// boundCursor is a cursor that DECLARE gave a query: the variables of its parameters, the scope that its query sees, and
// its scroll option.
type boundCursor struct {
	args   []*Var
	query  *plpgsql.Expr
	sc     *scope
	scroll plpgsql.Scroll
}

// cursorUse is what a statement that names a cursor needs of it: the variable, and for the arguments of a bound cursor the
// expressions in the order of its parameters.
type cursorUse struct {
	v    *Var
	args []plpgsql.Expr
	rec  *Var // FOR: the private record of the loop
	sc   *scope
}

// handler is a WHEN clause of an EXCEPTION section: its scope, which has SQLSTATE and SQLERRM, and the conditions that
// it catches, as SQLSTATEs or "others".
type handler struct {
	sc         *scope
	state, msg *Var
	codes      []string
}

type scope struct {
	parent *scope
	label  string
	names  map[string]*Var
}

// Func is a compiled function. It is read-only once made, so that a session can run it in every call that is
// active at once.
type Func struct {
	def      FuncDef
	body     *plpgsql.BlockStmt
	top      *scope
	scopes   map[plpgsql.Stmt]*scope
	vars     []*Var // by Slot-1
	nrec     int
	found    *Var // FOUND
	handlers map[*plpgsql.ExceptionHandler]*handler
	loops    map[*plpgsql.ForIntStmt]*Var // the counter of each integer loop
	cases    map[*plpgsql.CaseStmt]*caseInfo
	sig      string // name(argument types), as the context lines write it
	outs     []*Var // the OUT, INOUT and TABLE parameters
	ins      []int  // the slots of the IN and INOUT parameters, which the values of a call are for
	outHead  []byte // the record header of the values of outs, for a function with more than one
	conflict string // #variable_conflict: use_variable or use_column, empty for error
	strict   bool   // #print_strict_params: the STRICT errors tell the parameters

	cursors map[plpgsql.Stmt]*cursorUse // the statements that name a cursor
}

func notYet(what string) error {
	return pgerr.Unsupported("%s", what)
}

// Compile is plpgsql_compile: it parses the body of the function, resolves the types of its variables and
// the targets of its assignments, and gives every variable a slot.
func Compile(ctx context.Context, h Host, def FuncDef) (*Func, error) {
	outParams := slices.ContainsFunc(def.ArgModes, func(m byte) bool { return m != 'i' })
	body, err := plpgsql.ParseWithOptions(def.Src, plpgsql.Options{CheckSQLSyntax: true, FuncName: def.Name, RetSet: def.RetSet, OutParams: outParams})
	if err != nil {
		return nil, plpgsql.CompileError(err, def.Name)
	}
	f := &Func{def: def, body: body, scopes: map[plpgsql.Stmt]*scope{}, handlers: map[*plpgsql.ExceptionHandler]*handler{},
		loops: map[*plpgsql.ForIntStmt]*Var{}, cases: map[*plpgsql.CaseStmt]*caseInfo{}, cursors: map[plpgsql.Stmt]*cursorUse{}}
	f.strict = def.PrintStrict
	for _, o := range body.Options {
		if o.Name == "variable_conflict" && o.Value != "error" {
			f.conflict = o.Value
		}
		if o.Name == "print_strict_params" {
			f.strict = o.Value == "on"
		}
	}
	args := make([]string, len(def.ArgTypes))
	for i, t := range def.ArgTypes {
		if args[i], err = h.TypeName(ctx, t, -1); err != nil {
			return nil, err
		}
	}
	f.sig = def.Schema + def.Name + "(" + strings.Join(args, ",") + ")"
	f.top = &scope{label: def.Name, names: map[string]*Var{}} // the parameters, and the implicit variables, as the namespace of the function name
	// A parameter has the slot of its position among all the arguments, which is the n of $n in a statement.
	all := def.AllArgTypes
	if all == nil {
		all = def.ArgTypes
	}
	params := make([]*Var, len(all))
	for i, t := range all {
		out := len(def.ArgModes) > 0 && (def.ArgModes[i] == 'o' || def.ArgModes[i] == 't')
		v := f.newVar("", t, -1)
		if out && v.Rec != 0 {
			return nil, notYet("an OUT parameter of type record")
		}
		if err := f.setFields(ctx, h, v); err != nil {
			return nil, err
		}
		if i < len(def.ArgNames) && def.ArgNames[i] != "" {
			v.Name = def.ArgNames[i]
			f.top.names[v.Name] = v
		}
		f.top.names["$"+strconv.Itoa(i+1)] = v
		params[i] = v
		if !out {
			f.ins = append(f.ins, v.Slot)
		}
	}
	var outNames []string
	var outTypes []uint32
	for i, v := range params {
		if len(def.ArgModes) > 0 && def.ArgModes[i] != 'i' {
			f.outs = append(f.outs, v)
			name := v.Name
			if name == "" {
				name = "column" + strconv.Itoa(len(f.outs))
			}
			outNames, outTypes = append(outNames, name), append(outTypes, v.Type)
		}
	}
	if len(f.outs) > 1 {
		f.outHead = pgtypes.RecordHeader(outNames, outTypes)
	}
	f.found = f.newVar("found", pgoid.BOOLOID, -1)
	f.top.names["found"] = f.found
	if def.Trigger {
		f.declareTrigger(ctx)
	}
	if err := f.compileBlock(ctx, h, body, f.top); err != nil {
		return nil, err
	}
	return f, nil
}

func (f *Func) newVar(name string, typ uint32, typmod int32) *Var {
	v := &Var{Name: name, Slot: len(f.vars) + 1, Type: typ, TypMod: typmod}
	if typ == pgoid.RECORDOID {
		f.nrec++
		v.Rec = f.nrec
	}
	f.vars = append(f.vars, v)
	return v
}

// setFields gives a variable of a composite type its fields, which are those of the type as it is now.
func (f *Func) setFields(ctx context.Context, h Host, v *Var) error {
	if v.Rec != 0 {
		return nil
	}
	var err error
	v.Fields, err = h.CompositeFields(ctx, v.Type)
	return err
}

// declareTrigger is the implicit variables of a trigger function (plpgsql_compile_callback, pl_comp.c:610).
// NEW and OLD are records whose fields are those of the table.
func (f *Func) declareTrigger(ctx context.Context) {
	for _, n := range []string{"new", "old"} {
		f.top.names[n] = f.newVar(n, pgoid.RECORDOID, -1)
	}
	for _, n := range []struct {
		name string
		typ  uint32
	}{
		{"tg_name", pgoid.NAMEOID}, {"tg_when", pgoid.TEXTOID}, {"tg_level", pgoid.TEXTOID}, {"tg_op", pgoid.TEXTOID},
		{"tg_relid", pgoid.OIDOID}, {"tg_relname", pgoid.NAMEOID}, {"tg_table_name", pgoid.NAMEOID},
		{"tg_table_schema", pgoid.NAMEOID}, {"tg_nargs", pgoid.INT4OID}, {"tg_argv", pgoid.TEXTARRAYOID},
	} {
		f.top.names[n.name] = f.newVar(n.name, n.typ, -1)
	}
}

// compileBlock makes the scope of a block, with its declarations, and compiles its statements.
func (f *Func) compileBlock(ctx context.Context, h Host, b *plpgsql.BlockStmt, parent *scope) error {
	sc := &scope{parent: parent, label: b.Label, names: map[string]*Var{}}
	f.scopes[b] = sc
	for _, d := range b.Decls {
		if err := f.declare(ctx, h, sc, d); err != nil {
			return err
		}
	}
	if err := f.compileStmts(ctx, h, sc, b.Body); err != nil {
		return err
	}
	for _, e := range b.Exceptions {
		hd := &handler{sc: &scope{parent: sc, names: map[string]*Var{}}}
		hd.state = f.newVar("sqlstate", pgoid.TEXTOID, -1)
		hd.msg = f.newVar("sqlerrm", pgoid.TEXTOID, -1)
		hd.sc.names["sqlstate"], hd.sc.names["sqlerrm"] = hd.state, hd.msg
		for _, c := range e.Conditions {
			if c.IsSQLState || c.Name == "others" {
				hd.codes = append(hd.codes, c.Name)
			} else {
				hd.codes = append(hd.codes, pgerr.ConditionCodes(c.Name)...)
			}
		}
		f.handlers[e] = hd
		if err := f.compileStmts(ctx, h, hd.sc, e.Body); err != nil {
			return err
		}
	}
	return nil
}

func (f *Func) declare(ctx context.Context, h Host, sc *scope, d *plpgsql.Decl) error {
	switch d.Kind {
	case plpgsql.DeclAlias:
		var v *Var
		if d.AliasParam > 0 {
			v = sc.lookupVar("$" + strconv.Itoa(d.AliasParam))
		} else if len(d.AliasFor) == 1 {
			v = sc.lookupVar(d.AliasFor[0])
		}
		if v == nil {
			return pgerr.New(pgerr.UndefinedObject, `variable "%s" does not exist`, strings.Join(d.AliasFor, "."))
		}
		sc.names[d.Name] = v
		return nil
	case plpgsql.DeclCursor:
		return f.declareCursor(ctx, h, sc, d)
	}
	typ, typmod, err := f.resolveType(ctx, h, sc, d.Type)
	if err != nil {
		return err
	}
	v := f.newVar(d.Name, typ, typmod)
	if err := f.setFields(ctx, h, v); err != nil {
		return err
	}
	v.Const, v.NotNull, v.Default = d.Constant, d.NotNull, d.Default
	if d.Default != nil {
		// The default sees the variables that come before the declaration, not those that come after.
		v.defScope = &scope{parent: sc.parent, label: sc.label, names: maps.Clone(sc.names)}
	}
	if v.NotNull && v.Default == nil {
		return pgerr.New(pgerr.SyntaxError, `variable "%s" must have a default value, since it's declared NOT NULL`, d.Name)
	}
	sc.names[d.Name] = v
	return nil
}

// resolveType is the type that a declaration names.
func (f *Func) resolveType(ctx context.Context, h Host, sc *scope, t plpgsql.TypeRef) (uint32, int32, error) {
	var typ uint32
	var typmod int32 = -1
	switch {
	case t.IsRecord():
		typ = pgoid.RECORDOID
	case t.Kind == plpgsql.TypeSQL:
		var err error
		if typ, typmod, err = h.ParseType(ctx, t.Name); err != nil {
			return 0, 0, err
		}
	case t.Kind == plpgsql.TypeRowType:
		if t.IsArray {
			return 0, 0, notYet("%ROWTYPE with an array decoration")
		}
		quoted := make([]string, len(t.Parts))
		for i, p := range t.Parts {
			quoted[i] = `"` + strings.ReplaceAll(p, `"`, `""`) + `"`
		}
		var err error
		if typ, typmod, err = h.ParseType(ctx, strings.Join(quoted, ".")); err != nil {
			if pe, ok := asPG(err); ok && pe.Code == pgerr.UndefinedObject {
				err = pgerr.New(pgerr.UndefinedTable, `relation "%s" does not exist`, strings.Join(t.Parts, "."))
			}
			return 0, 0, err
		}
	default:
		if t.IsArray {
			return 0, 0, notYet("%TYPE with an array decoration")
		}
		if len(t.Parts) == 1 {
			ref := sc.lookupVar(t.Parts[0])
			if ref == nil {
				return 0, 0, pgerr.New(pgerr.UndefinedObject, `variable "%s" does not exist`, t.Parts[0])
			}
			typ, typmod = ref.Type, ref.TypMod
			break
		}
		var ok bool
		var err error
		if typ, typmod, ok, err = h.ColumnType(ctx, t.Parts); err != nil {
			return 0, 0, err
		}
		if !ok {
			return 0, 0, pgerr.New(pgerr.UndefinedColumn, `column "%s" of relation "%s" does not exist`, t.Parts[len(t.Parts)-1], strings.Join(t.Parts[:len(t.Parts)-1], "."))
		}
	}
	return typ, typmod, nil
}

// declareCursor is the declaration of a bound cursor (decl_statement, pl_gram.y:553): a variable of type refcursor, NULL
// until a statement opens the cursor, and the parameters of the query as variables that only the query sees.
func (f *Func) declareCursor(ctx context.Context, h Host, sc *scope, d *plpgsql.Decl) error {
	v := f.newVar(d.Name, pgoid.REFCURSOROID, -1)
	bc := &boundCursor{query: &d.CursorQuery, scroll: d.Scroll}
	// The query sees the variables that come before the declaration, and the parameters.
	args := map[string]*Var{}
	bc.sc = &scope{parent: &scope{parent: sc.parent, label: sc.label, names: maps.Clone(sc.names)}, names: args}
	for _, a := range d.CursorArgs {
		typ, typmod, err := f.resolveType(ctx, h, bc.sc, a.Type)
		if err != nil {
			return err
		}
		av := f.newVar(a.Name, typ, typmod)
		if err := f.setFields(ctx, h, av); err != nil {
			return err
		}
		bc.args = append(bc.args, av)
		args[a.Name] = av
	}
	v.Cursor = bc
	sc.names[d.Name] = v
	return nil
}

// cursorVar is the variable that a statement names as its cursor (cursor_variable, pl_gram.y:2282).
func (f *Func) cursorVar(sc *scope, ref plpgsql.CursorRef) (*Var, error) {
	v := sc.lookupVar(ref.Name)
	if v == nil {
		return nil, f.atLine(pgerr.New(pgerr.SyntaxError, `"%s" is not a known variable`, ref.Name), ref.Line)
	}
	if v.Type != pgoid.REFCURSOROID {
		return nil, f.atLine(pgerr.New(pgerr.DatatypeMismatch, `variable "%s" must be of type cursor or refcursor`, v.Name), ref.Line)
	}
	return v, nil
}

// cursorArgs is the check of the arguments of OPEN or FOR against the parameters of a bound cursor (read_cursor_args,
// pl_gram.y:3908): the expressions in the order of the parameters.
func (f *Func) cursorArgs(v *Var, call *plpgsql.CursorCall, line int) ([]plpgsql.Expr, error) {
	fail := func(code, format string, args ...any) ([]plpgsql.Expr, error) {
		return nil, f.atLine(pgerr.New(code, format, args...), line)
	}
	n := len(v.Cursor.args)
	if n == 0 {
		if call != nil {
			return fail(pgerr.SyntaxError, `cursor "%s" has no arguments`, v.Name)
		}
		return nil, nil
	}
	if call == nil {
		return fail(pgerr.SyntaxError, `cursor "%s" has arguments`, v.Name)
	}
	out := make([]plpgsql.Expr, n)
	set := make([]bool, n)
	for i, a := range call.Values {
		pos := i
		if a.Name != "" {
			pos = slices.IndexFunc(v.Cursor.args, func(p *Var) bool { return p.Name == a.Name })
			if pos < 0 {
				return fail(pgerr.SyntaxError, `cursor "%s" has no argument named "%s"`, v.Name, a.Name)
			}
		}
		if pos >= n || set[pos] {
			if pos < n {
				return fail(pgerr.SyntaxError, `value for parameter "%s" of cursor "%s" specified more than once`, v.Cursor.args[pos].Name, v.Name)
			}
			return fail(pgerr.SyntaxError, `too many arguments for cursor "%s"`, v.Name)
		}
		out[pos], set[pos] = a.Expr, true
		last := i == len(call.Values)-1
		if last && i != n-1 {
			return fail(pgerr.SyntaxError, `not enough arguments for cursor "%s"`, v.Name)
		}
		if !last && i == n-1 {
			return fail(pgerr.SyntaxError, `too many arguments for cursor "%s"`, v.Name)
		}
	}
	return out, nil
}

func (f *Func) compileStmts(ctx context.Context, h Host, sc *scope, stmts []plpgsql.Stmt) error {
	for _, s := range stmts {
		if err := f.compileStmt(ctx, h, sc, s); err != nil {
			return err
		}
	}
	return nil
}

func (f *Func) compileStmt(ctx context.Context, h Host, sc *scope, s plpgsql.Stmt) error {
	f.scopes[s] = sc
	switch s := s.(type) {
	case *plpgsql.BlockStmt:
		return f.compileBlock(ctx, h, s, sc)
	case *plpgsql.AssignStmt:
		if recordField(sc, s.Target) != nil {
			return nil
		}
		return f.checkTarget(sc, s.Target)
	case *plpgsql.IfStmt:
		if err := f.compileStmts(ctx, h, sc, s.Then); err != nil {
			return err
		}
		for _, e := range s.ElsIfs {
			if err := f.compileStmts(ctx, h, sc, e.Body); err != nil {
				return err
			}
		}
		return f.compileStmts(ctx, h, sc, s.Else)
	case *plpgsql.ExecSQLStmt:
		for _, t := range s.Targets {
			if err := f.checkTarget(sc, t); err != nil {
				return err
			}
		}
	case *plpgsql.ReturnQueryStmt:
		return nil
	case *plpgsql.DynExecStmt:
		for _, t := range s.Targets {
			if err := f.checkTarget(sc, t); err != nil {
				return err
			}
		}
	case *plpgsql.ReturnStmt:
		if s.Expr != nil && f.def.RetType == pgoid.VOIDOID && !f.def.Trigger {
			e := pgerr.New(pgerr.DatatypeMismatch, "RETURN cannot have a parameter in function returning void")
			return f.atLine(e, s.Line)
		}
	case *plpgsql.LoopStmt:
		return f.compileStmts(ctx, h, sc, s.Body)
	case *plpgsql.WhileStmt:
		return f.compileStmts(ctx, h, sc, s.Body)
	case *plpgsql.ForIntStmt:
		// The counter is a variable of the loop, whatever else the name stands for outside.
		ls := &scope{parent: sc, label: s.Label, names: map[string]*Var{}}
		v := f.newVar(s.Var, pgoid.INT4OID, -1)
		ls.names[s.Var] = v
		f.loops[s] = v
		return f.compileStmts(ctx, h, ls, s.Body)
	case *plpgsql.ForQueryStmt:
		return f.compileForRows(ctx, h, sc, s.Targets, s.Body, s.Line)
	case *plpgsql.ForDynStmt:
		return f.compileForRows(ctx, h, sc, s.Targets, s.Body, s.Line)
	case *plpgsql.OpenStmt:
		return f.compileOpen(sc, s)
	case *plpgsql.FetchStmt:
		v, err := f.cursorVar(sc, s.Cursor)
		if err != nil {
			return err
		}
		for _, t := range s.Targets {
			if err := f.checkTarget(sc, t); err != nil {
				return err
			}
		}
		f.cursors[s] = &cursorUse{v: v}
	case *plpgsql.CloseStmt:
		v, err := f.cursorVar(sc, s.Cursor)
		if err != nil {
			return err
		}
		f.cursors[s] = &cursorUse{v: v}
	case *plpgsql.ForCursorStmt:
		return f.compileForCursor(ctx, h, sc, s)
	case *plpgsql.CaseStmt:
		f.compileCase(sc, s)
		for _, w := range s.Whens {
			if err := f.compileStmts(ctx, h, sc, w.Body); err != nil {
				return err
			}
		}
		return f.compileStmts(ctx, h, sc, s.Else)
	case *plpgsql.UnsupportedStmt:
		return f.atLine(notYet(s.Name+" statement").(*pgerr.Error), s.Line)
	}
	return nil
}

// compileForRows checks the targets of a loop over the rows of a query: variables that are declared, a single record or
// a list of scalars.
func (f *Func) compileForRows(ctx context.Context, h Host, sc *scope, targets []plpgsql.Target, body []plpgsql.Stmt, line int) error {
	if t := targets[0]; len(targets) == 1 && len(t.Names) == 1 && sc.lookupVar(t.Names[0]) == nil {
		e := pgerr.New(pgerr.DatatypeMismatch, "loop variable of loop over rows must be a record variable or list of scalar variables")
		return f.atLine(e, line)
	}
	for _, t := range targets {
		if _, err := targetVar(sc, t); err != nil {
			return f.atLine(err.(*pgerr.Error), line)
		}
	}
	return f.compileStmts(ctx, h, sc, body)
}

// compileOpen checks OPEN against the declaration of its cursor: a bound cursor takes arguments, as its parameters say and
// no query, any other takes a query.
func (f *Func) compileOpen(sc *scope, s *plpgsql.OpenStmt) error {
	v, err := f.cursorVar(sc, s.Cursor)
	if err != nil {
		return err
	}
	cu := &cursorUse{v: v}
	f.cursors[s] = cu
	switch {
	case v.Cursor == nil && s.Bound:
		return f.atLine(pgerr.New(pgerr.SyntaxError, `syntax error, expected "FOR"`), s.Line)
	case v.Cursor != nil && !s.Bound:
		if len(v.Cursor.args) > 0 {
			return f.atLine(pgerr.New(pgerr.SyntaxError, `cursor "%s" has arguments`, v.Name), s.Line)
		}
		return f.atLine(pgerr.New(pgerr.SyntaxError, "syntax error"), s.Line)
	case v.Cursor != nil:
		cu.args, err = f.cursorArgs(v, s.Call, s.Line)
	}
	return err
}

// compileForCursor is the loop over a bound cursor (for_control, pl_gram.y:1420): the variable of the loop is a record that
// only the loop sees.
func (f *Func) compileForCursor(ctx context.Context, h Host, sc *scope, s *plpgsql.ForCursorStmt) error {
	v, err := f.cursorVar(sc, s.Cursor)
	if err != nil {
		return err
	}
	if len(s.Targets) != 1 || len(s.Targets[0].Names) != 1 {
		return f.atLine(pgerr.New(pgerr.SyntaxError, "cursor FOR loop must have only one target variable"), s.Line)
	}
	if v.Cursor == nil {
		return f.atLine(pgerr.New(pgerr.SyntaxError, "cursor FOR loop must use a bound cursor variable"), s.Line)
	}
	cu := &cursorUse{v: v}
	if cu.args, err = f.cursorArgs(v, s.Call, s.Line); err != nil {
		return err
	}
	name := s.Targets[0].Names[0]
	cu.rec = f.newVar(name, pgoid.RECORDOID, -1)
	cu.sc = &scope{parent: sc, label: s.Label, names: map[string]*Var{name: cu.rec}}
	f.cursors[s] = cu
	return f.compileStmts(ctx, h, cu.sc, s.Body)
}

// compileCase gives a simple CASE its hidden variable and the conditions of its WHEN clauses, which PostgreSQL
// writes as "var IN (values)".
func (f *Func) compileCase(sc *scope, s *plpgsql.CaseStmt) {
	if s.Expr == nil {
		return
	}
	v := f.newVar("", pgoid.TEXTOID, -1)
	v.Name = "__Case__Variable_" + strconv.Itoa(v.Slot) + "__"
	v.Dyn = true
	ci := &caseInfo{v: v, sc: &scope{parent: sc, names: map[string]*Var{v.Name: v}}}
	for _, w := range s.Whens {
		raw := `"` + v.Name + `" IN (` + w.Expr.Raw + ")"
		ci.whens = append(ci.whens, plpgsql.Expr{Raw: raw, SQL: "SELECT " + raw, Offset: w.Expr.Offset, Line: w.Expr.Line})
	}
	f.cases[s] = ci
}

// checkTarget is targetVar at compile time, where the error of a CONSTANT target points at the target in the source.
func (f *Func) checkTarget(sc *scope, t plpgsql.Target) error {
	_, err := targetVar(sc, t)
	if pe, ok := asPG(err); ok && pe.Code == pgerr.ErrorInAssignment && pe.Position == 0 {
		pe.Position = utf8.RuneCountInString(f.def.Src[:t.Offset]) + 1
	}
	return err
}

// atLine puts the compile-time CONTEXT line on an error of statement line.
func (f *Func) atLine(e *pgerr.Error, line int) error {
	e.Where = "compilation of PL/pgSQL function \"" + f.def.Name + "\" near line " + strconv.Itoa(line)
	return e
}

// lookupVar is the variable called name in the innermost scope that has one.
func (sc *scope) lookupVar(name string) *Var {
	for ; sc != nil; sc = sc.parent {
		if v, ok := sc.names[name]; ok {
			return v
		}
	}
	return nil
}

// qualified is the variable b of the block or function that is labelled a.
func (sc *scope) qualified(a, b string) *Var {
	for ; sc != nil; sc = sc.parent {
		if sc.label == a {
			if v, ok := sc.names[b]; ok {
				return v
			}
		}
	}
	return nil
}
