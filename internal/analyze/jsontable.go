package analyze

import (
	"fmt"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// JSON_TABLE in FROM: transformJsonTable and the plan of its row patterns (parse_jsontable.c).

// JsonTableFunc is the TableFunc of a JSON_TABLE. The Funcs of the range table entry that holds it are the JsonExpr of
// the document (JsonOpTable: the document, the root path and the PASSING values) and then one JsonExpr for each column
// that has a path, whose context item is the CaseTestExpr that stands for the current row pattern. ColExprs gives, for
// each output column, its place in Funcs (0 for a FOR ORDINALITY column, which has none). ColNames are the names that
// COLUMNS gives (the Eref of the entry has those of the alias first); the types are the ColTypes, ColTypMods and
// ColCollations of the entry.
type JsonTableFunc struct {
	Plans    []JsonTablePlan // the plan of the root path at Root, and what its Left, Right and Child say, by place
	Root     int
	ColNames []string
	ColExprs []int
	Loc      int
}

// JsonTablePlan is a JsonTablePathScan, or a JsonTableSiblingJoin when Left is not -1. A path scan evaluates Path on the
// row pattern of its parent (the document for the root) and gives the columns ColMin to ColMax of the output, both -1
// when it has none of its own; Child is the plan of the NESTED paths under it, -1 for none. Left, Right and Child are
// places in JsonTableFunc.Plans.
type JsonTablePlan struct {
	Left, Right    int
	Path, Name     string
	ErrorOnError   bool
	Child          int
	ColMin, ColMax int
}

// preAnalyzed is an expression that is already analyzed, in a raw tree: transformExpr gives it back as it is.
type preAnalyzed struct{ x Expr }

func (*preAnalyzed) Tag() nodes.NodeTag { return nodes.T_Invalid }

// jsonTableCtx is JsonTableParseContext.
type jsonTableCtx struct {
	p            *pstate
	jt           *nodes.JsonTable
	funcs        []Expr
	colNames     []string
	colTypes     []uint32
	colTypMods   []int32
	colColls     []uint32
	colExprs     []int
	plans        []JsonTablePlan
	pathNames    []string
	pathNameID   int
	errorOnError bool
	ctxType      uint32
	ordinality   bool
}

// transformJsonTable is transformJsonTable (parse_jsontable.c:73) with addRangeTableEntryForTableFunc
// (parse_relation.c:2098): the entry in FROM for a JSON_TABLE. It is LATERAL when the user says so or its expressions
// use a column of this query level.
func (p *pstate) transformJsonTable(jt *nodes.JsonTable) (*ScopeItem, error) {
	root := jt.Pathspec
	if jt.OnError != nil {
		switch jt.OnError.Btype {
		case nodes.JSON_BEHAVIOR_ERROR, nodes.JSON_BEHAVIOR_EMPTY, nodes.JSON_BEHAVIOR_EMPTY_ARRAY:
		default:
			e := p.errAt(pgerr.SyntaxError, jt.OnError.Loc.Start, "invalid ON ERROR behavior")
			e.Detail = "Only EMPTY [ ARRAY ] or ERROR is allowed in the top-level ON ERROR clause."
			return nil, e
		}
	}
	cx := &jsonTableCtx{p: p, jt: jt, errorOnError: jt.OnError != nil && jt.OnError.Btype == nodes.JSON_BEHAVIOR_ERROR}
	rootName := root.Name
	if rootName == "" {
		rootName = cx.generatePathName()
	}
	cx.pathNames = append(cx.pathNames, rootName)
	if err := cx.checkDuplicates(jt.Columns); err != nil {
		return nil, err
	}

	// The names of this level that are LATERAL only are visible, whether or not LATERAL is written.
	p.sc.LateralActive = true
	saved := p.kind
	p.kind = ExprKindFromFunction
	defer func() { p.kind, p.sc.LateralActive = saved, false }()

	// The document: a dummy JSON_TABLE_OP JsonExpr that holds the context item, the root path and the PASSING values.
	doc, err := p.transformJsonFuncExpr(&nodes.JsonFuncExpr{Op: nodes.JSON_TABLE_OP, ContextItem: jt.ContextItem,
		Pathspec: root.String, Passing: jt.Passing, OnError: jt.OnError, Loc: jt.Loc})
	if err != nil {
		return nil, err
	}
	if err := p.assignExprCollations(doc); err != nil {
		return nil, err
	}
	cx.funcs = []Expr{doc}
	cx.ctxType = ExprType(doc.(*JsonExpr).Formatted)

	root0, err := cx.columns(jt.Columns, root, jsonPathText(doc.(*JsonExpr).PathSpec), rootName)
	if err != nil {
		return nil, err
	}
	tf := &JsonTableFunc{Plans: cx.plans, Root: root0, ColNames: cx.colNames, ColExprs: cx.colExprs, Loc: jt.Loc.Start}

	// addRangeTableEntryForTableFunc: the column names fill what the alias does not name.
	alias := aliasOf(jt.Alias)
	eref := &Alias{Name: "json_table"}
	if alias != nil {
		eref.Name = alias.Name
	}
	var aliasNames []string
	if alias != nil {
		aliasNames = alias.ColNames
		alias.ColNames = nil
	}
	if len(aliasNames) > len(cx.colNames) {
		return nil, p.errAt(pgerr.InvalidColumnReference, -1, "JSON_TABLE function has %d columns available but %d columns specified",
			len(cx.colNames), len(aliasNames))
	}
	cols := make([]ScopeCol, len(cx.colNames))
	for i, name := range cx.colNames {
		if i < len(aliasNames) {
			name = aliasNames[i]
			alias.ColNames = append(alias.ColNames, name)
		}
		eref.ColNames = append(eref.ColNames, name)
		cols[i] = ScopeCol{Name: name, AttNum: int16(i + 1), Type: cx.colTypes[i], TypMod: cx.colTypMods[i], Coll: cx.colColls[i]}
	}
	lateral := jt.Lateral
	for _, e := range cx.funcs {
		walkLevels(e, 0, func(n Expr, sub int) bool {
			if v, ok := n.(*Var); ok && v.LevelsUp == sub {
				lateral = true
			}
			return !lateral
		})
	}
	item := &ScopeItem{Name: eref.Name, Aliased: alias != nil, RelVisible: true, ColsVisible: true, LateralOK: true}
	item.RTE = &RangeTblEntry{Kind: RTEFunction, Alias: alias, Eref: eref, Funcs: cx.funcs, TableFunc: tf,
		ColTypes: cx.colTypes, ColTypMods: cx.colTypMods, ColCollations: cx.colColls, Lateral: lateral, InFromCl: true}
	p.addItem(item)
	for i := range cols {
		cols[i].RT, cols[i].RTSyn, cols[i].AttSyn = item.RTIndex, item.RTIndex, cols[i].AttNum
	}
	item.Cols = cols
	return item, nil
}

// jsonPathText is the text of a constant jsonpath.
func jsonPathText(e Expr) string {
	if c, ok := e.(*Const); ok {
		s, _ := c.Val.(string)
		return s
	}
	return ""
}

// generatePathName is generateJsonTablePathName (parse_jsontable.c:238).
func (cx *jsonTableCtx) generatePathName() string {
	name := fmt.Sprintf("json_table_path_%d", cx.pathNameID)
	cx.pathNameID++
	cx.pathNames = append(cx.pathNames, name)
	return name
}

// checkDuplicates is CheckDuplicateColumnOrPathNames (parse_jsontable.c:182).
func (cx *jsonTableCtx) checkDuplicates(columns *nodes.List) error {
	if columns == nil {
		return nil
	}
	has := func(name string) bool {
		for _, n := range cx.pathNames {
			if n == name {
				return true
			}
		}
		return false
	}
	for _, it := range columns.Items {
		jtc := it.(*nodes.JsonTableColumn)
		if jtc.Coltype == nodes.JTC_NESTED {
			if name := jtc.Pathspec.Name; name != "" {
				if has(name) {
					return cx.p.errAt(pgerr.DuplicateAlias, jtc.Pathspec.NameLoc.Start, "duplicate JSON_TABLE column or path name: %s", name)
				}
				cx.pathNames = append(cx.pathNames, name)
			}
			if err := cx.checkDuplicates(jtc.Columns); err != nil {
				return err
			}
			continue
		}
		if has(jtc.Name) {
			return cx.p.errAt(pgerr.DuplicateAlias, jtc.Loc.Start, "duplicate JSON_TABLE column or path name: %s", jtc.Name)
		}
		cx.pathNames = append(cx.pathNames, jtc.Name)
	}
	return nil
}

// columns is transformJsonTableColumns (parse_jsontable.c:263): the plan that supplies the row patterns of columns,
// with the columns added to the flat lists of cx.
func (cx *jsonTableCtx) columns(columns *nodes.List, pathspec *nodes.JsonTablePathSpec, path, name string) (int, error) {
	p := cx.p
	colMin := len(cx.colNames)
	var raw []nodes.Node
	if columns != nil {
		raw = columns.Items
	}
	ordinalityFound := false
	for _, it := range raw {
		rawc := it.(*nodes.JsonTableColumn)
		if rawc.Coltype == nodes.JTC_NESTED {
			continue
		}
		var typ uint32
		var typmod int32
		var coll uint32
		colExpr := 0
		switch rawc.Coltype {
		case nodes.JTC_FOR_ORDINALITY:
			if ordinalityFound {
				return 0, p.errAt(pgerr.SyntaxError, rawc.Loc.Start, "only one FOR ORDINALITY column is allowed")
			}
			ordinalityFound = true
			typ, typmod = pgoid.INT4OID, -1
		default:
			coltype := rawc.Coltype
			if coltype == nodes.JTC_REGULAR {
				t, _, err := p.typenameType(rawc.TypeName)
				if err != nil {
					return 0, err
				}
				// JSON_QUERY is for a type that is better handled by it, and for a column with a non-default
				// WRAPPER or QUOTES behavior.
				composite, err := p.jsonTableUsesQuery(t)
				if err != nil {
					return 0, err
				}
				if composite || rawc.Quotes != nodes.JS_QUOTES_UNSPEC || rawc.Wrapper != nodes.JSW_UNSPEC {
					coltype = nodes.JTC_FORMATTED
				}
			}
			jfe := cx.columnExpr(rawc, coltype)
			x, err := p.transformJsonFuncExpr(jfe)
			if err != nil {
				return 0, err
			}
			if err := p.assignExprCollations(x); err != nil {
				return 0, err
			}
			typ, typmod, coll = ExprType(x), ExprTypMod(x), ExprCollation(x)
			cx.funcs = append(cx.funcs, x)
			colExpr = len(cx.funcs) - 1
		}
		cx.colNames = append(cx.colNames, rawc.Name)
		cx.colTypes = append(cx.colTypes, typ)
		cx.colTypMods = append(cx.colTypMods, typmod)
		cx.colColls = append(cx.colColls, coll)
		cx.colExprs = append(cx.colExprs, colExpr)
	}
	colMax := len(cx.colNames) - 1
	if len(cx.colNames) == colMin { // no columns here beside the nested ones
		colMin, colMax = -1, -1
	}

	// The NESTED columns: one plan for each, joined as siblings when there are several.
	child := -1
	for _, it := range raw {
		jtc := it.(*nodes.JsonTableColumn)
		if jtc.Coltype != nodes.JTC_NESTED {
			continue
		}
		nname := jtc.Pathspec.Name
		if nname == "" {
			nname = cx.generatePathName()
		}
		text, err := cx.nestedPath(jtc.Pathspec)
		if err != nil {
			return 0, err
		}
		nested, err := cx.columns(jtc.Columns, jtc.Pathspec, text, nname)
		if err != nil {
			return 0, err
		}
		if child >= 0 {
			child = cx.addPlan(JsonTablePlan{Left: child, Right: nested, Child: -1, ColMin: -1, ColMax: -1})
		} else {
			child = nested
		}
	}
	return cx.addPlan(JsonTablePlan{Left: -1, Right: -1, Path: path, Name: name, ErrorOnError: cx.errorOnError, Child: child, ColMin: colMin, ColMax: colMax}), nil
}

// addPlan puts a plan in the list of the table and gives its place.
func (cx *jsonTableCtx) addPlan(p JsonTablePlan) int {
	cx.plans = append(cx.plans, p)
	return len(cx.plans) - 1
}

// nestedPath is the jsonpath of a NESTED PATH as makeJsonTablePathScan reads it: no position goes with an error.
func (cx *jsonTableCtx) nestedPath(ps *nodes.JsonTablePathSpec) (string, error) {
	text := ps.String.(*nodes.A_Const).Val.(*nodes.String).Str
	p := cx.p
	pt, ok, err := p.Cat.ValueCodec(p.ctx, pgoid.JSONPATHOID)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", p.unsupported(-1, "type jsonpath")
	}
	v, err := pt.In(text, -1, p.Env)
	if err != nil {
		return "", err
	}
	s, _ := v.(string)
	return s, nil
}

