package analyze

import (
	"fmt"
	"strings"
	"testing"
)

// TestMergeErrors checks the errors of MERGE and the statements that analyse. Every message, DETAIL, HINT and position
// was taken from PostgreSQL 18.7 for the same statement on a table dmlfix (v varchar(5), a dropped column, n int4), except
// the ON condition that is not a boolean: PostgreSQL 18.7 plans ON 1 without coercing it, and pqlite refuses it as it
// refuses a WHERE or a JOIN ... ON that is not a boolean.
func TestMergeErrors(t *testing.T) {
	a := dmlAnalyzer(t)
	for _, tc := range []struct{ sql, want string }{
		{`WITH RECURSIVE c AS (SELECT 1) MERGE INTO dmlfix t USING c ON true WHEN MATCHED THEN DELETE`,
			"ERROR 42601 pos=0: WITH RECURSIVE is not supported for MERGE statement\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN MATCHED THEN DELETE WHEN MATCHED THEN DO NOTHING`,
			"ERROR 42601 pos=0: unreachable WHEN clause specified after unconditional WHEN clause\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN NOT MATCHED THEN DO NOTHING WHEN NOT MATCHED THEN INSERT DEFAULT VALUES`,
			"ERROR 42601 pos=0: unreachable WHEN clause specified after unconditional WHEN clause\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN NOT MATCHED BY SOURCE THEN DELETE WHEN NOT MATCHED BY SOURCE AND t.n > 1 THEN DELETE WHEN NOT MATCHED BY SOURCE THEN DO NOTHING`,
			"ERROR 42601 pos=0: unreachable WHEN clause specified after unconditional WHEN clause\n"},
		{`MERGE INTO dmlfix t USING dmlfix t ON true WHEN MATCHED THEN DELETE`,
			"ERROR 42712 pos=0: name \"t\" specified more than once\nDETAIL: The name is used both as MERGE target table and data source.\n"},
		{`MERGE INTO dmlfix USING dmlfix ON true WHEN MATCHED THEN DELETE`,
			"ERROR 42712 pos=0: name \"dmlfix\" specified more than once\nDETAIL: The name is used both as MERGE target table and data source.\n"},
		{`MERGE INTO dmlfix t USING (SELECT t.n) s ON true WHEN MATCHED THEN DELETE`,
			"ERROR 42P01 pos=35: invalid reference to FROM-clause entry for table \"t\"\nDETAIL: There is an entry for table \"t\", but it cannot be referenced from this part of the query.\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN NOT MATCHED BY SOURCE THEN UPDATE SET n = s.x`,
			"ERROR 42P01 pos=100: invalid reference to FROM-clause entry for table \"s\"\nDETAIL: There is an entry for table \"s\", but it cannot be referenced from this part of the query.\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN NOT MATCHED BY SOURCE AND s.x > 0 THEN DELETE`,
			"ERROR 42P01 pos=84: invalid reference to FROM-clause entry for table \"s\"\nDETAIL: There is an entry for table \"s\", but it cannot be referenced from this part of the query.\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN NOT MATCHED THEN INSERT (n) VALUES (t.n)`,
			"ERROR 42P01 pos=94: invalid reference to FROM-clause entry for table \"t\"\nDETAIL: There is an entry for table \"t\", but it cannot be referenced from this part of the query.\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN NOT MATCHED AND t.n > 0 THEN DO NOTHING`,
			"ERROR 42P01 pos=74: invalid reference to FROM-clause entry for table \"t\"\nDETAIL: There is an entry for table \"t\", but it cannot be referenced from this part of the query.\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN MATCHED AND count(*) > 0 THEN DELETE`,
			"ERROR 42803 pos=70: aggregate functions are not allowed in MERGE WHEN conditions\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN MATCHED AND sum(t.n) over () > 0 THEN DELETE`,
			"ERROR 42P20 pos=70: window functions are not allowed in MERGE WHEN conditions\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN MATCHED AND generate_series(1,2) > 0 THEN DELETE`,
			"ERROR 0A000 pos=70: set-returning functions are not allowed in MERGE WHEN conditions\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON count(*) > 0 WHEN MATCHED THEN DELETE`,
			"ERROR 42803 pos=48: aggregate functions are not allowed in JOIN conditions\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN MATCHED AND t.xmin::text = '1' THEN DELETE`,
			"ERROR 42P10 pos=70: cannot use system column \"xmin\" in MERGE WHEN condition\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN MATCHED THEN UPDATE SET n = t.xmin`,
			"ERROR 42804 pos=86: column \"n\" is of type integer but expression is of type xid\nHINT: You will need to rewrite or cast the expression.\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN MATCHED THEN UPDATE SET n = merge_action()::int`,
			"ERROR 42601 pos=86: MERGE_ACTION() can only be used in the RETURNING list of a MERGE command\n"},
		{`SELECT merge_action()`,
			"ERROR 42601 pos=8: MERGE_ACTION() can only be used in the RETURNING list of a MERGE command\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN MATCHED THEN DELETE RETURNING nosuch`,
			"ERROR 42703 pos=88: column \"nosuch\" does not exist\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN MATCHED THEN DELETE RETURNING count(*)`,
			"ERROR 42803 pos=88: aggregate functions are not allowed in RETURNING\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN MATCHED THEN DELETE RETURNING generate_series(1,2)`,
			"ERROR 0A000 pos=88: set-returning functions are not allowed in RETURNING\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON 1 WHEN MATCHED THEN DELETE`,
			"ERROR 42804 pos=48: argument of JOIN/ON must be type boolean, not type integer\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON t.nosuch = 1 WHEN MATCHED THEN DELETE`,
			"ERROR 42703 pos=48: column t.nosuch does not exist\n"},
		{`MERGE INTO dmlfix t USING nosuchtab s ON true WHEN MATCHED THEN DELETE`,
			"ERROR 42P01 pos=27: relation \"nosuchtab\" does not exist\n"},
		{`MERGE INTO nosuchtab t USING (SELECT 1 AS x) s ON true WHEN MATCHED THEN DELETE`,
			"ERROR 42P01 pos=12: relation \"nosuchtab\" does not exist\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN NOT MATCHED THEN INSERT (n) VALUES (1, 2)`,
			"ERROR 42601 pos=97: INSERT has more expressions than target columns\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN NOT MATCHED THEN INSERT (n, n) VALUES (1, 2)`,
			"ERROR 42701 pos=86: column \"n\" specified more than once\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN NOT MATCHED THEN INSERT (nosuch) VALUES (1)`,
			"ERROR 42703 pos=83: column \"nosuch\" of relation \"dmlfix\" does not exist\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN NOT MATCHED THEN INSERT VALUES (1, 2, 3)`,
			"ERROR 42601 pos=96: INSERT has more expressions than target columns\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN NOT MATCHED THEN INSERT (n) VALUES ('x')`,
			"ERROR 22P02 pos=94: invalid input syntax for type integer: \"x\"\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN MATCHED THEN UPDATE SET n = 1, n = 2`,
			"ERROR 42601 pos=0: multiple assignments to same column \"n\"\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN MATCHED THEN UPDATE SET nosuch = 1`,
			"ERROR 42703 pos=82: column \"nosuch\" of relation \"dmlfix\" does not exist\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN MATCHED THEN UPDATE SET n = 'x'`,
			"ERROR 22P02 pos=86: invalid input syntax for type integer: \"x\"\n"},
		{`MERGE INTO dmlfix t USING (VALUES (1, 2)) s (a, b) ON t.n = s.a WHEN MATCHED THEN UPDATE SET n = s.nosuch`,
			"ERROR 42703 pos=98: column s.nosuch does not exist\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS n) s ON t.n = n WHEN MATCHED THEN DELETE`,
			"ERROR 42702 pos=54: column reference \"n\" is ambiguous\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS n) s ON t.n = s.n WHEN MATCHED THEN UPDATE SET n = n`,
			"ERROR 42702 pos=91: column reference \"n\" is ambiguous\n"},
		{`MERGE INTO dmlfix t USING (SELECT 1 AS n) s ON t.n = s.n WHEN MATCHED THEN UPDATE SET n = $1`,
			"ERROR 42P02 pos=91: there is no parameter $1\n"},
	} {
		got := strings.TrimPrefix(renderDump(t, a, tc.sql, false, true), "-- "+tc.sql+"\n")
		if got != tc.want {
			t.Errorf("%s:\ngot\n%s\nwant\n%s", tc.sql, got, tc.want)
		}
	}
}

