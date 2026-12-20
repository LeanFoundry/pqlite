package ddl

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/plpgsql"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// createFunction is CreateFunction (functioncmds.c:1037) for LANGUAGE C, SQL and plpgsql.
// For LANGUAGE C, functions are Go functions registered via pgfunc.RegisterC; prosrc is the
// link symbol and probin the library path. For LANGUAGE SQL, prosrc is the SQL body, validated
// when check_function_bodies is on. Supports CREATE OR REPLACE FUNCTION, SECURITY DEFINER/INVOKER,
// and SET search_path. Other languages, VARIADIC arguments, defaults, polymorphic SQL functions, OUT parameters of SQL
// functions, composite SQL results that are not sets, SQL-standard bodies (BEGIN ATOMIC / RETURN), and other options give 0A000.
func createFunction(ctx context.Context, x *Ctx, n *nodes.CreateFunctionStmt) error {
	var language, as, strict, volatility, parallel, security, cost, rows *nodes.DefElem
	var sets []*nodes.VariableSetStmt
	if n.Options != nil {
		for _, o := range n.Options.Items {
			def := o.(*nodes.DefElem)
			var slot **nodes.DefElem
			switch def.Defname {
			case "language":
				slot = &language
			case "as":
				slot = &as
			case "strict":
				slot = &strict
			case "volatility":
				slot = &volatility
			case "parallel":
				slot = &parallel
			case "security":
				slot = &security
			case "cost":
				slot = &cost
			case "rows":
				slot = &rows
			case "set":
				vs, ok := def.Arg.(*nodes.VariableSetStmt)
				if !ok {
					return notYet("the set option of CREATE FUNCTION")
				}
				sets = append(sets, vs)
				continue
			case "isProcedure": // how omni marks CREATE PROCEDURE
				return notYet("CREATE PROCEDURE")
			default:
				return notYet("the " + def.Defname + " option of CREATE FUNCTION")
			}
			if *slot != nil {
				return x.conflictingDefElem(def)
			}
			*slot = def
		}
	}
	// interpret_func_options (functioncmds.c:840): the values of COST and ROWS must be positive. -1 is not set.
	procost, prorows := -1.0, -1.0
	var err error
	if cost != nil {
		if procost, err = defGetNumeric(cost); err != nil {
			return err
		}
		if procost <= 0 {
			return pgerr.New(pgerr.InvalidParameterValue, "COST must be positive")
		}
	}
	if rows != nil {
		if prorows, err = defGetNumeric(rows); err != nil {
			return err
		}
		if prorows <= 0 {
			return pgerr.New(pgerr.InvalidParameterValue, "ROWS must be positive")
		}
	}
	// A SQL function body without a LANGUAGE is language sql (functioncmds.c:1114).
	lang := "sql"
	switch {
	case language != nil:
		lang = language.Arg.(*nodes.String).Str
	case n.SqlBody == nil:
		return pgerr.New(pgerr.InvalidFunctionDefinition, "no language specified")
	}
	langOID, langFound, err := x.Tx.LanguageByName(ctx, lang)
	if err != nil {
		return err
	}
	if !langFound {
		return pgerr.New(pgerr.UndefinedObject, `language "%s" does not exist`, lang)
	}
	if langOID != pgoid.ClanguageId && langOID != pgoid.SQLlanguageId && lang != "plpgsql" {
		return notYet(`CREATE FUNCTION in language "` + lang + `"`)
	}
	if n.SqlBody != nil {
		return notYet("a SQL function body")
	}
	if as == nil {
		return pgerr.New(pgerr.InvalidFunctionDefinition, "no function body specified")
	}

	proConfig, err := parseFuncSetConfig(sets)
	if err != nil {
		return err
	}

	nsp, name, err := functionName(ctx, x, n.Funcname)
	if err != nil {
		return err
	}
	if err := checkCreationNamespace(x, nsp, name); err != nil {
		return err
	}

	p := &catalog.Proc{
		Name: name, Namespace: nsp, Owner: x.Owner, Lang: langOID, Kind: 'f',
		Volatile: 'v', Parallel: 'u', Config: proConfig, Cost: procost,
	}
	// Defaults for COST: 1 for a function in C, 100 for any other language (functioncmds.c:1261). ROWS is a dummy 0 for
	// a function that returns no set.
	if p.Cost < 0 {
		p.Cost = 100
		if langOID == pgoid.ClanguageId {
			p.Cost = 1
		}
	}
	named := false
	var argNames []string
	var allTypes []uint32
	var modes []byte
	// required is the result type that the OUT parameters give: the type of the only one, record for several.
	var required uint32
	outCount, tableCount := 0, 0
	var params []*nodes.FunctionParameter
	if n.Parameters != nil {
		for _, it := range n.Parameters.Items {
			params = append(params, it.(*nodes.FunctionParameter))
		}
	}
	for i, fp := range params {
		mode := byte(fp.Mode)
		if fp.Mode == nodes.FUNC_PARAM_DEFAULT {
			mode = 'i'
		}
		if mode == 'v' {
			return notYetPlural("VARIADIC parameters")
		}
		if fp.Defexpr != nil {
			return notYetPlural("function arguments with defaults")
		}
		typ, _, err := x.Analyzer().TypenameType(ctx, x.SQL, fp.ArgType)
		if err != nil {
			return err
		}
		if langOID == pgoid.SQLlanguageId {
			if mode != 'i' {
				return notYetPlural("SQL functions with OUT parameters")
			}
			if isPolymorphicOID(typ) {
				return notYetPlural("polymorphic SQL functions")
			}
			at, err := x.Tx.Type(ctx, typ)
			if err != nil {
				return err
			}
			if at != nil && at.Typtype == 'p' {
				return pgerr.New(pgerr.InvalidFunctionDefinition, "SQL functions cannot have arguments of type %s", at.Name)
			}
		}
		if mode != 'o' && mode != 't' {
			p.ArgTypes = append(p.ArgTypes, typ)
		}
		if mode != 'i' {
			if outCount == 0 {
				required = typ
			}
			outCount++
		}
		if mode == 't' {
			tableCount++
		}
		if fp.Name != "" {
			// An input and an output parameter may have the same name (interpret_function_parameter_list).
			for _, prev := range params[:i] {
				pm := byte(prev.Mode)
				if (mode == 'i' && (pm == 'o' || pm == 't')) || ((pm == 'i' || pm == 'd') && (mode == 'o' || mode == 't')) {
					continue
				}
				if prev.Name == fp.Name {
					pe := pgerr.New(pgerr.InvalidFunctionDefinition, `parameter name "%s" used more than once`, fp.Name)
					pe.Position = x.position(fp.Loc.Start)
					return pe
				}
			}
		}
		allTypes = append(allTypes, typ)
		modes = append(modes, mode)
		argNames = append(argNames, fp.Name)
		named = named || fp.Name != ""
	}
	p.NArgs = int16(len(p.ArgTypes))
	if outCount > 0 {
		p.AllArgTypes, p.ArgModes = allTypes, modes
		if outCount > 1 {
			required = pgoid.RECORDOID
		}
	}
	if named {
		p.ArgNames = argNames
	}
	// RETURNS TABLE returns a set of the only column, or of records (TableFuncTypeName); the omni parser gives it as record.
	switch {
	case tableCount > 0:
		p.RetType, p.RetSet = required, true
	case n.ReturnType != nil:
		if p.RetType, _, err = x.Analyzer().TypenameType(ctx, x.SQL, n.ReturnType); err != nil {
			return err
		}
		p.RetSet = n.ReturnType.Setof
		if required != 0 && p.RetType != required {
			name, err := x.Analyzer().FormatType(ctx, required)
			if err != nil {
				return err
			}
			return pgerr.New(pgerr.InvalidFunctionDefinition, "function result type must be %s because of OUT parameters", name)
		}
	case required != 0:
		p.RetType = required
	default:
		return pgerr.New(pgerr.InvalidFunctionDefinition, "function result type must be specified")
	}
	// ROWS is for a function that returns a set, and 0 for one that does not (functioncmds.c:1270).
	switch {
	case prorows >= 0 && !p.RetSet:
		return pgerr.New(pgerr.InvalidParameterValue, "ROWS is not applicable when function does not return a set")
	case prorows >= 0:
		p.Rows = prorows
	case p.RetSet:
		p.Rows = 1000
	}
	if langOID == pgoid.SQLlanguageId {
		if isPolymorphicOID(p.RetType) {
			return notYetPlural("polymorphic SQL functions")
		}
		if p.RetType == pgoid.RECORDOID {
			return notYetPlural("SQL functions returning composite types")
		}
		rt, err := x.Tx.Type(ctx, p.RetType)
		if err != nil {
			return err
		}
		if rt != nil && rt.Typtype == 'c' && !p.RetSet {
			return notYetPlural("SQL functions returning composite types")
		}
		if rt != nil && rt.Typtype == 'p' && p.RetType != pgoid.VOIDOID {
			return pgerr.New(pgerr.InvalidFunctionDefinition, "SQL functions cannot return type %s", rt.Name)
		}
	}
	if err := checkSignature(ctx, x, p.RetType, p.ArgTypes); err != nil {
		return err
	}

	if strict != nil {
		p.Strict = strict.Arg.(*nodes.Integer).Ival != 0
	}
	if security != nil {
		p.SecDef = security.Arg.(*nodes.Integer).Ival != 0
	}
	if volatility != nil {
		switch v := volatility.Arg.(*nodes.String).Str; v {
		case "immutable":
			p.Volatile = 'i'
		case "stable":
			p.Volatile = 's'
		case "volatile":
			p.Volatile = 'v'
		}
	}
	if parallel != nil {
		switch v := parallel.Arg.(*nodes.String).Str; v {
		case "safe":
			p.Parallel = 's'
		case "restricted":
			p.Parallel = 'r'
		case "unsafe":
			p.Parallel = 'u'
		default:
			return pgerr.New(pgerr.SyntaxError, `parameter "parallel" must be SAFE, RESTRICTED, or UNSAFE`)
		}
	}

	files := as.Arg.(*nodes.List).Items
	if langOID == pgoid.ClanguageId {
		// interpret_AS_clause (functioncmds.c:882): the file is probin, and the link symbol, if the clause
		// has one and it is not "-", prosrc, else the name of the function.
		p.Probin, p.Src = files[0].(*nodes.String).Str, name
		if len(files) > 1 {
			if sym := files[1].(*nodes.String).Str; sym != "-" {
				p.Src = sym
			}
		}
	} else {
		if len(files) > 1 {
			return pgerr.New(pgerr.InvalidFunctionDefinition, `only one AS item needed for language "%s"`, lang)
		}
		p.Src = files[0].(*nodes.String).Str
	}

	existing, err := x.Tx.ProcsByName(ctx, name)
	if err != nil {
		return err
	}
	var old *catalog.Proc
	for _, e := range existing {
		if e.Namespace == nsp && slices.Equal(e.ArgTypes, p.ArgTypes) {
			old = e
			break
		}
	}
	if old != nil {
		if !n.IsOrReplace {
			return pgerr.New(pgerr.DuplicateFunction, `function "%s" already exists with same argument types`, name)
		}
		if old.Kind != 'f' {
			return pgerr.New(pgerr.WrongObjectType, `cannot replace non-function "%s" with a function`, name)
		}
		if old.RetType != p.RetType || old.RetSet != p.RetSet {
			sig, err := formatProcSignature(ctx, x.Tx.Snapshot, x.Path, old)
			if err != nil {
				return err
			}
			pe := pgerr.New(pgerr.InvalidFunctionDefinition, "cannot change return type of existing function")
			pe.Hint = "Use DROP FUNCTION " + sig + " first."
			return pe
		}
		if p.RetType == pgoid.RECORDOID && !sameResultRow(old, p) {
			sig, err := formatProcSignature(ctx, x.Tx.Snapshot, x.Path, old)
			if err != nil {
				return err
			}
			pe := pgerr.New(pgerr.InvalidFunctionDefinition, "cannot change return type of existing function")
			pe.Detail = "Row type defined by OUT parameters is different."
			pe.Hint = "Use DROP FUNCTION " + sig + " first."
			return pe
		}
		newNames := inputArgNames(p)
		for i, oldName := range inputArgNames(old) {
			if oldName == "" {
				continue
			}
			var newName string
			if i < len(newNames) {
				newName = newNames[i]
			}
			if newName != oldName {
				sig, err := formatProcSignature(ctx, x.Tx.Snapshot, x.Path, old)
				if err != nil {
					return err
				}
				pe := pgerr.New(pgerr.InvalidFunctionDefinition, `cannot change name of input parameter "%s"`, oldName)
				pe.Hint = "Use DROP FUNCTION " + sig + " first."
				return pe
			}
		}
	}

	switch langOID {
	case pgoid.ClanguageId:
		library := pgfunc.CLibrary(p.Probin)
		if !pgfunc.HasLibraryC(library) {
			return pgerr.New(pgerr.UndefinedFile, `could not access file "%s": No such file or directory`, p.Probin)
		}
		if _, ok := pgfunc.LookupC(library, p.Src); !ok {
			return pgerr.New(pgerr.UndefinedFunction, `could not find function "%s" in file "%s"`, p.Src, p.Probin)
		}
	case pgoid.SQLlanguageId:
		if !x.NoCheckFunctionBodies {
			if err := validateSQLFunction(ctx, x, p, as.Loc); err != nil {
				return err
			}
		}
	default:
		if !x.NoCheckFunctionBodies {
			if err := validatePLFunction(x, p, as.Loc); err != nil {
				return err
			}
		}
	}

	if old != nil {
		p.OID = old.OID
		if err := x.Tx.UpdateProc(ctx, p); err != nil {
			return err
		}
		if _, err := x.Tx.DeleteDependencies(ctx, catalog.ObjectAddress{ClassID: procedureRelationID, ObjectID: p.OID}); err != nil {
			return err
		}
	} else {
		if p.OID, err = x.Tx.NewOID(ctx); err != nil {
			return err
		}
		if err := x.Tx.InsertProc(ctx, p); err != nil {
			return err
		}
	}
	if old != nil || p.Lang != pgoid.ClanguageId {
		pgfunc.UnbindC(p.OID)
	}
	// ProcedureCreate records the schema, the result type and the argument types (pg_proc.c:658-684);
	// the language, the extension and the owner give no row for the objects pqlite has.
	refs := []catalog.ObjectAddress{{ClassID: namespaceRelationID, ObjectID: nsp}, {ClassID: typeRelationID, ObjectID: p.RetType}}
	argTypes := p.ArgTypes
	if p.AllArgTypes != nil {
		argTypes = p.AllArgTypes
	}
	for _, t := range argTypes {
		refs = append(refs, catalog.ObjectAddress{ClassID: typeRelationID, ObjectID: t})
	}
	return x.Tx.RecordDependencies(ctx, catalog.ObjectAddress{ClassID: procedureRelationID, ObjectID: p.OID}, catalog.DepNormal, refs...)
}

