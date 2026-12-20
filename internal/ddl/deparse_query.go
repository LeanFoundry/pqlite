package ddl

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// The query printer is the part of ruleutils.c that pg_get_viewdef and pg_get_ruledef use: get_query_def and what it
// calls for a SELECT, with the naming of the range table entries and their columns that decides how a column is
// written (set_deparse_for_query). A construct that this printer does not model is a feature that is not supported,
// never a guess at its text. PostgreSQL's NULL name is the empty string here: no name is empty.

// namedataLen is NAMEDATALEN.
const namedataLen = 64

// prettyIndentJoin is PRETTYINDENT_JOIN.
const prettyIndentJoin = 4

// colInfo is deparse_columns: the names of the columns of one range table entry.
type colInfo struct {
	colnames     []string // the name of each column of the entry, "" for one that is dropped or hidden
	newColnames  []string // the names the entry's column alias list has, in order
	isNewCol     []bool   // whether each of those columns was added by an alias list
	printAliases bool     // whether the column alias list is written
	parentUsing  []string // the USING names of the joins above the entry
	leftrti      int      // of a join: the range table indexes of its inputs
	rightrti     int
	leftattnos   []int // of a join: for each output column, the input column that it comes from, 0 for none
	rightattnos  []int
	usingNames   []string // of a join: the USING names it prints
}

// expandTo is expand_colnames_array_to.
func (c *colInfo) expandTo(n int) {
	for len(c.colnames) < n {
		c.colnames = append(c.colnames, "")
	}
}

// dns is deparse_namespace for a query: its range table, the names that those entries and their columns get.
type dns struct {
	q           *analyze.Query
	rtable      []*analyze.RangeTblEntry
	names       []string // the name of each entry, "" for none
	cols        []*colInfo
	uniqueUsing bool
	usingNames  []string
}

// queryState is the part of deparse_context that get_query_def makes anew for each query.
type queryState struct {
	nss             []*dns // the namespaces, the outermost query first
	varprefix       bool
	colNamesVisible bool
	inGroupBy       bool
	varInOrderBy    bool
	resultDesc      []string
	targetList      []*analyze.TargetEntry
	windowClause    []*analyze.WindowClause
	indent          int
}

func (d *dp) saveState() queryState {
	return queryState{d.nss, d.varprefix, d.colNamesVisible, d.inGroupBy, d.varInOrderBy, d.resultDesc, d.targetList, d.windowClause, d.indent}
}

func (d *dp) restoreState(s queryState) {
	d.nss, d.varprefix, d.colNamesVisible, d.inGroupBy, d.varInOrderBy = s.nss, s.varprefix, s.colNamesVisible, s.inGroupBy, s.varInOrderBy
	d.resultDesc, d.targetList, d.windowClause, d.indent = s.resultDesc, s.targetList, s.windowClause, s.indent
}

// notYetView stops the printing of a query with the 0A000 of a construct that pg_get_viewdef does not print.
func (d *dp) notYetView(what string) {
	panic(deparseError{notYet("pg_get_viewdef of " + what)})
}

// IsViewDefRefused reports whether err is the 0A000 of a view that pg_get_viewdef does not print.
func IsViewDefRefused(err error) bool {
	pe, ok := err.(*pgerr.Error)
	return ok && pe.Code == pgerr.FeatureNotSupported && strings.HasPrefix(pe.Message, "pg_get_viewdef of ")
}