// TestMergeAnalyzes lists statements that PostgreSQL 18.7 analyses without an error.
func TestMergeAnalyzes(t *testing.T) {
	a := dmlAnalyzer(t)
	for _, sql := range []string{
		`MERGE INTO dmlfix t USING (SELECT 1 AS x, 'a' AS y) s ON t.n = s.x WHEN MATCHED THEN DELETE`,
		`MERGE INTO dmlfix t USING (SELECT 1 AS x, 'a' AS y) s ON t.n = s.x WHEN MATCHED THEN UPDATE SET v = s.y, n = t.n + 1 WHEN NOT MATCHED THEN INSERT (v, n) VALUES (s.y, s.x) WHEN NOT MATCHED BY SOURCE THEN DELETE RETURNING merge_action(), *`,
		`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON t.n = s.x WHEN NOT MATCHED THEN INSERT DEFAULT VALUES WHEN MATCHED THEN DO NOTHING`,
		`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON t.n = s.x WHEN NOT MATCHED THEN INSERT VALUES (s.x, s.x)`,
		`MERGE INTO dmlfix USING (SELECT 1 AS x) s ON n = x WHEN MATCHED THEN UPDATE SET n = DEFAULT`,
		`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN MATCHED THEN DELETE RETURNING (SELECT merge_action())`,
		`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN MATCHED THEN DELETE RETURNING merge_action() AS act, t.n, s.x, old.n, new.n`,
		`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON n = x WHEN MATCHED THEN DELETE`,
		`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN NOT MATCHED THEN INSERT (n) VALUES (DEFAULT)`,
		`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN NOT MATCHED THEN INSERT (n) OVERRIDING SYSTEM VALUE VALUES (1)`,
		`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN MATCHED THEN UPDATE SET (v, n) = ('a', 1)`,
		`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN MATCHED THEN UPDATE SET n = (SELECT s.x)`,
		`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON true WHEN NOT MATCHED THEN INSERT (n) VALUES ((SELECT s.x))`,
		`MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON t.n IN (SELECT n FROM dmlfix) WHEN MATCHED THEN DELETE`,
		`MERGE INTO dmlfix t USING dmlempty ON true WHEN MATCHED THEN DELETE RETURNING *`,
		`MERGE INTO dmlempty t USING (SELECT 1 AS x) s ON true WHEN NOT MATCHED THEN INSERT DEFAULT VALUES`,
		`MERGE INTO dmlfix t USING (VALUES (1, 2)) s (a, b) ON t.n = s.a WHEN MATCHED THEN UPDATE SET n = s.b`,
		`MERGE INTO dmlfix t USING (SELECT 1 AS n) s ON t.n = s.n WHEN MATCHED THEN UPDATE SET n = s.n RETURNING *`,
		`MERGE INTO dmlfix t USING (SELECT 1 AS n) s ON t.n = s.n WHEN MATCHED AND t.v IS NOT NULL THEN UPDATE SET n = s.n WHEN NOT MATCHED BY TARGET THEN INSERT (n) VALUES (s.n)`,
		`MERGE INTO dmlfix t USING (SELECT 1 AS n) s ON t.n = s.n WHEN MATCHED THEN UPDATE SET n = s.n WHEN NOT MATCHED THEN INSERT (n) VALUES (s.n)`,
		`MERGE INTO ONLY dmlfix t USING (SELECT 1 AS n) s ON t.n = s.n WHEN MATCHED THEN DELETE`,
	} {
		q, err := qrefStatement(a, sql)
		if err != nil {
			t.Errorf("%s: %v", sql, err)
		} else if q.CommandType != CmdMerge && !strings.HasPrefix(sql, "SELECT") {
			t.Errorf("%s: command type %d", sql, q.CommandType)
		}
	}
}

