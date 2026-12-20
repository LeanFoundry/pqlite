package rewrite

import (
	"context"
	"strconv"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
)

// domainRule is one test that a value must pass to become a value of a domain: NOT NULL, or a CHECK, in the order of
// load_domaintype_info (typcache.c:1060): NOT NULL first, then the CHECKs of the base domain before those of the domain over it,
// those of one domain by name.
type domainRule struct {
	name  string
	check analyze.Expr // nil for NOT NULL
}

// domainRules are the rules of the domain oid, none for a type that is not a domain or has no constraints.
func (e *emitter) domainRules(oid uint32) ([]domainRule, error) {
	var stack [][]domainRule
	notNull := false
	for {
		t, err := e.r.Cat.Type(e.ctx, oid)
		if err != nil {
			return nil, err
		}
		if t == nil || t.Typtype != 'd' {
			break
		}
		notNull = notNull || t.NotNull
		cons, err := e.r.Cat.DomainConstraints(e.ctx, oid)
		if err != nil {
			return nil, err
		}
		var rules []domainRule
		for _, c := range cons {
			if c.Type != 'c' {
				continue
			}
			n, err := analyze.UnmarshalNode(c.Bin)
			if err != nil {
				return nil, err
			}
			x, ok := n.(analyze.Expr)
			if !ok {
				return nil, pgerr.New(pgerr.InternalError, "the check %q of domain %d is not an expression", c.Name, oid)
			}
			rules = append(rules, domainRule{name: c.Name, check: x})
		}
		stack = append(stack, rules)
		oid = t.BaseType
	}
	var out []domainRule
	if notNull {
		out = append(out, domainRule{})
	}
	for i := len(stack) - 1; i >= 0; i-- {
		out = append(out, stack[i]...)
	}
	return out, nil
}

// domainCheck is the text that gives the value v, which is of the domain oid, or the error of domain_check_input (domains.c:166)
// for the first rule that it breaks; a domain with no rule gives v. When once is false, v is a value that may be written as many times as
// the rules need it, and is: the aggregate or window function in it is then computed by the query that it is in, which a sub-select of
// its own would not do, and the text has no sub-select, which a CHECK, a generated column and an index expression refuse. When once is
// true, v is a value that must be computed once (a volatile one), and is the sub-select that the rules read as dv.
func (e *emitter) domainCheck(oid uint32, v string, once bool) (string, error) {
	rules, err := e.domainRules(oid)
	if err != nil || len(rules) == 0 {
		return v, err
	}
	dom := strconv.Itoa(int(oid))
	dv := v
	if once {
		dv = "dv"
	}
	whens := ""
	for _, r := range rules {
		if r.check == nil {
			whens += " WHEN " + dv + " IS NULL THEN " + call('i', pgfunc.HelperDomainFail, "0", dom, "''", dv)
			continue
		}
		e.domainValues = append(e.domainValues, dv)
		c, err := e.expr(r.check)
		e.domainValues = e.domainValues[:len(e.domainValues)-1]
		if err != nil {
			return "", err
		}
		whens += " WHEN (" + c + ") IS FALSE THEN " + call('i', pgfunc.HelperDomainFail, "1", dom, quoteString(r.name), dv)
	}
	if once {
		return "(SELECT CASE" + whens + " ELSE dv END FROM (SELECT " + v + " AS dv))", nil
	}
	return "CASE" + whens + " ELSE " + v + " END", nil
}

// coerceToDomain is CoerceToDomain (ExecEvalConstraintNotNull and ExecEvalConstraintCheck, execExprInterp.c:4092). A value that has a
// volatile function or a sub-select is computed once; one with an aggregate or a window function as well cannot be.
func (e *emitter) coerceToDomain(x *analyze.CoerceToDomain) (string, error) {
	a, err := e.expr(x.Arg)
	if err != nil {
		return "", err
	}
	once := analyze.Volatility(x.Arg) == 'v'
	aggregated := false
	analyze.Walk(x.Arg, func(n analyze.Expr) bool {
		switch n.(type) {
		case *analyze.SubLink:
			once = true
		case *analyze.Aggref, *analyze.WindowFunc, *analyze.GroupingFunc:
			aggregated = true
		}
		return true
	})
	if once && aggregated {
		return "", unsupported("an aggregate or a window function in a volatile value that becomes a value of a domain")
	}
	// Any other value is written once, in a sub-select, unless it costs nothing to repeat it (a column, a constant, a parameter), or the
	// text may have no sub-select (a CHECK, a generated column or an index expression of a table) or the value is computed by the query
	// that it is in (an aggregate or a window function).
	if !once && !aggregated && !e.bare && !cheapValue(x.Arg) {
		once = true
	}
	return e.domainCheck(x.ResultType, a, once)
}

// cheapValue says that x is a column, a constant or a parameter: the text of the rules may repeat it.
func cheapValue(x analyze.Expr) bool {
	switch x.(type) {
	case *analyze.Var, *analyze.Const, *analyze.Param, *analyze.CoerceToDomainValue:
		return true
	}
	return false
}

// domainValue is CoerceToDomainValue: the value that the check being emitted tests.
func (e *emitter) domainValue() (string, error) {
	if len(e.domainValues) == 0 {
		return "", pgerr.New(pgerr.InternalError, "VALUE outside a domain constraint")
	}
	return e.domainValues[len(e.domainValues)-1], nil
}

// DomainCheckSQL is the SQLite text of the CHECK x of a domain, which tests the value v (SQLite text of a column, as RelExprSQL
// gives it), for the scan that finds the values that break a constraint that is new.
func DomainCheckSQL(ctx context.Context, cat *catalog.Snapshot, x analyze.Expr, v string) (string, error) {
	e := &emitter{ctx: ctx, r: &Rewriter{Cat: cat}, bare: true, domainValues: []string{v}}
	sql, err := e.expr(x)
	if err != nil {
		return "", err
	}
	if len(e.args) > 0 {
		return "", unsupported("a parameter in a table expression")
	}
	return sql, nil
}
