package analyze

import (
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// transformTargetList is transformTargetList (parse_target.c:121) for a SELECT: a ResTarget list
// becomes target entries, with "*" and "rel.*" expanded to the columns.
func (p *pstate) transformTargetList(list *nodes.List) ([]*TargetEntry, error) {
	var tl []*TargetEntry
	if list == nil {
		return nil, nil
	}
	for _, n := range list.Items {
		res := n.(*nodes.ResTarget)
		switch v := res.Val.(type) {
		case *nodes.ColumnRef:
			if _, ok := v.Fields.Items[len(v.Fields.Items)-1].(*nodes.A_Star); ok {
				es, err := p.expandColumnRefStar(v)
				if err != nil {
					return nil, err
				}
				tl = append(tl, es...)
				continue
			}
		case *nodes.A_Indirection:
			if _, ok := v.Indirection.Items[len(v.Indirection.Items)-1].(*nodes.A_Star); ok {
				es, err := p.expandIndirectionStar(v)
				if err != nil {
					return nil, err
				}
				tl = append(tl, es...)
				continue
			}
		}
		te, err := p.transformTargetEntry(res.Val, res.Name)
		if err != nil {
			return nil, err
		}
		tl = append(tl, te)
	}
	return tl, nil
}

// transformTargetEntry is transformTargetEntry (parse_target.c:75): the column is named colname, or
// by what the expression looks like.
func (p *pstate) transformTargetEntry(n nodes.Node, colname string) (*TargetEntry, error) {
	e, err := p.transformExpr(n)
	if err != nil {
		return nil, err
	}
	if colname == "" {
		colname = p.figureColname(n)
	}
	te := &TargetEntry{Expr: e, ResNo: p.nextResNo, ResName: colname}
	p.nextResNo++
	return te, nil
}

// expandColumnRefStar is ExpandColumnRefStar (parse_target.c:1123) for a target entry: "*" is every
// table visible for unqualified names, "rel.*" is one table.
func (p *pstate) expandColumnRefStar(cref *nodes.ColumnRef) ([]*TargetEntry, error) {
	loc := cref.Loc.Start
	var names []string
	for _, f := range cref.Fields.Items {
		if s, ok := f.(*nodes.String); ok {
			names = append(names, s.Str)
		} else {
			names = append(names, "*")
		}
	}
	if len(names) == 1 {
		return p.expandAllTables(loc)
	}
	var nsp, rel string
	switch len(names) {
	case 2:
		rel = names[0]
	case 3:
		nsp, rel = names[0], names[1]
	case 4:
		if names[0] != p.Database {
			return nil, p.errAt(pgerr.FeatureNotSupported, loc, "cross-database references are not implemented: %s", strings.Join(names, "."))
		}
		nsp, rel = names[1], names[2]
	default:
		return nil, p.errAt(pgerr.SyntaxError, loc, "improper qualified name (too many dotted names): %s", strings.Join(names, "."))
	}
	item, levels, err := p.refnameNamespaceItem(nsp, rel, loc)
	if err != nil {
		return nil, err
	}
	if item == nil {
		if p.ColumnRefHook != nil && nsp == "" {
			// A variable of a function, as ExpandColumnRefStar sees it after p_pre_columnref_hook: its fields.
			node, err := p.ColumnRefHook(names, loc, nil)
			if err != nil {
				return nil, err
			}
			if node != nil {
				return p.expandRowReference(node, loc)
			}
		}
		return nil, p.errorMissingRTE(nsp, rel, loc)
	}
	return p.expandNSItemAttrs(item, levels, loc), nil
}

// expandAllTables is ExpandAllTables (parse_target.c:1296).
func (p *pstate) expandAllTables(loc int) ([]*TargetEntry, error) {
	var tl []*TargetEntry
	found := false
	for _, item := range p.sc.Items {
		// An item that only a qualified name reaches is no part of "*".
		if !item.ColsVisible {
			continue
		}
		found = true
		tl = append(tl, p.expandNSItemAttrs(item, 0, loc)...)
	}
	// A table without columns is fine, so this is not a test of tl.
	if !found {
		return nil, p.errAt(pgerr.SyntaxError, loc, "SELECT * with no tables specified is not valid")
	}
	return tl, nil
}

// expandNSItemAttrs is expandNSItemAttrs (parse_relation.c:3341): a target entry for each column of
// the item that is not dropped.
func (p *pstate) expandNSItemAttrs(item *ScopeItem, levelsUp, loc int) []*TargetEntry {
	var tl []*TargetEntry
	for i := range item.Cols {
		c := &item.Cols[i]
		if c.Dropped || c.Name == "" {
			continue
		}
		tl = append(tl, &TargetEntry{Expr: p.varFromCol(item, c, levelsUp, loc), ResNo: p.nextResNo, ResName: c.Name})
		p.nextResNo++
	}
	return tl
}

// figureColname is FigureColname (parse_target.c:1713): the name a result column gets when the query
// gives none, from the expression as written.
func (p *pstate) figureColname(n nodes.Node) string {
	var name string
	p.figureColnameInternal(n, &name)
	if name != "" {
		return name
	}
	return "?column?"
}

// figureColnameInternal is FigureColnameInternal (parse_target.c:1752): the strength of the name it
// sets, 2 for the name of a column or function, 1 for a type or CASE, 0 for none.
func (p *pstate) figureColnameInternal(n nodes.Node, name *string) int {
	lastName := func(l *nodes.List) string {
		var s string
		if l != nil {
			for _, i := range l.Items {
				if v, ok := i.(*nodes.String); ok {
					s = v.Str
				}
			}
		}
		return s
	}
	switch n := n.(type) {
	case *nodes.ColumnRef:
		if s := lastName(n.Fields); s != "" {
			*name = s
			return 2
		}
	case *nodes.A_Indirection:
		if s := lastName(n.Indirection); s != "" {
			*name = s
			return 2
		}
		return p.figureColnameInternal(n.Arg, name)
	case *nodes.FuncCall:
		*name = lastName(n.Funcname)
		return 2
	case *nodes.JsonParseExpr:
		*name = "json"
		return 2
	case *nodes.JsonScalarExpr:
		*name = "json_scalar"
		return 2
	case *nodes.JsonSerializeExpr:
		*name = "json_serialize"
		return 2
	case *nodes.JsonFuncExpr:
		// JSON_TABLE_OP can't happen here.
		*name = [...]string{nodes.JSON_EXISTS_OP: "json_exists", nodes.JSON_QUERY_OP: "json_query", nodes.JSON_VALUE_OP: "json_value"}[n.Op]
		return 2
	case *nodes.JsonObjectConstructor:
		*name = "json_object"
		return 2
	case *nodes.JsonArrayConstructor, *nodes.JsonArrayQueryConstructor:
		*name = "json_array"
		return 2
	case *nodes.JsonObjectAgg:
		*name = "json_objectagg"
		return 2
	case *nodes.JsonArrayAgg:
		*name = "json_arrayagg"
		return 2
	case *nodes.A_Expr:
		switch n.Kind {
		case nodes.AEXPR_NULLIF:
			*name = "nullif"
			return 2
		case nodes.AEXPR_OVERLAPS: // gram.y builds a FuncCall of overlaps
			*name = "overlaps"
			return 2
		}
	case *nodes.TypeCast:
		if s := p.figureColnameInternal(n.Arg, name); s > 1 {
			return s
		}
		if n.TypeName != nil {
			*name = lastName(n.TypeName.Names)
			return 1
		}
	case *nodes.CollateClause:
		return p.figureColnameInternal(n.Arg, name)
	case *nodes.SubLink:
		switch nodes.SubLinkType(n.SubLinkType) {
		case nodes.EXISTS_SUBLINK:
			*name = "exists"
			return 2
		case nodes.ARRAY_SUBLINK:
			*name = "array"
			return 2
		case nodes.EXPR_SUBLINK:
			// The name of the sub-SELECT's only output column.
			if q := p.sublinkQueries[n]; q != nil && len(q.TargetList) > 0 && q.TargetList[0].ResName != "" {
				*name = q.TargetList[0].ResName
				return 2
			}
		}
	case *nodes.CaseExpr:
		s := p.figureColnameInternal(n.Defresult, name)
		if s <= 1 {
			*name = "case"
			return 1
		}
		return s
	case *nodes.GroupingFunc:
		*name = "grouping"
		return 2
	case *nodes.A_ArrayExpr:
		*name = "array"
		return 2
	case *nodes.RowExpr:
		*name = "row"
		return 2
	case *nodes.CoalesceExpr:
		*name = "coalesce"
		return 2
	case *nodes.MinMaxExpr:
		if n.Op == nodes.IS_GREATEST {
			*name = "greatest"
		} else {
			*name = "least"
		}
		return 2
	case *nodes.SQLValueFunction:
		*name = svfName[n.Op]
		return 2
	case *nodes.MergeSupportFunc:
		*name = "merge_action"
		return 2
	}
	return 0
}

// svfName is the column name of each SQLValueFunction.
var svfName = map[nodes.SVFOp]string{
	nodes.SVFOP_CURRENT_DATE:        "current_date",
	nodes.SVFOP_CURRENT_TIME:        "current_time",
	nodes.SVFOP_CURRENT_TIME_N:      "current_time",
	nodes.SVFOP_CURRENT_TIMESTAMP:   "current_timestamp",
	nodes.SVFOP_CURRENT_TIMESTAMP_N: "current_timestamp",
	nodes.SVFOP_LOCALTIME:           "localtime",
	nodes.SVFOP_LOCALTIME_N:         "localtime",
	nodes.SVFOP_LOCALTIMESTAMP:      "localtimestamp",
	nodes.SVFOP_LOCALTIMESTAMP_N:    "localtimestamp",
	nodes.SVFOP_CURRENT_ROLE:        "current_role",
	nodes.SVFOP_CURRENT_USER:        "current_user",
	nodes.SVFOP_USER:                "user",
	nodes.SVFOP_SESSION_USER:        "session_user",
	nodes.SVFOP_CURRENT_CATALOG:     "current_catalog",
	nodes.SVFOP_CURRENT_SCHEMA:      "current_schema",
}

// markTargetListOrigin is markTargetListOrigin (parse_target.c:343): a target entry that is a plain
// Var of a relation names the relation and column, one of a subquery has those of the subquery's
// entry, one of a WITH item has those of the item's output column. A join's column is no direct
// reference to a table column, so it has none.
func (p *pstate) markTargetListOrigin(te *TargetEntry) {
	v, ok := te.Expr.(*Var)
	if !ok {
		return
	}
	sc := p.sc
	for i := v.LevelsUp; i > 0; i-- {
		sc = sc.Parent
	}
	item := sc.All[v.RT-1]
	rte := item.RTE
	switch rte.Kind {
	case RTERelation:
		te.ResOrigTbl, te.ResOrigCol = rte.RelID, v.Att
	case RTECTE:
		// A self-reference is inside the recursive term, whose markings cannot affect the result.
		if v.Att != 0 && !rte.SelfReference {
			cte := p.cteForRTE(rte, v.LevelsUp)
			for _, s := range CTETargetList(cte.Query) {
				if s.ResNo == v.Att {
					te.ResOrigTbl, te.ResOrigCol = s.ResOrigTbl, s.ResOrigCol
				}
			}
		}
	case RTESubquery:
		if item.RelID != 0 { // a view: it is the relation, as it is before the rewriter expands it
			te.ResOrigTbl, te.ResOrigCol = item.RelID, v.Att
		} else if v.Att != 0 {
			for _, s := range rte.Subquery.TargetList {
				if s.ResNo == v.Att {
					te.ResOrigTbl, te.ResOrigCol = s.ResOrigTbl, s.ResOrigCol
				}
			}
		}
	}
}

// resolveTargetListUnknowns is resolveTargetListUnknowns (parse_target.c:288): a column of unknown
// type, such as a string literal, becomes text.
func (p *pstate) resolveTargetListUnknowns(tl []*TargetEntry) error {
	for _, te := range tl {
		if t := ExprType(te.Expr); t == pgoid.UNKNOWNOID {
			e, err := p.coerceType(te.Expr, t, pgoid.TEXTOID, -1, coerceImplicit, CoerceImplicitCast, -1)
			if err != nil {
				return err
			}
			te.Expr = e
		}
	}
	return nil
}