// inputArgNames are the names of the input parameters of p (get_func_input_arg_names): ArgNames has those of all.
func inputArgNames(p *catalog.Proc) []string {
	var names []string
	for i, name := range p.ArgNames {
		if len(p.ArgModes) == 0 || (p.ArgModes[i] != 'o' && p.ArgModes[i] != 't') {
			names = append(names, name)
		}
	}
	return names
}

// resultRow is the row type that the OUT parameters of p define (build_function_result_tupdesc_d): the types and the
// names of the output parameters, an unnamed one as columnN. It is nil for fewer than two.
func resultRow(p *catalog.Proc) (types []uint32, names []string) {
	for i, m := range p.ArgModes {
		if m == 'i' || m == 'v' {
			continue
		}
		name := ""
		if i < len(p.ArgNames) {
			name = p.ArgNames[i]
		}
		if name == "" {
			name = "column" + strconv.Itoa(len(types)+1)
		}
		types, names = append(types, p.AllArgTypes[i]), append(names, name)
	}
	if len(types) < 2 {
		return nil, nil
	}
	return types, names
}

// sameResultRow says that the functions return the same row type from their OUT parameters.
func sameResultRow(a, b *catalog.Proc) bool {
	at, an := resultRow(a)
	bt, bn := resultRow(b)
	return slices.Equal(at, bt) && slices.Equal(an, bn)
}

