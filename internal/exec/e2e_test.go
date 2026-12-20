package exec

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/testdb"
)

// stmtSession is the SessionInfo of the end-to-end tests.
type stmtSession struct{ testdb.NoSequences }

func (stmtSession) CurrentSetting(name string, missingOK bool) (string, bool, error) {
	return "", false, nil
}
func (stmtSession) SetConfig(name string, value *string, local bool) (string, error) { return "", nil }
func (stmtSession) User() string                                                     { return "alice" }
func (stmtSession) Database() string                                                 { return "postgres" }
func (stmtSession) CurrentSchema() (string, bool, error)                             { return "public", true, nil }

// pipeline is a testdb database with the whole read path: parse, analyze, fold, rewrite and Run.
type pipeline struct {
	a    *analyze.Analyzer
	rw   *rewrite.Rewriter
	x    *rewrite.ExecCtx
	name Namer
}

func newPipeline(t *testing.T, env *pgtypes.Env) *pipeline {
	t.Helper()
	db, snap, sp := testdb.OpenCalls(t, Dispatch, AggDispatch)
	fn := &pgfunc.Ctx{Env: env, Session: stmtSession{}}
	return &pipeline{
		a:  &analyze.Analyzer{Cat: snap, Path: sp, Env: env, Call: fn.Call, Database: "postgres"},
		rw: &rewrite.Rewriter{Cat: snap},
		x:  &rewrite.ExecCtx{Ctx: context.Background(), Conn: db.Writer(), Fn: fn},
	}
}

// run runs the one statement of sql and returns what the client would receive: the column names and
// types, the rows and the tag.
func (p *pipeline) run(t *testing.T, sql string) (out *fakeOut, tag string, err error) {
	t.Helper()
	stmts, err := parser.Parse(sql)
	if err != nil || len(stmts) != 1 {
		t.Fatalf("%s: %d statements, %v", sql, len(stmts), err)
	}
	ctx := context.Background()
	q, err := p.a.Statement(ctx, sql, stmts[0].Node)
	if err == nil {
		err = p.a.FoldQuery(ctx, q)
	}
	if err != nil {
		return nil, "", err
	}
	plan, err := p.rw.Query(ctx, q)
	if err != nil {
		return nil, "", err
	}
	out = &fakeOut{}
	tag, err = Run(p.x, plan, out, p.name)
	return out, tag, err
}

func (p *pipeline) want(t *testing.T, sql, wantRows, wantTag string) *fakeOut {
	t.Helper()
	out, tag, err := p.run(t, sql)
	if err != nil {
		t.Errorf("%s: %v", sql, err)
		return out
	}
	if got := joined(out.rows); got != wantRows || tag != wantTag {
		t.Errorf("%s\n got %q, %s\nwant %q, %s", sql, got, tag, wantRows, wantTag)
	}
	return out
}

