package exec

import (
	"context"
	"database/sql/driver"
	"encoding/hex"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// open returns the writer connection of a database whose pgi, pgv and pga run Dispatch and
// AggDispatch. withCtx says whether Conn.Data holds the function context.
func open(t *testing.T, withCtx bool) *sqlitex.Conn {
	t.Helper()
	dir := t.TempDir()
	db, err := sqlitex.Open(sqlitex.Options{
		Path: filepath.Join(dir, "t.db"), TmpDir: dir, PoolSize: 1,
		Call: Dispatch, Agg: AggDispatch,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	w := db.Writer()
	if withCtx {
		w.Data = &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	}
	return w
}

// query returns the rows of sql, each as its values joined with "|"; NULL is "NULL".
func query(c *sqlitex.Conn, sql string) ([]string, error) {
	rows, err := c.Query(context.Background(), sql)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	dest := make([]driver.Value, len(rows.Columns()))
	for {
		if err := rows.Next(dest); err != nil {
			if err == io.EOF {
				return out, nil
			}
			return out, err
		}
		parts := make([]string, len(dest))
		for i, d := range dest {
			if d == nil {
				parts[i] = "NULL"
			} else {
				parts[i] = fmt.Sprint(d)
			}
		}
		out = append(out, strings.Join(parts, "|"))
	}
}

// wantRows runs sql and compares its rows with want.
func wantRows(t *testing.T, c *sqlitex.Conn, sql string, want ...string) {
	t.Helper()
	got, err := query(c, sql)
	if err != nil || strings.Join(got, ";") != strings.Join(want, ";") {
		t.Errorf("%s\n got %q, %v\nwant %q", sql, got, err, want)
	}
}

// wantErr runs sql and checks the SQLSTATE and, when msg is not empty, the message of its error.
func wantErr(t *testing.T, c *sqlitex.Conn, sql, code, msg string) {
	t.Helper()
	_, err := query(c, sql)
	pe, ok := err.(*pgerr.Error)
	if !ok || pe.Code != code || (msg != "" && pe.Message != msg) {
		t.Errorf("%s\n got %v (%T), want %s %q", sql, err, err, code, msg)
	}
}

// pgi(-1, x) is the int4 range check of helper -1.
func TestDispatchHelper(t *testing.T) {
	w := open(t, true)
	wantErr(t, w, "SELECT pgi(-1, 2147483647 + 1)", "22003", "integer out of range")
	wantRows(t, w, "SELECT pgi(-1, 2147483647)", "2147483647")
}

// int4pl (177) is strict: ExecInterpExpr does not call it with a NULL argument
// (execExprInterp.c:942) and gives NULL.
func TestDispatchStrict(t *testing.T) {
	w := open(t, true)
	wantRows(t, w, "SELECT pgi(177, 1, 2)", "3")
	wantRows(t, w, "SELECT pgi(177, 1, NULL)", "NULL")
	wantRows(t, w, "SELECT pgi(177, NULL, 2)", "NULL")
}

func TestDispatchUnsupported(t *testing.T) {
	w := open(t, true)
	// The pg_proc lookup of bindC fails without the catalog: its error, not 0A000.
	if _, err := query(w, "SELECT pgi(999999, 1)"); err == nil || !strings.Contains(err.Error(), "no such table: pg_proc") {
		t.Errorf("without pg_proc: got %v, want the lookup error", err)
	}
	if _, err := query(w, "CREATE TABLE pg_proc (oid, prolang, proisstrict, prosrc, probin)"); err != nil {
		t.Fatal(err)
	}
	wantErr(t, w, "SELECT pgi(999999, 1)", "0A000", "function with OID 999999 is not supported in pqlite yet")
	wantErr(t, w, "SELECT pga(999999, 1)", "0A000", "function with OID 999999 is not supported in pqlite yet")
	wantErr(t, w, "SELECT pga(-39, 1)", "XX000", "unknown helper -39")
}

// A connection without the function context is a bug of the caller: XX000, not a panic.
func TestDispatchMissingCtx(t *testing.T) {
	w := open(t, false)
	wantErr(t, w, "SELECT pgi(177, 1, 2)", "XX000", "")
	wantErr(t, w, "SELECT pgv(-1, 1)", "XX000", "")
	wantErr(t, w, "SELECT pga(-30, 1)", "XX000", "")
	var nilCtx *pgfunc.Ctx
	w.Data = nilCtx
	wantErr(t, w, "SELECT pgi(177, 1, 2)", "XX000", "")
	w.Data = "not a context"
	wantErr(t, w, "SELECT pga(-30, 1)", "XX000", "")
}

// Helper -30 is the scalar sub-link of the rewriter: (SELECT pga(-30, c1) FROM (SELECT * FROM
// (<sub>) LIMIT 2)). Zero rows give NULL; a second row is 21000 (nodeSubplan.c, ExecScanSubPlan).
func TestSingleRow(t *testing.T) {
	w := open(t, true)
	const q = "SELECT pga(-30, c1) FROM (SELECT * FROM (SELECT column1 AS c1 FROM (VALUES %s)) LIMIT 2)"
	wantRows(t, w, fmt.Sprintf(q, "(1)"), "1")
	wantRows(t, w, fmt.Sprintf(q, "(7)"), "7")
	wantRows(t, w, fmt.Sprintf(q, "(NULL)"), "NULL")
	wantRows(t, w, "SELECT pga(-30, c1) FROM (SELECT column1 AS c1 FROM (VALUES (1)) WHERE 0)", "NULL")
	wantErr(t, w, fmt.Sprintf(q, "(1), (2)"), "21000", "more than one row returned by a subquery used as an expression")
	wantErr(t, w, fmt.Sprintf(q, "(NULL), (NULL)"), "21000", "more than one row returned by a subquery used as an expression")
}

// Helper -31 is the first value of a group, which the rewriter prints for a GROUP BY over keys: the
// value of the first row seen, NULL included; no row gives NULL.
func TestFirst(t *testing.T) {
	w := open(t, true)
	const rows = "(SELECT column1 AS g, column2 AS v FROM (VALUES (1, 'b'), (2, NULL), (1, 'a'), (2, 'c'), (3, 'd')))"
	wantRows(t, w, "SELECT g, pga(-31, v) FROM "+rows+" GROUP BY g ORDER BY g", "1|b", "2|NULL", "3|d")
	wantRows(t, w, "SELECT pga(-31, v) FROM "+rows+" WHERE 0", "NULL")
	wantErr(t, w, "SELECT pga(-31, v, v) FROM "+rows, "XX000", "")
}

// string_agg(text, text): string_agg_transfn and string_agg_finalfn (varlena.c). A NULL value is
// skipped with its delimiter, the delimiter of the first value is not emitted, a NULL delimiter
// is empty, and no value gives NULL.
func TestStringAgg(t *testing.T) {
	w := open(t, true)
	wantRows(t, w, "SELECT pga(3538, v, ',' ORDER BY v) FROM (SELECT column1 AS v FROM (VALUES ('b'), (NULL), ('c'), ('a')))", "a,b,c")
	wantRows(t, w, "SELECT pga(3538, v, ',' ORDER BY v DESC) FROM (SELECT column1 AS v FROM (VALUES ('b'), (NULL), ('c'), ('a')))", "c,b,a")
	const rows = "(SELECT column1 AS v, column2 AS d, column3 AS o FROM (VALUES (NULL, '+', 1), ('a', '-', 2), ('b', NULL, 3), ('c', '/', 4)))"
	wantRows(t, w, "SELECT pga(3538, v, d ORDER BY o) FROM "+rows, "ab/c")
	wantRows(t, w, "SELECT pga(3538, v, d ORDER BY o) FROM "+rows+" WHERE v IS NULL", "NULL")
	wantRows(t, w, "SELECT pga(3538, v, d) FROM "+rows+" WHERE 0", "NULL")
	wantRows(t, w, "SELECT pga(3538, v, d ORDER BY o) FILTER (WHERE o > 2) FROM "+rows, "b/c")
	wantRows(t, w, "SELECT pga(3538, v, ',') FROM (SELECT '' AS v UNION ALL SELECT '')", ",")
}

// The sub-link of the rewriter, once per row of the outer query: the state starts anew each time, and
// the result is an operand of an expression.
func TestSingleRowCorrelated(t *testing.T) {
	w := open(t, true)
	const outer = "(SELECT column1 AS x FROM (VALUES (1), (2))) AS t"
	wantRows(t, w, "SELECT (SELECT pga(-30, c1) FROM (SELECT * FROM (SELECT t.x AS c1) LIMIT 2)) FROM "+outer, "1", "2")
	wantRows(t, w, "SELECT 1 + (SELECT pga(-30, c1) FROM (SELECT * FROM (SELECT t.x AS c1) LIMIT 2)) FROM "+outer, "2", "3")
	wantRows(t, w, "SELECT 10 + (SELECT pga(-30, c1) FROM (SELECT * FROM (SELECT 5 AS c1 WHERE 0) LIMIT 2)) IS NULL", "1")
}

// string_agg in groups and in windows. Value runs after each row of a window, and the frame that
// moves needs Inverse, which string_agg does not have.
func TestStringAggGroupsAndWindows(t *testing.T) {
	w := open(t, true)
	const rows = "(SELECT column1 AS g, column2 AS v, column3 AS o FROM (VALUES (1, 'a', 1), (2, NULL, 2), (1, 'b', 3), (3, 'c', 4), (2, NULL, 5)))"
	wantRows(t, w, "SELECT g, pga(3538, v, '-' ORDER BY o) FROM "+rows+" GROUP BY g ORDER BY g", "1|a-b", "2|NULL", "3|c")
	wantRows(t, w, "SELECT g, pga(3538, v, '-') OVER (PARTITION BY g ORDER BY o ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING) FROM "+rows+" ORDER BY g, o",
		"1|a-b", "1|a-b", "2|NULL", "2|NULL", "3|c")
	wantRows(t, w, "SELECT o, pga(3538, v, '-') OVER (ORDER BY o) FROM "+rows+" ORDER BY o",
		"1|a", "2|a", "3|a-b", "4|a-b-c", "5|a-b-c")
	wantErr(t, w, "SELECT pga(3538, v, '-') OVER (ORDER BY o ROWS BETWEEN 1 PRECEDING AND CURRENT ROW) FROM "+rows,
		"0A000", "aggregate with OID 3538 does not support a moving window frame")
	// with the AggMoving bit, pga starts the aggregate again from the rows that are left in the frame
	moving := fmt.Sprintf("pga(%d, v, '-')", 3538|pgfunc.AggMoving)
	wantRows(t, w, "SELECT o, "+moving+" OVER (ORDER BY o ROWS BETWEEN 1 PRECEDING AND CURRENT ROW) FROM "+rows+" ORDER BY o",
		"1|a", "2|a", "3|b", "4|b-c", "5|c")
	wantRows(t, w, "SELECT o, "+moving+" OVER (ORDER BY o ROWS BETWEEN 2 PRECEDING AND 1 PRECEDING) FROM "+rows+" ORDER BY o",
		"1|NULL", "2|a", "3|a", "4|b", "5|b-c")
	wantRows(t, w, "SELECT o, "+moving+" OVER (ORDER BY o ROWS BETWEEN CURRENT ROW AND UNBOUNDED FOLLOWING) FROM "+rows+" ORDER BY o",
		"1|a-b-c", "2|b-c", "3|b-c", "4|c", "5|NULL")
}

// A context cancelled while pga takes rows ends the statement with 57014. The rows are all NULL, so
// string_agg keeps no memory; without the cancel the statement would run for minutes.
func TestAggCancel(t *testing.T) {
	w := open(t, true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(100*time.Millisecond, cancel)
	rows, err := w.Query(ctx, "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 1000000000) SELECT pga(3538, NULL, ',') FROM n")
	if err == nil {
		defer rows.Close()
		dest := make([]driver.Value, 1)
		err = rows.Next(dest)
	}
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.QueryCanceled {
		t.Errorf("got %v (%T), want %s", err, err, pgerr.QueryCanceled)
	}
	wantRows(t, w, "SELECT 1", "1")
}

// sum(interval) and avg(interval) have the inverse transition of PostgreSQL's moving aggregate, so a
// frame that moves works, and DISTINCT runs through pga with the sort keys in front. The rows and
// the sums are those of tests/golden/types/datetime/agg_overlaps.sql, as PostgreSQL 18.7 answers them.
func TestIntervalAggWindowAndDistinct(t *testing.T) {
	w := open(t, true)
	const h = pgdt.UsecsPerHour
	iv := func(month, day int32, time int64) string {
		return strings.ToUpper(hex.EncodeToString(pgdt.IntervalSend(pgdt.Interval{Month: month, Day: day, Time: time})))
	}
	rows := fmt.Sprintf("(SELECT column1 AS o, column2 AS v FROM (VALUES (1, x'%s'), (2, x'%s'), (3, x'%s'), (4, x'%s'), (5, NULL)))",
		iv(0, 0, 3*h), iv(0, 1, 2*h), iv(1, -1, 0), iv(0, 0, 1500000))
	frame := "OVER (ORDER BY o ROWS BETWEEN 1 PRECEDING AND CURRENT ROW)"
	wantRows(t, w, fmt.Sprintf("SELECT o, hex(pga(%d, v) %s) FROM %s ORDER BY o", pgoid.F_SUM_INTERVAL, frame, rows),
		"1|"+iv(0, 0, 3*h), "2|"+iv(0, 1, 5*h), "3|"+iv(1, 0, 2*h), "4|"+iv(1, -1, 1500000), "5|"+iv(0, 0, 1500000))
	wantRows(t, w, fmt.Sprintf("SELECT o, hex(pga(%d, v) %s) FROM %s ORDER BY o", pgoid.F_AVG_INTERVAL, frame, rows),
		"1|"+iv(0, 0, 3*h), "2|"+iv(0, 0, 14*h+30*60*1000000), "3|"+iv(0, 15, h), "4|"+iv(0, 15, -(11*h+59*60*1000000+59250000)), "5|"+iv(0, 0, 1500000))

	// DISTINCT: the id of sum(interval) with the flag, the number of keys, the keys, then the argument
	distinct := fmt.Sprintf("hex(pga(%d, 1, pgi(-21, v), v ORDER BY pgi(-21, v)))", int64(pgoid.F_SUM_INTERVAL)|pgfunc.AggDistinct)
	dup := fmt.Sprintf("(SELECT column1 AS v FROM (VALUES (x'%s'), (x'%s'), (x'%s'), (NULL), (x'%s')))", iv(0, 2, 0), iv(0, 1, 0), iv(0, 2, 0), iv(0, 2, 0))
	wantRows(t, w, "SELECT "+distinct+" FROM "+dup, iv(0, 3, 0))
}