// defGetNumeric is defGetNumeric (define.c:68), as a float4: pg_proc keeps COST and ROWS in one.
func defGetNumeric(def *nodes.DefElem) (float64, error) {
	switch v := def.Arg.(type) {
	case *nodes.Integer:
		return float64(float32(v.Ival)), nil
	case *nodes.Float:
		f, err := strconv.ParseFloat(v.Fval, 32)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return 0, err
		}
		return f, nil
	}
	return 0, pgerr.New(pgerr.SyntaxError, "%s requires a numeric value", def.Defname)
}

// parseFuncSetConfig converts function-level SET clauses into pg_proc.proconfig entries ("name=value").
// Only SET search_path = ... is supported in Part 1; other parameters or RESET/FROM CURRENT give 0A000.
func parseFuncSetConfig(sets []*nodes.VariableSetStmt) ([]string, error) {
	if len(sets) == 0 {
		return nil, nil
	}
	var cfg []string
	for _, vs := range sets {
		if strings.ToLower(vs.Name) != "search_path" || vs.Kind != nodes.VAR_SET_VALUE {
			return nil, notYet("function-level SET options other than SET search_path")
		}
		var parts []string
		if vs.Args != nil {
			for _, arg := range vs.Args.Items {
				c, ok := arg.(*nodes.A_Const)
				if !ok {
					return nil, notYet("function-level SET search_path expression")
				}
				switch v := c.Val.(type) {
				case *nodes.String:
					if len(vs.Args.Items) == 1 && v.Str == "" {
						parts = append(parts, "")
					} else {
						parts = append(parts, analyze.QuoteIdentifier(v.Str))
					}
				case *nodes.Integer:
					parts = append(parts, strconv.FormatInt(v.Ival, 10))
				default:
					return nil, notYet("function-level SET search_path value")
				}
			}
		}
		val := strings.Join(parts, ", ")
		if _, ok := analyze.SplitIdentifierString(val, ','); !ok {
			pe := pgerr.New(pgerr.InvalidParameterValue, `invalid value for parameter "search_path": "%s"`, val)
			pe.Detail = "List syntax is invalid."
			return nil, pe
		}
		entry := "search_path=" + val
		replaced := false
		for i, existing := range cfg {
			if strings.HasPrefix(existing, "search_path=") {
				cfg[i] = entry
				replaced = true
				break
			}
		}
		if !replaced {
			cfg = append(cfg, entry)
		}
	}
	return cfg, nil
}

