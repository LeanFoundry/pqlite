package rewrite

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/srf"
)

// jsonTable is a JSON_TABLE in FROM, as the table function srf_rows<K> of one BLOB, like a LATERAL row set (rowSet). The
// BLOB (helper -32) holds what the columns give for each row of the plan, read from a second row set that helper -72
// makes: the row pattern item and the ordinal of each path scan, one row for each row of the plan. A column is the
// JsonExpr of JSON_VALUE, JSON_QUERY or JSON_EXISTS, written over the item of its scan, and NULL on a row where the scan
// has no item. So
//
//	temp.srf_rows<K>(COALESCE((SELECT pga(-32, c1, ..., cn) FROM (SELECT <column> AS c1, ... FROM
//	    temp.srf_rows<J>(COALESCE(pgv(-72, <document>, J, '<plan>', <PASSING>), 0)) AS <items>)), 0))
func (e *emitter) jsonTable(f *frame, idx int, rte *analyze.RangeTblEntry, alias string) (string, error) {
	if rte.Lateral && f.joinsAbove(idx) == joinRight {
		return "", unsupported("LATERAL JSON_TABLE under a RIGHT or FULL JOIN")
	}
	tf := rte.TableFunc
	outName := srf.RowsName(len(rte.Eref.ColNames))
	if outName == "" {
		return "", unsupported("a JSON_TABLE of more than " + strconv.Itoa(srf.MaxRowCols) + " columns")
	}
	doc := rte.Funcs[0].(*analyze.JsonExpr)

	// The layout of the row pattern row set: the columns of each path scan that has one.
	lay := &jsonTableLayout{tf: tf}
	plan := lay.plan(tf.Root)
	inName := srf.RowsName(lay.n)
	if inName == "" {
		return "", unsupported("a JSON_TABLE of more than " + strconv.Itoa(srf.MaxRowCols) + " path scans and ordinality columns")
	}
	planJSON, err := json.Marshal(plan)
	if err != nil {
		return "", err
	}

	docSQL, err := e.expr(doc.Formatted)
	if err != nil {
		return "", err
	}
	args := []string{docSQL, strconv.Itoa(lay.n), quoteString(string(planJSON))}
	for i, v := range doc.PassingValues {
		t, s, err := e.jsonValue(v)
		if err != nil {
			return "", err
		}
		args = append(args, quoteString(doc.PassingNames[i]), strconv.Itoa(int(t)), s)
	}
	if len(args)+1 > maxCallElems {
		return "", unsupported("a JSON_TABLE with more than " + strconv.Itoa((maxCallElems-4)/3) + " PASSING arguments")
	}
	rows := call('v', pgfunc.HelperJsonTable, args...)

	e.ctes++
	items := e.tempName("j" + strconv.Itoa(e.ctes))
	var cols, names []string
	for i := range rte.Eref.ColNames {
		owner := lay.owner[i]
		var s string
		if x := tf.ColExprs[i]; x == 0 {
			s = items + "." + colName(int16(owner.Ord+1))
		} else {
			item := items + "." + colName(int16(owner.Item+1))
			e.cases = append(e.cases, &caseArg{text: item})
			s, err = e.expr(rte.Funcs[x])
			e.cases = e.cases[:len(e.cases)-1]
			if err != nil {
				return "", err
			}
			s = "CASE WHEN " + item + " IS NULL THEN NULL ELSE " + s + " END"
		}
		names = append(names, colName(int16(i+1)))
		cols = append(cols, s+" AS "+names[i])
	}
	sel := "SELECT " + strings.Join(cols, ", ") + " FROM temp." + inName + "(COALESCE(" + rows + ", 0)) AS " + items
	agg := "(SELECT pga(" + strings.Join(append([]string{strconv.Itoa(pgfunc.HelperRowSet)}, names...), ", ") + ") FROM (" + sel + "))"
	return "temp." + outName + "(COALESCE(" + agg + ", 0))" + alias, nil
}

// jsonTableLayout gives the columns of the row pattern row set to the path scans of a plan, and finds the scan of each
// column of the table.
type jsonTableLayout struct {
	tf    *analyze.JsonTableFunc
	n     int
	owner map[int]*pgfunc.JsonTablePlan // the scan of each output column
}

// plan is the plan at place i of the table as helper -72 takes it. A scan has an item column when one of its columns is a
// JSON_VALUE, JSON_QUERY or JSON_EXISTS, and an ordinal column when one is FOR ORDINALITY.
func (l *jsonTableLayout) plan(i int) *pgfunc.JsonTablePlan {
	if i < 0 {
		return nil
	}
	if l.owner == nil {
		l.owner = map[int]*pgfunc.JsonTablePlan{}
	}
	p := l.tf.Plans[i]
	if p.Left >= 0 {
		return &pgfunc.JsonTablePlan{Left: l.plan(p.Left), Right: l.plan(p.Right), Item: -1, Ord: -1}
	}
	r := &pgfunc.JsonTablePlan{Path: p.Path, Err: p.ErrorOnError, Item: -1, Ord: -1}
	for i := p.ColMin; i >= 0 && i <= p.ColMax; i++ {
		l.owner[i] = r
		if l.tf.ColExprs[i] == 0 {
			if r.Ord < 0 {
				r.Ord, l.n = l.n, l.n+1
			}
		} else if r.Item < 0 {
			r.Item, l.n = l.n, l.n+1
		}
	}
	r.Child = l.plan(p.Child)
	return r
}