// mbClip is pg_mbcliplen for UTF-8: the longest length of s up to n that ends at a character.
func mbClip(s string, n int) int {
	if n >= len(s) {
		return len(s)
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return n
}

// withBuf runs f with an empty buffer and returns what it printed; the indentation carries on.
func (d *dp) withBuf(f func()) string {
	buf := d.buf
	d.buf = nil
	f()
	s := string(d.buf)
	d.buf = buf
	return s
}

// trimSpaces is removeStringInfoSpaces.
func (d *dp) trimSpaces() {
	for len(d.buf) > 0 && d.buf[len(d.buf)-1] == ' ' {
		d.buf = d.buf[:len(d.buf)-1]
	}
}

// lastLineLen is the length of the text after the last newline of the buffer, all of it if there is none.
func (d *dp) lastLineLen() int {
	for j := len(d.buf) - 1; j >= 0; j-- {
		if d.buf[j] == '\n' {
			return len(d.buf) - j - 1
		}
	}
	return len(d.buf)
}

// innermost is the namespace of the query being printed.
func (d *dp) innermost() *dns { return d.nss[len(d.nss)-1] }

// rtableName is get_rtable_name.
func (d *dp) rtableName(rti int) string {
	n := d.innermost()
	if rti < 1 || rti > len(n.names) {
		d.check(pgerr.New(pgerr.InternalError, "bogus range table index %d", rti))
	}
	return n.names[rti-1]
}

// queryDef is get_query_def (ruleutils.c:5538): the query q, whose columns are named by resultDesc when that is not
// nil, indented from startIndent. The query is printed with the namespaces of the queries around it.
func (d *dp) queryDef(q *analyze.Query, resultDesc []string, colNamesVisible bool, startIndent int) {
	rtableSize := len(q.RTable)
	if q.HasGroupRTE {
		rtableSize--
		analyze.FlattenGroupExprs(q)
	}
	saved := d.saveState()
	defer d.restoreState(saved)
	parent := d.nss
	d.nss = append(slices.Clone(parent), d.deparseForQuery(q, parent))
	d.varprefix = len(parent) != 0 || rtableSize != 1
	d.resultDesc, d.targetList, d.windowClause = nil, nil, nil
	d.inGroupBy, d.varInOrderBy = false, false
	d.indent = startIndent
	d.colNamesVisible = colNamesVisible
	if q.CommandType != analyze.CmdSelect {
		d.notYetView("a query that is not a SELECT")
	}
	d.resultDesc = resultDesc
	d.selectQueryDef(q)
}

// deparseForQuery is set_deparse_for_query (ruleutils.c:3898).
func (d *dp) deparseForQuery(q *analyze.Query, parents []*dns) *dns {
	n := &dns{q: q, rtable: q.RTable}
	if len(q.CTEList) > 0 {
		d.notYetView("a WITH clause")
	}
	d.setRtableNames(n, parents)
	n.cols = make([]*colInfo, len(n.rtable))
	for i := range n.cols {
		n.cols[i] = &colInfo{}
	}
	if q.JoinTree != nil {
		for _, item := range q.JoinTree.FromList {
			if n.dangerousJoinUsing(item) {
				n.uniqueUsing = true
				break
			}
		}
		for _, item := range q.JoinTree.FromList {
			d.setUsingNames(n, item, nil)
		}
	}
	for i, rte := range n.rtable {
		if rte.Kind == analyze.RTEJoin {
			d.setJoinColumnNames(n, rte, n.cols[i])
		} else {
			d.setRelationColumnNames(n, rte, n.cols[i])
		}
	}
	return n
}

// setRtableNames is set_rtable_names (ruleutils.c:3601): the name of each entry, made unique among the entries of
// the query and the queries around it by a suffix _N.
func (d *dp) setRtableNames(n *dns, parents []*dns) {
	counters := map[string]int{}
	for _, p := range parents {
		for _, name := range p.names {
			if name != "" {
				counters[name] = 0
			}
		}
	}
	n.names = make([]string, len(n.rtable))
	for i, rte := range n.rtable {
		var refname string
		switch {
		case rte.Alias != nil:
			refname = rte.Alias.Name
		case rte.Kind == analyze.RTERelation:
			refname = d.class(rte.RelID).Name
		case rte.Kind == analyze.RTEJoin:
		default:
			refname = rte.Eref.Name
		}
		if refname != "" {
			if _, found := counters[refname]; found {
				l := len(refname)
				var mod string
				for {
					counters[refname]++
					for {
						mod = refname[:l] + "_" + strconv.Itoa(counters[refname])
						if len(mod) < namedataLen {
							break
						}
						l = mbClip(refname, l-1)
					}
					if _, found := counters[mod]; !found {
						break
					}
				}
				counters[mod] = 0
				refname = mod
			} else {
				counters[refname] = 0
			}
		}
		n.names[i] = refname
	}
}

// dangerousJoinUsing is has_dangerous_join_using: whether a join of the tree has a USING column that is not a plain
// Var.
func (n *dns) dangerousJoinUsing(node analyze.JoinNode) bool {
	j, ok := node.(*analyze.JoinExpr)
	if !ok {
		return false
	}
	if j.Alias == nil && len(j.UsingClause) > 0 {
		jrte := n.rtable[j.RTIndex-1]
		for i := 0; i < jrte.JoinMergedCols; i++ {
			if _, ok := jrte.JoinAliasVars[i].(*analyze.Var); !ok {
				return true
			}
		}
	}
	return n.dangerousJoinUsing(j.Larg) || n.dangerousJoinUsing(j.Rarg)
}

// colnameIsUnique is colname_is_unique.
func (n *dns) colnameIsUnique(name string, ci *colInfo) bool {
	for _, l := range [][]string{ci.colnames, ci.newColnames, ci.parentUsing, n.usingNames} {
		if slices.Contains(l, name) {
			return false
		}
	}
	return true
}

// makeColnameUnique is make_colname_unique.
func (n *dns) makeColnameUnique(name string, ci *colInfo) string {
	if n.colnameIsUnique(name, ci) {
		return name
	}
	l := len(name)
	for i := 1; ; i++ {
		var mod string
		for {
			mod = name[:l] + "_" + strconv.Itoa(i)
			if len(mod) < namedataLen {
				break
			}
			l = mbClip(name, l-1)
		}
		if n.colnameIsUnique(mod, ci) {
			return mod
		}
	}
}

// identifyJoinColumns is identify_join_columns.
func (d *dp) identifyJoinColumns(j *analyze.JoinExpr, jrte *analyze.RangeTblEntry, ci *colInfo) {
	rti := func(node analyze.JoinNode) int {
		switch x := node.(type) {
		case *analyze.RangeTblRef:
			return x.RTIndex
		case *analyze.JoinExpr:
			return x.RTIndex
		}
		d.check(pgerr.New(pgerr.InternalError, "unrecognized node type in jointree: %T", node))
		return 0
	}
	ci.leftrti, ci.rightrti = rti(j.Larg), rti(j.Rarg)
	num := len(jrte.JoinAliasVars)
	ci.leftattnos, ci.rightattnos = make([]int, num), make([]int, num)
	jcolno := 0
	for _, a := range jrte.JoinLeftCols {
		ci.leftattnos[jcolno] = int(a)
		jcolno++
	}
	for rcolno, a := range jrte.JoinRightCols {
		if rcolno < jrte.JoinMergedCols {
			ci.rightattnos[rcolno] = int(a)
		} else {
			ci.rightattnos[jcolno] = int(a)
			jcolno++
		}
	}
}

// setUsingNames is set_using_names: the names of the USING columns of the joins, and from them the names of the
// columns of their inputs.
func (d *dp) setUsingNames(n *dns, node analyze.JoinNode, parentUsing []string) {
	j, ok := node.(*analyze.JoinExpr)
	if !ok {
		return
	}
	rte := n.rtable[j.RTIndex-1]
	ci := n.cols[j.RTIndex-1]
	d.identifyJoinColumns(j, rte, ci)
	left, right := n.cols[ci.leftrti-1], n.cols[ci.rightrti-1]
	if rte.Alias == nil {
		for i := range ci.leftattnos {
			if i >= len(ci.colnames) || ci.colnames[i] == "" {
				continue
			}
			name := ci.colnames[i]
			if ci.leftattnos[i] > 0 {
				left.expandTo(ci.leftattnos[i])
				left.colnames[ci.leftattnos[i]-1] = name
			}
			if ci.rightattnos[i] > 0 {
				right.expandTo(ci.rightattnos[i])
				right.colnames[ci.rightattnos[i]-1] = name
			}
		}
	}
	if len(j.UsingClause) > 0 {
		parentUsing = slices.Clone(parentUsing)
		ci.expandTo(len(j.UsingClause))
		for i, colname := range j.UsingClause {
			if ci.colnames[i] != "" {
				colname = ci.colnames[i]
			} else {
				if rte.Alias != nil && i < len(rte.Alias.ColNames) {
					colname = rte.Alias.ColNames[i]
				}
				colname = n.makeColnameUnique(colname, ci)
				if n.uniqueUsing {
					n.usingNames = append(n.usingNames, colname)
				}
				ci.colnames[i] = colname
			}
			ci.usingNames = append(ci.usingNames, colname)
			parentUsing = append(parentUsing, colname)
			if ci.leftattnos[i] > 0 {
				left.expandTo(ci.leftattnos[i])
				left.colnames[ci.leftattnos[i]-1] = colname
			}
			if ci.rightattnos[i] > 0 {
				right.expandTo(ci.rightattnos[i])
				right.colnames[ci.rightattnos[i]-1] = colname
			}
		}
	}
	left.parentUsing, right.parentUsing = parentUsing, parentUsing
	d.setUsingNames(n, j.Larg, parentUsing)
	d.setUsingNames(n, j.Rarg, parentUsing)
}

// functionColumnNames are the column names of a function entry as expandRTE gives them with the dropped columns
// included: those of the composite type that a function returns, else the names of the entry.
func (d *dp) functionColumnNames(rte *analyze.RangeTblEntry) []string {
	var names []string
	pos := 0
	for _, f := range rte.Funcs {
		typ := analyze.ExprType(f)
		if typ == pgoid.RECORDOID {
			out := d.outColumnNames(f)
			if out == nil {
				d.notYetView("a function with a column definition list")
			}
			names = append(names, out...)
			pos += len(out)
			continue
		}
		t, err := d.Cat.Type(d.ctx, typ)
		d.check(err)
		if t != nil && t.Typtype == 'c' {
			attrs, err := d.Cat.Attributes(d.ctx, t.Relid)
			d.check(err)
			for _, a := range attrs {
				if a.IsDropped {
					names = append(names, "")
				} else {
					names = append(names, a.Name)
				}
			}
			pos += len(attrs)
		} else {
			if pos >= len(rte.Eref.ColNames) {
				d.check(pgerr.New(pgerr.InternalError, "deparse: a function entry has no name for its column %d", pos+1))
			}
			names = append(names, rte.Eref.ColNames[pos])
			pos++
		}
	}
	if rte.FuncOrdinality {
		names = append(names, "ordinality")
	}
	return names
}

// outColumnNames are the columns of the record that the call f returns when the function has OUT parameters, nil
// for any other function that returns a record.
func (d *dp) outColumnNames(f analyze.Expr) []string {
	fe, ok := f.(*analyze.FuncExpr)
	if !ok {
		return nil
	}
	proc, err := d.Cat.Proc(d.ctx, fe.FuncID)
	d.check(err)
	if proc == nil {
		return nil
	}
	return analyze.OutColumnNames(proc)
}

// setRelationColumnNames is set_relation_column_names.
func (d *dp) setRelationColumnNames(n *dns, rte *analyze.RangeTblEntry, ci *colInfo) {
	var real []string
	switch {
	case rte.Kind == analyze.RTERelation:
		attrs, err := d.Cat.Attributes(d.ctx, rte.RelID)
		d.check(err)
		for _, a := range attrs {
			if a.IsDropped {
				real = append(real, "")
			} else {
				real = append(real, a.Name)
			}
		}
	case rte.Kind == analyze.RTEFunction && len(rte.Funcs) > 0 && rte.TableFunc == nil:
		real = d.functionColumnNames(rte)
	default:
		real = slices.Clone(rte.Eref.ColNames)
	}
	ci.expandTo(len(real))
	newColnames := make([]string, 0, len(real))
	isNew := make([]bool, 0, len(real))
	noldcolumns := len(rte.Eref.ColNames)
	changedAny := false
	for i, realName := range real {
		colname := ci.colnames[i]
		if realName == "" {
			continue
		}
		if colname == "" {
			if rte.Alias != nil && i < len(rte.Alias.ColNames) {
				colname = rte.Alias.ColNames[i]
			} else {
				colname = realName
			}
			colname = n.makeColnameUnique(colname, ci)
			ci.colnames[i] = colname
		}
		newColnames = append(newColnames, colname)
		isNew = append(isNew, i >= noldcolumns)
		if colname != realName {
			changedAny = true
		}
	}
	ci.newColnames, ci.isNewCol = newColnames, isNew
	switch {
	case rte.Kind == analyze.RTERelation:
		ci.printAliases = changedAny
	case rte.Kind == analyze.RTEFunction && rte.TableFunc != nil:
		ci.printAliases = false // the column names are part of the JSON_TABLE
	case rte.Kind == analyze.RTEFunction:
		ci.printAliases = true
	case rte.Alias != nil && len(rte.Alias.ColNames) > 0:
		ci.printAliases = true
	default:
		ci.printAliases = changedAny
	}
}

// setJoinColumnNames is set_join_column_names.
func (d *dp) setJoinColumnNames(n *dns, rte *analyze.RangeTblEntry, ci *colInfo) {
	left, right := n.cols[ci.leftrti-1], n.cols[ci.rightrti-1]
	noldcolumns := len(rte.Eref.ColNames)
	ci.expandTo(noldcolumns)
	changedAny := false
	for i := len(ci.usingNames); i < noldcolumns; i++ {
		colname := ci.colnames[i]
		var realName string
		switch {
		case ci.leftattnos[i] > 0:
			realName = left.colnames[ci.leftattnos[i]-1]
		case ci.rightattnos[i] > 0:
			realName = right.colnames[ci.rightattnos[i]-1]
		default:
			realName = rte.Eref.ColNames[i]
		}
		if realName == "" {
			ci.colnames[i] = ""
			continue
		}
		if rte.Alias == nil {
			ci.colnames[i] = realName
			continue
		}
		if colname == "" {
			if i < len(rte.Alias.ColNames) {
				colname = rte.Alias.ColNames[i]
			} else {
				colname = realName
			}
			colname = n.makeColnameUnique(colname, ci)
			ci.colnames[i] = colname
		}
		if colname != realName {
			changedAny = true
		}
	}
	nnew := len(left.newColnames) + len(right.newColnames) - len(ci.usingNames)
	ci.newColnames, ci.isNewCol = make([]string, nnew), make([]bool, nnew)
	leftMerged, rightMerged := map[int]bool{}, map[int]bool{}
	i, j := 0, 0
	for i < noldcolumns && ci.leftattnos[i] != 0 && ci.rightattnos[i] != 0 {
		ci.newColnames[j] = ci.colnames[i]
		if ci.leftattnos[i] > 0 {
			leftMerged[ci.leftattnos[i]] = true
		}
		if ci.rightattnos[i] > 0 {
			rightMerged[ci.rightattnos[i]] = true
		}
		i++
		j++
	}
	side := func(child *colInfo, merged map[int]bool, attnos []int) {
		ic := 0
		for jc := range child.newColnames {
			childName := child.newColnames[jc]
			if !child.isNewCol[jc] {
				for ic < len(child.colnames) && child.colnames[ic] == "" {
					ic++
				}
				if ic >= len(child.colnames) {
					d.check(pgerr.New(pgerr.InternalError, "deparse: a join has fewer columns than its input"))
				}
				ic++
				if merged[ic] {
					continue
				}
				for i < len(ci.colnames) && ci.colnames[i] == "" {
					i++
				}
				if i >= len(ci.colnames) || attnos[i] != ic {
					d.check(pgerr.New(pgerr.InternalError, "deparse: the columns of a join do not match those of its input"))
				}
				ci.newColnames[j] = ci.colnames[i]
				i++
			} else {
				if rte.Alias != nil {
					ci.newColnames[j] = n.makeColnameUnique(childName, ci)
					if ci.newColnames[j] != childName {
						changedAny = true
					}
				} else {
					ci.newColnames[j] = childName
				}
			}
			ci.isNewCol[j] = child.isNewCol[jc]
			j++
		}
	}
	side(left, leftMerged, ci.leftattnos)
	side(right, rightMerged, ci.rightattnos)
	ci.printAliases = rte.Alias != nil && changedAny
}

// getVariable is get_variable (ruleutils.c:7469): the column that v names, written as the query names it. The result
// is the name of the column, and false for a whole-row reference, which has none.
func (d *dp) getVariable(v *analyze.Var, levelsup int, topLevel bool) (string, bool) {
	netlevelsup := v.LevelsUp + levelsup
	if netlevelsup >= len(d.nss) {
		d.check(pgerr.New(pgerr.InternalError, "bogus varlevelsup: %d offset %d", v.LevelsUp, levelsup))
	}
	dpns := d.nss[len(d.nss)-1-netlevelsup]
	varno, varattno := v.RT, v.Att
	if v.RTSyn > 0 {
		varno, varattno = v.RTSyn, v.AttSyn
	}
	if varno < 1 || varno > len(dpns.rtable) {
		d.check(pgerr.New(pgerr.InternalError, "bogus varno: %d", varno))
	}
	rte := dpns.rtable[varno-1]
	refname := dpns.names[varno-1]
	ci := dpns.cols[varno-1]
	attnum := varattno
	if rte.Kind == analyze.RTEJoin && rte.Alias == nil && attnum > 0 {
		if alias, ok := rte.JoinAliasVars[attnum-1].(*analyze.Var); ok {
			return d.getVariable(alias, v.LevelsUp+levelsup, topLevel)
		}
	}
	var attname string
	hasName := true
	switch {
	case attnum == 0:
		hasName = false
	case attnum > 0:
		if int(attnum) > len(ci.colnames) {
			d.check(pgerr.New(pgerr.InternalError, "invalid attnum %d for relation \"%s\"", attnum, rte.Eref.Name))
		}
		attname = ci.colnames[attnum-1]
		if attname == "" {
			attname = "?dropped?column?"
		}
	default:
		attname = systemColumnNames[-attnum-1]
	}
	needPrefix := d.varprefix || !hasName || v.ReturningType != 0
	if d.varInOrderBy && !d.inGroupBy && !needPrefix {
		colno := 0
		for _, tle := range d.targetList {
			if tle.ResJunk {
				continue
			}
			colno++
			colname := d.resultName(colno, tle)
			if colname != "" && colname == attname && !analyze.ExprEqual(v, tle.Expr) {
				needPrefix = true
				break
			}
		}
	}
	if refname != "" && needPrefix {
		d.w(analyze.QuoteIdentifier(refname) + ".")
	}
	if hasName {
		d.w(analyze.QuoteIdentifier(attname))
	} else {
		d.w("*")
		if topLevel {
			d.w("::" + d.typeName(v.Type, v.TypMod))
		}
	}
	return attname, hasName
}

// resultName is the name of the output column colno: the one that the result descriptor gives, else the one of the
// target entry.
func (d *dp) resultName(colno int, tle *analyze.TargetEntry) string {
	if d.resultDesc != nil && colno <= len(d.resultDesc) {
		return d.resultDesc[colno-1]
	}
	return tle.ResName
}

// selectQueryDef is get_select_query_def (ruleutils.c:5750).
func (d *dp) selectQueryDef(q *analyze.Query) {
	d.targetList, d.windowClause = q.TargetList, q.WindowClause
	forceColno := false
	if q.SetOperations != nil {
		d.setopQuery(q.SetOperations, q)
		forceColno = true
	} else {
		d.basicSelectQuery(q)
	}
	if len(q.SortClause) > 0 {
		d.keyword(" ORDER BY ", -prettyIndentStd, prettyIndentStd, 1)
		d.orderBy(q.SortClause, q.TargetList, forceColno)
	}
	if q.LimitOffset != nil {
		d.keyword(" OFFSET ", -prettyIndentStd, prettyIndentStd, 0)
		d.expr(q.LimitOffset, false)
	}
	if q.LimitCount != nil {
		if q.LimitOption == 1 {
			d.keyword(" FETCH FIRST ", -prettyIndentStd, prettyIndentStd, 0)
			d.w("(")
			d.expr(q.LimitCount, false)
			d.w(") ROWS WITH TIES")
		} else {
			d.keyword(" LIMIT ", -prettyIndentStd, prettyIndentStd, 0)
			if c, ok := q.LimitCount.(*analyze.Const); ok && c.IsNull {
				d.w("ALL")
			} else {
				d.expr(q.LimitCount, false)
			}
		}
	}
	if q.HasForUpdate {
		for _, rc := range q.RowMarks {
			if rc.PushedDown {
				continue
			}
			switch rc.Strength {
			case 1:
				d.keyword(" FOR KEY SHARE", -prettyIndentStd, prettyIndentStd, 0)
			case 2:
				d.keyword(" FOR SHARE", -prettyIndentStd, prettyIndentStd, 0)
			case 3:
				d.keyword(" FOR NO KEY UPDATE", -prettyIndentStd, prettyIndentStd, 0)
			case 4:
				d.keyword(" FOR UPDATE", -prettyIndentStd, prettyIndentStd, 0)
			default:
				d.check(pgerr.New(pgerr.InternalError, "unrecognized LockClauseStrength %d", rc.Strength))
			}
			d.w(" OF " + analyze.QuoteIdentifier(d.rtableName(rc.RTI)))
			switch rc.WaitPolicy {
			case 2:
				d.w(" NOWAIT")
			case 1:
				d.w(" SKIP LOCKED")
			}
		}
	}
}

// simpleValuesRTE is get_simple_values_rte: the VALUES entry that a query consists of and prints as a VALUES list.
func (d *dp) simpleValuesRTE(q *analyze.Query) *analyze.RangeTblEntry {
	var result *analyze.RangeTblEntry
	for _, rte := range q.RTable {
		switch {
		case rte.Kind == analyze.RTEValues && rte.InFromCl:
			if result != nil {
				return nil
			}
			result = rte
		case rte.Kind == analyze.RTERelation && !rte.InFromCl:
		default:
			return nil
		}
	}
	if result == nil {
		return nil
	}
	if len(q.TargetList) != len(result.Eref.ColNames) {
		return nil
	}
	for i, tle := range q.TargetList {
		if tle.ResJunk {
			return nil
		}
		colname := d.resultName(i+1, tle)
		if colname == "" || colname != result.Eref.ColNames[i] {
			return nil
		}
	}
	return result
}

// valuesDef is get_values_def.
func (d *dp) valuesDef(lists [][]analyze.Expr) {
	d.w("VALUES ")
	for i, row := range lists {
		if i > 0 {
			d.w(", ")
		}
		d.w("(")
		for j, col := range row {
			if j > 0 {
				d.w(",")
			}
			d.exprToplevel(col, false)
		}
		d.w(")")
	}
}

// exprToplevel is get_rule_expr_toplevel: a Var is written as a column of the result.
func (d *dp) exprToplevel(e analyze.Expr, showImplicit bool) {
	if v, ok := e.(*analyze.Var); ok {
		d.getVariable(v, 0, true)
		return
	}
	d.expr(e, showImplicit)
}

// basicSelectQuery is get_basic_select_query (ruleutils.c:5926).
func (d *dp) basicSelectQuery(q *analyze.Query) {
	if d.pretty() {
		d.indent += prettyIndentStd
		d.w(" ")
	}
	if v := d.simpleValuesRTE(q); v != nil {
		d.valuesDef(v.ValuesLists)
		return
	}
	d.w("SELECT")
	if len(q.DistinctClause) > 0 {
		if q.HasDistinctOn {
			d.w(" DISTINCT ON (")
			for i, srt := range q.DistinctClause {
				if i > 0 {
					d.w(", ")
				}
				d.sortGroupClause(srt.TLESortGroupRef, q.TargetList, false)
			}
			d.w(")")
		} else {
			d.w(" DISTINCT")
		}
	}
	d.targetListDef(q.TargetList)
	d.fromClause(q, " FROM ")
	if q.JoinTree.Quals != nil {
		d.keyword(" WHERE ", -prettyIndentStd, prettyIndentStd, 1)
		d.expr(q.JoinTree.Quals, false)
	}
	if len(q.GroupClause) > 0 || len(q.GroupingSets) > 0 {
		d.keyword(" GROUP BY ", -prettyIndentStd, prettyIndentStd, 1)
		if q.GroupDistinct {
			d.w("DISTINCT ")
		}
		save := d.inGroupBy
		d.inGroupBy = true
		if len(q.GroupingSets) == 0 {
			for i, grp := range q.GroupClause {
				if i > 0 {
					d.w(", ")
				}
				d.sortGroupClause(grp.TLESortGroupRef, q.TargetList, false)
			}
		} else {
			for i, gs := range q.GroupingSets {
				if i > 0 {
					d.w(", ")
				}
				d.groupingSet(gs, q.TargetList, true)
			}
		}
		d.inGroupBy = save
	}
	if q.HavingQual != nil {
		d.keyword(" HAVING ", -prettyIndentStd, prettyIndentStd, 0)
		d.expr(q.HavingQual, false)
	}
	if len(q.WindowClause) > 0 {
		d.windowClauseDef(q)
	}
}

// targetListDef is get_target_list (ruleutils.c:6051): the output columns, each with the name that the result gives
// it unless the column is written under that name already, wrapped as the wrap column says.
func (d *dp) targetListDef(tl []*analyze.TargetEntry) {
	sep := " "
	colno := 0
	lastWasMultiline := false
	for _, tle := range tl {
		if tle.ResJunk {
			continue
		}
		d.w(sep)
		sep = ", "
		colno++
		target := d.withBuf(func() {
			var attname string
			hasAtt := false
			if v, ok := tle.Expr.(*analyze.Var); ok {
				attname, hasAtt = d.getVariable(v, 0, true)
			} else {
				d.expr(tle.Expr, true)
				if !d.colNamesVisible {
					attname, hasAtt = "?column?", true
				}
			}
			if colname := d.resultName(colno, tle); colname != "" {
				if !hasAtt || attname != colname {
					d.w(" AS " + analyze.QuoteIdentifier(colname))
				}
			}
		})
		if d.pretty() && d.wrapColumn >= 0 {
			leading := -1
			if strings.HasPrefix(target, "\n") {
				leading = 0
			}
			if leading >= 0 {
				d.trimSpaces()
			} else if colno > 1 && (d.lastLineLen()+len(target) > d.wrapColumn || lastWasMultiline) {
				d.keyword("", -prettyIndentStd, prettyIndentStd, prettyIndentVar)
			}
			lastWasMultiline = strings.Contains(target[leading+1:], "\n")
		}
		d.buf = append(d.buf, target...)
	}
}

// setopQuery is get_setop_query (ruleutils.c:6200).
func (d *dp) setopQuery(node analyze.SetOpNode, q *analyze.Query) {
	switch n := node.(type) {
	case *analyze.RangeTblRef:
		sub := q.RTable[n.RTIndex-1].Subquery
		needParen := len(sub.CTEList) > 0 || len(sub.SortClause) > 0 || len(sub.RowMarks) > 0 ||
			sub.LimitOffset != nil || sub.LimitCount != nil || sub.SetOperations != nil
		if needParen {
			d.w("(")
		}
		d.queryDef(sub, d.resultDesc, d.colNamesVisible, d.indent)
		if needParen {
			d.w(")")
		}
	case *analyze.SetOperationStmt:
		needParen := false
		if lop, ok := n.Larg.(*analyze.SetOperationStmt); ok {
			needParen = n.Op != lop.Op || n.All != lop.All
		}
		subindent := 0
		if needParen {
			d.w("(")
			subindent = prettyIndentStd
			d.keyword("", subindent, 0, 0)
		}
		d.setopQuery(n.Larg, q)
		switch {
		case needParen:
			d.keyword(") ", -subindent, 0, 0)
		case d.pretty():
			d.keyword("", -subindent, 0, 0)
		default:
			d.w(" ")
		}
		switch n.Op {
		case 1:
			d.w("UNION ")
		case 2:
			d.w("INTERSECT ")
		case 3:
			d.w("EXCEPT ")
		default:
			d.check(pgerr.New(pgerr.InternalError, "unrecognized set op: %d", n.Op))
		}
		if n.All {
			d.w("ALL ")
		}
		_, needParen = n.Rarg.(*analyze.SetOperationStmt)
		if needParen {
			d.w("(")
			subindent = prettyIndentStd
		} else {
			subindent = 0
		}
		d.keyword("", subindent, 0, 0)
		save := d.colNamesVisible
		d.colNamesVisible = false
		d.setopQuery(n.Rarg, q)
		d.colNamesVisible = save
		if d.pretty() {
			d.indent -= subindent
		}
		if needParen {
			d.keyword(")", 0, 0, 0)
		}
	default:
		d.check(pgerr.New(pgerr.InternalError, "unrecognized node type: %T", node))
	}
}

// sortGroupTLE is get_sortgroupref_tle.
func (d *dp) sortGroupTLE(ref int, tl []*analyze.TargetEntry) *analyze.TargetEntry {
	for _, tle := range tl {
		if tle.SortGroupRef == ref {
			return tle
		}
	}
	d.check(pgerr.New(pgerr.InternalError, "ORDER/GROUP BY expression not found in targetlist"))
	return nil
}

// sortGroupClause is get_rule_sortgroupclause (ruleutils.c:6256): the expression that a sort or group item refers
// to, which is returned.
func (d *dp) sortGroupClause(ref int, tl []*analyze.TargetEntry, forceColno bool) analyze.Expr {
	tle := d.sortGroupTLE(ref, tl)
	e := tle.Expr
	switch n := e.(type) {
	case nil:
	case *analyze.Const:
		if forceColno {
			d.w(strconv.Itoa(int(tle.ResNo)))
		} else {
			d.constant(n, 1)
		}
	case *analyze.Var:
		if forceColno {
			d.w(strconv.Itoa(int(tle.ResNo)))
		} else {
			save := d.varInOrderBy
			d.varInOrderBy = true
			d.getVariable(n, 0, false)
			d.varInOrderBy = save
		}
	default:
		if forceColno {
			d.w(strconv.Itoa(int(tle.ResNo)))
			return e
		}
		_, isFunc := e.(*analyze.FuncExpr)
		_, isAgg := e.(*analyze.Aggref)
		_, isWin := e.(*analyze.WindowFunc)
		_, isJson := e.(*analyze.JsonConstructorExpr)
		needParen := d.paren() || isFunc || isAgg || isWin || isJson
		if needParen {
			d.w("(")
		}
		d.expr(e, true)
		if needParen {
			d.w(")")
		}
	}
	return e
}

// groupingSet is get_rule_groupingset.
func (d *dp) groupingSet(gs *analyze.GroupingSet, tl []*analyze.TargetEntry, omitParens bool) {
	omitChildParens := true
	switch gs.Kind {
	case analyze.GroupingSetEmpty:
		d.w("()")
		return
	case analyze.GroupingSetSimple:
		paren := !omitParens || len(gs.Refs) != 1
		if paren {
			d.w("(")
		}
		for i, ref := range gs.Refs {
			if i > 0 {
				d.w(", ")
			}
			d.sortGroupClause(ref, tl, false)
		}
		if paren {
			d.w(")")
		}
		return
	case analyze.GroupingSetRollup:
		d.w("ROLLUP(")
	case analyze.GroupingSetCube:
		d.w("CUBE(")
	case analyze.GroupingSetSets:
		d.w("GROUPING SETS (")
		omitChildParens = false
	}
	for i, c := range gs.Content {
		if i > 0 {
			d.w(", ")
		}
		d.groupingSet(c, tl, omitChildParens)
	}
	d.w(")")
}

// orderBy is get_rule_orderby (ruleutils.c:6355): the sort items, each with its direction unless that is the
// default of the type's btree operator class.
func (d *dp) orderBy(list []*analyze.SortGroupClause, tl []*analyze.TargetEntry, forceColno bool) {
	for i, srt := range list {
		if i > 0 {
			d.w(", ")
		}
		sortExpr := d.sortGroupClause(srt.TLESortGroupRef, tl, forceColno)
		typ := analyze.ExprType(sortExpr)
		lt, gt, err := d.analyzer().SortOperators(d.ctx, typ)
		d.check(err)
		switch srt.SortOp {
		case lt:
			if srt.NullsFirst {
				d.w(" NULLS FIRST")
			}
		case gt:
			d.w(" DESC")
			if !srt.NullsFirst {
				d.w(" NULLS LAST")
			}
		default:
			d.w(" USING " + d.operatorName(srt.SortOp))
			if srt.NullsFirst {
				d.w(" NULLS FIRST")
			} else {
				d.w(" NULLS LAST")
			}
		}
	}
}

// windowClauseDef is get_rule_windowclause: the named windows.
func (d *dp) windowClauseDef(q *analyze.Query) {
	first := true
	for _, wc := range q.WindowClause {
		if wc.Name == "" {
			continue
		}
		if first {
			d.keyword(" WINDOW ", -prettyIndentStd, prettyIndentStd, 1)
			first = false
		} else {
			d.w(", ")
		}
		d.w(analyze.QuoteIdentifier(wc.Name) + " AS ")
		d.windowSpec(wc, q.TargetList)
	}
}

// windowSpec is get_rule_windowspec.
func (d *dp) windowSpec(wc *analyze.WindowClause, tl []*analyze.TargetEntry) {
	d.w("(")
	needSpace := false
	if wc.RefName != "" {
		d.w(analyze.QuoteIdentifier(wc.RefName))
		needSpace = true
	}
	if len(wc.PartitionClause) > 0 && wc.RefName == "" {
		if needSpace {
			d.w(" ")
		}
		d.w("PARTITION BY ")
		for i, grp := range wc.PartitionClause {
			if i > 0 {
				d.w(", ")
			}
			d.sortGroupClause(grp.TLESortGroupRef, tl, false)
		}
		needSpace = true
	}
	if len(wc.OrderClause) > 0 && !wc.CopiedOrder {
		if needSpace {
			d.w(" ")
		}
		d.w("ORDER BY ")
		d.orderBy(wc.OrderClause, tl, false)
		needSpace = true
	}
	if wc.FrameOptions&frameNonDefault != 0 {
		if needSpace {
			d.w(" ")
		}
		d.windowFrame(wc)
	}
	d.w(")")
}

// The FRAMEOPTION_* bits of parsenodes.h.
const (
	frameNonDefault            = 0x00001
	frameRange                 = 0x00002
	frameRows                  = 0x00004
	frameGroups                = 0x00008
	frameBetween               = 0x00010
	frameStartUnboundedPrec    = 0x00020
	frameEndUnboundedFollowing = 0x00100
	frameStartCurrentRow       = 0x00200
	frameEndCurrentRow         = 0x00400
	frameStartOffsetPreceding  = 0x00800
	frameEndOffsetPreceding    = 0x01000
	frameStartOffsetFollowing  = 0x02000
	frameEndOffsetFollowing    = 0x04000
	frameExcludeCurrentRow     = 0x08000
	frameExcludeGroup          = 0x10000
	frameExcludeTies           = 0x20000
	frameStartOffset           = frameStartOffsetPreceding | frameStartOffsetFollowing
	frameEndOffset             = frameEndOffsetPreceding | frameEndOffsetFollowing
)

// windowFrame is get_window_frame_options.
func (d *dp) windowFrame(wc *analyze.WindowClause) {
	o := wc.FrameOptions
	switch {
	case o&frameRange != 0:
		d.w("RANGE ")
	case o&frameRows != 0:
		d.w("ROWS ")
	case o&frameGroups != 0:
		d.w("GROUPS ")
	}
	if o&frameBetween != 0 {
		d.w("BETWEEN ")
	}
	switch {
	case o&frameStartUnboundedPrec != 0:
		d.w("UNBOUNDED PRECEDING ")
	case o&frameStartCurrentRow != 0:
		d.w("CURRENT ROW ")
	case o&frameStartOffset != 0:
		d.expr(wc.StartOffset, false)
		if o&frameStartOffsetPreceding != 0 {
			d.w(" PRECEDING ")
		} else {
			d.w(" FOLLOWING ")
		}
	}
	if o&frameBetween != 0 {
		d.w("AND ")
		switch {
		case o&frameEndUnboundedFollowing != 0:
			d.w("UNBOUNDED FOLLOWING ")
		case o&frameEndCurrentRow != 0:
			d.w("CURRENT ROW ")
		case o&frameEndOffset != 0:
			d.expr(wc.EndOffset, false)
			if o&frameEndOffsetPreceding != 0 {
				d.w(" PRECEDING ")
			} else {
				d.w(" FOLLOWING ")
			}
		}
	}
	switch {
	case o&frameExcludeCurrentRow != 0:
		d.w("EXCLUDE CURRENT ROW ")
	case o&frameExcludeGroup != 0:
		d.w("EXCLUDE GROUP ")
	case o&frameExcludeTies != 0:
		d.w("EXCLUDE TIES ")
	}
	d.buf = d.buf[:len(d.buf)-1]
}

// fromClause is get_from_clause (ruleutils.c:9628): the FROM items of the query, the first after prefix; with a
// wrap column the next ones go on a line of their own when they do not fit.
func (d *dp) fromClause(q *analyze.Query, prefix string) {
	first := true
	for _, item := range q.JoinTree.FromList {
		if r, ok := item.(*analyze.RangeTblRef); ok && !q.RTable[r.RTIndex-1].InFromCl {
			continue
		}
		if first {
			d.keyword(prefix, -prettyIndentStd, prettyIndentStd, 2)
			first = false
			d.fromClauseItem(item, q)
			continue
		}
		d.w(", ")
		itembuf := d.withBuf(func() { d.fromClauseItem(item, q) })
		if d.pretty() && d.wrapColumn >= 0 {
			if strings.HasPrefix(itembuf, "\n") {
				d.trimSpaces()
			} else if d.lastLineLen()+len(itembuf) > d.wrapColumn {
				d.keyword("", -prettyIndentStd, prettyIndentStd, prettyIndentVar)
			}
		}
		d.buf = append(d.buf, itembuf...)
	}
}

// funcCall is get_rule_expr_funccall: a function call in FROM, or a CAST of anything else.
func (d *dp) funcCall(e analyze.Expr, showImplicit bool) {
	if looksLikeFunction(e) {
		d.expr(e, showImplicit)
		return
	}
	d.w("CAST(")
	d.expr(e, false)
	d.w(" AS " + d.typeName(analyze.ExprType(e), analyze.ExprTypMod(e)) + ")")
}

// fromClauseItem is get_from_clause_item (ruleutils.c:9686).
func (d *dp) fromClauseItem(node analyze.JoinNode, q *analyze.Query) {
	dpns := d.innermost()
	switch n := node.(type) {
	case *analyze.RangeTblRef:
		rte := q.RTable[n.RTIndex-1]
		ci := dpns.cols[n.RTIndex-1]
		if rte.Lateral {
			d.w("LATERAL ")
		}
		switch rte.Kind {
		case analyze.RTERelation:
			if !rte.Inh {
				d.w("ONLY ")
			}
			d.w(d.relationName(rte.RelID))
		case analyze.RTESubquery:
			d.w("(")
			d.queryDef(rte.Subquery, nil, true, d.indent)
			d.w(")")
		case analyze.RTEFunction:
			d.functionRTE(rte)
		case analyze.RTEValues:
			d.w("(")
			d.valuesDef(rte.ValuesLists)
			d.w(")")
		default:
			d.notYetView("a range table entry of kind " + strconv.Itoa(int(rte.Kind)))
		}
		d.rteAlias(rte, n.RTIndex, false)
		d.columnAliasList(ci)
	case *analyze.JoinExpr:
		ci := dpns.cols[n.RTIndex-1]
		_, rarg := n.Rarg.(*analyze.RangeTblRef)
		rj, rjoin := n.Rarg.(*analyze.JoinExpr)
		needParenOnRight := d.paren() && !rarg && !(rjoin && rj.Alias != nil)
		if d.noParen() || n.Alias != nil {
			d.w("(")
		}
		d.fromClauseItem(n.Larg, q)
		switch n.JoinType {
		case analyze.JoinInner:
			if n.Quals != nil {
				d.keyword(" JOIN ", -prettyIndentStd, prettyIndentStd, prettyIndentJoin)
			} else {
				d.keyword(" CROSS JOIN ", -prettyIndentStd, prettyIndentStd, prettyIndentJoin)
			}
		case analyze.JoinLeft:
			d.keyword(" LEFT JOIN ", -prettyIndentStd, prettyIndentStd, prettyIndentJoin)
		case analyze.JoinFull:
			d.keyword(" FULL JOIN ", -prettyIndentStd, prettyIndentStd, prettyIndentJoin)
		case analyze.JoinRight:
			d.keyword(" RIGHT JOIN ", -prettyIndentStd, prettyIndentStd, prettyIndentJoin)
		default:
			d.check(pgerr.New(pgerr.InternalError, "unrecognized join type: %d", n.JoinType))
		}
		if needParenOnRight {
			d.w("(")
		}
		d.fromClauseItem(n.Rarg, q)
		if needParenOnRight {
			d.w(")")
		}
		switch {
		case len(n.UsingClause) > 0:
			d.w(" USING (")
			for i, name := range ci.usingNames {
				if i > 0 {
					d.w(", ")
				}
				d.w(analyze.QuoteIdentifier(name))
			}
			d.w(")")
			if n.JoinUsingAlias != nil {
				d.w(" AS " + analyze.QuoteIdentifier(n.JoinUsingAlias.Name))
			}
		case n.Quals != nil:
			d.w(" ON ")
			if d.noParen() {
				d.w("(")
			}
			d.expr(n.Quals, false)
			if d.noParen() {
				d.w(")")
			}
		case n.JoinType != analyze.JoinInner:
			d.w(" ON TRUE")
		}
		if d.noParen() || n.Alias != nil {
			d.w(")")
		}
		if n.Alias != nil {
			d.w(" " + analyze.QuoteIdentifier(d.rtableName(n.RTIndex)))
			d.columnAliasList(ci)
		}
	default:
		d.check(pgerr.New(pgerr.InternalError, "unrecognized node type: %T", node))
	}
}

// functionRTE is the RTE_FUNCTION arm of get_from_clause_item.
func (d *dp) functionRTE(rte *analyze.RangeTblEntry) {
	if rte.TableFunc != nil {
		d.jsonTable(rte)
		return
	}
	for _, f := range rte.Funcs {
		if analyze.ExprType(f) == pgoid.RECORDOID && d.outColumnNames(f) == nil {
			d.notYetView("a function with a column definition list")
		}
	}
	if len(rte.Funcs) == 1 {
		d.funcCall(rte.Funcs[0], true)
	} else {
		allUnnest := true
		for _, f := range rte.Funcs {
			if fe, ok := f.(*analyze.FuncExpr); !ok || fe.FuncID != pgoid.F_UNNEST_ANYARRAY {
				allUnnest = false
				break
			}
		}
		if allUnnest {
			var all []analyze.Expr
			for _, f := range rte.Funcs {
				all = append(all, f.(*analyze.FuncExpr).Args...)
			}
			d.w("UNNEST(")
			d.exprList(all, true)
			d.w(")")
		} else {
			d.w("ROWS FROM(")
			for i, f := range rte.Funcs {
				if i > 0 {
					d.w(", ")
				}
				d.funcCall(f, true)
			}
			d.w(")")
		}
	}
	if rte.FuncOrdinality {
		d.w(" WITH ORDINALITY")
	}
}

// jsonTable is get_json_table (ruleutils.c:12314): the text of a JSON_TABLE in FROM. Funcs[0] of the entry is the
// document, the JsonExpr that jexpr is in PostgreSQL.
func (d *dp) jsonTable(rte *analyze.RangeTblEntry) {
	tf := rte.TableFunc
	if len(tf.ColNames) != len(rte.ColTypes) {
		d.notYetView("a JSON_TABLE stored by an older pqlite build")
	}
	doc := rte.Funcs[0].(*analyze.JsonExpr)
	root := &tf.Plans[tf.Root]
	d.w("JSON_TABLE(")
	if d.pretty() {
		d.indent += prettyIndentVar
	}
	d.keyword("", 0, 0, 0)
	d.expr(doc.Formatted, true)
	d.w(", ")
	d.jsonPathConst(root.Path)
	d.w(" AS " + analyze.QuoteIdentifier(root.Name))
	if len(doc.PassingValues) > 0 {
		d.w(" ")
		d.keyword("PASSING ", 0, 0, 0)
		if d.pretty() {
			d.indent += prettyIndentVar
		}
		for i, v := range doc.PassingValues {
			if i > 0 {
				d.w(", ")
			}
			d.keyword("", 0, 0, 0)
			d.expr(v, false)
			d.w(" AS " + analyze.QuoteIdentifier(doc.PassingNames[i]))
		}
		if d.pretty() {
			d.indent -= prettyIndentVar
		}
	}
	d.jsonTableColumns(rte, root)
	if doc.OnError != nil && doc.OnError.Type != analyze.JsonBehEmptyArray {
		d.jsonBehavior(doc.OnError, "ERROR")
	}
	if d.pretty() {
		d.indent -= prettyIndentVar
	}
	d.keyword(")", 0, 0, 0)
}

// jsonPathConst prints the jsonpath constant that a path of the plan stands for, as get_const_expr does.
func (d *dp) jsonPathConst(path string) {
	d.constant(&analyze.Const{Type: pgoid.JSONPATHOID, TypMod: -1, Val: path}, -1)
}

// jsonTableColumns is get_json_table_columns (ruleutils.c:12208): COLUMNS ( ... ) of one path scan, with the scans
// below it.
func (d *dp) jsonTableColumns(rte *analyze.RangeTblEntry, scan *analyze.JsonTablePlan) {
	tf := rte.TableFunc
	d.w(" ")
	d.keyword("COLUMNS (", 0, 0, 0)
	if d.pretty() {
		d.indent += prettyIndentVar
	}
	if scan.ColMin >= 0 {
		for i := scan.ColMin; i <= scan.ColMax; i++ {
			if i > scan.ColMin {
				d.w(", ")
			}
			d.keyword("", 0, 0, 0)
			d.w(analyze.QuoteIdentifier(tf.ColNames[i]) + " ")
			if tf.ColExprs[i] == 0 {
				d.w("FOR ORDINALITY")
				continue
			}
			// A column of a domain over integer that is EXISTS is the JsonExpr under a CoerceToDomain.
			colExpr := rte.Funcs[tf.ColExprs[i]]
			if c, ok := colExpr.(*analyze.CoerceToDomain); ok {
				colExpr = c.Arg
			}
			col, ok := colExpr.(*analyze.JsonExpr)
			if !ok {
				d.check(pgerr.New(pgerr.InternalError, "deparse: the column %q of a JSON_TABLE is a %T", tf.ColNames[i], colExpr))
			}
			typ := rte.ColTypes[i]
			d.w(d.typeName(typ, rte.ColTypMods[i]))
			def := analyze.JsonBehNull
			switch col.Op {
			case analyze.JsonOpExists:
				d.w(" EXISTS")
				def = analyze.JsonBehFalse
			case analyze.JsonOpQuery:
				t, err := d.Cat.Type(d.ctx, typ)
				d.check(err)
				if t == nil {
					d.check(pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", typ))
				}
				if t.Category == 'S' {
					if col.Format != nil && col.Format.Type == analyze.JsonFormatJSONB {
						d.w(" FORMAT JSONB")
					} else {
						d.w(" FORMAT JSON")
					}
				}
			}
			d.w(" PATH ")
			if c, ok := col.PathSpec.(*analyze.Const); ok {
				d.constant(c, -1)
			} else {
				d.expr(col.PathSpec, true)
			}
			d.jsonExprOptions(col, def)
		}
	}
	if scan.Child >= 0 {
		d.jsonTableNestedColumns(rte, &tf.Plans[scan.Child], scan.ColMin >= 0)
	}
	if d.pretty() {
		d.indent -= prettyIndentVar
	}
	d.keyword(")", 0, 0, 0)
}

// jsonTableNestedColumns is get_json_table_nested_columns (ruleutils.c:12176): the NESTED PATH of a scan, or of each
// scan of a sibling join, after the columns of the parent.
func (d *dp) jsonTableNestedColumns(rte *analyze.RangeTblEntry, plan *analyze.JsonTablePlan, needComma bool) {
	tf := rte.TableFunc
	if plan.Left < 0 {
		if needComma {
			d.w(",")
		}
		d.w(" ")
		d.keyword("NESTED PATH ", 0, 0, 0)
		d.jsonPathConst(plan.Path)
		d.w(" AS " + analyze.QuoteIdentifier(plan.Name))
		d.jsonTableColumns(rte, plan)
		return
	}
	d.jsonTableNestedColumns(rte, &tf.Plans[plan.Left], needComma)
	d.jsonTableNestedColumns(rte, &tf.Plans[plan.Right], true)
}

// rteAlias is get_rte_alias: the alias of the entry, where it has one that the query needs.
func (d *dp) rteAlias(rte *analyze.RangeTblEntry, varno int, useAs bool) {
	refname := d.rtableName(varno)
	ci := d.innermost().cols[varno-1]
	printAlias := false
	switch {
	case rte.Alias != nil, ci.printAliases:
		printAlias = true
	case rte.Kind == analyze.RTERelation:
		printAlias = refname != d.class(rte.RelID).Name
	case rte.Kind == analyze.RTEFunction && rte.TableFunc == nil, rte.Kind == analyze.RTESubquery, rte.Kind == analyze.RTEValues:
		printAlias = true
	case rte.Kind == analyze.RTECTE:
		printAlias = refname != rte.CTEName
	}
	if printAlias {
		if useAs {
			d.w(" AS ")
		} else {
			d.w(" ")
		}
		d.w(analyze.QuoteIdentifier(refname))
	}
}

// columnAliasList is get_column_alias_list.
func (d *dp) columnAliasList(ci *colInfo) {
	if !ci.printAliases {
		return
	}
	for i, name := range ci.newColnames {
		if i == 0 {
			d.w("(")
		} else {
			d.w(", ")
		}
		d.w(analyze.QuoteIdentifier(name))
	}
	if len(ci.newColnames) > 0 {
		d.w(")")
	}
}

// sublink is get_sublink_expr (ruleutils.c:9381).
func (d *dp) sublink(s *analyze.SubLink) {
	if s.Kind == analyze.SubLinkArray {
		d.w("ARRAY(")
	} else {
		d.w("(")
	}
	var opname string
	if s.TestExpr != nil {
		switch t := s.TestExpr.(type) {
		case *analyze.OpExpr:
			d.exprParen(t.Args[0], s, true)
			opname = d.operatorName(t.OpNo)
		case *analyze.BoolExpr:
			d.w("(")
			for i, a := range t.Args {
				op, ok := a.(*analyze.OpExpr)
				if !ok {
					d.notYetView("a row comparison")
				}
				if i > 0 {
					d.w(", ")
				}
				d.expr(op.Args[0], true)
				if opname == "" {
					opname = d.operatorName(op.OpNo)
				}
			}
			d.w(")")
		default:
			d.check(pgerr.New(pgerr.InternalError, "unrecognized testexpr type: %T", s.TestExpr))
		}
	}
	needParen := true
	switch s.Kind {
	case analyze.SubLinkExists:
		d.w("EXISTS ")
	case analyze.SubLinkAny:
		if opname == "=" {
			d.w(" IN ")
		} else {
			d.w(" " + opname + " ANY ")
		}
	case analyze.SubLinkAll:
		d.w(" " + opname + " ALL ")
	case analyze.SubLinkRowCompare:
		d.w(" " + opname + " ")
	case analyze.SubLinkExpr, analyze.SubLinkArray:
		needParen = false
	default:
		d.check(pgerr.New(pgerr.InternalError, "unrecognized sublink type: %d", s.Kind))
	}
	if needParen {
		d.w("(")
	}
	d.queryDef(s.Subselect, nil, false, d.indent)
	if needParen {
		d.w("))")
	} else {
		d.w(")")
	}
}

// aggref is get_agg_expr_helper (ruleutils.c:10100).
func (d *dp) aggref(a *analyze.Aggref) { d.aggrefHelper(a, "", "", false) }

// aggrefHelper is get_agg_expr_helper with the name and the options of a JSON aggregate constructor, and the key and
// the value of JSON_OBJECTAGG joined by a colon.
func (d *dp) aggrefHelper(a *analyze.Aggref, funcname, options string, objectAgg bool) {
	distinct := ""
	if len(a.Distinct) > 0 {
		distinct = "DISTINCT "
	}
	if funcname == "" {
		funcname = d.functionName(a.FnOID)
	}
	d.w(funcname + "(" + distinct)
	if a.Kind == 'o' || a.Kind == 'h' {
		d.exprList(a.DirectArgs, true)
		d.w(") WITHIN GROUP (ORDER BY ")
		d.orderBy(a.Order, a.Args, false)
	} else {
		if a.Star {
			d.w("*")
		} else {
			i := 0
			for _, tle := range a.Args {
				if tle.ResJunk {
					continue
				}
				if i > 0 {
					if objectAgg {
						if i > 1 {
							break
						}
						d.w(" : ")
					} else {
						d.w(", ")
					}
				}
				i++
				if a.Variadic && i == len(a.Args) {
					d.w("VARIADIC ")
				}
				d.expr(tle.Expr, true)
			}
		}
		if len(a.Order) > 0 {
			d.w(" ORDER BY ")
			d.orderBy(a.Order, a.Args, false)
		}
	}
	d.w(options)
	if a.Filter != nil {
		d.w(") FILTER (WHERE ")
		d.expr(a.Filter, false)
	}
	d.w(")")
}

// windowFunc is get_windowfunc_expr_helper.
func (d *dp) windowFunc(w *analyze.WindowFunc) { d.windowFuncHelper(w, "", "", false) }

// windowFuncHelper is get_windowfunc_expr_helper with the name and the options of a JSON aggregate constructor.
func (d *dp) windowFuncHelper(w *analyze.WindowFunc, funcname, options string, objectAgg bool) {
	if funcname == "" {
		funcname = d.functionName(w.FnOID)
	}
	d.w(funcname + "(")
	switch {
	case w.Star:
		d.w("*")
	case objectAgg:
		d.expr(w.Args[0], false)
		d.w(" : ")
		d.expr(w.Args[1], false)
	default:
		d.exprList(w.Args, true)
	}
	d.w(options)
	if w.Filter != nil {
		d.w(") FILTER (WHERE ")
		d.expr(w.Filter, false)
	}
	d.w(") OVER ")
	for _, wc := range d.windowClause {
		if wc.WinRef == w.WinRef {
			if wc.Name != "" {
				d.w(analyze.QuoteIdentifier(wc.Name))
			} else {
				d.windowSpec(wc, d.targetList)
			}
			return
		}
	}
	d.check(pgerr.New(pgerr.InternalError, "could not find window clause for winref %d", w.WinRef))
}

// ViewDef is pg_get_viewdef: the SELECT of the view relid as the flags print it, wrapped at wrapColumn; found is
// false for a relation that is not a view.
func (p *Deparser) ViewDef(ctx context.Context, relid uint32, flags, wrapColumn int) (s string, found bool, err error) {
	rw, err := p.Cat.RewriteOf(ctx, relid)
	if err != nil || rw == nil {
		return "", false, err
	}
	s, err = p.run(ctx, flags, func(d *dp) {
		d.wrapColumn = wrapColumn
		d.viewQuery(relid, rw)
		d.w(";")
	})
	return s, err == nil, err
}

// RuleDef is pg_get_ruledef for the rule oid, of which a view has the one that makes it a view.
func (p *Deparser) RuleDef(ctx context.Context, oid uint32, flags int) (s string, found bool, err error) {
	rw, err := p.Cat.RewriteByOID(ctx, oid)
	if err != nil || rw == nil {
		return "", false, err
	}
	s, err = p.run(ctx, flags, func(d *dp) {
		d.w("CREATE RULE " + analyze.QuoteIdentifier(rw.Name) + " AS")
		if d.pretty() {
			d.w("\n    ON ")
		} else {
			d.w(" ON ")
		}
		d.w("SELECT TO ")
		if d.flags&PrettySchema != 0 {
			d.w(d.relationName(rw.Class))
		} else {
			d.w(d.qualifiedRelationName(rw.Class))
		}
		d.w(" DO INSTEAD ")
		d.viewQuery(rw.Class, rw)
		d.w(";")
	})
	return s, err == nil, err
}

// viewQuery prints the query of the rule of a view as get_query_def does for make_viewdef and make_ruledef.
func (d *dp) viewQuery(relid uint32, rw *catalog.Rewrite) {
	n, err := analyze.UnmarshalNode(rw.Action)
	d.check(err)
	q, ok := n.(*analyze.Query)
	if !ok {
		d.check(pgerr.New(pgerr.InternalError, "deparse: the rule %q has %T for its action", rw.Name, n))
	}
	attrs, err := d.Cat.Attributes(d.ctx, relid)
	d.check(err)
	desc := make([]string, len(attrs))
	for i, a := range attrs {
		desc[i] = a.Name
	}
	d.query = true
	d.queryDef(q, desc, true, 0)
}