// TestEndToEnd checks the text that the client receives for statements of rewrite's TestQueryValues
// and TestValues.
func TestEndToEnd(t *testing.T) {
	p := newPipeline(t, pgtypes.DefaultEnv())
	p.want(t, `SELECT true, false, NULL::bool`, "t|f|<NULL>", "SELECT 1")
	p.want(t, `SELECT 0.1::float8, 'NaN'::float8, '-Infinity'::float8, '-0'::float8, 1e20::float8`, "0.1|NaN|-Infinity|-0|1e+20", "SELECT 1")
	p.want(t, `SELECT 'a'::bpchar, ''::text, 'é'::text`, "a||é", "SELECT 1")
	p.want(t, `SELECT '\x00ff'::bytea`, `\x00ff`, "SELECT 1")
	p.want(t, `SELECT x FROM (VALUES (2), (NULL), (1)) v(x) ORDER BY x`, "1;2;<NULL>", "SELECT 3")
	p.want(t, `SELECT x FROM (VALUES (2), (NULL), (1)) v(x) ORDER BY x DESC`, "<NULL>;2;1", "SELECT 3")
	p.want(t, `SELECT count(*), count(x), min(x), max(x), count(DISTINCT x) FROM (VALUES (1), (NULL), (1), (3)) v(x)`, "4|3|1|3|2", "SELECT 1")
	p.want(t, `SELECT string_agg(x, ',' ORDER BY x) FROM (VALUES ('b'), ('a'), (NULL), ('c')) v(x)`, "a,b,c", "SELECT 1")
	p.want(t, `SELECT (SELECT oid FROM pg_am WHERE amname = 'btree')`, "403", "SELECT 1")
	p.want(t, `SELECT amname FROM pg_am WHERE amname = 'btree'`, "btree", "SELECT 1")
	p.want(t, `SELECT x FROM (VALUES (1), (2)) v(x) WHERE false`, "", "SELECT 0")
	p.want(t, `SELECT 1 FROM pg_am HAVING count(*) > 100`, "", "SELECT 0")

	// The columns of RowDescription: name, table, attribute, type, length, modifier.
	out := p.want(t, `SELECT amname, 1 AS one, 'x'::bpchar FROM pg_am WHERE amname = 'btree'`, "btree|1|x", "SELECT 1")
	if len(out.cols) == 3 {
		c := out.cols
		if string(c[0].Name) != "amname" || c[0].TableOID != 2601 /* pg_am */ || c[0].TableAttributeNumber != 2 ||
			c[0].DataTypeOID != pgoid.NAMEOID || c[0].DataTypeSize != 64 || c[0].TypeModifier != -1 {
			t.Errorf("amname column: %+v", c[0])
		}
		if string(c[1].Name) != "one" || c[1].TableOID != 0 || c[1].DataTypeOID != pgoid.INT4OID || c[1].DataTypeSize != 4 {
			t.Errorf("one column: %+v", c[1])
		}
		if c[2].DataTypeOID != pgoid.BPCHAROID || c[2].DataTypeSize != -1 {
			t.Errorf("bpchar column: %+v", c[2])
		}
	}

	// R24: an empty target list has no columns and one empty DataRow per row.
	count, _, err := p.run(t, `SELECT count(*) FROM pg_am`)
	if err != nil {
		t.Fatal(err)
	}
	out, tag, err := p.run(t, `SELECT FROM pg_am`)
	if err != nil || len(out.cols) != 0 || tag != "SELECT "+count.rows[0][0] || len(out.rows) == 0 || len(out.rows[0]) != 0 {
		t.Errorf("empty target list: tag %q, %d columns, %d rows, err %v", tag, len(out.cols), len(out.rows), err)
	}

	// An error at run time keeps its SQLSTATE and ends the statement.
	_, _, err = p.run(t, `SELECT relnatts::int4 * 2147483647 FROM pg_class WHERE relname = 'pg_class'`)
	var pe *pgerr.Error
	if !errors.As(err, &pe) || pe.Code != pgerr.NumericValueOutOfRange || pe.Message != "integer out of range" {
		t.Errorf("overflow: %v", err)
	}
	if p.x.Conn.Data != nil {
		t.Errorf("Conn.Data after an error: %v", p.x.Conn.Data)
	}
}

