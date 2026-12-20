package analyze

import (
	"context"
	"database/sql/driver"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// cloneRow inserts a copy of the row of table where selects, with the columns of set replaced.
func cloneRow(t testing.TB, w *sqlitex.Conn, tx *catalog.Tx, table, where string, set map[string]driver.Value) {
	t.Helper()
	ctx := context.Background()
	rows, err := w.Query(ctx, `SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		t.Fatal(err)
	}
	var cols, sel []string
	var args []driver.Value
	dest := make([]driver.Value, 1)
	for {
		if err := rows.Next(dest); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		col := dest[0].(string)
		cols = append(cols, col)
		if v, ok := set[col]; ok {
			sel = append(sel, "?")
			args = append(args, v)
		} else {
			sel = append(sel, col)
		}
	}
	rows.Close()
	q := "INSERT INTO " + table + " (" + strings.Join(cols, ", ") + ") SELECT " + strings.Join(sel, ", ") + " FROM " + table + " WHERE " + where
	if _, err := tx.Exec(ctx, q, args...); err != nil {
		t.Fatal(err)
	}
}

// dmlAnalyzer is an Analyzer over a catalog with the table
//
//	public.dmlfix (v varchar(5), <dropped>, n int4)
//
// which has a typmod to coerce to and a dropped column to skip, and public.dmlempty, which has no
// column.
func dmlAnalyzer(t testing.TB) *Analyzer {
	return testAnalyzerWith(t, func(w *sqlitex.Conn, tx *catalog.Tx) {
		oid, err := tx.NewOID(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		cloneRow(t, w, tx, "pg_class", "oid = 2609", map[string]driver.Value{
			"oid": int64(oid), "relname": "dmlfix", "relnamespace": int64(2200), "reltype": int64(0), "relnatts": int64(3)})
		att := func(where string, set map[string]driver.Value) {
			set["attrelid"] = int64(oid)
			cloneRow(t, w, tx, "pg_attribute", "attrelid = 2609 AND "+where, set)
		}
		att("attnum = 4", map[string]driver.Value{"attname": "v", "attnum": int64(1), "atttypid": int64(1043), "atttypmod": int64(9), "attcollation": int64(100)})
		att("attnum = 4", map[string]driver.Value{"attname": "........pg.dropped.2........", "attnum": int64(2), "atttypid": int64(0), "attisdropped": int64(1)})
		att("attnum = 3", map[string]driver.Value{"attname": "n", "attnum": int64(3)})

		// dmlempty has no columns, so "*" expands to nothing.
		empty, err := tx.NewOID(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		cloneRow(t, w, tx, "pg_class", "oid = 2609", map[string]driver.Value{
			"oid": int64(empty), "relname": "dmlempty", "relnamespace": int64(2200), "reltype": int64(0), "relnatts": int64(0)})

		// dmlview is a view, which no catalog has yet.
		view, err := tx.NewOID(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		cloneRow(t, w, tx, "pg_class", "oid = 2609", map[string]driver.Value{
			"oid": int64(view), "relname": "dmlview", "relnamespace": int64(2200), "reltype": int64(0), "relnatts": int64(0), "relkind": "v"})
	})
}

// The dump of a statement on dmlfix, written out by hand from the rules of PostgreSQL: a dropped
// column takes no value and has the name "" in eref; an assignment to v is the length coercion
// varchar(value, 9, false), function 669, whose input is an unknown literal turned into a varchar
// constant of typmod -1; a DEFAULT takes the type, typmod and collation of its column.
func dmlDump(cmd int, inh bool, jointree, targetlist string) string {
	return fmt.Sprintf(`Query commandtype=%d hasaggs=false haswindowfuncs=false hassublinks=false hasdistincton=false hasgrouprte=false hasforupdate=false limitoption=0 resultrelation=1 override=0 returningoldalias="" returningnewalias=""
  rtable:
    RangeTblEntry eref="dmlfix" erefcols=["v" "" "n"] rtekind=0 relid=16384 inh=%t relkind=r lateral=false infromcl=false
  jointree:
    FromExpr
%s  targetlist:
%s`, cmd, inh, jointree, targetlist)
}

const (
	fromlistT = "      fromlist:\n        RangeTblRef rtindex=1\n"
	lenCoerce = `      FuncExpr funcid=669 funcresulttype=1043 funcretset=false funcvariadic=false funcformat=2 funccollid=100 inputcollid=100 | vol=i loc=-1
%s        Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=9 loc=-1
        Const consttype=16 consttypmod=-1 constcollid=0 constisnull=false | val=0 loc=-1
`
	targetV = `    TargetEntry resno=1 resname="v" ressortgroupref=0 resorigtbl=0 resorigcol=0 resjunk=false
`
	targetN = `    TargetEntry resno=3 resname="n" ressortgroupref=0 resorigtbl=0 resorigcol=0 resjunk=false
`
)

func varcharConst(val string, loc int) string {
	return fmt.Sprintf("        Const consttype=1043 consttypmod=-1 constcollid=100 constisnull=false | val=%q loc=%d\n", val, loc)
}

func intConst(val, loc int) string {
	return fmt.Sprintf("      Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=%d loc=%d\n", val, loc)
}

// TestDMLDroppedAndTypmod checks INSERT and UPDATE on a table with a varchar(5) column and a dropped
// column against dumps written by hand.
func TestDMLDroppedAndTypmod(t *testing.T) {
	a := dmlAnalyzer(t)
	viaIO := `        CoerceViaIO resulttype=1043 resultcollid=100 coerceformat=2 | vol=i loc=-1
          Var varno=1 varattno=3 vartype=23 vartypmod=-1 varcollid=0 varlevelsup=0 | loc=22
`
	for _, tc := range []struct{ sql, want string }{
		// The dropped column is skipped when there is no column list.
		{`INSERT INTO dmlfix VALUES ('abc', 1)`, dmlDump(3, false, "",
			targetV+fmt.Sprintf(lenCoerce, varcharConst("abc", 27))+targetN+intConst(1, 34))},
		// The list order is the order of the target list, with the numbers of the columns.
		{`INSERT INTO dmlfix (n, v) VALUES (1, 'abc')`, dmlDump(3, false, "",
			targetN+intConst(1, 34)+targetV+fmt.Sprintf(lenCoerce, varcharConst("abc", 37)))},
		// The length is checked when the plan is folded, not by analysis.
		{`INSERT INTO dmlfix VALUES ('abcdef', 1)`, dmlDump(3, false, "",
			targetV+fmt.Sprintf(lenCoerce, varcharConst("abcdef", 27))+targetN+intConst(1, 37))},
		{`UPDATE dmlfix SET v = 'abc', n = 1`, dmlDump(2, true, fromlistT,
			targetV+fmt.Sprintf(lenCoerce, varcharConst("abc", 22))+targetN+intConst(1, 33))},
		{`UPDATE dmlfix SET v = n`, dmlDump(2, true, fromlistT, targetV+fmt.Sprintf(lenCoerce, viaIO))},
		{`UPDATE dmlfix SET v = DEFAULT`, dmlDump(2, true, fromlistT, targetV+
			"      SetToDefault typeid=1043 typemod=9 collation=100 | loc=22\n")},
		// The two columns that are left take two values at most; fewer is no error without a list.
		{`INSERT INTO dmlfix VALUES ('a', 1, 2)`, "ERROR 42601 pos=36: INSERT has more expressions than target columns\n"},
		{`INSERT INTO dmlfix VALUES ('a')`, dmlDump(3, false, "", targetV+fmt.Sprintf(lenCoerce, varcharConst("a", 27)))},
		{`INSERT INTO dmlfix (v, n) VALUES ('a')`, "ERROR 42601 pos=24: INSERT has more target columns than expressions\n"},
		// An empty SELECT list gives no expression to look at for the hint (Review S15-1).
		{`INSERT INTO dmlfix (v) SELECT`, "ERROR 42601 pos=21: INSERT has more target columns than expressions\n"},
		{`INSERT INTO dmlfix (v) SELECT FROM dmlfix`, "ERROR 42601 pos=21: INSERT has more target columns than expressions\n"},
		// The row expression of a sub-SELECT output gets the hint of a bare one (Review S15-5).
		{`INSERT INTO dmlfix (v, n) SELECT ('a', 1)`, "ERROR 42601 pos=24: INSERT has more target columns than expressions\nHINT: The insertion source is a row expression containing the same number of columns expected by the INSERT. Did you accidentally use extra parentheses?\n"},
		{`INSERT INTO dmlfix (v, n) VALUES (('a', 1))`, "ERROR 42601 pos=24: INSERT has more target columns than expressions\nHINT: The insertion source is a row expression containing the same number of columns expected by the INSERT. Did you accidentally use extra parentheses?\n"},
		{`INSERT INTO dmlfix (v, n) SELECT ('a', 1, 2)`, "ERROR 42601 pos=24: INSERT has more target columns than expressions\n"},
		// A dropped column has no name to give.
		{`INSERT INTO dmlfix (n, "........pg.dropped.2........") VALUES (1, 2)`,
			"ERROR 42703 pos=24: column \"........pg.dropped.2........\" of relation \"dmlfix\" does not exist\n"},
		{`UPDATE dmlfix SET "........pg.dropped.2........" = 1`,
			"ERROR 42703 pos=19: column \"........pg.dropped.2........\" of relation \"dmlfix\" does not exist\n"},
	} {
		got := strings.TrimPrefix(renderDump(t, a, tc.sql, false, true), "-- "+tc.sql+"\n")
		if got != tc.want {
			t.Errorf("%s:\ngot\n%s\nwant\n%s", tc.sql, got, tc.want)
		}
	}
}

// TestDMLErrors checks errors that the ref files do not hold: a view as the target, which PostgreSQL
// refuses only in the rewriter and pqlite cuts, and errors whose messages and positions were taken
// from PostgreSQL 18.7 by hand.
func TestDMLErrors(t *testing.T) {
	a := dmlAnalyzer(t)
	for _, tc := range []struct{ sql, want string }{
		{`DELETE FROM dmlview`, "ERROR 0A000 pos=13: changing the view \"dmlview\" is not supported in pqlite yet\n"},
		{`UPDATE dmlview SET x = 1`, "ERROR 0A000 pos=8: changing the view \"dmlview\" is not supported in pqlite yet\n"},
		{`INSERT INTO dmlview DEFAULT VALUES`, "ERROR 0A000 pos=13: changing the view \"dmlview\" is not supported in pqlite yet\n"},
		{`UPDATE pg_class SET relacl[1] = DEFAULT`, "ERROR 0A000 pos=21: cannot set an array element to DEFAULT\n"},
		{`INSERT INTO pg_class (relacl[1]) VALUES (DEFAULT)`, "ERROR 0A000 pos=23: cannot set an array element to DEFAULT\n"},
		{`UPDATE pg_class SET relacl.x = DEFAULT`, "ERROR 0A000 pos=21: cannot set a subfield to DEFAULT\n"},
		{`UPDATE pg_description SET (objsubid, description) = ARRAY(SELECT 1)`, "ERROR 0A000 pos=53: source for a multiple-column UPDATE item must be a sub-SELECT or ROW() expression\n"},
		{`UPDATE pg_description SET (objsubid, description) = CASE WHEN true THEN 1 END`, "ERROR 0A000 pos=53: source for a multiple-column UPDATE item must be a sub-SELECT or ROW() expression\n"},
		{`UPDATE pg_description SET (objsubid, description) = 1 IS NULL`, "ERROR 0A000 pos=53: source for a multiple-column UPDATE item must be a sub-SELECT or ROW() expression\n"},
	} {
		got := strings.TrimPrefix(renderDump(t, a, tc.sql, false, true), "-- "+tc.sql+"\n")
		if got != tc.want {
			t.Errorf("%s:\ngot\n%s\nwant\n%s", tc.sql, got, tc.want)
		}
	}
}

// TestReturningNoColumns checks the error for a RETURNING list that expands to nothing: the OLD and
// NEW items do not give their columns to "*", only to their own "old.*".
func TestReturningNoColumns(t *testing.T) {
	a := dmlAnalyzer(t)
	for _, tc := range []struct{ sql, want string }{
		{`DELETE FROM dmlempty RETURNING *`, "ERROR 42601 pos=32: RETURNING must have at least one column\n"},
		{`INSERT INTO dmlempty DEFAULT VALUES RETURNING *`, "ERROR 42601 pos=47: RETURNING must have at least one column\n"},
		// RETURNING is analyzed before the SET list, so its error comes first.
		{`UPDATE dmlempty SET x = 1 RETURNING old.*`, "ERROR 42601 pos=37: RETURNING must have at least one column\n"},
		{`DELETE FROM dmlempty RETURNING old.*`, "ERROR 42601 pos=32: RETURNING must have at least one column\n"},
	} {
		got := strings.TrimPrefix(renderDump(t, a, tc.sql, false, true), "-- "+tc.sql+"\n")
		if got != tc.want {
			t.Errorf("%s:\ngot\n%s\nwant\n%s", tc.sql, got, tc.want)
		}
	}
}
