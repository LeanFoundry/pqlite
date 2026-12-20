package analyze

import (
	"slices"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// funcMaxArgs is FUNC_MAX_ARGS.
const funcMaxArgs = 100

// funcDetail is FuncDetailCode: what a function call name resolved to.
type funcDetail int

const (
	funcNotFound funcDetail = iota
	funcMultiple
	funcNormal
	funcAggregate
	funcProcedure
	funcWindow
	funcCoercion // a type name used as a function: int4(x)
)

// funcCandidates is FuncnameGetCandidates (namespace.c:1192) for a call with nargs arguments, the
// last len(argnames) of them named: the functions of the name that accept that many, counting the
// variadic parameter expanded when expandVariadic and the parameters that have defaults. For a call
// with names the candidate's arguments are in the call's order, as argnumbers says. A function that
// an earlier schema of the path hides is left out, and two that cannot be told apart become one,
// with oid 0. A schema that does not exist is 3F000 at loc.
func (p *pstate) funcCandidates(n opName, nargs int, argnames []string, expandVariadic bool, loc int) ([]*candidate, error) {
	procs, err := p.Cat.FuncCandidates(p.ctx, p.Path, n.schema, n.name)
	if err != nil {
		return nil, p.atLoc(err, loc)
	}
	var out []*candidate
	for _, f := range procs {
		pathpos := 0
		if n.schema == "" {
			pathpos = slices.Index(p.Path.Schemas, f.Namespace)
		}
		pronargs := int(f.NArgs)
		var argnumbers []int
		variadic := false
		useDefaults := pronargs > nargs
		if argnames != nil {
			// Named or mixed notation matches a variadic function only if it is not expanded.
			if f.Variadic != 0 && expandVariadic {
				continue
			}
			if useDefaults && nargs+int(f.NArgDefaults) < pronargs {
				continue
			}
			if pronargs != nargs && !useDefaults {
				continue
			}
			var ok bool
			if argnumbers, ok = matchNamedCall(f, nargs, argnames, pronargs); !ok {
				continue
			}
		} else {
			variadic = pronargs <= nargs && expandVariadic && f.Variadic != 0
			if useDefaults && nargs+int(f.NArgDefaults) < pronargs {
				continue
			}
			if pronargs != nargs && !variadic && !useDefaults {
				continue
			}
		}
		c := &candidate{oid: f.OID, args: make([]uint32, max(pronargs, nargs)), pathpos: pathpos, argnumbers: argnumbers}
		if argnumbers != nil {
			for j := range pronargs {
				c.args[j] = f.ArgTypes[argnumbers[j]]
			}
		} else {
			copy(c.args, f.ArgTypes[:pronargs])
		}
		if variadic {
			c.nvargs = len(c.args) - pronargs + 1
			for j := pronargs - 1; j < len(c.args); j++ {
				c.args[j] = f.Variadic
			}
		}
		if useDefaults {
			c.ndargs = pronargs - nargs
		}
		out = mergeCandidate(out, c)
	}
	return out, nil
}

// matchNamedCall is MatchNamedCall (namespace.c:1585): whether the function could match a call
// with nargs arguments, the last len(argnames) of them named, which is so if every name is a
// parameter after the last positional argument and every parameter not given has a default. It
// returns the mapping from the call's arguments, the defaulted ones last, to the function's
// parameters. The parameters are the IN ones: pronargs of them.
func matchNamedCall(f *catalog.Proc, nargs int, argnames []string, pronargs int) ([]int, bool) {
	numposargs := nargs - len(argnames)
	if f.ArgNames == nil {
		return nil, false
	}
	argnumbers := make([]int, pronargs)
	arggiven := make([]bool, max(len(f.ArgNames), pronargs))
	ap := 0
	for ; ap < numposargs; ap++ {
		argnumbers[ap] = ap
		arggiven[ap] = true
	}
	for _, argname := range argnames {
		pp, found := 0, false
		for i, name := range f.ArgNames {
			// Consider only the input parameters.
			if f.ArgModes != nil && f.ArgModes[i] != 'i' && f.ArgModes[i] != 'b' && f.ArgModes[i] != 'v' {
				continue
			}
			if name == argname {
				// A name that matches a positional argument fails.
				if arggiven[pp] {
					return nil, false
				}
				arggiven[pp] = true
				argnumbers[ap] = pp
				found = true
				break
			}
			pp++
		}
		if !found {
			return nil, false
		}
		ap++
	}
	if nargs < pronargs {
		firstWithDefault := pronargs - int(f.NArgDefaults)
		for pp := numposargs; pp < pronargs; pp++ {
			if arggiven[pp] {
				continue
			}
			// An argument not given and with no default fails.
			if pp < firstWithDefault {
				return nil, false
			}
			argnumbers[ap] = pp
			ap++
		}
	}
	return argnumbers, true
}

// mergeCandidate adds c to the candidates. Of two with the same arguments, the one in the earlier
// schema of the path wins, then the one that is not variadic; if neither does, the earlier stays
// with oid 0 to say that the call is ambiguous.
func mergeCandidate(out []*candidate, c *candidate) []*candidate {
	cmp := len(c.args) - c.ndargs
	prev := slices.IndexFunc(out, func(e *candidate) bool {
		return cmp == len(e.args)-e.ndargs && slices.Equal(c.args[:cmp], e.args[:cmp])
	})
	if prev < 0 {
		return append(out, c)
	}
	e := out[prev]
	preference := 0
	switch {
	case c.pathpos != e.pathpos:
		preference = c.pathpos - e.pathpos
	case c.nvargs > 0 && e.nvargs == 0:
		preference = 1
	case c.nvargs == 0 && e.nvargs > 0:
		preference = -1
	}
	switch {
	case preference > 0:
		return out
	case preference == 0:
		e.oid = 0
		return out
	}
	return append(slices.Delete(out, prev, prev+1), c)
}

// funcNameAsType is FuncNameAsType: the type that a function name names, or 0 when there is none,
// it is a shell or it is a composite type. A type in the temporary schema is not considered.
func (p *pstate) funcNameAsType(n opName) (uint32, error) {
	path := *p.Path
	path.Schemas = slices.DeleteFunc(slices.Clone(path.Schemas), func(s uint32) bool { return s == path.Temp })
	id, err := p.Cat.TypeID(p.ctx, &path, n.schema, n.name)
	if err != nil || id == 0 {
		return 0, err
	}
	t, err := p.typeRow(id)
	if err != nil || !t.IsDefined || t.Relid != 0 {
		return 0, err
	}
	return id, nil
}

// funcCall is what funcGetDetail found.
type funcCall struct {
	detail funcDetail
	cand   *candidate    // for the detail that is a function
	proc   *catalog.Proc // for the detail that is a function
	target uint32        // for funcCoercion, the type
}

// funcGetDetail is func_get_detail (parse_func.c:1450): the function that a call resolves to, or
// why it does not. fargs are the transformed arguments and argtypes their types; the last
// len(argnames) are named.
func (p *pstate) funcGetDetail(n opName, fargs []Expr, argnames []string, argtypes []uint32, expandVariadic bool, loc int) (funcCall, error) {
	nargs := len(argtypes)
	cands, err := p.funcCandidates(n, nargs, argnames, expandVariadic, loc)
	if err != nil {
		return funcCall{}, err
	}

	// An exact match on the argument types comes first.
	var best *candidate
	for _, c := range cands {
		if nargs == 0 || slices.Equal(argtypes, c.args[:nargs]) {
			best = c
			break
		}
	}

	if best == nil {
		// A type name with one argument is a cast, if it would be one.
		if nargs == 1 && argnames == nil {
			target, err := p.funcNameAsType(n)
			if err != nil {
				return funcCall{}, err
			}
			if target != 0 {
				iscoercion, err := p.funcIsCoercion(fargs[0], argtypes[0], target)
				if err != nil {
					return funcCall{}, err
				}
				if iscoercion {
					return funcCall{detail: funcCoercion, target: target}, nil
				}
			}
		}
		if len(cands) > 0 {
			matched, err := p.funcMatchArgtypes(argtypes, cands)
			if err != nil {
				return funcCall{}, err
			}
			switch {
			case len(matched) == 1:
				best = matched[0]
			case len(matched) > 1:
				if best, err = p.funcSelectCandidate(argtypes, matched); err != nil {
					return funcCall{}, err
				}
				if best == nil {
					return funcCall{detail: funcMultiple}, nil
				}
			}
		}
	}
	if best == nil {
		return funcCall{}, nil
	}
	if best.oid == 0 {
		return funcCall{detail: funcMultiple}, nil
	}
	// VARIADIC with named arguments only if the last argument matched the variadic parameter.
	if argnames != nil && !expandVariadic && nargs > 0 && best.argnumbers[nargs-1] != nargs-1 {
		return funcCall{}, nil
	}
	proc, err := p.Cat.Proc(p.ctx, best.oid)
	if err != nil {
		return funcCall{}, err
	}
	if proc == nil {
		return funcCall{}, pgerr.New(pgerr.InternalError, "cache lookup failed for function %d", best.oid)
	}
	res := funcCall{cand: best, proc: proc}
	switch proc.Kind {
	case 'f':
		res.detail = funcNormal
	case 'a':
		res.detail = funcAggregate
	case 'p':
		res.detail = funcProcedure
	case 'w':
		res.detail = funcWindow
	default:
		return funcCall{}, pgerr.New(pgerr.InternalError, "unrecognized prokind: %c", proc.Kind)
	}
	return res, nil
}

// funcIsCoercion says whether type(arg), where the function name is a type name, is the explicit
// cast of the argument to it: that is so for an unknown literal and for a cast that needs no
// function, or one through the type's I/O functions unless it would be a record's text.
func (p *pstate) funcIsCoercion(arg Expr, source, target uint32) (bool, error) {
	if _, ok := arg.(*Const); ok && source == pgoid.UNKNOWNOID {
		return true, nil
	}
	path, _, err := p.findCoercionPathway(target, source, coerceExplicit)
	if err != nil {
		return false, err
	}
	switch path {
	case pathRelabel:
		return true, nil
	case pathViaIO:
		rowType := source == pgoid.RECORDOID
		if !rowType {
			if rowType, err = p.isComplex(source); err != nil {
				return false, err
			}
		}
		if !rowType {
			return true, nil
		}
		cat, _, err := p.typeCategory(target)
		return cat != 'S', err
	}
	return false, nil
}

// transformFuncCall is transformFuncCall of parse_expr.c with ParseFuncOrColumn (parse_func.c:56)
// for the function syntax. Ordered-set aggregates, window functions, the variadic parameter that
// needs an array, set-returning functions and a function call that may be a column projection give
// 0A000. The default arguments and the named ones are put in the argument list here, in the order of
// the parameters, where PostgreSQL leaves them to the planner (expand_function_arguments,
// clauses.c:4254).
func (p *pstate) transformFuncCall(fn *nodes.FuncCall) (Expr, error) {
	loc := fn.Loc.Start
	last := p.lastSRF
	n, err := p.qualifiedName(fn.Funcname, loc, "a function")
	if err != nil {
		return nil, err
	}
	var fargs []Expr
	var named []*nodes.NamedArgExpr // aligned with fargs, nil for a positional argument
	if fn.Args != nil {
		for _, a := range fn.Args.Items {
			na, _ := a.(*nodes.NamedArgExpr)
			if na != nil {
				a = na.Arg
			}
			e, err := p.transformExpr(a)
			if err != nil {
				return nil, err
			}
			fargs = append(fargs, e)
			named = append(named, na)
		}
	}
	// The expressions of WITHIN GROUP are arguments for the lookup and the coercion.
	if fn.AggWithinGroup {
		for _, item := range fn.AggOrder.Items {
			e, err := p.transformExpr(item.(*nodes.SortBy).Node)
			if err != nil {
				return nil, err
			}
			fargs = append(fargs, e)
			named = append(named, nil)
		}
	}
	// The names, with the checks that ParseFuncOrColumn makes (parse_func.c:178) once every argument is
	// transformed.
	var argnames []string
	for i, na := range named {
		if na == nil {
			if argnames != nil {
				return nil, p.errAt(pgerr.SyntaxError, ExprLocation(fargs[i]), "positional argument cannot follow named argument")
			}
			continue
		}
		if slices.Contains(argnames, na.Name) {
			return nil, p.errAt(pgerr.SyntaxError, na.Loc.Start, "argument name \"%s\" used more than once", na.Name)
		}
		argnames = append(argnames, na.Name)
	}
	filter, err := p.transformWhereClause(fn.AggFilter, ExprKindFilter, "FILTER")
	if err != nil {
		return nil, err
	}
	if len(fargs) > funcMaxArgs {
		return nil, p.errAt(pgerr.TooManyArguments, loc, "cannot pass more than %d arguments to a function", funcMaxArgs)
	}
	argtypes := make([]uint32, len(fargs))
	for i, a := range fargs {
		argtypes[i] = ExprType(a)
	}
	signature := func() (string, error) { return p.funcSignature(p.ctx, n.String(), argnames, argtypes) }

	// A single argument of composite type may be a column projection.
	couldBeProjection := false
	if len(fargs) == 1 && argnames == nil && fn.AggOrder == nil && fn.AggFilter == nil && !fn.AggStar && !fn.AggDistinct &&
		fn.Over == nil && !fn.FuncVariadic && n.schema == "" {
		couldBeProjection = argtypes[0] == pgoid.RECORDOID
		if !couldBeProjection {
			if couldBeProjection, err = p.isComplex(argtypes[0]); err != nil {
				return nil, err
			}
		}
	}

	found, err := p.funcGetDetail(n, fargs, argnames, argtypes, !fn.FuncVariadic, loc)
	if err != nil {
		return nil, err
	}

	if found.detail == funcProcedure {
		sig, err := signature()
		if err != nil {
			return nil, err
		}
		e := p.errAt(pgerr.WrongObjectType, loc, "%s is a procedure", sig)
		e.Hint = "To call a procedure, use CALL."
		return nil, e
	}
	if found.detail == funcNormal || found.detail == funcCoercion {
		// Complain about anything that says it must be an aggregate or a window function.
		var specified string
		switch {
		case fn.AggStar:
			return nil, p.errAt(pgerr.WrongObjectType, loc, "%s(*) specified, but %s is not an aggregate function", n, n)
		case fn.AggDistinct:
			specified = "DISTINCT"
		case fn.AggWithinGroup:
			specified = "WITHIN GROUP"
		case fn.AggOrder != nil:
			specified = "ORDER BY"
		case fn.AggFilter != nil:
			specified = "FILTER"
		case fn.Over != nil:
			return nil, p.errAt(pgerr.WrongObjectType, loc, "OVER specified, but %s is not a window function nor an aggregate function", n)
		}
		if specified != "" {
			return nil, p.errAt(pgerr.WrongObjectType, loc, "%s specified, but %s is not an aggregate function", specified, n)
		}
	}

	var aggKind byte
	switch found.detail {
	case funcAggregate:
		agg, err := p.Cat.Aggregate(p.ctx, found.proc.OID)
		if err != nil {
			return nil, err
		}
		aggKind = agg.Kind
		if aggKind != 'n' {
			if !fn.AggWithinGroup {
				return nil, p.errAt(pgerr.WrongObjectType, loc, "WITHIN GROUP is required for ordered-set aggregate %s", n)
			}
			if fn.Over != nil {
				return nil, p.errAt(pgerr.FeatureNotSupported, loc, "OVER is not supported for ordered-set aggregate %s", n)
			}
			return nil, p.unsupported(loc, "ordered-set aggregates")
		}
		if fn.AggWithinGroup {
			return nil, p.errAt(pgerr.WrongObjectType, loc, "%s is not an ordered-set aggregate, so it cannot have WITHIN GROUP", n)
		}
	case funcWindow:
		// True window functions must be called with a window definition, and per spec have no WITHIN GROUP.
		if fn.Over == nil {
			return nil, p.errAt(pgerr.WrongObjectType, loc, "window function %s requires an OVER clause", n)
		}
		if fn.AggWithinGroup {
			return nil, p.errAt(pgerr.WrongObjectType, loc, "window function %s cannot have WITHIN GROUP", n)
		}
	case funcCoercion:
		return p.coerceType(fargs[0], argtypes[0], found.target, -1, coerceExplicit, CoerceExplicitCall, loc)
	case funcMultiple:
		sig, err := signature()
		if err != nil {
			return nil, err
		}
		e := p.errAt(pgerr.AmbiguousFunction, loc, "function %s is not unique", sig)
		e.Hint = "Could not choose a best candidate function. You might need to add explicit type casts."
		return nil, e
	case funcNotFound:
		if couldBeProjection {
			return nil, p.unsupported(loc, "column projection syntax")
		}
		sig, err := signature()
		if err != nil {
			return nil, err
		}
		e := p.errAt(pgerr.UndefinedFunction, loc, "function %s does not exist", sig)
		e.Hint = "No function matches the given name and argument types. You might need to add explicit type casts."
		if fn.AggOrder != nil && len(fn.AggOrder.Items) > 1 && !fn.AggWithinGroup {
			e.Hint = "No aggregate function matches the given name and argument types. Perhaps you misplaced ORDER BY; ORDER BY must appear after all regular arguments of the aggregate."
		}
		return nil, e
	}

	c, proc := found.cand, found.proc
	// The defaults the call uses are the parameters after the given arguments, and their types count
	// for the check of polymorphic types.
	var defaults []Expr
	actual := argtypes
	if c.ndargs > 0 {
		if defaults, err = p.callDefaults(proc, c, len(fargs)); err != nil {
			return nil, err
		}
		actual = slices.Clone(argtypes)
		for _, d := range defaults {
			actual = append(actual, ExprType(d))
		}
	}
	// Polymorphic argument and result types: declared now holds the types to coerce to.
	declared := slices.Clone(c.args)
	rettype, err := p.enforceGenericTypeConsistency(actual, declared, proc.RetType)
	if err != nil {
		return nil, err
	}
	if err := p.rejectInternal(declared, rettype, loc); err != nil {
		return nil, err
	}
	if rettype == pgoid.TRIGGEROID || rettype == pgoid.EVENT_TRIGGEROID {
		pe := pgerr.New(pgerr.FeatureNotSupported, "trigger functions can only be called as triggers")
		if proc.Lang != pgoid.INTERNALlanguageId && proc.Lang != pgoid.ClanguageId && proc.Lang != pgoid.SQLlanguageId {
			pe.Where = `compilation of PL/pgSQL function "` + proc.Name + `" near line 1`
		}
		return nil, pe
	}
	if err := p.makeFnArguments(fargs, argtypes, declared); err != nil {
		return nil, err
	}

	// An argument list that was not marked VARIADIC, for a variadic function, is the elements of
	// an array that "any" does not need built.
	variadic := fn.FuncVariadic && proc.Variadic != 0
	if c.nvargs > 0 && proc.Variadic != pgoid.ANYOID {
		return nil, p.unsupported(loc, "a variadic function call that needs an ARRAY")
	}
	if len(argtypes) > 0 && variadic && proc.Variadic == pgoid.ANYOID {
		base, err := p.getBaseType(argtypes[len(argtypes)-1])
		if err != nil {
			return nil, err
		}
		if elem, err := p.elementType(base); err != nil {
			return nil, err
		} else if elem == 0 {
			return nil, p.errAt(pgerr.DatatypeMismatch, ExprLocation(fargs[len(fargs)-1]), "VARIADIC argument must be an array")
		}
	}
	if proc.RetSet {
		if plural := storedExprName(p.kind); plural != "" {
			return nil, p.errAt(pgerr.FeatureNotSupported, loc, "set-returning functions are not allowed in %s", plural)
		}
		if err := p.checkSRFCallPlacement(last, loc); err != nil {
			return nil, err
		}
		// The ones that pqlite runs are the array ones, generate_series, string_to_table, those on a jsonb, and the user ones in FROM.
		switch proc.OID {
		case pgoid.F_UNNEST_ANYARRAY, pgoid.F_GENERATE_SUBSCRIPTS_ANYARRAY_INT4, pgoid.F_GENERATE_SUBSCRIPTS_ANYARRAY_INT4_BOOL,
			pgoid.F_JSONB_ARRAY_ELEMENTS, pgoid.F_JSONB_ARRAY_ELEMENTS_TEXT, pgoid.F_JSONB_OBJECT_KEYS, pgoid.F_JSONB_EACH, pgoid.F_JSONB_EACH_TEXT,
			pgoid.F_JSONB_PATH_QUERY, pgoid.F_JSONB_PATH_QUERY_TZ, pgoid.F_GENERATE_SERIES_INT4_INT4, pgoid.F_GENERATE_SERIES_INT4_INT4_INT4, pgoid.F_GENERATE_SERIES_INT8_INT8,
			pgoid.F_GENERATE_SERIES_INT8_INT8_INT8, pgoid.F_GENERATE_SERIES_NUMERIC_NUMERIC, pgoid.F_GENERATE_SERIES_NUMERIC_NUMERIC_NUMERIC,
			pgoid.F_GENERATE_SERIES_TIMESTAMP_TIMESTAMP_INTERVAL, pgoid.F_GENERATE_SERIES_TIMESTAMPTZ_TIMESTAMPTZ_INTERVAL,
			pgoid.F_GENERATE_SERIES_TIMESTAMPTZ_TIMESTAMPTZ_INTERVAL_TEXT, pgoid.F_STRING_TO_TABLE_TEXT_TEXT, pgoid.F_STRING_TO_TABLE_TEXT_TEXT_TEXT:
		default:
			if proc.OID < firstUserOID || p.kind != ExprKindFromFunction {
				return nil, p.unsupported(loc, "set-returning function %s", proc.Name)
			}
		}
	}
	if fn.Over != nil && (found.detail == funcAggregate || found.detail == funcWindow) {
		return p.windowFuncCall(fn, n, proc.OID, rettype, found.detail == funcAggregate, arrangeArgs(fargs, defaults, c.argnumbers), filter, last, loc)
	}
	if found.detail == funcAggregate {
		if argnames != nil {
			return nil, p.errAt(pgerr.FeatureNotSupported, loc, "aggregates cannot use named arguments")
		}
		return p.aggregateCall(fn, n, proc.OID, rettype, aggKind, fargs, variadic, filter, loc)
	}
	call := &FuncExpr{FuncID: proc.OID, ResultType: rettype, Variadic: variadic, Format: CoercionForm(fn.FuncFormat),
		Args: arrangeArgs(fargs, defaults, c.argnumbers), Vol: proc.Volatile, Loc: loc, RetSet: proc.RetSet}
	if proc.RetSet {
		p.lastSRF = call
	}
	if c.argnumbers == nil {
		call.Defaulted = len(defaults)
	} else {
		call.ArgNums = slices.Clone(c.argnumbers[:len(fargs)])
		call.Positional = slices.IndexFunc(named, func(na *nodes.NamedArgExpr) bool { return na != nil })
		if call.Positional < 0 {
			call.Positional = len(fargs)
		}
	}
	return call, nil
}

// callDefaults returns the default expressions that a call with nargs given arguments uses, in the
// order of the parameters they stand for after the given ones: those parameters are the last
// ndargs, or in named notation the ones argnumbers lists after the given arguments. They are
// fetch_function_defaults (clauses.c:4373) cut as func_get_detail does (parse_func.c:1688).
func (p *pstate) callDefaults(proc *catalog.Proc, c *candidate, nargs int) ([]Expr, error) {
	all, err := UnmarshalExprs(proc.ArgDefaults)
	if err != nil {
		return nil, err
	}
	if c.ndargs > len(all) || len(all) != int(proc.NArgDefaults) {
		return nil, pgerr.New(pgerr.InternalError, "not enough default arguments")
	}
	first := int(proc.NArgs) - len(all)
	out := make([]Expr, 0, c.ndargs)
	for i := nargs; i < len(c.args); i++ {
		pp := i
		if c.argnumbers != nil {
			pp = c.argnumbers[i]
		}
		d := all[pp-first]
		// The stored text has no location; a default stands where the call is, so an error that points at
		// the call is not at the start of the statement (ExprLocation takes the leftmost known).
		if c, ok := d.(*Const); ok {
			c.Loc = -1
		}
		out = append(out, d)
	}
	return out, nil
}

// arrangeArgs is reorder_function_arguments (clauses.c:4335) and add_function_defaults
// (clauses.c:4405): the given arguments and the defaults in the order of the function's parameters.
// argnumbers is nil for a call in positional notation.
func arrangeArgs(fargs, defaults []Expr, argnumbers []int) []Expr {
	if argnumbers == nil {
		return append(fargs, defaults...)
	}
	out := make([]Expr, len(argnumbers))
	for i, a := range fargs {
		out[argnumbers[i]] = a
	}
	for j, d := range defaults {
		out[argnumbers[len(fargs)+j]] = d
	}
	return out
}

// firstUserOID is FirstNormalObjectId (transam.h:197): the functions below it are built in.
const firstUserOID = 16384

// checkSRFCallPlacement is check_srf_call_placement (parse_func.c:2564): a set-returning function stands in the
// target list, GROUP BY, ORDER BY and DISTINCT ON, which set hasTargetSRFs, and as a function in FROM; last is
// lastSRF from before the arguments of the call. A VALUES list is refused for the part that PostgreSQL allows
// and pqlite does not run; the kinds that a stored expression has are refused before the call.
func (p *pstate) checkSRFCallPlacement(last Expr, loc int) error {
	switch p.kind {
	case ExprKindJoinOn:
		return p.errAt(pgerr.FeatureNotSupported, loc, "set-returning functions are not allowed in JOIN conditions")
	case ExprKindFromFunction:
		if p.lastSRF != last {
			return p.errAt(pgerr.FeatureNotSupported, ExprLocation(p.lastSRF), "set-returning functions must appear at top level of FROM")
		}
	case ExprKindFromSubselect, ExprKindWhere, ExprKindHaving, ExprKindFilter, ExprKindUpdateSource, ExprKindLimit,
		ExprKindOffset, ExprKindReturning, ExprKindMergeReturning, ExprKindValues:
		return p.errAt(pgerr.FeatureNotSupported, loc, "set-returning functions are not allowed in %s", exprKindName(p.kind))
	case ExprKindWindowFrameRange, ExprKindWindowFrameRows, ExprKindWindowFrameGroups:
		return p.errAt(pgerr.FeatureNotSupported, loc, "set-returning functions are not allowed in window definitions")
	case ExprKindSelectTarget, ExprKindGroupBy, ExprKindOrderBy, ExprKindDistinctOn, ExprKindWindowPartition, ExprKindWindowOrder:
		p.hasTargetSRFs = true
	case ExprKindValuesSingle:
		return p.unsupported(loc, "a set-returning function in VALUES")
	}
	return nil
}

// srfNotAllowed is the error of transformCaseExpr (parse_expr.c:1766) and transformCoalesceExpr (:2259) for a
// set-returning function among the subexpressions, which is the one that lastSRF is.
func (p *pstate) srfNotAllowed(construct string) *pgerr.Error {
	e := p.errAt(pgerr.FeatureNotSupported, ExprLocation(p.lastSRF), "set-returning functions are not allowed in %s", construct)
	e.Hint = "You might be able to move the set-returning function into a LATERAL FROM item."
	return e
}
