package rewrite

import (
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
)

// jsonConstructor is JsonConstructorExpr (ExecInitExprRec, execExpr.c:2385). An aggregate constructor is its
// aggregate, JSON() without unique keys and JSON_SERIALIZE are their first argument, and the others are helper -67
// with the type of each argument before its value. The coercion to the RETURNING type works on the value that the
// rest gave, which is what the CaseTestExpr in it stands for.
func (e *emitter) jsonConstructor(x *analyze.JsonConstructorExpr) (string, error) {
	var inner string
	var err error
	switch {
	case x.Func != nil:
		inner, err = e.expr(x.Func)
	case (x.Kind == analyze.JsonCtorParse && !x.Unique) || x.Kind == analyze.JsonCtorSerialize:
		inner, err = e.expr(x.Args[0])
	default:
		bit := func(b bool) string {
			if b {
				return "1"
			}
			return "0"
		}
		parts := []string{strconv.Itoa(int(x.Kind)), bit(x.AbsentOnNull), bit(x.Unique), bit(x.Returning.Format.Type == analyze.JsonFormatJSONB)}
		for _, a := range x.Args {
			t, s, err := e.jsonValue(a)
			if err != nil {
				return "", err
			}
			parts = append(parts, strconv.Itoa(int(t)), s)
		}
		inner = call(analyze.Volatility(x), pgfunc.HelperJsonCtor, parts...)
	}
	if err != nil {
		return "", err
	}
	if x.Coercion == nil {
		return inner, nil
	}
	e.cases = append(e.cases, &caseArg{text: inner, volatile: analyze.Volatility(x) == 'v'})
	defer func() { e.cases = e.cases[:len(e.cases)-1] }()
	return e.expr(x.Coercion)
}

// jsonIsPredicate is IS JSON (ExecEvalJsonIsPredicate): helper -68 with the item type, the unique keys flag, the type of
// the argument and the argument.
func (e *emitter) jsonIsPredicate(x *analyze.JsonIsPredicate) (string, error) {
	t, s, err := e.jsonValue(x.Expr)
	if err != nil {
		return "", err
	}
	unique := "0"
	if x.Unique {
		unique = "1"
	}
	return call(analyze.Volatility(x), pgfunc.HelperJsonIs, strconv.Itoa(int(x.ItemType)), unique, strconv.Itoa(int(t)), s), nil
}

// jsonExpr is JSON_EXISTS, JSON_QUERY and JSON_VALUE (ExecInitJsonExpr, execExpr.c:4780): helper -69 with the operation,
// wrapper mode, OMIT QUOTES, how the result is coerced, the RETURNING type and typmod, the column name, the document
// and path, the ON ERROR and ON EMPTY behaviors (type, flags, value) and the PASSING variables (name, type OID, value).
// A behavior whose value is a constant goes in as an argument and the helper answers with it. The expression of any
// other is evaluated only when it is needed, as PostgreSQL jumps to it: the helper gives NULL and a status, and
//
//	COALESCE(pgv(-69, ...), CASE pgv(-70) WHEN 1 THEN <ON ERROR value> WHEN 2 THEN <ON EMPTY value> END)
//
// reads it, with helper -71 around a value that json_populate_type has to coerce. The call is volatile then, so that
// SQLite neither caches it nor reads the status of another call.
func (e *emitter) jsonExpr(x *analyze.JsonExpr) (string, error) {
	if err := e.checkType(x.Returning.Type); err != nil {
		return "", err
	}
	doc, err := e.expr(x.Formatted)
	if err != nil {
		return "", err
	}
	path, err := e.expr(x.PathSpec)
	if err != nil {
		return "", err
	}
	column := "NULL"
	if x.ColumnName != "" {
		column = quoteString(x.ColumnName)
	}
	coercion := pgfunc.JsonCoerceNone
	if x.UseJSONCoercion {
		coercion = pgfunc.JsonCoerceJSON
	} else if x.UseIOCoercion {
		coercion = pgfunc.JsonCoerceIO
	}
	omit := "0"
	if x.OmitQuotes {
		omit = "1"
	}
	args := []string{strconv.Itoa(int(x.Op)), strconv.Itoa(int(x.Wrapper)), omit, strconv.Itoa(coercion),
		strconv.Itoa(int(x.Returning.Type)), strconv.Itoa(int(x.Returning.TypMod)), column, doc, path}
	lazy := false
	var branches []string // WHEN clauses over the status of the helper
	for i, b := range []*analyze.JsonBehavior{x.OnError, x.OnEmpty} {
		if b == nil {
			args = append(args, "-1", "0", "NULL")
			continue
		}
		flags, value := 0, "NULL"
		if b.Coerce {
			flags |= pgfunc.JsonBehCoerce
		}
		if b.Expr != nil {
			if _, ok := b.Expr.(*analyze.Const); ok {
				if value, err = e.expr(b.Expr); err != nil {
					return "", err
				}
			} else {
				flags |= pgfunc.JsonBehLazy
				lazy = true
				v, err := e.expr(b.Expr)
				if err != nil {
					return "", err
				}
				if b.Coerce {
					clause, catch := 1+i, "1"
					if x.OnError.Type == analyze.JsonBehError {
						catch = "0"
					}
					v = call('v', pgfunc.HelperJsonBehavior, strconv.Itoa(clause), strconv.Itoa(int(b.Type)), catch,
						strconv.Itoa(int(x.Returning.Type)), strconv.Itoa(int(x.Returning.TypMod)), omit, v)
				}
				branches = append(branches, "WHEN "+strconv.Itoa(1+i)+" THEN "+v)
			}
		}
		args = append(args, strconv.Itoa(int(b.Type)), strconv.Itoa(flags), value)
	}
	for i, v := range x.PassingValues {
		t, s, err := e.jsonValue(v)
		if err != nil {
			return "", err
		}
		args = append(args, quoteString(x.PassingNames[i]), strconv.Itoa(int(t)), s)
	}
	if len(args) > maxCallElems {
		return "", unsupported("a SQL/JSON function with more than " + strconv.Itoa((maxCallElems-15)/3) + " PASSING arguments")
	}
	if !lazy {
		return call(analyze.Volatility(x), pgfunc.HelperJsonExpr, args...), nil
	}
	return "COALESCE(" + call('v', pgfunc.HelperJsonExpr, args...) + ", CASE " + call('v', pgfunc.HelperJsonStatus) + " " +
		strings.Join(branches, " ") + " END)", nil
}