// TestNumericEndToEnd: numeric compares, sorts and groups by value and shows the stored text.
func TestNumericEndToEnd(t *testing.T) {
	p := newPipeline(t, pgtypes.DefaultEnv())
	const vals = `(VALUES (2.50), ('NaN'), (1.0), (NULL), ('-Infinity'), (1.00), (10), ('Infinity'), (-1.5)) v(x)`
	p.want(t, `SELECT x FROM `+vals+` ORDER BY x`, "-Infinity;-1.5;1.0;1.00;2.50;10;Infinity;NaN;<NULL>", "SELECT 9")
	p.want(t, `SELECT x FROM `+vals+` ORDER BY x DESC NULLS LAST`, "NaN;Infinity;10;2.50;1.0;1.00;-1.5;-Infinity;<NULL>", "SELECT 9")
	p.want(t, `SELECT x FROM `+vals+` WHERE x = 1 ORDER BY x`, "1.0;1.00", "SELECT 2")
	p.want(t, `SELECT x FROM `+vals+` WHERE x > 'Infinity' OR x < -1.5`, "NaN;-Infinity", "SELECT 2")
	p.want(t, `SELECT x FROM `+vals+` WHERE x IN (1.000, 10, 'NaN') ORDER BY x`, "1.0;1.00;10;NaN", "SELECT 4")
	p.want(t, `SELECT x FROM `+vals+` WHERE x IN (SELECT y FROM (VALUES (2.5000), (-1.50)) w(y)) ORDER BY x`, "-1.5;2.50", "SELECT 2")
	p.want(t, `SELECT x, count(*) FROM `+vals+` GROUP BY x ORDER BY x`, "-Infinity|1;-1.5|1;1.0|2;2.50|1;10|1;Infinity|1;NaN|1;<NULL>|1", "SELECT 8")
	p.want(t, `SELECT count(DISTINCT x) FROM `+vals, "7", "SELECT 1")
	p.want(t, `SELECT GREATEST(x, 3), LEAST(x, 3) FROM `+vals+` WHERE x = 10 OR x = 1.00`, "3|1.0;3|1.00;10|3", "SELECT 3")
	p.want(t, `SELECT 1.5 + 2, 1.50 = 1.5, 0.1 + 0.2 = 0.3`, "3.5|t|t", "SELECT 1")

	// The first row of a group is the one that is printed, also for many rows: row i is (i mod 3, that
	// value with i mod 7 + 1 decimals).
	var rows []string
	for i := 0; i < 300; i++ {
		rows = append(rows, fmt.Sprintf("(%d, %d.%s)", i%3, i%3, strings.Repeat("0", i%7+1)))
	}
	p.want(t, `SELECT g, x FROM (VALUES `+strings.Join(rows, ", ")+`) v(g, x) GROUP BY g, x ORDER BY g`, "0|0.0;1|1.00;2|2.000", "SELECT 3")
	p.want(t, `SELECT x FROM (VALUES `+strings.Join(rows, ", ")+`) v(g, x) GROUP BY x ORDER BY x`, "0.0;1.00;2.000", "SELECT 3")
}

