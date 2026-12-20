package analyze

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A parser for PostgreSQL's node text (outfuncs.c), as pg_rewrite.ev_action stores a query, and
// its conversion to the shape dump of dump.go. The recorder uses it on the stored tree of a
// reference query; TestPgNode checks it on pasted samples.
//
// A node is {NAME :field value ...}. A value is a node, a list (v v ...), <> for NIL, a quoted
// string, a binary block "len [ b b ... ]" or a bare word.

// pgNode is a parsed {NAME :field value ...} with its fields in text order.
type pgNode struct {
	name   string
	fields []pgField
}

type pgField struct {
	key string // lower case
	val any    // *pgNode, []any, string, or nil for <>
}

// get returns the value of a field, nil if it is absent or NIL.
func (n *pgNode) get(key string) any {
	for _, f := range n.fields {
		if f.key == key {
			return f.val
		}
	}
	return nil
}

type pgParser struct {
	s   string
	pos int
}

func (p *pgParser) skip() {
	for p.pos < len(p.s) && (p.s[p.pos] == ' ' || p.s[p.pos] == '\n' || p.s[p.pos] == '\t') {
		p.pos++
	}
}

// parsePgNode parses one value of node text.
func parsePgNode(s string) (v any, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("node text: %v", r)
		}
	}()
	p := &pgParser{s: s}
	v = p.value()
	p.skip()
	if p.pos != len(s) {
		return nil, fmt.Errorf("node text: trailing text at %d", p.pos)
	}
	return v, nil
}

func (p *pgParser) value() any {
	p.skip()
	if p.pos >= len(p.s) {
		panic("unexpected end")
	}
	switch c := p.s[p.pos]; {
	case c == '{':
		p.pos++
		n := &pgNode{name: p.bare()}
		for {
			p.skip()
			if p.pos >= len(p.s) {
				panic("unterminated node " + n.name)
			}
			if p.s[p.pos] == '}' {
				p.pos++
				return n
			}
			if p.s[p.pos] != ':' {
				panic(fmt.Sprintf("field name expected in %s at %d", n.name, p.pos))
			}
			p.pos++
			n.fields = append(n.fields, pgField{key: strings.ToLower(p.bare()), val: p.value()})
		}
	case c == '(':
		p.pos++
		list := []any{}
		for {
			p.skip()
			if p.pos >= len(p.s) {
				panic("unterminated list")
			}
			if p.s[p.pos] == ')' {
				p.pos++
				return list
			}
			list = append(list, p.value())
		}
	case strings.HasPrefix(p.s[p.pos:], "<>"):
		p.pos += 2
		return nil
	case c == '"':
		p.pos++
		var b strings.Builder
		for p.pos < len(p.s) && p.s[p.pos] != '"' {
			if p.s[p.pos] == '\\' {
				p.pos++
			}
			b.WriteByte(p.s[p.pos])
			p.pos++
		}
		p.pos++
		return b.String()
	}
	w := p.bare()
	// A Const's value is "len [ bytes ]".
	save := p.pos
	p.skip()
	if p.pos < len(p.s) && p.s[p.pos] == '[' {
		end := strings.IndexByte(p.s[p.pos:], ']')
		if end < 0 {
			panic("unterminated binary block")
		}
		p.pos += end + 1
		return w + " [..]"
	}
	p.pos = save
	return w
}

// bare reads a word up to a space or a brace, with backslash escapes.
func (p *pgParser) bare() string {
	var b strings.Builder
	for p.pos < len(p.s) {
		c := p.s[p.pos]
		if c == ' ' || c == '\n' || c == '\t' || c == '{' || c == '}' || c == '(' || c == ')' {
			break
		}
		if c == '\\' {
			p.pos++
			c = p.s[p.pos]
		}
		b.WriteByte(c)
		p.pos++
	}
	if b.Len() == 0 {
		panic(fmt.Sprintf("word expected at %d", p.pos))
	}
	return b.String()
}

// pgTargetExprs returns the expression of every TargetEntry of the first query of ev_action text.
func pgTargetExprs(evAction string) ([]*pgNode, error) {
	v, err := parsePgNode(evAction)
	if err != nil {
		return nil, err
	}
	queries, _ := v.([]any)
	if len(queries) == 0 {
		return nil, fmt.Errorf("ev_action is not a list of queries")
	}
	q, _ := queries[0].(*pgNode)
	if q == nil || q.name != "QUERY" {
		return nil, fmt.Errorf("ev_action does not hold a QUERY")
	}
	var out []*pgNode
	targets, _ := q.get("targetlist").([]any)
	for _, t := range targets {
		te, _ := t.(*pgNode)
		if te == nil || te.name != "TARGETENTRY" {
			return nil, fmt.Errorf("target list holds a %v", t)
		}
		e, _ := te.get("expr").(*pgNode)
		if e == nil {
			return nil, fmt.Errorf("a TARGETENTRY has no expression")
		}
		out = append(out, e)
	}
	return out, nil
}

// unsupportedNode is the error of a stored node that the typed tree has no node for (a RowExpr,
// a WindowFunc, ...).
type unsupportedNode struct{ name string }

func (e *unsupportedNode) Error() string { return "node " + e.name + " is not in the typed tree" }

