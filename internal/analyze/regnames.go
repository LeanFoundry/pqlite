package analyze

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// RegIn is the input function of a reg* type for a text that is a name and not a number or "-": regclassin,
// regtypein, regprocin, regprocedurein, regnamespacein and regrolein (regproc.c) on the state of the
// statement. The errors that PostgreSQL gives to its ErrorSaveContext are soft: ok is false and the error
// is nil if soft is set, and they are the error if it is not. Any other error is returned either way. The
// errors carry no position: the caller puts the constant's, as the position callback of stringTypeDatum does.
func (a *Analyzer) RegIn(ctx context.Context, typ uint32, text string, soft bool) (oid uint32, ok bool, err error) {
	oid, bad, err := a.state(ctx, "", nil, ExprKindSelectTarget).regIn(typ, text)
	switch {
	case err != nil:
		return 0, false, err
	case bad == nil:
		return oid, true, nil
	case soft:
		return 0, false, nil
	}
	return 0, false, bad
}

// TypeNameType is typenameTypeIdAndMod (parse_type.c:310) of a type name of the statement text src, as PREPARE
// resolves the types of its parameters: the OID and typmod, or the error with the position in src.
func (a *Analyzer) TypeNameType(ctx context.Context, src string, tn *nodes.TypeName) (oid uint32, typmod int32, err error) {
	return a.state(ctx, src, nil, ExprKindSelectTarget).typenameType(tn)
}

// regNameSupported says whether regIn resolves the names of the reg* type typ.
func regNameSupported(typ uint32) bool {
	switch typ {
	case pgoid.REGCLASSOID, pgoid.REGTYPEOID, pgoid.REGPROCOID, pgoid.REGPROCEDUREOID, pgoid.REGNAMESPACEOID, pgoid.REGROLEOID:
		return true
	}
	return false
}

// regIn resolves the name text for the reg* type typ. bad is the error that the input function reports softly.
func (p *pstate) regIn(typ uint32, text string) (oid uint32, bad *pgerr.Error, err error) {
	switch typ {
	case pgoid.REGCLASSOID:
		oid, err := p.regclassIn(text)
		var pe *pgerr.Error
		if errors.As(err, &pe) && (pe.Code == pgerr.InvalidName || pe.Code == pgerr.UndefinedTable) {
			return 0, pe, nil
		}
		return oid, nil, err
	case pgoid.REGTYPEOID:
		return p.parseTypeStr(text)
	case pgoid.REGPROCOID:
		return p.regprocIn(text)
	case pgoid.REGPROCEDUREOID:
		return p.regprocedureIn(text)
	case pgoid.REGNAMESPACEOID, pgoid.REGROLEOID:
		return p.regSingleIn(typ, text)
	}
	return 0, nil, pgerr.Unsupported("conversion of the name %q to type %d", text, typ)
}

// qualifiedNameList is stringToQualifiedNameList (regproc.c:1797).
func qualifiedNameList(text string) ([]string, *pgerr.Error) {
	names, ok := SplitIdentifierString(text, '.')
	if !ok || len(names) == 0 {
		return nil, pgerr.New(pgerr.InvalidName, "invalid name syntax")
	}
	return names, nil
}

// parseTypeStr is parseTypeString (parse_type.c:785) with an ErrorSaveContext: the type that the text names, or
// the soft error that ParseTypeString gives for it.
func (p *pstate) parseTypeStr(text string) (uint32, *pgerr.Error, error) {
	oid, _, ok, err := p.Analyzer.ParseTypeString(p.ctx, text, true)
	if ok || err != nil {
		return oid, nil, err
	}
	_, _, _, err = p.Analyzer.ParseTypeString(p.ctx, text, false)
	var pe *pgerr.Error
	if !errors.As(err, &pe) {
		return 0, nil, pgerr.New(pgerr.InternalError, "type name %q is invalid without an error", text)
	}
	return 0, pe, nil
}

// funcName is DeconstructQualifiedName (namespace.c:3250) of a list of names.
func (p *pstate) funcName(names []string) (opName, error) {
	switch len(names) {
	case 1:
		return opName{name: names[0]}, nil
	case 2:
		return opName{schema: names[0], name: names[1]}, nil
	case 3:
		if names[0] != p.Database {
			return opName{}, pgerr.New(pgerr.FeatureNotSupported, "cross-database references are not implemented: %s", strings.Join(names, "."))
		}
		return opName{schema: names[1], name: names[2]}, nil
	}
	return opName{}, pgerr.New(pgerr.SyntaxError, "improper qualified name (too many dotted names): %s", strings.Join(names, "."))
}

// noSchema says that err is the 3F000 of a function name that gives a schema that does not exist, which
// FuncnameGetCandidates (namespace.c:1226) takes for a name without functions.
func noSchema(err error) bool {
	var pe *pgerr.Error
	return errors.As(err, &pe) && pe.Code == pgerr.UndefinedSchema
}

