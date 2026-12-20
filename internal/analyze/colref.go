package analyze

import (
	"fmt"
	"slices"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// transformColumnRef is transformColumnRef of parse_expr.c:509. A reference to a whole row, by a
// relation name or by "*", is a Var of attribute 0 (wholeRowVar); a name that parse_func.c would try as a
// function on the whole row gives 0A000.
func (p *pstate) transformColumnRef(cref *nodes.ColumnRef) (Expr, error) {
	loc := cref.Loc.Start
	if p.kind == ExprKindColumnDefault {
		return nil, p.errAt(pgerr.FeatureNotSupported, loc, "cannot use column reference in DEFAULT expression")
	}
	if p.kind == ExprKindPartitionBound {
		return nil, p.errAt(pgerr.FeatureNotSupported, loc, "cannot use column reference in partition bound expression")
	}
	if p.domainValue != nil && p.kind == ExprKindDomainCheck && len(cref.Fields.Items) == 1 {
		// replace_domain_constraint_value (typecmds.c:3534): the single name VALUE, whatever the case, is the value being checked.
		if s, ok := cref.Fields.Items[0].(*nodes.String); ok && s.Str == "value" {
			v := *p.domainValue
			v.Loc = loc
			return &v, nil
		}
	}
	var names []string
	star := false // the last field is A_Star
	for _, f := range cref.Fields.Items {
		if s, ok := f.(*nodes.String); ok {
			names = append(names, s.Str)
		} else {
			star = true
			names = append(names, "*")
		}
	}
	// nsp and rel are the schema and relation names of a qualified reference, col the column.
	var nsp, rel, col string
	switch len(names) {
	case 1:
		col = names[0]
		v, err := p.colNameToVar(col, false, loc)
		if err != nil {
			return nil, err
		}
		node := varOrNil(v)
		if node == nil {
			// Not a column: try the name as a relation, the PostQUEL-style "rel" for "rel.*".
			item, levels, err := p.refnameNamespaceItem("", col, loc)
			if err != nil {
				return nil, err
			}
			if item != nil {
				node, err = p.wholeRowVar(item, levels, loc)
				if err != nil {
					return nil, err
				}
			}
		}
		if p.ColumnRefHook != nil {
			node, err = p.ColumnRefHook(names, loc, node)
			if err != nil {
				return nil, err
			}
		}
		if node != nil {
			return node, nil
		}
		return nil, p.errorMissingColumn("", col, loc)
	case 2:
		rel, col = names[0], names[1]
	case 3:
		nsp, rel, col = names[0], names[1], names[2]
	case 4:
		// A catalog name must be the current database; it is then ignored.
		if names[0] != p.Database {
			return nil, p.errAt(pgerr.FeatureNotSupported, loc, "cross-database references are not implemented: %s", strings.Join(names, "."))
		}
		nsp, rel, col = names[1], names[2], names[3]
	default:
		return nil, p.errAt(pgerr.SyntaxError, loc, "improper qualified name (too many dotted names): %s", strings.Join(names, "."))
	}
	item, levels, err := p.refnameNamespaceItem(nsp, rel, loc)
	if err != nil {
		return nil, err
	}
	if star {
		if item == nil {
			return nil, p.errorMissingRTE(nsp, rel, loc)
		}
		return p.wholeRowVar(item, levels, loc)
	}
	var node Expr
	if item != nil {
		v, err := p.scanItemForColumn(item, levels, col, loc)
		if err != nil {
			return nil, err
		}
		node = varOrNil(v)
	}
	if p.ColumnRefHook != nil {
		node, err = p.ColumnRefHook(names, loc, node)
		if err != nil {
			return nil, err
		}
	}
	if node != nil {
		return node, nil
	}
	if item == nil {
		return nil, p.errorMissingRTE(nsp, rel, loc)
	}
	// Not a column: try the name as a function on the whole row (attribute notation). The row of a function that
	// returns one scalar column is that column, so the function must take its type.
	if rte := item.RTE; rte != nil && rte.Kind == RTEFunction && rte.TableFunc == nil && len(item.Cols) == 1 {
		whole := p.varFromCol(item, &item.Cols[0], levels, loc)
		found, err := p.funcGetDetail(opName{name: col}, []Expr{whole}, nil, []uint32{whole.Type}, true, loc)
		if err != nil {
			return nil, err
		}
		if found.detail == funcNotFound {
			return nil, p.errorMissingColumn(rel, col, loc)
		}
		return nil, p.unsupported(loc, "a function on a whole-row reference")
	}
	cands, err := p.funcCandidates(opName{name: col}, 1, nil, true, loc)
	if err != nil {
		return nil, err
	}
	if len(cands) > 0 {
		return nil, p.unsupported(loc, "a function on a whole-row reference")
	}
	return nil, p.errorMissingColumn(rel, col, loc)
}

// wholeRowVar is the Var of attribute 0 that a reference to the whole row of an item is (transformWholeRowRef,
// parse_expr.c:2693): of the row type of a table or view, of RECORD for any other item. The rows that only the json
// functions can read are those of a relation, a sub-select, a WITH item and VALUES, and a function is the one column of
// its row when it has just that; the rest give 0A000: a function with more columns or with ORDINALITY or a join, the
// row of the target of an UPDATE or DELETE, of OLD and NEW, or of a recursive term, and a whole row in an expression
// of a definition. The WHEN condition of a trigger gets the Var, so that TransformTriggerWhen finds the errors that
// PostgreSQL gives for it before it refuses it.
func (p *pstate) wholeRowVar(item *ScopeItem, levels, loc int) (Expr, error) {
	switch p.kind {
	case ExprKindGeneratedColumn:
		// check_nested_generated (heap.c:3602): a whole-row Var is necessarily self-referential.
		e := p.errAt(pgerr.InvalidObjectDefinition, loc, "cannot use whole-row variable in column generation expression")
		e.Detail = "This would cause the generated column to depend on its own value."
		return nil, e
	case ExprKindReturning, ExprKindMergeReturning, ExprKindColumnDefault, ExprKindCheckConstraint, ExprKindIndexExpression, ExprKindIndexPredicate, ExprKindAlterColTransform:
		return nil, p.unsupported(loc, "whole-row reference")
	}
	if item.ReturningType != 0 {
		return nil, p.unsupported(loc, "whole-row reference")
	}
	if rte := item.RTE; rte != nil {
		// The row of one function that returns one scalar column is that column (makeWholeRowVar, parse_relation.c:2557).
		if rte.Kind == RTEFunction && rte.TableFunc == nil && len(rte.Funcs) == 1 && !rte.FuncOrdinality && len(item.Cols) == 1 {
			return p.varFromCol(item, &item.Cols[0], levels, loc), nil
		}
		if rte.Kind == RTEFunction || rte.Kind == RTEJoin || rte.SelfReference {
			return nil, p.unsupported(loc, "whole-row reference")
		}
		for q := p; q != nil; q = q.parent {
			if q.target != nil && q.target.RTE == rte {
				return nil, p.unsupported(loc, "whole-row reference")
			}
		}
	}
	typ := uint32(pgoid.RECORDOID)
	if item.RelID != 0 {
		cl, err := p.Cat.Class(p.ctx, item.RelID)
		if err != nil {
			return nil, err
		}
		if cl != nil && cl.Type != 0 {
			typ = cl.Type
		}
	}
	v := &Var{RT: item.RTIndex, Att: 0, Type: typ, TypMod: -1, LevelsUp: levels, Loc: loc}
	p.markNullableIfNeeded(v)
	return v, nil
}

// varOrNil keeps a nil *Var from becoming a non-nil Expr.
func varOrNil(v *Var) Expr {
	if v == nil {
		return nil
	}
	return v
}

// colNameToVar is colNameToVar of parse_relation.c:930: the column col of the innermost level that
// has one, nil if no level does; with localOnly, of this level only. Two such columns in one level
// are ambiguous.
func (p *pstate) colNameToVar(col string, localOnly bool, loc int) (*Var, error) {
	var found *Var
	for sc, levels := p.sc, 0; sc != nil; sc, levels = sc.Parent, levels+1 {
		for _, item := range sc.Items {
			if !item.ColsVisible || item.LateralOnly && !sc.LateralActive {
				continue
			}
			v, err := p.scanItemForColumn(item, levels, col, loc)
			if err != nil {
				return nil, err
			}
			if v == nil {
				continue
			}
			if found != nil {
				return nil, p.errAt(pgerr.AmbiguousColumn, loc, "column reference \"%s\" is ambiguous", col)
			}
			if err := p.checkLateralRefOK(item, loc); err != nil {
				return nil, err
			}
			found = v
		}
		if found != nil || localOnly {
			break
		}
	}
	return found, nil
}

// checkLateralRefOK is check_lateral_ref_ok (parse_relation.c:491): an item that only a LATERAL
// reference may name, and that the join type forbids it to, is an error. The target of an UPDATE or
// DELETE, which a FROM item may not name, gets a hint in place of the detail. The item is found at
// this level or one above it, and the target is that of the level it was found in.
func (p *pstate) checkLateralRefOK(item *ScopeItem, loc int) error {
	if !item.LateralOnly || item.LateralOK {
		return nil
	}
	e := p.errAt(pgerr.InvalidColumnReference, loc, "invalid reference to FROM-clause entry for table \"%s\"", item.Name)
	for q := p; q != nil; q = q.parent {
		if q.target != nil && q.target.RTE == item.RTE {
			e.Hint = fmt.Sprintf("There is an entry for table \"%s\", but it cannot be referenced from this part of the query.", item.Name)
			return e
		}
	}
	e.Detail = "The combining JOIN type must be INNER or LEFT for a LATERAL reference."
	return e
}

// scanItemForColumn is scanNSItemForColumn (parse_relation.c:720): the Var of column col of the
// item, nil if it has none.
func (p *pstate) scanItemForColumn(item *ScopeItem, levelsUp int, col string, loc int) (*Var, error) {
	att, err := p.scanRTEForColumn(item, col, loc, 0, nil)
	if att == 0 || err != nil {
		return nil, err
	}
	if att > 0 {
		return p.varFromCol(item, &item.Cols[att-1], levelsUp, loc), nil
	}
	if p.kind == ExprKindMergeWhen && att != -6 {
		return nil, p.errAt(pgerr.InvalidColumnReference, loc, "cannot use system column \"%s\" in MERGE WHEN condition", col)
	}
	if p.kind == ExprKindCheckConstraint && att != -6 {
		return nil, p.errAt(pgerr.InvalidColumnReference, loc, "system column \"%s\" reference in check constraint is invalid", col)
	}
	if p.kind == ExprKindGeneratedColumn && att != -6 {
		return nil, p.errAt(pgerr.InvalidColumnReference, loc, "cannot use system column \"%s\" in column generation expression", col)
	}
	if p.kind == ExprKindGeneratedColumn {
		// PostgreSQL stores the tableoid of the row, which for a partition is the partition's, and pqlite has no tableoid.
		return nil, p.errAt(pgerr.FeatureNotSupported, loc, "tableoid in a column generation expression"+pgerr.UnsupportedSuffix)
	}
	_, typ := systemColumn(col)
	v := &Var{RT: item.RTIndex, Att: int16(att), Type: typ, TypMod: -1, LevelsUp: levelsUp, ReturningType: item.ReturningType, Loc: loc}
	p.markNullableIfNeeded(v)
	return v, nil
}

// scanRTEForColumn is scanRTEForColumn (parse_relation.c:847): the attribute number of column col
// of the item, which is its position among the names counted from 1, or that of a system column,
// negative; 0 if it has none. A column of the item hides a system column of the same name. A
// dropped column has no name. fz is nil, except when the search for a hint scans the item.
func (p *pstate) scanRTEForColumn(item *ScopeItem, col string, loc, penalty int, fz *fuzzyState) (int, error) {
	result := 0
	for i := range item.Cols {
		name := item.Cols[i].Name
		if item.Cols[i].Dropped {
			name = ""
		}
		if name == col {
			if result != 0 {
				return 0, p.errAt(pgerr.AmbiguousColumn, loc, "column reference \"%s\" is ambiguous", col)
			}
			result = i + 1
		}
		if fz != nil {
			fz.update(penalty, item, name, col, i+1)
		}
	}
	if result != 0 || item.RelID == 0 {
		return result, nil
	}
	att, _ := systemColumn(col)
	if att == 0 {
		return 0, nil
	}
	// A view or a composite type has no system columns.
	cl, err := p.Cat.Class(p.ctx, item.RelID)
	if err != nil || cl == nil || cl.Kind == 'v' || cl.Kind == 'c' {
		return 0, err
	}
	return int(att), nil
}

// varFromCol is buildVarFromNSColumn (parse_clause.c:1636) with the level and location: the Var of
// a column of the item, marked with the outer joins that null it.
func (p *pstate) varFromCol(item *ScopeItem, c *ScopeCol, levelsUp, loc int) *Var {
	v := &Var{RT: c.RT, Att: c.AttNum, Type: c.Type, TypMod: c.TypMod, Coll: c.Coll, LevelsUp: levelsUp, ReturningType: item.ReturningType, Loc: loc}
	if v.RT == 0 {
		v.RT = item.RTIndex
	}
	if c.RTSyn != 0 && (c.RTSyn != v.RT || c.AttSyn != v.Att) {
		v.RTSyn, v.AttSyn = c.RTSyn, c.AttSyn
	}
	p.markNullableIfNeeded(v)
	return v
}

// markNullableIfNeeded is markNullableIfNeeded (parse_relation.c:1082): the Var gets the outer
// joins that null its range table entry at this point of the query.
func (p *pstate) markNullableIfNeeded(v *Var) {
	sc := p.sc
	for i := 0; i < v.LevelsUp; i++ {
		sc = sc.Parent
	}
	if v.RT > 0 && v.RT <= len(sc.NullingRels) && len(sc.NullingRels[v.RT-1]) > 0 {
		v.NullingRels = unionInts(v.NullingRels, sc.NullingRels[v.RT-1])
	}
}

// unionInts is the sorted set union, in a new slice.
func unionInts(a, b []int) []int {
	r := append(append([]int(nil), a...), b...)
	slices.Sort(r)
	return slices.Compact(r)
}

// systemColumn is specialAttNum and SystemAttributeByName (heap.c): the attribute number and type of
// the system column of that name, 0 if there is none.
func systemColumn(name string) (att int16, typ uint32) {
	switch name {
	case "ctid":
		return -1, pgoid.TIDOID
	case "xmin":
		return -2, pgoid.XIDOID
	case "cmin":
		return -3, pgoid.CIDOID
	case "xmax":
		return -4, pgoid.XIDOID
	case "cmax":
		return -5, pgoid.CIDOID
	case "tableoid":
		return -6, pgoid.OIDOID
	}
	return 0, 0
}

// lookupRelation is RangeVarGetRelid with missing_ok: the OID of the relation rel in schema, or in
// the first schema of the search path that has one when schema is empty; 0 if there is none, also
// when the schema does not exist.
func (p *pstate) lookupRelation(schema, rel string) (uint32, error) {
	if schema == "" {
		return p.Cat.RelationID(p.ctx, p.Path, "", rel)
	}
	nsp, err := p.Cat.ExplicitNamespaceID(p.ctx, p.Path, schema)
	if err != nil || nsp == 0 {
		return 0, err
	}
	c, err := p.Cat.ClassByName(p.ctx, rel, nsp)
	if err != nil || c == nil {
		return 0, err
	}
	return c.OID, nil
}

// refnameNamespaceItem is refnameNamespaceItem of parse_relation.c:134: the visible item named
// rel, or with the relation schema.rel when schema is given, and the number of levels up it is. nil
// if there is none.
func (p *pstate) refnameNamespaceItem(schema, rel string, loc int) (*ScopeItem, int, error) {
	var relID uint32
	if schema != "" {
		// A schema or relation that does not exist is no match, not an error.
		id, err := p.lookupRelation(schema, rel)
		if err != nil || id == 0 {
			return nil, 0, err
		}
		relID = id
	}
	for sc, levels := p.sc, 0; sc != nil; sc, levels = sc.Parent, levels+1 {
		var found *ScopeItem
		for _, item := range sc.Items {
			if !item.RelVisible || item.LateralOnly && !sc.LateralActive {
				continue
			}
			// An item with an alias is not found by the relation it stands for, and neither is an
			// OLD or NEW item of RETURNING.
			if relID != 0 && (item.RelID != relID || item.Aliased || item.ReturningType != 0) || relID == 0 && item.Name != rel {
				continue
			}
			if found != nil {
				if relID != 0 {
					return nil, 0, p.errAt(pgerr.AmbiguousAlias, loc, "table reference %d is ambiguous", relID)
				}
				return nil, 0, p.errAt(pgerr.AmbiguousAlias, loc, "table reference \"%s\" is ambiguous", rel)
			}
			if err := p.checkLateralRefOK(item, loc); err != nil {
				return nil, 0, err
			}
			found = item
		}
		if found != nil {
			return found, levels, nil
		}
	}
	return nil, 0, nil
}

// allItems are the range table entries of a level, the namespace for a scope built by hand.
func (sc *Scope) allItems() []*ScopeItem {
	if sc.All != nil {
		return sc.All
	}
	return sc.Items
}

// isJoin says whether the item is a join range table entry.
func (item *ScopeItem) isJoin() bool { return item.RTE != nil && item.RTE.Kind == RTEJoin }

// sameRTE says whether two items are the same range table entry; a join's USING alias is a second
// item for the entry of the join.
func (item *ScopeItem) sameRTE(other *ScopeItem) bool {
	return item == other || item.RTE != nil && item.RTE == other.RTE
}

// findNSItemForRTE is findNSItemForRTE (parse_relation.c:3896): the item of the entry in the
// namespace of this level or an outer one, nil if there is none.
func (p *pstate) findNSItemForRTE(rte *ScopeItem) *ScopeItem {
	for sc := p.sc; sc != nil; sc = sc.Parent {
		for _, item := range sc.Items {
			if item.sameRTE(rte) {
				return item
			}
		}
	}
	return nil
}

// rteVisibleIfLateral is rte_visible_if_lateral (parse_relation.c:3924): whether the entry would be
// visible had the query written LATERAL.
func (p *pstate) rteVisibleIfLateral(rte *ScopeItem) bool {
	if p.sc.LateralActive {
		return false
	}
	item := p.findNSItemForRTE(rte)
	return item != nil && item.LateralOnly && item.LateralOK
}

// rteVisibleIfQualified is rte_visible_if_qualified (parse_relation.c:3944): whether the columns of
// the entry would be visible if qualified.
func (p *pstate) rteVisibleIfQualified(rte *ScopeItem) bool {
	item := p.findNSItemForRTE(rte)
	return item != nil && item.RelVisible && !item.ColsVisible
}

// errorMissingRTE is errorMissingRTE of parse_relation.c:3732, over the items of every level.
func (p *pstate) errorMissingRTE(schema, rel string, loc int) error {
	// searchRangeTableForRel: the relation named, if any, then any item of that relation or name.
	relID, err := p.lookupRelation(schema, rel)
	if err != nil {
		return err
	}
	var rte *ScopeItem
search:
	for sc := p.sc; sc != nil; sc = sc.Parent {
		for _, item := range sc.allItems() {
			if relID != 0 && item.RelID == relID || item.Name == rel {
				rte = item
				break search
			}
		}
	}
	// A match with an alias that differs from the name, and that the alias reaches, is a use of the
	// relation's name instead of its alias.
	if rte != nil && rte.Aliased && rte.Name != rel {
		item, _, err := p.refnameNamespaceItem("", rte.Name, loc)
		if err != nil {
			return err
		}
		if item != nil && item.sameRTE(rte) {
			e := p.errAt(pgerr.UndefinedTable, loc, "invalid reference to FROM-clause entry for table \"%s\"", rel)
			e.Hint = "Perhaps you meant to reference the table alias \"" + rte.Name + "\"."
			return e
		}
	}
	if rte != nil {
		e := p.errAt(pgerr.UndefinedTable, loc, "invalid reference to FROM-clause entry for table \"%s\"", rel)
		e.Detail = "There is an entry for table \"" + rte.Name + "\", but it cannot be referenced from this part of the query."
		if p.rteVisibleIfLateral(rte) {
			e.Hint = "To reference that table, you must mark this subquery with LATERAL."
		}
		return e
	}
	return p.errAt(pgerr.UndefinedTable, loc, "missing FROM-clause entry for table \"%s\"", rel)
}

// maxFuzzyDistance is MAX_FUZZY_DISTANCE, the largest distance of a column name that is a hint.
const maxFuzzyDistance = 3

// fuzzyState is FuzzyAttrMatchState: the best columns that are close to a name that is not a column,
// and the columns of that name that cannot be referenced.
type fuzzyState struct {
	distance         int
	rfirst, rsecond  *ScopeItem
	first, second    int
	rexact1, rexact2 *ScopeItem
}

// update is updateFuzzyAttrMatchState (parse_relation.c:627): column attnum of the item, named
// actual, is a candidate for the name match; penalty is the distance of the qualifier.
func (fz *fuzzyState) update(penalty int, item *ScopeItem, actual, match string, attnum int) {
	if penalty > fz.distance || actual == "" {
		return
	}
	d := levenshteinLessEqual(actual, match, fz.distance+1-penalty)
	// If more than half the characters are different, it is no match.
	if d > len(match)/2 {
		return
	}
	d += penalty
	switch {
	case d < fz.distance:
		fz.distance, fz.rfirst, fz.first, fz.rsecond = d, item, attnum, nil
	case d == fz.distance:
		if fz.rsecond != nil {
			// Too many matches at this distance: keep the distance, drop them.
			fz.rfirst, fz.rsecond = nil, nil
		} else if fz.rfirst != nil {
			fz.rsecond, fz.second = item, attnum
		}
	}
}

// levenshteinLessEqual is varstr_levenshtein_less_equal with unit costs: the edit distance of a and
// b, or maxD+1 when it is more than maxD.
func levenshteinLessEqual(a, b string, maxD int) int {
	s, t := []rune(a), []rune(b)
	prev := make([]int, len(t)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(s); i++ {
		cur := make([]int, len(t)+1)
		cur[0] = i
		for j := 1; j <= len(t); j++ {
			cost := 1
			if s[i-1] == t[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return min(prev[len(t)], maxD+1)
}

// searchRangeTableForCol is searchRangeTableForCol (parse_relation.c:999): the columns of the
// entries of every level that are close to col, or are col itself. alias is the qualifier, "" if
// there is none.
func (p *pstate) searchRangeTableForCol(alias, col string, loc int) (*fuzzyState, error) {
	fz := &fuzzyState{distance: maxFuzzyDistance + 1}
	for sc := p.sc; sc != nil; sc = sc.Parent {
		for _, item := range sc.allItems() {
			// A join entry duplicates the entries it joins.
			if item.isJoin() {
				continue
			}
			penalty := 0
			if alias != "" {
				penalty = levenshteinLessEqual(alias, item.Name, maxFuzzyDistance+1)
			}
			att, err := p.scanRTEForColumn(item, col, loc, penalty, fz)
			if err != nil {
				return nil, err
			}
			if att != 0 && penalty == 0 {
				if fz.rexact1 == nil {
					fz.rexact1 = item
				} else {
					fz.rexact2 = item
				}
			}
		}
	}
	return fz, nil
}

// errorMissingColumn is errorMissingColumn of parse_relation.c:3803: the error for a column that
// does not exist, with a hint that names the column of an entry that cannot be referenced from here,
// or a column of a similar name. rel is the qualifier, "" if there is none.
func (p *pstate) errorMissingColumn(rel, col string, loc int) error {
	fz, err := p.searchRangeTableForCol(rel, col, loc)
	if err != nil {
		return err
	}
	var e *pgerr.Error
	if rel != "" {
		e = p.errAt(pgerr.UndefinedColumn, loc, "column %s.%s does not exist", rel, col)
	} else {
		e = p.errAt(pgerr.UndefinedColumn, loc, "column \"%s\" does not exist", col)
	}
	switch {
	case fz.rexact2 != nil:
		e.Detail = "There are columns named \"" + col + "\", but they are in tables that cannot be referenced from this part of the query."
		if rel == "" {
			e.Hint = "Try using a table-qualified name."
		}
	case fz.rexact1 != nil:
		e.Detail = "There is a column named \"" + col + "\" in table \"" + fz.rexact1.Name + "\", but it cannot be referenced from this part of the query."
		if p.rteVisibleIfLateral(fz.rexact1) {
			e.Hint = "To reference that column, you must mark this subquery with LATERAL."
		} else if rel == "" && p.rteVisibleIfQualified(fz.rexact1) {
			e.Hint = "To reference that column, you must use a table-qualified name."
		}
	case fz.rsecond != nil:
		e.Hint = "Perhaps you meant to reference the column \"" + fz.rfirst.Name + "." + fz.rfirst.Cols[fz.first-1].Name +
			"\" or the column \"" + fz.rsecond.Name + "." + fz.rsecond.Cols[fz.second-1].Name + "\"."
	case fz.rfirst != nil:
		e.Hint = "Perhaps you meant to reference the column \"" + fz.rfirst.Name + "." + fz.rfirst.Cols[fz.first-1].Name + "\"."
	}
	return e
}

// transformParamRef is transformParamRef of parse_expr.c:885 with the fixed parameter types of
// fixed_paramref_hook (parse_param.c:100), or variable_paramref_hook with VarParams.
func (p *pstate) transformParamRef(pr *nodes.ParamRef) (Expr, error) {
	n, loc := pr.Number, pr.Loc.Start
	if p.VarParams {
		return p.variableParamRef(n, loc)
	}
	if n <= 0 || n > len(p.ParamTypes) || p.ParamTypes[n-1] == 0 {
		return nil, p.errAt(pgerr.UndefinedParameter, loc, "there is no parameter $%d", n)
	}
	typ := p.ParamTypes[n-1]
	t, err := p.typeRow(typ)
	if err != nil {
		return nil, err
	}
	return &Param{ID: n, Type: typ, TypMod: -1, Coll: t.Collation, Loc: loc}, nil
}