// columnExpr is transformJsonTableColumn (parse_jsontable.c:361): the JSON_VALUE, JSON_QUERY or JSON_EXISTS that a column
// is. Its context item is the row pattern, which a CaseTestExpr stands for.
func (cx *jsonTableCtx) columnExpr(jtc *nodes.JsonTableColumn, coltype nodes.JsonTableColumnType) *nodes.JsonFuncExpr {
	jfe := &nodes.JsonFuncExpr{ColumnName: jtc.Name, Passing: cx.jt.Passing, OnEmpty: jtc.OnEmpty, OnError: jtc.OnError,
		Quotes: jtc.Quotes, Wrapper: jtc.Wrapper, Loc: jtc.Loc}
	switch coltype {
	case nodes.JTC_REGULAR:
		jfe.Op = nodes.JSON_VALUE_OP
	case nodes.JTC_EXISTS:
		jfe.Op = nodes.JSON_EXISTS_OP
	default:
		jfe.Op = nodes.JSON_QUERY_OP
	}
	jfe.ContextItem = &nodes.JsonValueExpr{RawExpr: &preAnalyzed{&CaseTestExpr{Type: cx.ctxType, TypMod: -1}}, Loc: nodes.NoLoc()}
	if jtc.Pathspec != nil {
		jfe.Pathspec = jtc.Pathspec.String
	} else {
		// The default path is $."name".
		jfe.Pathspec = &nodes.A_Const{Val: &nodes.String{Str: "$." + escapeJSON(jtc.Name)}, Loc: nodes.NoLoc()}
	}
	jfe.Output = &nodes.JsonOutput{TypeName: jtc.TypeName, Returning: &nodes.JsonReturning{Format: jtc.Format}}
	return jfe
}

// escapeJSON is escape_json (json.c): the text as a JSON string.
func escapeJSON(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, c := range s {
		switch c {
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		default:
			if c < ' ' {
				fmt.Fprintf(&b, `\u%04x`, c)
			} else {
				b.WriteRune(c)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// jsonTableUsesQuery is isCompositeType of parse_jsontable.c (:340), the types that JSON_QUERY handles: json, jsonb, record, an array or a composite type, or a
// domain over one of them.
func (p *pstate) jsonTableUsesQuery(typ uint32) (bool, error) {
	if typ == pgoid.JSONOID || typ == pgoid.JSONBOID || typ == pgoid.RECORDOID {
		return true, nil
	}
	t, err := p.typeRow(typ)
	if err != nil {
		return false, err
	}
	if t.Typtype == 'c' || (t.Elem != 0 && t.Len == -1) {
		return true, nil
	}
	if t.Typtype == 'd' {
		base, err := p.getBaseType(typ)
		if err != nil {
			return false, err
		}
		return p.jsonTableUsesQuery(base)
	}
	return false, nil
}