// regprocIn is regprocin (regproc.c:99): FuncnameGetCandidates with any number of arguments must find one
// function. A schema that does not exist has no functions.
func (p *pstate) regprocIn(text string) (uint32, *pgerr.Error, error) {
	names, bad := qualifiedNameList(text)
	if bad != nil {
		return 0, bad, nil
	}
	n, err := p.funcName(names)
	if err != nil {
		return 0, nil, err
	}
	procs, err := p.Cat.FuncCandidates(p.ctx, p.Path, n.schema, n.name)
	if noSchema(err) {
		procs, err = nil, nil
	}
	if err != nil {
		return 0, nil, err
	}
	procs = catalog.DistinctProcs(procs)
	switch len(procs) {
	case 0:
		return 0, pgerr.New(pgerr.UndefinedFunction, `function "%s" does not exist`, text), nil
	case 1:
		return procs[0].OID, nil, nil
	}
	return 0, pgerr.New(pgerr.AmbiguousFunction, `more than one function named "%s"`, text), nil
}

// regprocedureIn is regprocedurein (regproc.c:296): the function of the name that has exactly the argument types.
func (p *pstate) regprocedureIn(text string) (uint32, *pgerr.Error, error) {
	n, argtypes, bad, err := p.nameAndArgTypes(text)
	if bad != nil || err != nil {
		return 0, bad, err
	}
	cands, err := p.funcCandidates(n, len(argtypes), nil, false, -1)
	if noSchema(err) {
		cands, err = nil, nil
	}
	if err != nil {
		return 0, nil, err
	}
	for _, c := range cands {
		// regprocedurein asks for no defaults to be filled in: the list is the function's whole one.
		if c.ndargs == 0 && slices.Equal(c.args[:len(argtypes)], argtypes) {
			return c.oid, nil, nil
		}
	}
	return 0, pgerr.New(pgerr.UndefinedFunction, `function "%s" does not exist`, text), nil
}

// nameAndArgTypes is parseNameAndArgTypes (regproc.c:1855) without NONE: the name before the first parenthesis
// that is not quoted, and the types in the parentheses.
func (p *pstate) nameAndArgTypes(text string) (n opName, argtypes []uint32, bad *pgerr.Error, err error) {
	soft := func(code, msg string) (opName, []uint32, *pgerr.Error, error) {
		return opName{}, nil, pgerr.New(code, "%s", msg), nil
	}
	inQuote := false
	i := 0
	for ; i < len(text); i++ {
		if text[i] == '"' {
			inQuote = !inQuote
		} else if text[i] == '(' && !inQuote {
			break
		}
	}
	if i == len(text) {
		return soft(pgerr.InvalidTextRepresentation, "expected a left parenthesis")
	}
	names, bad := qualifiedNameList(text[:i])
	if bad != nil {
		return opName{}, nil, bad, nil
	}
	if n, err = p.funcName(names); err != nil {
		return opName{}, nil, nil, err
	}
	rest := text[i+1:]
	// The trailing right parenthesis, which may be followed by spaces. The scan stops at the first character
	// if the rest is one, as in the C loop.
	end := len(rest)
	for end--; end > 0 && scannerIsSpace(rest[end]); end-- {
	}
	if end < 0 || rest[end] != ')' {
		return soft(pgerr.InvalidTextRepresentation, "expected a right parenthesis")
	}
	rest = rest[:end]
	hadComma := false
	for {
		rest = strings.TrimLeftFunc(rest, func(r rune) bool { return r < 0x80 && scannerIsSpace(byte(r)) })
		if rest == "" {
			if hadComma {
				return soft(pgerr.InvalidTextRepresentation, "expected a type name")
			}
			return n, argtypes, nil, nil
		}
		inQuote, depth := false, 0
		j := 0
		for ; j < len(rest); j++ {
			c := rest[j]
			if c == '"' {
				inQuote = !inQuote
			} else if c == ',' && !inQuote && depth == 0 {
				break
			} else if !inQuote {
				switch c {
				case '(', '[':
					depth++
				case ')', ']':
					depth--
				}
			}
		}
		if inQuote || depth != 0 {
			return soft(pgerr.InvalidTextRepresentation, "improper type name")
		}
		name := strings.TrimRightFunc(rest[:j], func(r rune) bool { return r < 0x80 && scannerIsSpace(byte(r)) })
		hadComma = j < len(rest)
		if hadComma {
			rest = rest[j+1:]
		} else {
			rest = ""
		}
		oid, bad, err := p.parseTypeStr(name)
		if bad != nil || err != nil {
			return opName{}, nil, bad, err
		}
		if len(argtypes) >= funcMaxArgs {
			return soft(pgerr.TooManyArguments, "too many arguments")
		}
		argtypes = append(argtypes, oid)
	}
}

// regSingleIn is regnamespacein (regproc.c:1646) and regrolein (regproc.c:1514): one name, looked up in
// pg_namespace or pg_authid.
func (p *pstate) regSingleIn(typ uint32, text string) (uint32, *pgerr.Error, error) {
	names, bad := qualifiedNameList(text)
	if bad != nil {
		return 0, bad, nil
	}
	if len(names) != 1 {
		return 0, pgerr.New(pgerr.InvalidName, "invalid name syntax"), nil
	}
	if typ == pgoid.REGROLEOID {
		oid, found, err := p.Cat.RoleOID(p.ctx, names[0])
		if err != nil || found {
			return oid, nil, err
		}
		return 0, pgerr.New(pgerr.UndefinedObject, `role "%s" does not exist`, names[0]), nil
	}
	ns, err := p.Cat.NamespaceByName(p.ctx, names[0])
	if err != nil {
		return 0, nil, err
	}
	if ns == nil {
		return 0, pgerr.New(pgerr.UndefinedSchema, `schema "%s" does not exist`, names[0]), nil
	}
	return ns.OID, nil, nil
}