// validateSQLFunction is fmgr_sql_validator (pg_proc.c:1104): parses and analyzes every statement in
// p.Src under any function-level search_path, checking return type compatibility on the final statement.
func validateSQLFunction(ctx context.Context, x *Ctx, p *catalog.Proc, asLoc nodes.Loc) error {
	stmts, err := parser.Parse(p.Src)
	if err != nil {
		if pe, ok := err.(*parser.Error); ok {
			e := &pgerr.Error{Severity: "ERROR", Code: pe.Code, Message: pe.Message, Position: pe.Pos}
			adjustFuncBodyPos(e, x.SQL, p.Src, asLoc)
			return e
		}
		return err
	}
	if len(stmts) == 0 {
		if p.RetType != pgoid.VOIDOID {
			retName, err := x.Analyzer().FormatType(ctx, p.RetType)
			if err != nil {
				return err
			}
			e := pgerr.New(pgerr.InvalidFunctionDefinition, "return type mismatch in function declared to return %s", retName)
			e.Detail = "Function's final statement must be SELECT or INSERT/UPDATE/DELETE/MERGE RETURNING."
			e.Where = `SQL function "` + p.Name + `"`
			return e
		}
		return nil
	}

	bodyPath := x.Path
	for _, entry := range p.Config {
		if val, ok := strings.CutPrefix(entry, "search_path="); ok {
			names, _ := analyze.SplitIdentifierString(val, ',')
			var err error
			if bodyPath, err = x.Tx.ResolveSearchPath(ctx, names, x.User, x.Path.Temp); err != nil {
				return err
			}
		}
	}

	a := x.Analyzer()
	a.Path = bodyPath
	a.ParamTypes = p.ArgTypes
	a.VarParams = false
	a.ColumnRefHook = analyze.SQLFuncParamHook(ctx, x.Tx.Snapshot, p.Name, p.ArgNames, p.ArgTypes)

	for i, st := range stmts {
		switch st.Node.(type) {
		case *nodes.SelectStmt, *nodes.InsertStmt, *nodes.UpdateStmt, *nodes.DeleteStmt, *nodes.MergeStmt:
		default:
			return notYetPlural("utility statements in SQL functions")
		}
		isLast := i == len(stmts)-1
		if _, err := a.AnalyzeSQLFuncStmt(ctx, p.Src, st.Node, p.RetType, isLast); err != nil {
			if pe, ok := err.(*pgerr.Error); ok {
				adjustFuncBodyPos(pe, x.SQL, p.Src, asLoc)
				if pe.Position == 0 {
					w := `SQL function "` + p.Name + `"`
					if pe.Where != "" {
						pe.Where += "\n" + w
					} else {
						pe.Where = w
					}
				}
			}
			return err
		}
	}
	return nil
}