// TestNumericDistinctEndToEnd: SELECT DISTINCT and the set operations over numeric compare by value and
// print the first row seen (PostgreSQL's recording in tests/golden/types/numeric/distinct.out).
func TestNumericDistinctEndToEnd(t *testing.T) {
	p := newPipeline(t, pgtypes.DefaultEnv())
	const (
		ma = `(VALUES (1, 5), (1.0, 5), (1.00, 5)) ma(v, w)`
		mb = `(VALUES (1.000), (1.0000)) mb(v)`
		mc = `(VALUES (2.0)) mc(v)`
		a  = `(VALUES (1.5), (1.5), (2.5), ('NaN'), ('NaN'), (NULL), (NULL), (0), ('Infinity'), (-3)) a(v)`
		b  = `(VALUES (1.5), (2.5), (2.5), ('NaN'), (NULL), ('Infinity'), ('Infinity'), (7), ('-Infinity')) b(v)`
	)
	// Mixed scales: the first row of the left arm.
	p.want(t, `SELECT DISTINCT v FROM `+ma, "1", "SELECT 1")
	p.want(t, `SELECT DISTINCT v, w FROM `+ma, "1|5", "SELECT 1")
	p.want(t, `SELECT v FROM `+ma+` UNION SELECT v FROM `+mb, "1", "SELECT 1")
	p.want(t, `SELECT v FROM `+mb+` UNION SELECT v FROM `+ma, "1.000", "SELECT 1")
	p.want(t, `SELECT v FROM `+ma+` INTERSECT SELECT v FROM `+mb, "1", "SELECT 1")
	p.want(t, `SELECT v FROM `+ma+` EXCEPT SELECT v FROM `+mc, "1", "SELECT 1")
	p.want(t, `SELECT v FROM `+ma+` EXCEPT ALL SELECT v FROM `+mb, "1", "SELECT 1")
	p.want(t, `SELECT count(*) FROM (SELECT DISTINCT v FROM `+ma+`) s`, "1", "SELECT 1")
	// NULL, NaN and the infinities, from tests/golden/types/numeric/distinct.sql.
	p.want(t, `SELECT DISTINCT v FROM `+a+` ORDER BY v`, "-3;0;1.5;2.5;Infinity;NaN;<NULL>", "SELECT 7")
	p.want(t, `SELECT DISTINCT v FROM `+a+` ORDER BY v DESC LIMIT 3`, "<NULL>;NaN;Infinity", "SELECT 3")
	p.want(t, `SELECT DISTINCT v FROM `+a+` ORDER BY v LIMIT 3 OFFSET 2`, "1.5;2.5;Infinity", "SELECT 3")
	p.want(t, `SELECT v FROM `+a+` UNION SELECT v FROM `+b+` ORDER BY v`, "-Infinity;-3;0;1.5;2.5;7;Infinity;NaN;<NULL>", "SELECT 9")
	p.want(t, `SELECT v FROM `+a+` UNION ALL SELECT v FROM `+b+` ORDER BY v LIMIT 3`, "-Infinity;-3;0", "SELECT 3")
	p.want(t, `SELECT v FROM `+a+` INTERSECT SELECT v FROM `+b+` ORDER BY v`, "1.5;2.5;Infinity;NaN;<NULL>", "SELECT 5")
	p.want(t, `SELECT v FROM `+a+` EXCEPT SELECT v FROM `+b+` ORDER BY v`, "-3;0", "SELECT 2")
	p.want(t, `SELECT v FROM `+a+` EXCEPT ALL SELECT v FROM `+b+` ORDER BY v`, "-3;0;1.5;NaN;<NULL>", "SELECT 5")
	p.want(t, `SELECT v FROM `+b+` EXCEPT ALL SELECT v FROM `+a+` ORDER BY v`, "-Infinity;2.5;7;Infinity", "SELECT 4")
	p.want(t, `(SELECT v FROM `+a+` UNION SELECT v FROM `+b+`) EXCEPT SELECT v FROM (VALUES (2.5), ('NaN'), (0)) c(v) ORDER BY v`, "-Infinity;-3;1.5;7;Infinity;<NULL>", "SELECT 6")
	p.want(t, `SELECT v FROM `+a+` EXCEPT (SELECT v FROM `+b+` INTERSECT SELECT v FROM (VALUES (2.5), ('NaN'), (0)) c(v)) ORDER BY v`, "-3;0;1.5;Infinity;<NULL>", "SELECT 5")

	// The first row also holds when many rows come: row i is (i mod 3, that value with i mod 7 + 1
	// decimals), and the groups come out as the first row of each.
	var rows []string
	for i := 0; i < 300; i++ {
		rows = append(rows, fmt.Sprintf("(%d, %d.%s)", i%3, i%3, strings.Repeat("0", i%7+1)))
	}
	v := `(VALUES ` + strings.Join(rows, ", ") + `) v(g, x)`
	p.want(t, `SELECT DISTINCT x FROM `+v+` ORDER BY x`, "0.0;1.00;2.000", "SELECT 3")
	p.want(t, `SELECT DISTINCT g, x FROM `+v+` ORDER BY g`, "0|0.0;1|1.00;2|2.000", "SELECT 3")
	p.want(t, `SELECT x FROM `+v+` UNION SELECT x FROM `+v+` ORDER BY x`, "0.0;1.00;2.000", "SELECT 3")
	p.want(t, `SELECT x FROM `+v+` INTERSECT SELECT x FROM `+v+` ORDER BY x`, "0.0;1.00;2.000", "SELECT 3")
}

func TestEndToEndRegNames(t *testing.T) {
	p := newPipeline(t, pgtypes.DefaultEnv())
	p.want(t, `SELECT pg_typeof(1)`, "23", "SELECT 1")
	p.name = &fakeNamer{names: map[[2]uint32]string{{pgoid.REGTYPEOID, pgoid.INT4OID}: "integer"}}
	out := p.want(t, `SELECT pg_typeof(1), pg_typeof('a'::text)`, "integer|25", "SELECT 1")
	if len(out.cols) == 2 && out.cols[0].DataTypeOID != pgoid.REGTYPEOID {
		t.Errorf("column type %d", out.cols[0].DataTypeOID)
	}
}

// The settings that the analyzer folds into the plan and the encoder prints are the session's.
func TestEndToEndEnv(t *testing.T) {
	zero := newPipeline(t, &pgtypes.Env{ExtraFloatDigits: 0, ByteaOutput: "escape", DateStyle: "ISO, MDY", IntervalStyle: "postgres"})
	zero.want(t, `SELECT '\x00615cff'::bytea`, `\000a\\\377`, "SELECT 1")
	zero.want(t, `SELECT 0.1::float4::float8, 1e20::float8`, "0.100000001490116|1e+20", "SELECT 1")
	one := newPipeline(t, pgtypes.DefaultEnv())
	one.want(t, `SELECT 0.1::float4::float8`, "0.10000000149011612", "SELECT 1")
}