// TestMergeDump is the dump of a MERGE with each kind of action, written out by hand from parse_merge.c: the
// target is range table entry 1 and the source entry 2; the query has no target list and a join tree of the source; the
// ON condition is mergejoincondition and not in the join tree; an INSERT action holds the entries of its columns and
// DELETE and DO NOTHING none; merge_action() is text with the default collation.
func TestMergeDump(t *testing.T) {
	a := dmlAnalyzer(t)
	const sql = `MERGE INTO dmlfix t USING (SELECT 1 AS x) s ON t.n = s.x WHEN MATCHED AND s.x > 0 THEN DELETE WHEN NOT MATCHED THEN INSERT (n) VALUES (s.x) WHEN NOT MATCHED BY SOURCE THEN DO NOTHING RETURNING merge_action()`
	const want = `Query commandtype=5 hasaggs=false haswindowfuncs=false hassublinks=false hasdistincton=false hasgrouprte=false hasforupdate=false limitoption=0 resultrelation=1 override=0 returningoldalias="old" returningnewalias="new" mergetargetrelation=1
  rtable:
    RangeTblEntry alias="t" eref="t" erefcols=["v" "" "n"] rtekind=0 relid=16384 inh=true relkind=r lateral=false infromcl=false
    RangeTblEntry alias="s" eref="s" erefcols=["x"] rtekind=1 lateral=false infromcl=true
      subquery:
        Query commandtype=1 hasaggs=false haswindowfuncs=false hassublinks=false hasdistincton=false hasgrouprte=false hasforupdate=false limitoption=0
          jointree:
            FromExpr
          targetlist:
            TargetEntry resno=1 resname="x" ressortgroupref=0 resorigtbl=0 resorigcol=0 resjunk=false
              Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=1 loc=34
  jointree:
    FromExpr
      fromlist:
        RangeTblRef rtindex=2
  returninglist:
    TargetEntry resno=1 resname="merge_action" ressortgroupref=0 resorigtbl=0 resorigcol=0 resjunk=false
      MergeSupportFunc msftype=25 msfcollid=100 | loc=%d
  mergeactionlist:
    MergeAction matchkind=0 commandtype=4 override=0
      qual:
        OpExpr opno=521 opfuncid=147 opresulttype=16 opcollid=0 inputcollid=0 | vol=i loc=%d
          Var varno=2 varattno=1 vartype=23 vartypmod=-1 varcollid=0 varlevelsup=0 | loc=%d
          Const consttype=23 consttypmod=-1 constcollid=0 constisnull=false | val=0 loc=%d
    MergeAction matchkind=2 commandtype=3 override=0
      targetlist:
        TargetEntry resno=3 resname="n" ressortgroupref=0 resorigtbl=0 resorigcol=0 resjunk=false
          Var varno=2 varattno=1 vartype=23 vartypmod=-1 varcollid=0 varlevelsup=0 | loc=%d
    MergeAction matchkind=1 commandtype=7 override=0
  mergejoincondition:
    OpExpr opno=96 opfuncid=65 opresulttype=16 opcollid=0 inputcollid=0 | vol=i loc=%d
      Var varno=1 varattno=3 vartype=23 vartypmod=-1 varcollid=0 varlevelsup=0 | loc=%d
      Var varno=2 varattno=1 vartype=23 vartypmod=-1 varcollid=0 varlevelsup=0 | loc=%d
`
	at := func(s string) int { return strings.Index(sql, s) }
	got := strings.TrimPrefix(renderDump(t, a, sql, false, true), "-- "+sql+"\n")
	want2 := fmt.Sprintf(want, at("merge_action()"), at("> 0"), at("s.x > 0"), at("0 THEN"), at("s.x) WHEN NOT MATCHED BY"), at("= s.x WHEN"), at("t.n ="), at("s.x WHEN MATCHED"))
	if got != want2 {
		t.Errorf("got\n%s\nwant\n%s", got, want2)
	}
}