// validatePLFunction is plpgsql_validator (pl_handler.c:350) as far as the syntax goes: the body is parsed, and the
// position of a syntax error is moved into the CREATE FUNCTION statement.
func validatePLFunction(x *Ctx, p *catalog.Proc, asLoc nodes.Loc) error {
	if _, err := plpgsql.ParseWithOptions(p.Src, plpgsql.Options{CheckSQLSyntax: true, FuncName: p.Name, RetSet: p.RetSet, OutParams: slices.ContainsFunc(p.ArgModes, func(m byte) bool { return m != 'i' })}); err != nil {
		err = plpgsql.CompileError(err, p.Name)
		if pe, ok := err.(*pgerr.Error); ok {
			adjustFuncBodyPos(pe, x.SQL, p.Src, asLoc)
		}
		return err
	}
	return nil
}

// AdjustBodyPos is adjustFuncBodyPos for the body literal of a DO statement, which lies at lit in outerSQL.
func AdjustBodyPos(e *pgerr.Error, outerSQL, body string, lit nodes.Loc) {
	adjustFuncBodyPos(e, outerSQL, body, lit)
}

// adjustFuncBodyPos maps a 1-based character Position inside p.Src into the outer CREATE FUNCTION
// query string x.SQL, matching PostgreSQL's syntax error cursor placement in fmgr_sql_validator.
func adjustFuncBodyPos(e *pgerr.Error, outerSQL, body string, asLoc nodes.Loc) {
	if e.Position <= 0 || asLoc.Start < 0 || asLoc.End > len(outerSQL) || asLoc.Start >= asLoc.End {
		return
	}
	start, quoted := asLiteralBodyStart(outerSQL, asLoc)
	if start < 0 {
		return
	}
	prefixRunes := utf8.RuneCountInString(outerSQL[:start])
	if !quoted {
		e.Position = prefixRunes + e.Position
		return
	}
	// Walk single-quoted literal accounting for '' escapes so position lands on the exact rune.
	target := e.Position - 1 // 0-based rune offset in body
	bodyRunes := 0
	outerRunes := 0
	for i := start; i < asLoc.End && bodyRunes < target; {
		if outerSQL[i] == '\'' && i+1 < asLoc.End && outerSQL[i+1] == '\'' {
			i += 2
			outerRunes += 2
			bodyRunes++
			continue
		}
		_, sz := utf8.DecodeRuneInString(outerSQL[i:])
		i += sz
		outerRunes++
		bodyRunes++
	}
	e.Position = prefixRunes + outerRunes + 1
}