// pgShape is the shape dump (Dump with full unset) of a node of the stored tree: the fields the
// dump has, none of location, constvalue or the other fields it lacks.
func pgShape(e *pgNode) (string, error) {
	var b strings.Builder
	if err := pgShapeNode(&b, e, 0); err != nil {
		return "", err
	}
	return b.String(), nil
}

func pgShapeNode(b *strings.Builder, n *pgNode, depth int) error {
	var name string
	var fields []string
	var args string  // the list of subexpressions, if any
	var extra string // fields that are printed only when they matter
	switch n.name {
	case "CONST":
		name, fields = "Const", []string{"consttype", "consttypmod", "constcollid", "constisnull"}
	case "VAR":
		name, fields = "Var", []string{"varno", "varattno", "vartype", "vartypmod", "varcollid", "varlevelsup"}
		if nr := pgInts(n.get("varnullingrels")); nr != "[]" {
			extra += " varnullingrels=" + nr
		}
		for _, f := range [][2]string{{"varnosyn", "varno"}, {"varattnosyn", "varattno"}} {
			if syn, _ := n.get(f[0]).(string); syn != "" && syn != n.get(f[1]) {
				extra += " " + f[0] + "=" + syn
			}
		}
		if rt, _ := n.get("varreturningtype").(string); rt != "" && rt != "0" {
			extra += " varreturningtype=" + rt
		}
	case "PARAM":
		name, fields = "Param", []string{"paramid", "paramtype", "paramtypmod", "paramcollid"}
		if kind, _ := n.get("paramkind").(string); kind != "" && kind != "0" {
			extra = " paramkind=" + kind
		}
	case "FUNCEXPR":
		name, args = "FuncExpr", "args"
		fields = []string{"funcid", "funcresulttype", "funcretset", "funcvariadic", "funcformat", "funccollid", "inputcollid"}
	case "OPEXPR", "DISTINCTEXPR", "NULLIFEXPR":
		switch n.name {
		case "OPEXPR":
			name = "OpExpr"
		case "DISTINCTEXPR":
			name = "DistinctExpr"
		default:
			name = "NullIfExpr"
		}
		args = "args"
		fields = []string{"opno", "opfuncid", "opresulttype", "opcollid", "inputcollid"}
	case "SCALARARRAYOPEXPR":
		name, args = "ScalarArrayOpExpr", "args"
		fields = []string{"opno", "opfuncid", "useor", "inputcollid"}
	case "ARRAYEXPR":
		name, args = "ArrayExpr", "elements"
		fields = []string{"array_typeid", "array_collid", "element_typeid", "multidims"}
	case "BOOLEXPR":
		name, args, fields = "BoolExpr", "args", []string{"boolop"}
	case "RELABELTYPE":
		name, args = "RelabelType", "arg"
		fields = []string{"resulttype", "resulttypmod", "resultcollid", "relabelformat"}
	case "COERCEVIAIO":
		name, args, fields = "CoerceViaIO", "arg", []string{"resulttype", "resultcollid", "coerceformat"}
	case "COLLATEEXPR":
		name, args, fields = "CollateExpr", "arg", []string{"colloid"}
	case "CASEEXPR":
		name, fields = "CaseExpr", []string{"casetype", "casecollid"}
	case "CASETESTEXPR":
		name, fields = "CaseTestExpr", []string{"typeid", "typemod", "collation"}
	case "COALESCEEXPR":
		name, args, fields = "CoalesceExpr", "args", []string{"coalescetype", "coalescecollid"}
	case "MINMAXEXPR":
		name, args, fields = "MinMaxExpr", "args", []string{"minmaxtype", "minmaxcollid", "inputcollid", "op"}
	case "NULLTEST":
		name, args, fields = "NullTest", "arg", []string{"nulltesttype", "argisrow"}
	case "BOOLEANTEST":
		name, args, fields = "BooleanTest", "arg", []string{"booltesttype"}
	case "SQLVALUEFUNCTION":
		name, fields = "SQLValueFunction", []string{"op", "type", "typmod"}
	case "SETTODEFAULT":
		name, fields = "SetToDefault", []string{"typeid", "typemod", "collation"}
	default:
		return pgStructShape(b, n, depth)
	}
	indent := strings.Repeat("  ", depth)
	b.WriteString(indent + name)
	for _, f := range fields {
		w, ok := n.get(f).(string)
		if !ok {
			return fmt.Errorf("%s: field %s is missing", n.name, f)
		}
		b.WriteString(" " + f + "=" + w)
	}
	b.WriteString(extra)
	b.WriteByte('\n')
	child := func(v any, depth int) error {
		c, _ := v.(*pgNode)
		if c == nil {
			return fmt.Errorf("%s: a subexpression is not a node", n.name)
		}
		return pgShapeNode(b, c, depth)
	}
	switch {
	case n.name == "CASEEXPR":
		if v := n.get("arg"); v != nil {
			b.WriteString(indent + "  arg:\n")
			if err := child(v, depth+2); err != nil {
				return err
			}
		}
		whens, _ := n.get("args").([]any)
		for _, w := range whens {
			wn, _ := w.(*pgNode)
			if wn == nil || wn.name != "CASEWHEN" {
				return fmt.Errorf("CASEEXPR: args hold a %v", w)
			}
			b.WriteString(indent + "  when:\n")
			if err := child(wn.get("expr"), depth+2); err != nil {
				return err
			}
			b.WriteString(indent + "  then:\n")
			if err := child(wn.get("result"), depth+2); err != nil {
				return err
			}
		}
		if v := n.get("defresult"); v != nil {
			b.WriteString(indent + "  else:\n")
			return child(v, depth+2)
		}
	case args == "arg":
		return child(n.get("arg"), depth+1)
	case args != "":
		list, _ := n.get(args).([]any)
		for _, v := range list {
			if err := child(v, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

// evActionShape is the shape dump of the first target expression of an ev_action text.
func evActionShape(evAction string) (string, error) {
	exprs, err := pgTargetExprs(evAction)
	if err != nil {
		return "", err
	}
	if len(exprs) == 0 {
		return "", fmt.Errorf("the query has no target")
	}
	return pgShape(exprs[0])
}

// pgNames prints a list of strings as DumpQuery does: ["a" "b"].
func pgNames(v any) string {
	l, _ := v.([]any)
	out := make([]string, len(l))
	for i, e := range l {
		out[i], _ = e.(string)
	}
	return fmt.Sprintf("%q", out)
}

// pgInts prints a list of integers, OIDs or a bitmapset, "(i 1 2)", "(o 19)" or "(b 3)", as [1 2].
func pgInts(v any) string {
	l, _ := v.([]any)
	if len(l) > 0 {
		l = l[1:]
	}
	out := make([]string, len(l))
	for i, e := range l {
		out[i], _ = e.(string)
	}
	return "[" + strings.Join(out, " ") + "]"
}

// pgAlias prints an Alias field as " key=<name>" and " keycols=<names>" when it has any, "" for NIL.
func pgAlias(n *pgNode, key string) string {
	a, _ := n.get(key).(*pgNode)
	if a == nil {
		return ""
	}
	name, _ := a.get("aliasname").(string)
	out := fmt.Sprintf(" %s=%q", key, name)
	if cols := pgNames(a.get("colnames")); cols != "[]" {
		out += " " + key + "cols=" + cols
	}
	return out
}

// pgStructShape is pgShapeNode for the nodes that are not expressions: the Query and the nodes of
// its range table, join tree and clauses, and the Aggref and SubLink, whose children are labelled.
// A child list has its label line only when it is not empty.
func pgStructShape(b *strings.Builder, n *pgNode, depth int) error {
	indent := strings.Repeat("  ", depth)
	// fields writes scalar fields, and returns an error for a missing one.
	fields := func(keys ...string) error {
		for _, k := range keys {
			w, ok := n.get(k).(string)
			if !ok {
				return fmt.Errorf("%s: field %s is missing", n.name, k)
			}
			b.WriteString(" " + k + "=" + w)
		}
		return nil
	}
	// head writes the node name and its scalar fields.
	head := func(name string, keys ...string) error {
		b.WriteString(indent + name)
		return fields(keys...)
	}
	// section writes the children of a field (a node or a list of nodes) under a label.
	section := func(label, key string) error {
		var kids []any
		switch v := n.get(key).(type) {
		case nil:
			return nil
		case []any:
			kids = v
		default:
			kids = []any{v}
		}
		if len(kids) == 0 {
			return nil
		}
		b.WriteString(indent + "  " + label + ":\n")
		for _, k := range kids {
			c, _ := k.(*pgNode)
			if c == nil {
				return fmt.Errorf("%s: %s holds a %v", n.name, key, k)
			}
			if err := pgShapeNode(b, c, depth+2); err != nil {
				return err
			}
		}
		return nil
	}
	sections := func(keys ...string) error {
		for _, k := range keys {
			if err := section(k, k); err != nil {
				return err
			}
		}
		return nil
	}
	end := func(extra string) { b.WriteString(extra + "\n") }
	switch n.name {
	case "QUERY":
		if err := head("Query", "commandtype", "hasaggs", "haswindowfuncs", "hassublinks", "hasdistincton", "hasgrouprte", "hasforupdate", "limitoption"); err != nil {
			return err
		}
		if n.get("commandtype") != "1" {
			if err := fields("resultrelation", "override"); err != nil {
				return err
			}
			for _, k := range []string{"returningoldalias", "returningnewalias"} {
				alias, _ := n.get(k).(string)
				b.WriteString(fmt.Sprintf(" %s=%q", k, alias))
			}
		}
		end("")
		return sections("rtable", "jointree", "targetlist", "returninglist", "groupclause", "havingqual", "distinctclause", "sortclause",
			"limitoffset", "limitcount", "rowmarks", "setoperations")
	case "RANGETBLENTRY":
		kind, _ := n.get("rtekind").(string)
		b.WriteString(indent + "RangeTblEntry" + pgAlias(n, "alias") + pgAlias(n, "eref") + " rtekind=" + kind)
		var kids [][2]string
		switch kind {
		case "0":
			if err := fields("relid", "inh", "relkind"); err != nil {
				return err
			}
		case "1":
			kids = [][2]string{{"subquery", "subquery"}}
		case "2":
			b.WriteString(fmt.Sprintf(" jointype=%v joinmergedcols=%v joinleftcols=%s joinrightcols=%s", n.get("jointype"), n.get("joinmergedcols"),
				pgInts(n.get("joinleftcols")), pgInts(n.get("joinrightcols"))) + pgAlias(n, "join_using_alias"))
			kids = [][2]string{{"joinaliasvars", "joinaliasvars"}}
		case "5":
			b.WriteString(" coltypes=" + pgInts(n.get("coltypes")) + " coltypmods=" + pgInts(n.get("coltypmods")) + " colcollations=" + pgInts(n.get("colcollations")))
		case "9":
			kids = [][2]string{{"groupexprs", "groupexprs"}}
		default:
			return &unsupportedNode{"RANGETBLENTRY of kind " + kind}
		}
		b.WriteString(fmt.Sprintf(" lateral=%v infromcl=%v\n", n.get("lateral"), n.get("infromcl")))
		for _, k := range kids {
			if err := section(k[0], k[1]); err != nil {
				return err
			}
		}
		if kind == "5" {
			rows, _ := n.get("values_lists").([]any)
			if len(rows) > 0 {
				b.WriteString(indent + "  values_lists:\n")
			}
			for _, row := range rows {
				b.WriteString(indent + "    list:\n")
				for _, e := range row.([]any) {
					if err := pgShapeNode(b, e.(*pgNode), depth+3); err != nil {
						return err
					}
				}
			}
		}
		return nil
	case "FROMEXPR":
		b.WriteString(indent + "FromExpr\n")
		return sections("fromlist", "quals")
	case "JOINEXPR":
		if err := head("JoinExpr", "jointype", "isnatural"); err != nil {
			return err
		}
		end(" usingclause=" + pgNames(n.get("usingclause")) + fmt.Sprintf(" rtindex=%v", n.get("rtindex")) + pgAlias(n, "join_using_alias") + pgAlias(n, "alias"))
		return sections("larg", "rarg", "quals")
	case "RANGETBLREF":
		if err := head("RangeTblRef", "rtindex"); err != nil {
			return err
		}
		end("")
	case "TARGETENTRY":
		resname, _ := n.get("resname").(string)
		if err := head("TargetEntry", "resno"); err != nil {
			return err
		}
		b.WriteString(fmt.Sprintf(" resname=%q", resname))
		for _, k := range []string{"ressortgroupref", "resorigtbl", "resorigcol", "resjunk"} {
			b.WriteString(fmt.Sprintf(" %s=%v", k, n.get(k)))
		}
		end("")
		c, _ := n.get("expr").(*pgNode)
		if c == nil {
			return fmt.Errorf("a TARGETENTRY has no expression")
		}
		return pgShapeNode(b, c, depth+1)
	case "SORTGROUPCLAUSE":
		if err := head("SortGroupClause", "tlesortgroupref", "eqop", "sortop", "reverse_sort", "nulls_first", "hashable"); err != nil {
			return err
		}
		end("")
	case "ROWMARKCLAUSE":
		if err := head("RowMarkClause", "rti", "strength", "waitpolicy", "pusheddown"); err != nil {
			return err
		}
		end("")
	case "SETOPERATIONSTMT":
		if err := head("SetOperationStmt", "op", "all"); err != nil {
			return err
		}
		end(" coltypes=" + pgInts(n.get("coltypes")) + " coltypmods=" + pgInts(n.get("coltypmods")) + " colcollations=" + pgInts(n.get("colcollations")))
		return sections("larg", "rarg", "groupclauses")
	case "AGGREF":
		if err := head("Aggref", "aggfnoid", "aggtype", "aggcollid", "inputcollid"); err != nil {
			return err
		}
		b.WriteString(" aggargtypes=" + pgInts(n.get("aggargtypes")))
		for _, k := range []string{"aggstar", "aggvariadic", "aggkind", "agglevelsup"} {
			b.WriteString(fmt.Sprintf(" %s=%v", k, n.get(k)))
		}
		end("")
		return sections("aggdirectargs", "args", "aggorder", "aggdistinct", "aggfilter")
	case "SUBLINK":
		if err := head("SubLink", "sublinktype"); err != nil {
			return err
		}
		end(" opername=" + pgNames(n.get("opername")))
		return sections("testexpr", "subselect")
	default:
		return &unsupportedNode{n.name}
	}
	return nil
}

// pgQueryShape is the shape dump (DumpQuery with full unset) of a QUERY node of the stored tree.
// With ignoreNames the resnames of the top-level target list are left blank: a view made with
// CREATE VIEW _v(c1, ...) renames them.
func pgQueryShape(q *pgNode, ignoreNames bool) (string, error) {
	if q.name != "QUERY" {
		return "", fmt.Errorf("%s is not a QUERY", q.name)
	}
	if ignoreNames {
		targets, _ := q.get("targetlist").([]any)
		for _, t := range targets {
			if te, _ := t.(*pgNode); te != nil {
				for i := range te.fields {
					if te.fields[i].key == "resname" {
						te.fields[i].val = ""
					}
				}
			}
		}
	}
	var b strings.Builder
	if err := pgShapeNode(&b, q, 0); err != nil {
		return "", err
	}
	return b.String(), nil
}

// evActionQueryShape is the shape dump of the first query of an ev_action text.
func evActionQueryShape(evAction string, ignoreNames bool) (string, error) {
	v, err := parsePgNode(evAction)
	if err != nil {
		return "", err
	}
	queries, _ := v.([]any)
	if len(queries) == 0 {
		return "", fmt.Errorf("ev_action is not a list of queries")
	}
	q, _ := queries[0].(*pgNode)
	if q == nil {
		return "", fmt.Errorf("ev_action does not hold a node")
	}
	return pgQueryShape(q, ignoreNames)
}

// sqlBodyQueryShape is the shape dump of the one statement of a prosqlbody text, a list that holds a
// list of the Queries of a function body: ((QUERY)).
func sqlBodyQueryShape(prosqlbody string) (string, error) {
	v, err := parsePgNode(prosqlbody)
	if err != nil {
		return "", err
	}
	outer, _ := v.([]any)
	if len(outer) != 1 {
		return "", fmt.Errorf("prosqlbody is not a list of one list")
	}
	inner, _ := outer[0].([]any)
	if len(inner) != 1 {
		return "", fmt.Errorf("prosqlbody does not hold one statement")
	}
	q, _ := inner[0].(*pgNode)
	if q == nil {
		return "", fmt.Errorf("prosqlbody does not hold a node")
	}
	return pgQueryShape(q, false)
}

func TestPgNode(t *testing.T) {
	// The parser: nested nodes, lists, NIL, quoted strings, escapes and binary blocks.
	v, err := parsePgNode(`{FOO :a "x y" :b ("p" "q") :c <> :d 4 [ 1 0 0 0 ] :e {BAR :f (b 1 2) :g a\ b}}`)
	if err != nil {
		t.Fatal(err)
	}
	foo := v.(*pgNode)
	bar := foo.get("e").(*pgNode)
	if foo.name != "FOO" || foo.get("a") != "x y" || foo.get("c") != nil || foo.get("d") != "4 [..]" ||
		len(foo.get("b").([]any)) != 2 || bar.name != "BAR" || len(bar.get("f").([]any)) != 3 || bar.get("g") != "a b" {
		t.Errorf("parsed %+v", foo)
	}
	for _, bad := range []string{`{FOO :a`, `{FOO a 1}`, `(1 2`, `{FOO :a 1} x`, ``} {
		if _, err := parsePgNode(bad); err == nil {
			t.Errorf("parsePgNode(%q) succeeded", bad)
		}
	}

	// Stored trees of the reference server, with the shape of each target expression.
	const c23 = "Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false\n"
	const c16 = "Const consttype=16 consttypmod=-1 constcollid=0 constisnull=false\n"
	const c25 = "Const consttype=25 consttypmod=-1 constcollid=100 constisnull=false\n"
	samples := []struct {
		file string
		want []string
	}{
		// SELECT relpages + 1 AS x FROM pg_class
		{"sample0.txt", []string{
			"OpExpr opno=551 opfuncid=177 opresulttype=23 opcollid=0 inputcollid=0\n" +
				"  Var varno=1 varattno=10 vartype=23 vartypmod=-1 varcollid=0 varlevelsup=0\n  " + c23,
		}},
		// SELECT CASE 1 WHEN 1 THEN 'a' ELSE 'b' END AS x, NOT (1 IS DISTINCT FROM 2) AS y, 'a' COLLATE "C" AS z
		{"sample1.txt", []string{
			"CaseExpr casetype=25 casecollid=100\n  arg:\n    " + c23 +
				"  when:\n    OpExpr opno=96 opfuncid=65 opresulttype=16 opcollid=0 inputcollid=0\n      CaseTestExpr typeid=23 typemod=-1 collation=0\n      " + c23 +
				"  then:\n    " + c25 + "  else:\n    " + c25,
			"BoolExpr boolop=not\n  DistinctExpr opno=96 opfuncid=65 opresulttype=16 opcollid=0 inputcollid=0\n    " + c23 + "    " + c23,
			"CollateExpr colloid=950\n  " + c25,
		}},
		// SELECT ARRAY[1,2] AS x, 1 = ANY (ARRAY[1,2]) AS y, CURRENT_USER AS z, GREATEST(1,2) AS g,
		//   true IS TRUE AS b, true AND false AS a, NULL IS NULL AS n, CURRENT_TIMESTAMP(3) AS t
		{"sample2.txt", []string{
			"ArrayExpr array_typeid=1007 array_collid=0 element_typeid=23 multidims=false\n  " + c23 + "  " + c23,
			"ScalarArrayOpExpr opno=96 opfuncid=65 useor=true inputcollid=0\n  " + c23 +
				"  ArrayExpr array_typeid=1007 array_collid=0 element_typeid=23 multidims=false\n    " + c23 + "    " + c23,
			"SQLValueFunction op=10 type=19 typmod=-1\n",
			"MinMaxExpr minmaxtype=23 minmaxcollid=0 inputcollid=0 op=0\n  " + c23 + "  " + c23,
			"BooleanTest booltesttype=0\n  " + c16,
			"BoolExpr boolop=and\n  " + c16 + "  " + c16,
			"NullTest nulltesttype=0 argisrow=false\n  Const consttype=705 consttypmod=-1 constcollid=0 constisnull=true\n",
			"SQLValueFunction op=4 type=1184 typmod=3\n",
		}},
		// SELECT 'abc'::varchar(2) AS x, NULLIF(1,2) AS n, COALESCE(1,2) AS c, relname::text AS r,
		//   pg_class AS w, 1::text AS v, 1::float8 AS f FROM pg_class
		{"sample3.txt", []string{
			"FuncExpr funcid=669 funcresulttype=1043 funcretset=false funcvariadic=false funcformat=1 funccollid=100 inputcollid=100\n" +
				"  Const consttype=1043 consttypmod=-1 constcollid=100 constisnull=false\n  " + c23 + "  " + c16,
			"NullIfExpr opno=96 opfuncid=65 opresulttype=23 opcollid=0 inputcollid=0\n  " + c23 + "  " + c23,
			"CoalesceExpr coalescetype=23 coalescecollid=0\n  " + c23 + "  " + c23,
			"FuncExpr funcid=406 funcresulttype=25 funcretset=false funcvariadic=false funcformat=1 funccollid=950 inputcollid=950\n" +
				"  Var varno=1 varattno=2 vartype=19 vartypmod=-1 varcollid=950 varlevelsup=0\n",
			"Var varno=1 varattno=0 vartype=83 vartypmod=-1 varcollid=0 varlevelsup=0\n",
			"CoerceViaIO resulttype=25 resultcollid=100 coerceformat=1\n  " + c23,
			"FuncExpr funcid=316 funcresulttype=701 funcretset=false funcvariadic=false funcformat=1 funccollid=0 inputcollid=0\n  " + c23,
		}},
	}
	for _, s := range samples {
		text, err := os.ReadFile(filepath.Join("testdata", "pgnode", s.file))
		if err != nil {
			t.Fatal(err)
		}
		exprs, err := pgTargetExprs(string(text))
		if err != nil {
			t.Fatalf("%s: %v", s.file, err)
		}
		if len(exprs) != len(s.want) {
			t.Fatalf("%s: %d targets, want %d", s.file, len(exprs), len(s.want))
		}
		for i, e := range exprs {
			if got, err := pgShape(e); err != nil || got != s.want[i] {
				t.Errorf("%s target %d: %v\n%s\nwant:\n%s", s.file, i, err, got, s.want[i])
			}
		}
		if got, err := evActionShape(string(text)); err != nil || got != s.want[0] {
			t.Errorf("%s: evActionShape = %v\n%s", s.file, err, got)
		}
	}
	var un *unsupportedNode
	if _, err := pgShape(&pgNode{name: "ROWEXPR"}); !errors.As(err, &un) || un.name != "ROWEXPR" {
		t.Errorf("pgShape of a ROWEXPR: %v", err)
	}

	// A Var prints varnullingrels when the set is not empty, and varnosyn and varattnosyn when
	// they differ from varno and varattno; a Param prints its kind unless it is PARAM_EXTERN.
	for _, tc := range []struct{ text, want string }{
		{`{VAR :varno 3 :varattno 2 :vartype 23 :vartypmod -1 :varcollid 0 :varnullingrels (b 1 2) :varlevelsup 0 :varreturningtype 0 :varnosyn 3 :varattnosyn 2 :location -1}`,
			"Var varno=3 varattno=2 vartype=23 vartypmod=-1 varcollid=0 varlevelsup=0 varnullingrels=[1 2]\n"},
		{`{VAR :varno 3 :varattno 2 :vartype 23 :vartypmod -1 :varcollid 0 :varnullingrels (b) :varlevelsup 0 :varreturningtype 0 :varnosyn 1 :varattnosyn 5 :location -1}`,
			"Var varno=3 varattno=2 vartype=23 vartypmod=-1 varcollid=0 varlevelsup=0 varnosyn=1 varattnosyn=5\n"},
		{`{VAR :varno 3 :varattno 2 :vartype 23 :vartypmod -1 :varcollid 0 :varnullingrels (b) :varlevelsup 0 :varreturningtype 0 :varnosyn 3 :varattnosyn 4 :location -1}`,
			"Var varno=3 varattno=2 vartype=23 vartypmod=-1 varcollid=0 varlevelsup=0 varattnosyn=4\n"},
		{`{PARAM :paramkind 2 :paramid 1 :paramtype 26 :paramtypmod -1 :paramcollid 0 :location -1}`,
			"Param paramid=1 paramtype=26 paramtypmod=-1 paramcollid=0 paramkind=2\n"},
		{`{PARAM :paramkind 0 :paramid 1 :paramtype 26 :paramtypmod -1 :paramcollid 0 :location -1}`,
			"Param paramid=1 paramtype=26 paramtypmod=-1 paramcollid=0\n"},
	} {
		v, err := parsePgNode(tc.text)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := pgShape(v.(*pgNode)); err != nil || got != tc.want {
			t.Errorf("pgShape(%s) = %q, %v, want %q", tc.text, got, err, tc.want)
		}
	}

	// Whole queries: the shape of query4 in full, and the marks of the others.
	query4, err := os.ReadFile(filepath.Join("testdata", "pgnode", "query4.txt"))
	if err != nil {
		t.Fatal(err)
	}
	const want4 = "Query commandtype=1 hasaggs=false haswindowfuncs=false hassublinks=false hasdistincton=false hasgrouprte=false hasforupdate=false limitoption=0\n" +
		"  rtable:\n" +
		"    RangeTblEntry eref=\"unnamed_subquery\" erefcols=[\"a\"] rtekind=1 lateral=false infromcl=true\n" +
		"      subquery:\n" +
		"        Query commandtype=1 hasaggs=false haswindowfuncs=false hassublinks=false hasdistincton=false hasgrouprte=false hasforupdate=false limitoption=0\n" +
		"          jointree:\n" +
		"            FromExpr\n" +
		"          targetlist:\n" +
		"            TargetEntry resno=1 resname=\"a\" ressortgroupref=0 resorigtbl=0 resorigcol=0 resjunk=false\n" +
		"              Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false\n" +
		"  jointree:\n" +
		"    FromExpr\n" +
		"      fromlist:\n" +
		"        RangeTblRef rtindex=1\n" +
		"  targetlist:\n" +
		"    TargetEntry resno=1 resname=\"a\" ressortgroupref=0 resorigtbl=0 resorigcol=0 resjunk=false\n" +
		"      Var varno=1 varattno=1 vartype=23 vartypmod=-1 varcollid=0 varlevelsup=0\n"
	if got, err := evActionQueryShape(string(query4), false); err != nil || got != want4 {
		t.Errorf("query4: %v\n%s\nwant:\n%s", err, got, want4)
	}
	if got, err := evActionQueryShape(string(query4), true); err != nil || strings.Contains(got, "  targetlist:\n    TargetEntry resno=1 resname=\"a\"") || !strings.Contains(got, "  targetlist:\n    TargetEntry resno=1 resname=\"\"") {
		t.Errorf("query4 with ignored names: %v\n%s", err, got)
	}
	for _, tc := range []struct {
		file string
		want []string
	}{
		// SELECT c.relname, t.typname FROM pg_class c LEFT JOIN pg_type t ON c.reltype = t.oid
		{"query0.txt", []string{
			`RangeTblEntry alias="c" eref="c" erefcols=["oid" "relname"`,
			`rtekind=0 relid=1259 inh=true relkind=r lateral=false infromcl=true`,
			`RangeTblEntry eref="unnamed_join" erefcols=["oid" "relname"`,
			` rtekind=2 jointype=1 joinmergedcols=0 joinleftcols=[1 2 3`,
			"      joinaliasvars:\n        Var varno=1 varattno=1 vartype=26 vartypmod=-1 varcollid=0 varlevelsup=0\n",
			"Var varno=2 varattno=1 vartype=26 vartypmod=-1 varcollid=0 varlevelsup=0 varnullingrels=[3]\n",
			"JoinExpr jointype=1 isnatural=false usingclause=[] rtindex=3\n",
			"          larg:\n            RangeTblRef rtindex=1\n          rarg:\n            RangeTblRef rtindex=2\n          quals:\n            OpExpr opno=607",
			"TargetEntry resno=2 resname=\"typname\" ressortgroupref=0 resorigtbl=1247 resorigcol=2 resjunk=false\n      Var varno=2 varattno=2 vartype=19 vartypmod=-1 varcollid=950 varlevelsup=0 varnullingrels=[3]\n",
		}},
		// SELECT relkind, count(*) FROM pg_class GROUP BY relkind HAVING count(*) > 1 ORDER BY 1
		{"query1.txt", []string{
			"hasaggs=true haswindowfuncs=false hassublinks=false hasdistincton=false hasgrouprte=true hasforupdate=false limitoption=0\n",
			`RangeTblEntry eref="*GROUP*" erefcols=["relkind"] rtekind=9 lateral=false infromcl=false` + "\n      groupexprs:\n        Var varno=1 varattno=18 vartype=18 vartypmod=-1 varcollid=0 varlevelsup=0\n",
			"      Var varno=2 varattno=1 vartype=18 vartypmod=-1 varcollid=0 varlevelsup=0\n",
			"Aggref aggfnoid=2803 aggtype=20 aggcollid=0 inputcollid=0 aggargtypes=[] aggstar=true aggvariadic=false aggkind=n agglevelsup=0\n",
			"  groupclause:\n    SortGroupClause tlesortgroupref=1 eqop=92 sortop=631 reverse_sort=false nulls_first=false hashable=true\n",
			"  havingqual:\n    OpExpr opno=419",
			"  sortclause:\n    SortGroupClause tlesortgroupref=1 eqop=92 sortop=631",
		}},
		// SELECT relname FROM pg_class UNION SELECT typname FROM pg_type ORDER BY 1 LIMIT 3
		{"query2.txt", []string{
			`RangeTblEntry alias="*SELECT* 1" eref="*SELECT* 1" erefcols=["relname"] rtekind=1 lateral=false infromcl=false` + "\n      subquery:\n",
			`RangeTblEntry alias="*SELECT* 2" eref="*SELECT* 2" erefcols=["typname"] rtekind=1`,
			"  limitcount:\n    FuncExpr funcid=481",
			"  setoperations:\n    SetOperationStmt op=1 all=false coltypes=[19] coltypmods=[-1] colcollations=[950]\n      larg:\n        RangeTblRef rtindex=1\n      rarg:\n        RangeTblRef rtindex=2\n      groupclauses:\n        SortGroupClause tlesortgroupref=0 eqop=93 sortop=660",
		}},
		// SELECT relname FROM pg_class c WHERE EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid)
		//   AND relnamespace IN (SELECT oid FROM pg_namespace)
		{"query3.txt", []string{
			"hasaggs=false haswindowfuncs=false hassublinks=true hasdistincton=false",
			"        BoolExpr boolop=and\n          SubLink sublinktype=0 opername=[]\n            subselect:\n              Query commandtype=1",
			"Var varno=1 varattno=1 vartype=26 vartypmod=-1 varcollid=0 varlevelsup=1\n",
			"SubLink sublinktype=2 opername=[\"=\"]\n            testexpr:\n              OpExpr opno=607",
			"Param paramid=1 paramtype=26 paramtypmod=-1 paramcollid=0 paramkind=2\n",
		}},
	} {
		text, err := os.ReadFile(filepath.Join("testdata", "pgnode", tc.file))
		if err != nil {
			t.Fatal(err)
		}
		got, err := evActionQueryShape(string(text), false)
		if err != nil {
			t.Errorf("%s: %v", tc.file, err)
			continue
		}
		for _, w := range tc.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: the shape lacks %q", tc.file, w)
			}
		}
	}
}

// TestPgNodeDML: the function-body samples of INSERT, UPDATE and DELETE convert to a shape that
// has the fields of a DML Query: the result relation and aliases on the Query line, the
// returning list, SetToDefault, varreturningtype and the RTE of a sub-SELECT that is not in FROM.
func TestPgNodeDML(t *testing.T) {
	const oldNew = " resultrelation=1 override=0 returningoldalias=\"old\" returningnewalias=\"new\"\n"
	cases := []struct {
		file string
		want []string
		not  []string
	}{
		// INSERT INTO pg_namespace (oid, nspname, nspowner) VALUES (1, 'x', 10) RETURNING oid, nspname
		{"dml0", []string{
			"Query commandtype=3 hasaggs=false haswindowfuncs=false hassublinks=false hasdistincton=false hasgrouprte=false hasforupdate=false limitoption=0" + oldNew,
			`rtekind=0 relid=2615 inh=false relkind=r lateral=false infromcl=false`,
			"  returninglist:\n    TargetEntry resno=1 resname=\"oid\" ressortgroupref=0 resorigtbl=2615 resorigcol=1 resjunk=false\n" +
				"      Var varno=1 varattno=1 vartype=26 vartypmod=-1 varcollid=0 varlevelsup=0\n",
		}, []string{"varreturningtype", "SetToDefault"}},
		// UPDATE pg_description d SET description = 'a', objsubid = DEFAULT FROM pg_am a WHERE d.objoid = a.oid
		//   RETURNING old.description, new.*
		{"dml1", []string{
			"Query commandtype=2 hasaggs=false haswindowfuncs=false hassublinks=false hasdistincton=false hasgrouprte=false hasforupdate=false limitoption=0" + oldNew,
			"    TargetEntry resno=3 resname=\"objsubid\" ressortgroupref=0 resorigtbl=0 resorigcol=0 resjunk=false\n      SetToDefault typeid=23 typemod=-1 collation=0\n",
			"  returninglist:\n    TargetEntry resno=1 resname=\"description\" ressortgroupref=0 resorigtbl=2609 resorigcol=4 resjunk=false\n" +
				"      Var varno=1 varattno=4 vartype=25 vartypmod=-1 varcollid=950 varlevelsup=0 varreturningtype=1\n",
			"Var varno=1 varattno=1 vartype=26 vartypmod=-1 varcollid=0 varlevelsup=0 varreturningtype=2\n",
		}, nil},
		// DELETE FROM pg_description USING pg_am a WHERE objoid = a.oid
		{"dml2", []string{
			"limitoption=0 resultrelation=1 override=0 returningoldalias=\"\" returningnewalias=\"\"\n",
			"Query commandtype=4 ",
		}, []string{"returninglist", "targetlist"}},
		// INSERT INTO pg_description SELECT oid, 1, 0, 'x' FROM pg_am
		{"dml3", []string{
			"Query commandtype=3 ",
			`RangeTblEntry eref="pg_description" erefcols=["objoid" "classoid" "objsubid" "description"] rtekind=0 relid=2609 inh=false relkind=r lateral=false infromcl=false`,
			`RangeTblEntry alias="*SELECT*" eref="*SELECT*" erefcols=["oid" "?column?" "?column?" "?column?"] rtekind=1 lateral=false infromcl=false` + "\n      subquery:\n",
			"Const consttype=705 consttypmod=-1 constcollid=0 constisnull=false\n",
		}, []string{"SetToDefault"}},
		// INSERT INTO pg_description VALUES (1, 1, 0, 'a'), (2, 1, DEFAULT, 'b')
		{"dml4", []string{
			`RangeTblEntry eref="*VALUES*" erefcols=["column1" "column2" "column3" "column4"] rtekind=5 coltypes=[26 26 23 25] coltypmods=[-1 -1 -1 -1] colcollations=[0 0 0 0] lateral=false infromcl=true`,
			"          SetToDefault typeid=23 typemod=-1 collation=0\n",
		}, nil},
	}
	s := samples(t)
	for _, tc := range cases {
		got, err := sqlBodyQueryShape(s[tc.file])
		if err != nil {
			t.Errorf("%s: %v", tc.file, err)
			continue
		}
		for _, w := range tc.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: the shape lacks %q\n%s", tc.file, w, got)
			}
		}
		for _, n := range tc.not {
			if strings.Contains(got, n) {
				t.Errorf("%s: the shape has %q", tc.file, n)
			}
		}
	}
	for _, bad := range []string{`({QUERY :commandType 3})`, `(({QUERY :commandType 3} {QUERY :commandType 3}))`, `(())`, `(({FOO :a 1}))`} {
		if _, err := sqlBodyQueryShape(bad); err == nil {
			t.Errorf("sqlBodyQueryShape(%q) succeeded", bad)
		}
	}
}