// asLiteralBodyStart returns the byte offset in outerSQL where the AS string literal's body starts,
// and whether it is a single-quoted literal (where ” decodes to '). Returns -1 if not found.
func asLiteralBodyStart(outerSQL string, asLoc nodes.Loc) (int, bool) {
	s := outerSQL[asLoc.Start:asLoc.End]
	i := 0
	// Skip leading "AS" keyword.
	if len(s) >= 2 && strings.EqualFold(s[:2], "as") {
		i = 2
	}
	// Skip whitespace and comments.
	for i < len(s) {
		switch s[i] {
		case ' ', '\t', '\n', '\r', '\f', '\v':
			i++
		case '-':
			if i+1 < len(s) && s[i+1] == '-' {
				nl := strings.IndexByte(s[i:], '\n')
				if nl < 0 {
					return -1, false
				}
				i += nl + 1
				continue
			}
			return -1, false
		case '/':
			if i+1 < len(s) && s[i+1] == '*' {
				end := strings.Index(s[i+2:], "*/")
				if end < 0 {
					return -1, false
				}
				i += end + 4
				continue
			}
			return -1, false
		case '\'':
			return asLoc.Start + i + 1, true
		case 'e', 'E':
			if i+1 < len(s) && s[i+1] == '\'' {
				return asLoc.Start + i + 2, true
			}
			return -1, false
		case '$':
			j := strings.IndexByte(s[i+1:], '$')
			if j < 0 {
				return -1, false
			}
			return asLoc.Start + i + j + 2, false
		default:
			return -1, false
		}
	}
	return -1, false
}

func isPolymorphicOID(oid uint32) bool {
	switch oid {
	case pgoid.ANYOID, pgoid.ANYELEMENTOID, pgoid.ANYARRAYOID, pgoid.ANYNONARRAYOID, pgoid.ANYENUMOID,
		pgoid.ANYRANGEOID, pgoid.ANYMULTIRANGEOID, pgoid.ANYCOMPATIBLEOID, pgoid.ANYCOMPATIBLEARRAYOID,
		pgoid.ANYCOMPATIBLENONARRAYOID, pgoid.ANYCOMPATIBLERANGEOID, pgoid.ANYCOMPATIBLEMULTIRANGEOID:
		return true
	}
	return false
}

// functionName is QualifiedNameGetCreationNamespace (namespace.c:3510): the schema that creates the
// function and its name.
func functionName(ctx context.Context, x *Ctx, names *nodes.List) (nsp uint32, name string, err error) {
	parts := dropNames(names)
	switch len(parts) {
	case 1:
		if x.Path.Creation == 0 {
			return 0, "", pgerr.New(pgerr.InvalidSchemaName, "no schema has been selected to create in")
		}
		return x.Path.Creation, parts[0], nil
	case 2:
		nsp, err = x.Tx.LookupExplicitNamespace(ctx, x.Path, parts[0])
		return nsp, parts[1], err
	case 3:
		if parts[0] != x.Analyzer().Database {
			return 0, "", pgerr.New(pgerr.FeatureNotSupported, `cross-database references are not implemented: %s`, nameListToString(parts))
		}
		nsp, err = x.Tx.LookupExplicitNamespace(ctx, x.Path, parts[1])
		return nsp, parts[2], err
	}
	return 0, "", pgerr.New(pgerr.SyntaxError, "improper qualified name (too many dotted names): %s", nameListToString(parts))
}

// checkSignature is check_valid_polymorphic_signature (parse_coerce.c:2878) and
// check_valid_internal_signature (parse_coerce.c:2955) on the result type, as ProcedureCreate calls
// them (pg_proc.c:213-232): a polymorphic result needs an argument of its family to be deduced from,
// and internal needs an internal argument.
func checkSignature(ctx context.Context, x *Ctx, ret uint32, args []uint32) error {
	var family []uint32
	var detail string
	switch ret {
	case pgoid.ANYRANGEOID, pgoid.ANYMULTIRANGEOID:
		family = []uint32{pgoid.ANYRANGEOID, pgoid.ANYMULTIRANGEOID}
		detail = "anyrange or anymultirange"
	case pgoid.ANYCOMPATIBLERANGEOID, pgoid.ANYCOMPATIBLEMULTIRANGEOID:
		family = []uint32{pgoid.ANYCOMPATIBLERANGEOID, pgoid.ANYCOMPATIBLEMULTIRANGEOID}
		detail = "anycompatiblerange or anycompatiblemultirange"
	case pgoid.ANYELEMENTOID, pgoid.ANYARRAYOID, pgoid.ANYNONARRAYOID, pgoid.ANYENUMOID:
		family = []uint32{pgoid.ANYELEMENTOID, pgoid.ANYARRAYOID, pgoid.ANYNONARRAYOID, pgoid.ANYENUMOID, pgoid.ANYRANGEOID, pgoid.ANYMULTIRANGEOID}
		detail = "anyelement, anyarray, anynonarray, anyenum, anyrange, or anymultirange"
	case pgoid.ANYCOMPATIBLEOID, pgoid.ANYCOMPATIBLEARRAYOID, pgoid.ANYCOMPATIBLENONARRAYOID:
		family = []uint32{pgoid.ANYCOMPATIBLEOID, pgoid.ANYCOMPATIBLEARRAYOID, pgoid.ANYCOMPATIBLENONARRAYOID, pgoid.ANYCOMPATIBLERANGEOID, pgoid.ANYCOMPATIBLEMULTIRANGEOID}
		detail = "anycompatible, anycompatiblearray, anycompatiblenonarray, anycompatiblerange, or anycompatiblemultirange"
	case pgoid.INTERNALOID:
		if slices.Contains(args, ret) {
			return nil
		}
		pe := pgerr.New(pgerr.InvalidFunctionDefinition, `unsafe use of pseudo-type "internal"`)
		pe.Detail = "A result of type internal requires at least one input of type internal."
		return pe
	default:
		return nil
	}
	if slices.ContainsFunc(args, func(a uint32) bool { return slices.Contains(family, a) }) {
		return nil
	}
	t, err := x.Tx.Type(ctx, ret)
	if err != nil || t == nil {
		return err
	}
	pe := pgerr.New(pgerr.InvalidFunctionDefinition, "cannot determine result data type")
	pe.Detail = "A result of type " + t.Name + " requires at least one input of type " + detail + "."
	return pe
}
