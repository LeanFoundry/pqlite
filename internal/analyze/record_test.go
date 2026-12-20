//go:build pgrecord

package analyze

// The recorder writes testdata/ref/*.tsv from the reference PostgreSQL 18.7 server:
//
//	go test -tags pgrecord -run TestRecord -count=1 ./internal/analyze
//
// PQLITE_RECORD=from,target (file names, comma separated) records only those files and leaves the
// others as they are.
//
// It talks to 127.0.0.1:55432 (PQLITE_REFPG_PORT overrides the port) as user postgres and never
// starts or stops the server. A case is one statement SELECT <expr> AS x [FROM rel]. Three probes
// run per case:
//
//   - describe: a Prepare gives the result column (name, type OID, typmod) or the error
//     (SQLSTATE, position, message, detail, hint);
//   - tree: in a transaction that is rolled back, CREATE TEMP VIEW _v AS <case> stores the
//     analyzed query in pg_rewrite; pgnode_test.go turns its first target expression into the
//     shape dump of dump.go. A node the typed tree lacks (a SubLink, a RowExpr, ...) records "-";
//   - value (the fold file, FROM-less cases): the SELECT runs and its text value is recorded.
//
// A query file (query in refCases) holds whole SELECT, VALUES and set operation statements and has the same probes except
// that the describe probe gives any number of result columns, the tree is the shape dump of the
// whole stored Query (evActionQueryShape), and there is no value probe. When two result columns
// have one name the view is created as _v(c1, ..., cn) and the tree ignores the names of the
// top-level target entries. A CREATE VIEW that fails (a void column, for one) records
// "-" for the tree.
//
// A query file of INSERT, UPDATE and DELETE statements has no view: its tree probe, in a
// transaction that is rolled back, is CREATE FUNCTION pg_temp._f() ... BEGIN ATOMIC <case>; END
// with check_function_bodies off, and the tree is the shape dump of the Query in pg_proc.prosqlbody
// (sqlBodyQueryShape). The result columns are the RETURNING list, and no names are ignored. A body
// that fails after the describe probe succeeded ends the test.
//
// Nothing else is written to the server.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func sel(expr string) string { return "SELECT " + expr + " AS x" }

func selFrom(expr, from string) string { return "SELECT " + expr + " AS x FROM " + from }

// each applies f to every element of exprs.
func each(f func(string) string, exprs ...string) []string {
	out := make([]string, len(exprs))
	for i, e := range exprs {
		out[i] = f(e)
	}
	return out
}

func fromClass(expr string) string { return selFrom(expr, "pg_class") }

// refCases returns the cases of each file, in file order.
func refCases() []struct {
	name  string
	sqls  []string
	value bool // run the value probe on FROM-less cases
	query bool // whole statements: record the shape of the Query
} {
	return []struct {
		name  string
		sqls  []string
		value bool
		query bool
	}{
		{"coerce", coerceCases(), false, false},
		{"oper", operCases(), false, false},
		{"func", funcCases(), false, false},
		{"colref", colrefCases(), false, false},
		{"special", specialCases(), false, false},
		{"collate", collateCases(), false, false},
		{"fold", foldCases(), true, false},
		{"from", fromCases(), false, true},
		{"target", targetCases(), false, true},
		{"clause", clauseCases(), false, true},
		{"sort", sortCases(), false, true},
		{"group", groupCases(), false, true},
		{"agg", aggCases(), false, true},
		{"sublink", sublinkCases(), false, true},
		{"values", valuesCases(), false, true},
		{"setop", setopCases(), false, true},
		{"locking", lockingCases(), false, true},
		{"errors", errorsCases(), false, true},
		{"insert", insertCases(), false, true},
		{"update", updateCases(), false, true},
		{"delete", deleteCases(), false, true},
		{"returning", returningCases(), false, true},
	}
}

// errorsStatements are the SELECT statements of src/test/regress/sql/errors.sql, by the line each is
// on, without the ";". Its DELETE statement is a case of the delete file.
var errorsStatements = []struct {
	line int
	sql  string
}{
	{6, `select 1`},
	{20, `select`},
	{23, `select * from nonesuch`},
	{26, `select nonesuch from pg_database`},
	{29, `select distinct from pg_database`},
	{32, `select * from pg_database where nonesuch = pg_database.datname`},
	{35, `select * from pg_database where pg_database.datname = nonesuch`},
	{38, `select distinct on (foobar) * from pg_database`},
	{41, `select null from pg_database group by datname for update`},
	{42, `select null from pg_database group by grouping sets (()) for update`},
}

func errorsCases() []string {
	var sqls []string
	for _, st := range errorsStatements {
		sqls = append(sqls, st.sql)
	}
	return sqls
}

// errorsHeader says which lines of errors.sql the rows of the errors file are.
func errorsHeader() string {
	var b strings.Builder
	b.WriteString("# The SELECT statements of src/test/regress/sql/errors.sql, by line:\n")
	for _, st := range errorsStatements {
		fmt.Fprintf(&b, "#   %d: %s\n", st.line, st.sql)
	}
	return b.String()
}

// fromCases are whole statements that exercise the FROM clause: the range table, joins with ON,
// USING and NATURAL, subqueries and LATERAL, and the errors that go with them.
func fromCases() []string {
	return []string{
		`SELECT 1 FROM pg_namespace, pg_namespace`,
		`SELECT 1 FROM pg_namespace n, pg_am n`,
		`SELECT 1 FROM pg_am a JOIN pg_am a ON true`,
		`SELECT 1 FROM nosuch`,
		`SELECT 1 FROM nosuch.pg_class`,
		`SELECT 1 FROM pg_catalog.nosuch`,
		`SELECT 1 FROM public.pg_class`,
		`SELECT 1 FROM nosuchdb.pg_catalog.pg_class`,
		`SELECT 1 FROM pg_namespace AS n(a, b, c, d, e)`,
		`SELECT 1 FROM (SELECT 1) AS s(a, b)`,
		`SELECT 1 FROM ((SELECT 1 AS a) x JOIN (SELECT 2 AS b) y ON true) AS j(c, d, e)`,
		`SELECT 1 FROM pg_am a JOIN pg_namespace n USING (oid, oid)`,
		`SELECT 1 FROM (pg_am a CROSS JOIN pg_am b) JOIN pg_namespace n USING (oid)`,
		`SELECT 1 FROM pg_namespace n JOIN (pg_am a CROSS JOIN pg_am b) USING (oid)`,
		`SELECT 1 FROM pg_am a JOIN pg_namespace n USING (nspname)`,
		`SELECT 1 FROM pg_am a JOIN pg_namespace n USING (amname)`,
		`SELECT 1 FROM pg_am a JOIN pg_namespace n ON n.oid`,
		`SELECT 1 FROM pg_am a NATURAL JOIN (SELECT 1 AS oid, 2 AS oid) s`,
		`SELECT 1 FROM (SELECT 1 AS oid, 2 AS oid) s JOIN pg_am USING (oid)`,
		`SELECT oid FROM pg_am, pg_namespace`,
		`SELECT a.oid FROM (pg_am a JOIN pg_namespace n USING (oid)) j`,
		`SELECT 1 FROM pg_am a, pg_namespace n JOIN pg_language l ON a.oid = l.oid`,
		`SELECT 1 FROM pg_am a, pg_namespace n JOIN pg_language l ON amname = lanname`,
		`SELECT amname FROM pg_am`,
		`SELECT a.amname FROM pg_am a`,
		`SELECT 1 FROM ONLY pg_am`,
		`SELECT 1 FROM postgres.pg_catalog.pg_am`,
		`SELECT * FROM pg_am`,
		`SELECT * FROM pg_am a, pg_namespace n`,
		`SELECT a.*, n.nspname FROM pg_am a, pg_namespace n`,
		`SELECT pg_catalog.pg_am.* FROM pg_am`,
		`SELECT postgres.pg_catalog.pg_am.* FROM pg_am`,
		`SELECT * FROM pg_am AS a(x, y)`,
		`SELECT x, amhandler FROM pg_am AS a(x, y)`,
		`SELECT * FROM (SELECT 1 AS a)`,
		`SELECT 1 FROM pg_class_oid_index`,
		`SELECT 1 FROM pg_class_oid_index AS i`,
		`SELECT * FROM (SELECT 1 AS a) s`,
		`SELECT * FROM (SELECT 1 AS a, 2 AS b) s(x)`,
		`SELECT s.a FROM (SELECT amname AS a FROM pg_am) s`,
		`SELECT * FROM (SELECT 'a', 1) s`,
		`SELECT * FROM pg_am a JOIN pg_namespace n ON a.oid = n.oid`,
		`SELECT * FROM pg_am a LEFT JOIN pg_namespace n ON a.oid = n.oid`,
		`SELECT * FROM pg_am a RIGHT JOIN pg_namespace n ON a.oid = n.oid`,
		`SELECT * FROM pg_am a FULL JOIN pg_namespace n ON a.oid = n.oid`,
		`SELECT * FROM pg_am a CROSS JOIN pg_namespace n`,
		`SELECT * FROM pg_am a JOIN pg_namespace n USING (oid)`,
		`SELECT * FROM pg_am a LEFT JOIN pg_namespace n USING (oid)`,
		`SELECT * FROM pg_am a RIGHT JOIN pg_namespace n USING (oid)`,
		`SELECT * FROM pg_am a FULL JOIN pg_namespace n USING (oid)`,
		`SELECT oid, amname, nspname FROM pg_am NATURAL JOIN pg_namespace`,
		`SELECT * FROM pg_am NATURAL LEFT JOIN pg_namespace`,
		`SELECT * FROM pg_am NATURAL FULL JOIN pg_namespace`,
		`SELECT * FROM pg_am NATURAL JOIN (SELECT 1 AS zz) s`,
		`SELECT * FROM pg_am a JOIN pg_namespace n USING (oid) AS u`,
		`SELECT u.oid FROM pg_am a JOIN pg_namespace n USING (oid) AS u`,
		`SELECT j.oid, j.amname FROM (pg_am a JOIN pg_namespace n USING (oid)) AS j`,
		`SELECT * FROM (pg_am a JOIN pg_namespace n ON true) AS j(c1, c2)`,
		`SELECT a.oid, n.oid FROM pg_am a JOIN pg_namespace n USING (oid)`,
		`SELECT oid FROM pg_am a JOIN pg_namespace n USING (oid)`,
		`SELECT oid FROM pg_am a FULL JOIN pg_namespace n USING (oid)`,
		`SELECT * FROM (SELECT 1::int4 AS k) a FULL JOIN (SELECT 2::int2 AS k) b USING (k)`,
		`SELECT k FROM (SELECT 1::int2 AS k) a JOIN (SELECT 2::int4 AS k) b USING (k)`,
		`SELECT * FROM (SELECT 'a'::varchar(3) AS k) a JOIN (SELECT 'b'::varchar(5) AS k) b USING (k)`,
		`SELECT * FROM (SELECT 'a'::varchar(3) AS k) a FULL JOIN (SELECT 'b'::varchar(5) AS k) b USING (k)`,
		`SELECT a.oid, n.nspname, l.lanname FROM pg_am a LEFT JOIN pg_namespace n ON a.oid = n.oid FULL JOIN pg_language l ON n.oid = l.oid`,
		`SELECT * FROM pg_am a LEFT JOIN pg_namespace n USING (oid) FULL JOIN pg_language l USING (oid)`,
		`SELECT * FROM pg_am a RIGHT JOIN (pg_namespace n LEFT JOIN pg_language l ON n.oid = l.oid) ON a.oid = n.oid`,
		`SELECT * FROM pg_am a, pg_namespace n JOIN pg_language l ON n.oid = l.oid`,
		`SELECT * FROM pg_am a, LATERAL (SELECT a.oid AS x) s`,
		`SELECT * FROM pg_am a, LATERAL (SELECT amname AS x) s`,
		`SELECT * FROM pg_am a LEFT JOIN LATERAL (SELECT a.oid AS x) s ON true`,
		`SELECT * FROM pg_am a JOIN LATERAL (SELECT a.oid AS x) s ON true`,
		`SELECT * FROM pg_am a CROSS JOIN LATERAL (SELECT a.oid AS x) s`,
		`SELECT * FROM pg_am a RIGHT JOIN LATERAL (SELECT a.oid AS x) s ON true`,
		`SELECT * FROM pg_am a FULL JOIN LATERAL (SELECT a.oid AS x) s ON true`,
		`SELECT 1 FROM pg_am a, (SELECT a.oid AS x) s`,
		`SELECT 1 FROM pg_am a, (SELECT amname AS x) s`,
		`SELECT * FROM (SELECT 1 AS a) s1, LATERAL (SELECT s1.a AS b) s2`,
		`SELECT * FROM pg_am a, LATERAL (SELECT * FROM pg_namespace n, LATERAL (SELECT a.oid AS q) z) s`,
	}
}

// targetCases are whole statements that exercise the target list: "*" and "t.*", the names that
// FigureColname gives, unknown literals and NULL as outputs, the origin of a column, and the hints of
// a column that does not exist.
func targetCases() []string {
	return []string{
		`SELECT *`,
		`SELECT 1`,
		`SELECT 1, 2 AS b, 'x'`,
		`SELECT 'a'`,
		`SELECT NULL`,
		`SELECT 'a' AS u, NULL AS v, 1 AS w`,
		`SELECT * FROM (SELECT 'a' AS u, NULL AS v) s`,
		`SELECT amname::text FROM pg_am`,
		`SELECT 1::int8`,
		`SELECT CAST('a' AS varchar(3))`,
		`SELECT CAST(1 AS int2)`,
		`SELECT 1::"char"`,
		`SELECT NULLIF(1, 2)`,
		`SELECT COALESCE(1, 2)`,
		`SELECT GREATEST(1, 2), LEAST(1, 2)`,
		`SELECT CASE WHEN true THEN 1 END`,
		`SELECT CASE WHEN true THEN 1 ELSE 2 END`,
		`SELECT CASE WHEN true THEN 1 ELSE oid END FROM pg_am`,
		`SELECT length('a'), pg_catalog.length('a'), upper('a')`,
		`SELECT current_user, current_catalog, session_user, user, current_schema, current_role`,
		`SELECT current_date`,
		`SELECT 1 + 2, 1 IS NULL, NOT true`,
		`SELECT 'a' COLLATE "C"`,
		`SELECT amname COLLATE "C" FROM pg_am`,
		`SELECT (amname) FROM pg_am`,
		`SELECT amname, amname FROM pg_am`,
		`SELECT amname AS "Mixed Case" FROM pg_am`,
		`SELECT oid AS amname FROM pg_am`,
		`SELECT ctid, tableoid FROM pg_am`,
		`SELECT amname || 'x' FROM pg_am`,
		`SELECT a.* FROM pg_am a`,
		`SELECT s.* FROM (SELECT 1 AS a, 2 AS b) s`,
		`SELECT pg_am.* FROM pg_am a`,
		`SELECT nosuch.* FROM pg_am`,
		`SELECT public.pg_am.* FROM pg_am`,
		`SELECT a.*, a.* FROM pg_am a`,
		`SELECT *, 1 AS one FROM pg_am`,
		`SELECT a.b.c.* FROM pg_am a`,
		`SELECT a.b.c.d.* FROM pg_am a`,
		`SELECT amnam FROM pg_am`,
		`SELECT "AmName" FROM pg_am`,
		`SELECT a.amnam FROM pg_am a`,
		`SELECT oidd FROM pg_am a, pg_namespace n`,
		`SELECT nspnam FROM pg_am a JOIN pg_namespace n USING (oid)`,
		`SELECT zzzzzz FROM pg_am`,
		`SELECT a.zzzzzz FROM pg_am a`,
		`SELECT a.nspname FROM pg_am a, pg_namespace n`,
		`SELECT pg_am.amname FROM pg_am a`,
		`SELECT b.amname FROM pg_am a`,
		`SELECT ctid FROM pg_am a JOIN pg_namespace n ON true`,
		`SELECT ctid FROM pg_am a JOIN (SELECT 1 AS z) s ON true`,
		`SELECT amname FROM (SELECT 1 AS z) s, pg_am a`,
		`SELECT (SELECT 1)`,
		`SELECT EXISTS (SELECT 1)`,
		`SELECT ARRAY(SELECT 1)`,
	}
}

// clauseCases are whole statements that exercise WHERE, LIMIT and OFFSET, and the order in which
// PostgreSQL reports the errors of the clauses and of collation assignment.
func clauseCases() []string {
	return []string{
		`SELECT 1 WHERE true`,
		`SELECT 1 WHERE false`,
		`SELECT 1 WHERE NULL`,
		`SELECT 1 WHERE 'true'`,
		`SELECT 1 WHERE 1`,
		`SELECT 1 WHERE 'a'`,
		`SELECT 'a' = 'b' WHERE NULL IS NULL`,
		`SELECT 1 FROM pg_am WHERE amname`,
		`SELECT 1 FROM pg_am WHERE amname = 'btree'`,
		`SELECT 1 FROM pg_am WHERE oid = 403`,
		`SELECT 1 FROM pg_am WHERE amname = 'x' AND oid > 1 OR amtype = 'i'`,
		`SELECT 1 FROM pg_am WHERE nosuch`,
		`SELECT 1 FROM pg_am WHERE amnam = 'x'`,
		`SELECT 1 FROM pg_am a WHERE a.amname = 'x'`,
		`SELECT 1 FROM pg_am a WHERE pg_am.amname = 'x'`,
		`SELECT 1 FROM pg_am a JOIN pg_namespace n ON a.oid = n.oid WHERE a.oid > 1`,
		`SELECT * FROM (SELECT oid FROM pg_am WHERE amname = 'heap') s WHERE oid > 1`,
		`SELECT 1 FROM pg_am, pg_namespace WHERE oid = 1`,
		`SELECT 1 FROM pg_am WHERE amname COLLATE "C" = 'x'`,
		`SELECT 1 FROM pg_am a LEFT JOIN pg_namespace n ON true WHERE n.oid IS NULL`,
		`SELECT oid FROM pg_am a FULL JOIN pg_namespace n USING (oid) WHERE oid = 1`,
		`SELECT 1 LIMIT 1`,
		`SELECT 1 LIMIT NULL`,
		`SELECT 1 LIMIT ALL`,
		`SELECT 1 OFFSET 1`,
		`SELECT 1 LIMIT 1 OFFSET 2`,
		`SELECT 1 LIMIT '1'`,
		`SELECT 1 LIMIT 1::int2`,
		`SELECT 1 LIMIT 1::int8`,
		`SELECT 1 LIMIT 1 + 1`,
		`SELECT 1 LIMIT 'a'`,
		`SELECT 1 LIMIT true`,
		`SELECT 1 OFFSET true`,
		`SELECT 1 LIMIT 'x'::text`,
		`SELECT 1 OFFSET NULL`,
		`SELECT 1 FROM pg_am LIMIT oid`,
		`SELECT 1 FROM pg_am OFFSET oid`,
		`SELECT 1 FROM pg_am a LIMIT a.oid + 1`,
		`SELECT 1 FROM pg_am LIMIT amname`,
		`SELECT 1 FETCH FIRST 1 ROWS ONLY`,
		`SELECT 1 FETCH FIRST ROW ONLY`,
		`SELECT 1 FETCH NEXT 2 ROWS ONLY`,
		`SELECT 1 OFFSET 1 ROW`,
		`SELECT 1 LIMIT length('abc')`,
		`SELECT 1 LIMIT nosuch`,
		`SELECT 1 LIMIT (1)`,
		`SELECT * FROM (SELECT 1 AS a LIMIT 1) s`,
		`SELECT * FROM (SELECT amname FROM pg_am LIMIT 2 OFFSET 1) s WHERE amname = 'x'`,
		`SELECT * FROM pg_am a, LATERAL (SELECT 1 AS x LIMIT a.oid) s`,
		`SELECT 'a'::text COLLATE "C" < 'b'::text COLLATE "POSIX"`,
		`SELECT 'a'::text COLLATE "C" < 'b'::text COLLATE "POSIX" FROM pg_am WHERE 1`,
		`SELECT 'a'::text COLLATE "C" < 'b'::text COLLATE "POSIX" FROM pg_am WHERE nosuch`,
		`SELECT 1 FROM pg_am WHERE 'a'::text COLLATE "C" < 'b'::text COLLATE "POSIX" LIMIT true`,
		`SELECT 'a'::text COLLATE "C" < 'b'::text COLLATE "POSIX" FROM pg_am WHERE 'c'::text COLLATE "C" < 'd'::text COLLATE "POSIX"`,
		`SELECT 1 FROM pg_am WHERE 1 GROUP BY oid`,
		`SELECT 1 FROM pg_am WHERE 1 HAVING true`,
		`SELECT 1 FROM pg_am WHERE 1 ORDER BY 1`,
		`SELECT 1 FROM pg_am WHERE 1 FOR UPDATE`,
		`SELECT 1 FROM pg_am WHERE true ORDER BY 1`,
		`SELECT 1 FROM pg_am GROUP BY oid LIMIT true`,
		`SELECT DISTINCT 1 FROM pg_am LIMIT true`,
		`SELECT 1 FETCH FIRST 1 ROWS WITH TIES`,
	}
}

// sortCases are whole statements that exercise ORDER BY, DISTINCT and DISTINCT ON: the output name
// and position rules of the SQL92 sort items, USING, junk columns, and the operator lookups.
func sortCases() []string {
	return []string{
		`SELECT amname FROM pg_am ORDER BY amname`,
		`SELECT amname FROM pg_am ORDER BY 1`,
		`SELECT amname FROM pg_am ORDER BY amname DESC`,
		`SELECT amname FROM pg_am ORDER BY amname ASC NULLS FIRST`,
		`SELECT amname FROM pg_am ORDER BY amname DESC NULLS LAST`,
		`SELECT amname FROM pg_am ORDER BY amname USING <`,
		`SELECT amname FROM pg_am ORDER BY amname USING >`,
		`SELECT amname FROM pg_am ORDER BY oid USING OPERATOR(pg_catalog.>)`,
		`SELECT amname FROM pg_am ORDER BY oid USING >= `,
		`SELECT amname FROM pg_am ORDER BY amname USING =`,
		`SELECT amname FROM pg_am ORDER BY amname USING <>`,
		`SELECT amname FROM pg_am ORDER BY amname USING !!!`,
		`SELECT amname FROM pg_am ORDER BY nosuch`,
		`SELECT amname FROM pg_am ORDER BY 2`,
		`SELECT amname FROM pg_am ORDER BY 0`,
		`SELECT amname FROM pg_am ORDER BY -1`,
		`SELECT amname FROM pg_am ORDER BY 1.5`,
		`SELECT amname FROM pg_am ORDER BY 'a'`,
		`SELECT amname FROM pg_am ORDER BY NULL`,
		`SELECT amname FROM pg_am ORDER BY true`,
		`SELECT amname FROM pg_am ORDER BY oid`,
		`SELECT amname AS n FROM pg_am ORDER BY n`,
		`SELECT amname AS oid FROM pg_am ORDER BY oid`,
		`SELECT amname AS n, oid AS n FROM pg_am ORDER BY n`,
		`SELECT amname, amname FROM pg_am ORDER BY amname`,
		`SELECT amname AS a, amhandler AS a FROM pg_am ORDER BY a`,
		`SELECT amname AS n FROM pg_am ORDER BY n || 'x'`,
		`SELECT amname FROM pg_am ORDER BY amname || 'x'`,
		`SELECT amname FROM pg_am ORDER BY upper(amname), oid`,
		`SELECT amname FROM pg_am ORDER BY amname, amname`,
		`SELECT amname FROM pg_am ORDER BY amname, amname DESC`,
		`SELECT amname FROM pg_am ORDER BY 1, 1 DESC`,
		`SELECT amname COLLATE "C" FROM pg_am ORDER BY 1`,
		`SELECT amname FROM pg_am ORDER BY amname COLLATE "C"`,
		`SELECT amname FROM pg_am ORDER BY amname COLLATE "nosuch"`,
		`SELECT 1 ORDER BY 1`,
		`SELECT 'a' ORDER BY 1`,
		`SELECT NULL ORDER BY 1`,
		`SELECT 1 AS x ORDER BY x`,
		`SELECT 1, 2 ORDER BY 2, 1`,
		`SELECT * FROM pg_am ORDER BY 1`,
		`SELECT * FROM pg_am ORDER BY oid, amname`,
		`SELECT a.oid FROM pg_am a ORDER BY a.oid`,
		`SELECT a.oid FROM pg_am a, pg_namespace n ORDER BY n.oid`,
		`SELECT oid FROM pg_am a, pg_namespace n ORDER BY oid`,
		`SELECT oid FROM pg_am ORDER BY oid LIMIT 1`,
		`SELECT oid FROM pg_am ORDER BY oid, nosuch`,
		`SELECT * FROM (SELECT oid FROM pg_am ORDER BY oid) s`,
		`SELECT s.x FROM (SELECT oid AS x FROM pg_am) s ORDER BY s.x DESC`,
		`SELECT relacl FROM pg_class ORDER BY relacl`,
		`SELECT proargtypes FROM pg_proc ORDER BY proargtypes`,
		`SELECT amtype FROM pg_am ORDER BY amtype`,
		`SELECT prosqlbody FROM pg_proc ORDER BY prosqlbody`,
		`SELECT 1 FROM pg_proc ORDER BY prosqlbody DESC`,
		`SELECT oid FROM pg_am a FULL JOIN pg_namespace n USING (oid) ORDER BY oid`,
		`SELECT a.oid FROM pg_am a LEFT JOIN pg_namespace n ON true ORDER BY n.oid`,
		`SELECT 'a'::text COLLATE "C" < 'b'::text COLLATE "POSIX" FROM pg_am ORDER BY 1`,
		`SELECT amname || relname FROM pg_am, pg_class ORDER BY 1`,
		`SELECT DISTINCT amname FROM pg_am`,
		`SELECT DISTINCT 1`,
		`SELECT DISTINCT amname, amtype FROM pg_am`,
		`SELECT DISTINCT amname FROM pg_am ORDER BY amname`,
		`SELECT DISTINCT amname FROM pg_am ORDER BY oid`,
		`SELECT DISTINCT amname FROM pg_am ORDER BY 1 DESC`,
		`SELECT DISTINCT amname, oid FROM pg_am ORDER BY oid, amname`,
		`SELECT DISTINCT * FROM pg_am`,
		`SELECT DISTINCT amname FROM pg_am ORDER BY amname USING >`,
		`SELECT DISTINCT relacl FROM pg_class`,
		`SELECT DISTINCT prosqlbody FROM pg_proc`,
		`SELECT DISTINCT 'a'`,
		`SELECT DISTINCT NULL`,
		`SELECT DISTINCT amname FROM pg_am LIMIT 1`,
		`SELECT DISTINCT amname AS n FROM pg_am ORDER BY n`,
		`SELECT DISTINCT ON (amname) amname, oid FROM pg_am ORDER BY amname, oid`,
		`SELECT DISTINCT ON (amname) amname, oid FROM pg_am`,
		`SELECT DISTINCT ON (amname) amname, oid FROM pg_am ORDER BY oid`,
		`SELECT DISTINCT ON (1) amname FROM pg_am ORDER BY 1`,
		`SELECT DISTINCT ON (oid, amname) amname FROM pg_am ORDER BY amname, oid`,
		`SELECT DISTINCT ON (oid, amname) amname FROM pg_am ORDER BY oid`,
		`SELECT DISTINCT ON (amname) amname FROM pg_am ORDER BY amname DESC`,
		`SELECT DISTINCT ON (nosuch) 1`,
		`SELECT DISTINCT ON (amname, amname) amname FROM pg_am`,
		`SELECT DISTINCT ON (amname || 'x') amname FROM pg_am`,
		`SELECT DISTINCT ON (relacl) relname FROM pg_class`,
		`SELECT DISTINCT ON (5) 1`,
		`SELECT DISTINCT ON (amname) amname FROM pg_am ORDER BY amname, oid`,
		`SELECT DISTINCT ON (amname) amname FROM pg_am ORDER BY oid, amname`,
		`SELECT DISTINCT ON (oid) oid FROM pg_am LIMIT 1`,
		`SELECT DISTINCT ON (amtype) amname FROM pg_am ORDER BY amtype USING >, amname`,
		`SELECT amname FROM pg_am ORDER BY (SELECT 1)`,
		`SELECT amname FROM pg_am a ORDER BY (SELECT a.oid)`,
		`SELECT amname FROM pg_am ORDER BY (SELECT amname)`,
		`SELECT (SELECT 1) AS s FROM pg_am ORDER BY s`,
		`SELECT (SELECT 1) FROM pg_am ORDER BY 1`,
		`SELECT DISTINCT amname FROM pg_am ORDER BY (SELECT 1)`,
		`SELECT DISTINCT ON ((SELECT 1)) amname FROM pg_am`,
		`SELECT amname FROM pg_am ORDER BY EXISTS (SELECT 1) DESC`,
		`SELECT DISTINCT r FROM (VALUES (NULL::int4range)) v(r)`,
		`SELECT r FROM (VALUES (NULL::int4range)) v(r) ORDER BY r`,
		`SELECT DISTINCT m FROM (VALUES (NULL::int4multirange)) v(m)`,
		`SELECT DISTINCT r FROM (VALUES (NULL::money[])) v(r)`,
	}
}

// groupCases are whole statements that exercise GROUP BY and HAVING: the target entries of the items,
// the ungrouped-column errors, the *GROUP* range table entry and the join aliases under it. The
// functional dependency on a primary key is not supported in pqlite yet.
func groupCases() []string {
	return []string{
		`SELECT amname FROM pg_am GROUP BY amname`,
		`SELECT amtype FROM pg_am GROUP BY amtype`,
		`SELECT amtype, amname FROM pg_am GROUP BY amtype, amname`,
		`SELECT amname FROM pg_am GROUP BY 1`,
		`SELECT amname FROM pg_am GROUP BY 2`,
		`SELECT amname FROM pg_am GROUP BY 0`,
		`SELECT amname FROM pg_am GROUP BY 'a'`,
		`SELECT amname FROM pg_am GROUP BY NULL`,
		`SELECT amname FROM pg_am GROUP BY nosuch`,
		`SELECT amname AS n FROM pg_am GROUP BY n`,
		`SELECT amname AS oid FROM pg_am GROUP BY oid`,
		`SELECT oid AS amname FROM pg_am GROUP BY amname`,
		`SELECT amname AS n, oid AS n FROM pg_am GROUP BY n`,
		`SELECT amname FROM pg_am GROUP BY amname, amname`,
		`SELECT amname FROM pg_am GROUP BY amname, 1`,
		`SELECT amname || 'x' FROM pg_am GROUP BY amname`,
		`SELECT amname || 'x' FROM pg_am GROUP BY amname || 'x'`,
		`SELECT amname || 'x' AS y FROM pg_am GROUP BY y`,
		`SELECT upper(amname) FROM pg_am GROUP BY upper(amname)`,
		`SELECT amname FROM pg_am GROUP BY upper(amname)`,
		`SELECT 1 FROM pg_am GROUP BY amname`,
		`SELECT 1 FROM pg_class GROUP BY relpages + 1`,
		`SELECT relpages + 1 FROM pg_class GROUP BY relpages`,
		`SELECT relpages + 1 FROM pg_class GROUP BY relpages + 1`,
		`SELECT relpages FROM pg_class GROUP BY relpages + 1`,
		`SELECT 1 + 1 FROM pg_am GROUP BY 1 + 1`,
		`SELECT length(amname) FROM pg_am GROUP BY amname`,
		`SELECT amname FROM pg_am a GROUP BY a.amname`,
		`SELECT a.amname FROM pg_am a GROUP BY amname`,
		`SELECT amname FROM pg_am GROUP BY pg_am.amname`,
		`SELECT amname, amtype FROM pg_am GROUP BY (amname, amtype)`,
		`SELECT amtype FROM pg_am GROUP BY (amname, amtype)`,
		`SELECT amtype FROM pg_am GROUP BY (amtype)`,
		`SELECT amname FROM pg_am GROUP BY amname ORDER BY amname`,
		`SELECT amname FROM pg_am GROUP BY amname ORDER BY amname DESC`,
		`SELECT amname FROM pg_am GROUP BY amname ORDER BY 1 USING >`,
		`SELECT amname FROM pg_am GROUP BY amname ORDER BY oid`,
		`SELECT amtype, amname FROM pg_am GROUP BY amtype, amname ORDER BY amname DESC, amtype`,
		`SELECT amtype FROM pg_am GROUP BY amtype ORDER BY amtype DESC NULLS FIRST`,
		`SELECT amname FROM pg_am GROUP BY amname HAVING amname > 'a'`,
		`SELECT amname FROM pg_am GROUP BY amname HAVING oid > 1`,
		`SELECT amname FROM pg_am HAVING true`,
		`SELECT 1 FROM pg_am HAVING true`,
		`SELECT 1 HAVING 1`,
		`SELECT 1 HAVING true`,
		`SELECT 1 FROM pg_am GROUP BY amname HAVING amname = 'x'`,
		`SELECT relacl FROM pg_class GROUP BY relacl`,
		`SELECT prosqlbody FROM pg_proc GROUP BY prosqlbody`,
		`SELECT 1 FROM pg_proc GROUP BY prosqlbody`,
		`SELECT relname FROM pg_class GROUP BY relname COLLATE "C"`,
		`SELECT x FROM (SELECT oid AS x FROM pg_am) s GROUP BY x`,
		`SELECT s.x FROM (SELECT oid AS x FROM pg_am) s GROUP BY s.x`,
		`SELECT * FROM (SELECT amtype FROM pg_am GROUP BY amtype) s`,
		`SELECT * FROM (SELECT amtype, amname FROM pg_am GROUP BY amtype) s`,
		`SELECT amtype FROM pg_am GROUP BY amtype LIMIT 1`,
		`SELECT amtype FROM pg_am GROUP BY amtype LIMIT oid`,
		`SELECT amtype FROM pg_am WHERE amname = 'x' GROUP BY amtype`,
		`SELECT oid FROM pg_am a JOIN pg_namespace n USING (oid) GROUP BY oid`,
		`SELECT a.oid FROM pg_am a JOIN pg_namespace n USING (oid) GROUP BY oid`,
		`SELECT oid FROM pg_am a FULL JOIN pg_namespace n USING (oid) GROUP BY oid`,
		`SELECT a.oid FROM pg_am a FULL JOIN pg_namespace n USING (oid) GROUP BY oid`,
		`SELECT oid FROM pg_am a FULL JOIN pg_namespace n USING (oid) GROUP BY a.oid`,
		`SELECT n.nspname FROM pg_am a LEFT JOIN pg_namespace n ON a.oid = n.oid GROUP BY n.nspname`,
		`SELECT n.nspname FROM pg_am a LEFT JOIN pg_namespace n ON a.oid = n.oid GROUP BY a.amname`,
		`SELECT j.oid FROM (pg_am a JOIN pg_namespace n USING (oid)) AS j GROUP BY j.oid`,
		`SELECT amtype FROM pg_am a(x, y, z, w) GROUP BY amtype`,
		`SELECT w FROM pg_am a(x, y, z, w) GROUP BY w`,
		`SELECT y FROM pg_am a(x, y, z, w) GROUP BY w`,
		`SELECT ctid FROM pg_am GROUP BY amname`,
		`SELECT oid, amname FROM pg_am GROUP BY oid`,
		`SELECT * FROM pg_am GROUP BY oid`,
		`SELECT * FROM pg_am GROUP BY amname`,
		`SELECT amname FROM pg_am GROUP BY oid`,
		`SELECT amname FROM pg_am GROUP BY amname, oid ORDER BY oid DESC`,
		`SELECT a.amname FROM pg_am a, pg_namespace n GROUP BY a.oid, n.nspname`,
		`SELECT nspname FROM pg_am a, pg_namespace n GROUP BY a.oid`,
		`SELECT 1 FROM pg_am GROUP BY ()`,
		`SELECT 1 GROUP BY ROLLUP (1)`,
		`SELECT amname FROM pg_am GROUP BY CUBE (amname)`,
		`SELECT amname FROM pg_am GROUP BY GROUPING SETS ((amname), ())`,
		`SELECT amname FROM pg_am GROUP BY DISTINCT amname`,
		`SELECT (SELECT amname) FROM pg_am GROUP BY amname`,
		`SELECT amname FROM pg_am GROUP BY amname HAVING (SELECT amname) > 'a'`,
		`SELECT amname FROM pg_am GROUP BY nosuch.x`,
		`SELECT oid FROM pg_am GROUP BY oid LIMIT true`,
		`SELECT amname FROM pg_am GROUP BY amname HAVING EXISTS (SELECT 1 WHERE amname = 'x')`,
		`SELECT amname, (SELECT oid FROM pg_namespace LIMIT 1) FROM pg_am GROUP BY amname`,
		`SELECT (SELECT amtype) FROM pg_am GROUP BY amname`,
		`SELECT amtype FROM pg_am GROUP BY amtype, (SELECT 1)`,
		`SELECT a.amname FROM pg_am a GROUP BY a.amname HAVING EXISTS (SELECT a.amname)`,
		`SELECT 1 FROM pg_am a GROUP BY a.amname HAVING (SELECT a.oid) > 1`,
		`SELECT (SELECT 1) FROM pg_am GROUP BY 1`,
		`SELECT a.amname FROM pg_am a GROUP BY a.amname HAVING (SELECT a.amname || 'x') > 'a'`,
		`SELECT (SELECT x FROM (VALUES (c.relname)) v(x)) FROM pg_class c GROUP BY c.relkind`,
		`SELECT attname FROM pg_attribute GROUP BY attrelid`,
		`SELECT refobjid FROM pg_depend GROUP BY objid`,
	}
}

// aggCases are whole statements that exercise aggregate calls: DISTINCT, ORDER BY and FILTER inside
// the call, the level of the aggregate and where it may stand, the collation of its arguments, and
// the ungrouped-column errors that an aggregate takes away or leaves.
func aggCases() []string {
	return []string{
		`SELECT count(*) FROM pg_am`,
		`SELECT count(*)`,
		`SELECT count(oid) FROM pg_am`,
		`SELECT count(*) FROM pg_am WHERE oid > 1`,
		`SELECT count(DISTINCT amname) FROM pg_am`,
		`SELECT count(ALL amname) FROM pg_am`,
		`SELECT sum(oid) FROM pg_am`,
		`SELECT sum(relpages) FROM pg_class`,
		`SELECT sum(reltuples) FROM pg_class`,
		`SELECT min(amname) FROM pg_am`,
		`SELECT max(amname), min(oid) FROM pg_am`,
		`SELECT max(amname) FROM pg_am GROUP BY amtype`,
		`SELECT amtype, count(*) FROM pg_am GROUP BY amtype`,
		`SELECT amtype, count(*) FROM pg_am GROUP BY 1`,
		`SELECT amtype, count(*) AS c FROM pg_am GROUP BY amtype HAVING count(*) > 1`,
		`SELECT amtype FROM pg_am GROUP BY amtype HAVING count(*) > 1`,
		`SELECT count(*) FROM pg_am HAVING count(*) > 1`,
		`SELECT count(*) FROM pg_am ORDER BY count(*)`,
		`SELECT amtype FROM pg_am GROUP BY amtype ORDER BY count(*) DESC`,
		`SELECT amname, count(*) FROM pg_am`,
		`SELECT amname FROM pg_am HAVING count(*) > 1`,
		`SELECT count(*) FILTER (WHERE oid > 1) FROM pg_am`,
		`SELECT count(*) FILTER (WHERE 1) FROM pg_am`,
		`SELECT count(*) FILTER (WHERE count(*) > 1) FROM pg_am`,
		`SELECT count(oid) FILTER (WHERE amname = 'x') FROM pg_am`,
		`SELECT sum(relpages) FILTER (WHERE relkind = 'r') FROM pg_class`,
		`SELECT string_agg(amname, ',') FROM pg_am`,
		`SELECT string_agg(amname, ',' ORDER BY amname) FROM pg_am`,
		`SELECT string_agg(amname, ',' ORDER BY oid DESC) FROM pg_am`,
		`SELECT string_agg(DISTINCT amname, ',' ORDER BY amname) FROM pg_am`,
		`SELECT string_agg(DISTINCT amname, ',' ORDER BY oid) FROM pg_am`,
		`SELECT array_agg(amname ORDER BY amname) FROM pg_am`,
		`SELECT array_agg(amname) FROM pg_am`,
		`SELECT array_agg(DISTINCT prosqlbody) FROM pg_proc`,
		`SELECT count(DISTINCT prosqlbody) FROM pg_proc`,
		`SELECT array_agg(prosqlbody ORDER BY prosqlbody) FROM pg_proc`,
		`SELECT count()`,
		`SELECT count() FROM pg_am`,
		`SELECT nosuch(*) FROM pg_am`,
		`SELECT count(amname, oid) FROM pg_am`,
		`SELECT string_agg(amname ORDER BY amname, ',') FROM pg_am`,
		`SELECT count(count(*)) FROM pg_am`,
		`SELECT count(max(oid)) FROM pg_am`,
		`SELECT max(oid) FROM pg_am WHERE count(*) > 1`,
		`SELECT 1 FROM pg_am a JOIN pg_namespace n ON count(*) > 1`,
		`SELECT 1 FROM pg_am GROUP BY count(*)`,
		`SELECT 1 FROM pg_am LIMIT count(*)`,
		`SELECT 1 FROM pg_am OFFSET count(*)`,
		`SELECT * FROM (SELECT count(*) AS c FROM pg_am) s`,
		`SELECT * FROM pg_am a, LATERAL (SELECT count(a.oid) AS c) s`,
		`SELECT (SELECT count(a.oid)) FROM pg_am a`,
		`SELECT count(*) = 0 FROM pg_am`,
		`SELECT count(*) + 1 FROM pg_am`,
		`SELECT count(*)::text FROM pg_am`,
		`SELECT coalesce(max(oid), 0) FROM pg_am`,
		`SELECT max(amname) COLLATE "C" FROM pg_am`,
		`SELECT max(amname COLLATE "C") FROM pg_am`,
		`SELECT string_agg(amname COLLATE "C", amname COLLATE "POSIX") FROM pg_am`,
		`SELECT string_agg(amname, ',' ORDER BY amname COLLATE "C") FROM pg_am`,
		`SELECT string_agg(amname, ',' ORDER BY amname COLLATE "C" || amname COLLATE "POSIX") FROM pg_am`,
		`SELECT max(oid) FROM pg_am a JOIN pg_namespace n USING (oid)`,
		`SELECT max(n.nspname) FROM pg_am a LEFT JOIN pg_namespace n ON a.oid = n.oid`,
		`SELECT a.amtype, max(n.nspname) FROM pg_am a LEFT JOIN pg_namespace n ON a.oid = n.oid GROUP BY a.amtype`,
		`SELECT count(oid) FROM pg_am a FULL JOIN pg_namespace n USING (oid)`,
		`SELECT mode() WITHIN GROUP (ORDER BY oid) FROM pg_am`,
		`SELECT percentile_cont('0.5'::float8) WITHIN GROUP (ORDER BY relpages) FROM pg_class`,
		`SELECT rank(1) WITHIN GROUP (ORDER BY oid) FROM pg_am`,
		`SELECT mode() FROM pg_am`,
		`SELECT count(oid) WITHIN GROUP (ORDER BY oid) FROM pg_am`,
		`SELECT count(*) OVER () FROM pg_am`,
		`SELECT lower(amname) FILTER (WHERE true) FROM pg_am`,
		`SELECT count(*) FROM pg_am GROUP BY amtype ORDER BY amtype`,
		`SELECT amtype FROM pg_am GROUP BY amtype HAVING max(amname) > 'a'`,
		`SELECT bool_and(oid > 1) FROM pg_am`,
		`SELECT count(DISTINCT amname, oid) FROM pg_am`,
		`SELECT max(relname) FROM pg_class`,
		`SELECT min(relpages), max(reltuples) FROM pg_class`,
		`SELECT array_agg(oid) FROM pg_am`,
		`SELECT 1 FROM pg_am HAVING max(amname) > 'a'`,
		`SELECT amname FROM pg_am GROUP BY amname HAVING count(*) > 1 ORDER BY count(*)`,
		`SELECT DISTINCT count(*) FROM pg_am`,
		`SELECT count(*) FROM pg_am GROUP BY oid LIMIT 1`,
		`SELECT max(oid) AS m FROM pg_am ORDER BY m`,
		`SELECT count(*) FROM pg_am a WHERE a.oid IN (1, 2)`,
		`SELECT count(*) FROM pg_am GROUP BY GROUPING SETS (amtype)`,
		`SELECT max(oid), amname FROM pg_am GROUP BY amname`,
		`SELECT max(relpages) + relpages FROM pg_class`,
		`SELECT max(relpages + 1) FROM pg_class`,
		`SELECT max(amname || 'x') FROM pg_am GROUP BY amtype`,
		`SELECT count(*) FROM pg_am GROUP BY amtype HAVING amtype = 'i'`,
		`SELECT count(*) FILTER (WHERE amtype = 'i') FROM pg_am GROUP BY amtype`,
		`SELECT (SELECT max(a.oid) FROM pg_namespace) FROM pg_am a`,
		`SELECT (SELECT count(*) FROM pg_namespace) FROM pg_am`,
		`SELECT (SELECT count(a.oid + n.oid) FROM pg_namespace n) FROM pg_am a`,
		`SELECT 1 FROM pg_am a WHERE (SELECT count(a.oid)) > 1`,
		`SELECT (SELECT sum(a.oid) FROM pg_namespace n WHERE n.oid > 1) FROM pg_am a`,
		`SELECT (SELECT count(a.amname)) FROM pg_am a GROUP BY a.oid`,
		`SELECT 1 FROM pg_am a GROUP BY a.oid HAVING (SELECT count(a.oid)) > 1`,
		`SELECT max((SELECT 1)) FROM pg_am`,
		`SELECT count(*) FILTER (WHERE EXISTS (SELECT 1)) FROM pg_am`,
		`SELECT 1 FROM pg_am a JOIN pg_namespace n ON (SELECT count(a.oid)) > 1`,
		`SELECT (SELECT max(a.oid) + 1) FROM pg_am a`,
		`SELECT (SELECT x FROM (VALUES (count(a.oid))) v(x)) FROM pg_am a`,
		`SELECT max((SELECT x FROM (VALUES (count(a.oid))) v(x))) FROM pg_am a`,
	}
}

// sublinkCases are whole statements with a sub-SELECT in an expression: scalar, EXISTS, IN and op
// ANY/ALL, correlated to one and two levels up, the collation of the result, and the errors of the
// column count and of the operator, and ARRAY(SELECT ...). Row comparisons are not supported in pqlite yet.
func sublinkCases() []string {
	return []string{
		`SELECT (SELECT 1)`,
		`SELECT (SELECT amname FROM pg_am LIMIT 1)`,
		`SELECT (SELECT oid FROM pg_am LIMIT 1) + 1`,
		`SELECT (SELECT 'a')`,
		`SELECT (SELECT NULL)`,
		`SELECT (SELECT 1, 2)`,
		`SELECT (SELECT)`,
		`SELECT (SELECT oid, amname FROM pg_am)`,
		`SELECT (SELECT amname FROM pg_am LIMIT 1) AS x`,
		`SELECT (SELECT amname COLLATE "C" FROM pg_am LIMIT 1)`,
		`SELECT (SELECT amname FROM pg_am LIMIT 1) || 'x'`,
		`SELECT (SELECT amname FROM pg_am LIMIT 1) COLLATE "C"`,
		`SELECT (SELECT amname FROM pg_am LIMIT 1) < (SELECT relname FROM pg_class LIMIT 1)`,
		`SELECT (SELECT amname COLLATE "C" FROM pg_am LIMIT 1) < (SELECT amname COLLATE "POSIX" FROM pg_am LIMIT 1)`,
		`SELECT (SELECT amname COLLATE "C" FROM pg_am LIMIT 1) || (SELECT amname COLLATE "POSIX" FROM pg_am LIMIT 1)`,
		`SELECT (SELECT oid) FROM pg_am`,
		`SELECT (SELECT a.oid) FROM pg_am a`,
		`SELECT (SELECT (SELECT a.oid)) FROM pg_am a`,
		`SELECT (SELECT (SELECT (SELECT a.oid))) FROM pg_am a`,
		`SELECT (SELECT (SELECT a.oid + n.oid FROM pg_namespace n)) FROM pg_am a`,
		`SELECT (SELECT a.oid + (SELECT n.oid) FROM pg_namespace n) FROM pg_am a`,
		`SELECT (SELECT oid FROM pg_namespace LIMIT 1) FROM pg_am`,
		`SELECT (SELECT a.amname FROM pg_namespace n) FROM pg_am a`,
		`SELECT (SELECT 1 WHERE a.oid > 1) FROM pg_am a`,
		`SELECT (SELECT nosuch) FROM pg_am`,
		`SELECT (SELECT a.nosuch) FROM pg_am a`,
		`SELECT (SELECT n.oid) FROM pg_am a`,
		`SELECT (SELECT 1) FROM (SELECT 1) s`,
		`SELECT (SELECT 1)::text`,
		`SELECT (SELECT oid FROM pg_am LIMIT 1) IS NULL`,
		`SELECT COALESCE((SELECT oid FROM pg_am LIMIT 1), 0)`,
		`SELECT CASE WHEN EXISTS (SELECT 1) THEN 'a' ELSE 'b' END`,
		`SELECT EXISTS (SELECT 1 FROM pg_am)`,
		`SELECT EXISTS (SELECT oid, amname FROM pg_am)`,
		`SELECT EXISTS (SELECT)`,
		`SELECT NOT EXISTS (SELECT 1)`,
		`SELECT EXISTS (SELECT 1) AS e`,
		`SELECT 1 IN (SELECT 1)`,
		`SELECT 1 IN (SELECT oid FROM pg_am)`,
		`SELECT 'a' IN (SELECT amname FROM pg_am)`,
		`SELECT oid IN (SELECT oid FROM pg_namespace) FROM pg_am`,
		`SELECT oid NOT IN (SELECT oid FROM pg_namespace) FROM pg_am`,
		`SELECT amname IN (SELECT relname FROM pg_class) FROM pg_am`,
		`SELECT amname IN (SELECT oid FROM pg_am) FROM pg_am`,
		`SELECT oid IN (SELECT oid, amname FROM pg_am) FROM pg_am`,
		`SELECT oid IN (SELECT) FROM pg_am`,
		`SELECT (oid, amname) IN (SELECT oid FROM pg_am) FROM pg_am`,
		`SELECT oid = ANY (SELECT oid FROM pg_namespace) FROM pg_am`,
		`SELECT oid < ALL (SELECT oid FROM pg_namespace) FROM pg_am`,
		`SELECT oid <> ALL (SELECT oid FROM pg_namespace) FROM pg_am`,
		`SELECT oid > SOME (SELECT oid FROM pg_namespace) FROM pg_am`,
		`SELECT amname = ANY (SELECT amname FROM pg_am) FROM pg_am`,
		`SELECT amname COLLATE "C" = ANY (SELECT amname COLLATE "POSIX" FROM pg_am) FROM pg_am`,
		`SELECT oid + ANY (SELECT oid FROM pg_am) FROM pg_am`,
		`SELECT oid = ANY (SELECT 'a') FROM pg_am`,
		`SELECT oid = ANY (SELECT NULL) FROM pg_am`,
		`SELECT oid !!! ANY (SELECT oid FROM pg_am) FROM pg_am`,
		`SELECT amname FROM pg_am WHERE oid IN (SELECT oid FROM pg_namespace)`,
		`SELECT amname FROM pg_am WHERE oid = (SELECT max(oid) FROM pg_namespace)`,
		`SELECT amname FROM pg_am WHERE amname = (SELECT 'x')`,
		`SELECT amname FROM pg_am WHERE (SELECT true)`,
		`SELECT amname FROM pg_am WHERE (SELECT 1)`,
		`SELECT * FROM pg_am a WHERE EXISTS (SELECT 1 FROM pg_namespace n WHERE n.oid = a.oid)`,
		`SELECT 1 WHERE EXISTS (SELECT 1)`,
		`SELECT amname FROM pg_am LIMIT (SELECT 1)`,
		`SELECT amname FROM pg_am LIMIT (SELECT amname FROM pg_am LIMIT 1)`,
		`SELECT amname FROM pg_am a LIMIT (SELECT a.oid)`,
		`SELECT amname FROM pg_am OFFSET (SELECT 1)`,
		`SELECT 1 FROM pg_am a JOIN pg_namespace n ON a.oid IN (SELECT oid FROM pg_class)`,
		`SELECT 1 FROM pg_am a JOIN pg_namespace n ON EXISTS (SELECT 1 WHERE a.oid = n.oid)`,
		`SELECT * FROM (SELECT (SELECT 1) AS c) s`,
		`SELECT * FROM pg_am a, LATERAL (SELECT (SELECT a.oid) AS c) s`,
		`SELECT * FROM (SELECT 1 AS c) s WHERE s.c IN (SELECT 1)`,
		`SELECT DISTINCT (SELECT 1) FROM pg_am`,
		`SELECT (SELECT count(*) FROM pg_namespace) FROM pg_am`,
		`SELECT ARRAY(SELECT 1)`,
		`SELECT ARRAY(SELECT oid, amname FROM pg_am)`,
	}
}

// valuesCases are whole statements with VALUES: the common type and collation of each column, the
// length of the lists, VALUES in FROM with and without column aliases, LATERAL, ORDER BY and LIMIT.
func valuesCases() []string {
	return []string{
		`VALUES (1)`,
		`VALUES (1), (2)`,
		`VALUES (1, 'a')`,
		`VALUES (1, 'a'), (2, 'b')`,
		`VALUES (1), (2147483648)`,
		`VALUES (1), ('a')`,
		`VALUES (1), (true)`,
		`VALUES ('a'), ('b')`,
		`VALUES (NULL)`,
		`VALUES (NULL), (1)`,
		`VALUES (1), (NULL)`,
		`VALUES (1, 2), (3)`,
		`VALUES (1), (2, 3)`,
		`VALUES (1 + 1)`,
		`VALUES ((SELECT 1))`,
		`VALUES (1) ORDER BY 1`,
		`VALUES (1), (2) ORDER BY column1 DESC`,
		`VALUES (1) ORDER BY 2`,
		`VALUES (1) ORDER BY column1 + 1`,
		`VALUES (1), (2) LIMIT 1`,
		`VALUES (1), (2) LIMIT 1 OFFSET 1`,
		`VALUES (1) LIMIT 'a'`,
		`VALUES (1) FOR UPDATE`,
		`VALUES (1) FOR SHARE`,
		`VALUES (nosuch)`,
		`VALUES (count(*))`,
		`VALUES (1, 'x'::varchar(3)), (2, 'y')`,
		`VALUES ('a' COLLATE "C"), ('b')`,
		`VALUES ('a' COLLATE "C"), ('b' COLLATE "POSIX")`,
		`VALUES ('a'::name), ('b'::name)`,
		`VALUES (1::int2), (2::int8)`,
		`SELECT * FROM (VALUES (1)) v`,
		`SELECT * FROM (VALUES (1, 'a')) v(a, b)`,
		`SELECT * FROM (VALUES (1, 'a')) v(a)`,
		`SELECT * FROM (VALUES (1, 'a')) v(a, b, c)`,
		`SELECT * FROM (VALUES (1), (2)) AS v`,
		`SELECT column1 FROM (VALUES (1)) v`,
		`SELECT v.column1 FROM (VALUES (1)) v`,
		`SELECT * FROM (VALUES (1)) v, pg_am`,
		`SELECT * FROM pg_am a, (VALUES (a.oid)) v`,
		`SELECT * FROM pg_am a, LATERAL (VALUES (a.oid)) v`,
		`SELECT * FROM pg_am a, LATERAL (VALUES (a.oid), (a.oid)) v(x)`,
		`SELECT * FROM (VALUES (1)) v JOIN (VALUES (2)) w ON v.column1 = w.column1`,
		`SELECT * FROM (VALUES (1)) v JOIN (VALUES (1)) w USING (column1)`,
		`SELECT column1 FROM (VALUES (1)) v1, (VALUES (2)) v2`,
		`SELECT * FROM (VALUES ('a')) v WHERE column1 = 'a'`,
		`SELECT * FROM (VALUES (1)) v ORDER BY 1`,
		`SELECT * FROM (VALUES (1, 2)) v GROUP BY column1, column2`,
		`SELECT count(*) FROM (VALUES (1), (2)) v`,
		`SELECT * FROM (VALUES (1), (2)) v(x) WHERE x > 1`,
		`SELECT * FROM (VALUES (1)) v(x) FOR UPDATE`,
		`SELECT (SELECT * FROM (VALUES (1)) v)`,
		`SELECT (VALUES (1))`,
		`SELECT (VALUES (1), (2))`,
		`SELECT EXISTS (VALUES (1))`,
		`SELECT 1 IN (VALUES (1), (2))`,
		`SELECT 1 IN (VALUES (1, 2))`,
		`SELECT * FROM pg_am WHERE oid IN (VALUES (1), (2))`,
		`SELECT (VALUES ('a' COLLATE "C")) || 'x'`,
		`VALUES (DEFAULT)`,
		`VALUES (1), (DEFAULT)`,
		`SELECT DEFAULT`,
		`SELECT (VALUES (1, DEFAULT))`,
	}
}

// setopCases are whole statements with UNION, INTERSECT and EXCEPT: the common type, typmod and
// collation of each column, the sort and group clauses of the operation, ORDER BY and LIMIT of the
// whole and of a leaf, and the errors of the column count and of the clauses a leaf may not have.
func setopCases() []string {
	return []string{
		`SELECT 1 UNION SELECT 2`,
		`SELECT 1 UNION ALL SELECT 2`,
		`SELECT 1 INTERSECT SELECT 2`,
		`SELECT 1 INTERSECT ALL SELECT 2`,
		`SELECT 1 EXCEPT SELECT 2`,
		`SELECT 1 EXCEPT ALL SELECT 2`,
		`SELECT 1 UNION SELECT 2 UNION SELECT 3`,
		`SELECT 1 UNION SELECT 2 INTERSECT SELECT 3`,
		`SELECT 1 UNION SELECT 2 UNION ALL SELECT 3`,
		`SELECT 1 UNION (SELECT 2 UNION ALL SELECT 3)`,
		`(SELECT 1 UNION SELECT 2) EXCEPT SELECT 3`,
		`SELECT 1 UNION SELECT 'a'`,
		`SELECT 'a' UNION SELECT 'b'`,
		`SELECT 'a' UNION SELECT 1`,
		`SELECT 1 UNION SELECT 2147483648`,
		`SELECT 1 UNION SELECT true`,
		`SELECT 1 UNION SELECT NULL`,
		`SELECT NULL UNION SELECT NULL`,
		`SELECT 1, 2 UNION SELECT 3`,
		`SELECT 1 UNION SELECT 2, 3`,
		`SELECT 1 INTERSECT SELECT 2, 3`,
		`SELECT 1 AS a UNION SELECT 2 AS b`,
		`SELECT 1 UNION SELECT 2 ORDER BY 1`,
		`SELECT 1 AS a UNION SELECT 2 ORDER BY a`,
		`SELECT 1 AS a UNION SELECT 2 ORDER BY a DESC`,
		`SELECT 1 AS a UNION SELECT 2 ORDER BY b`,
		`SELECT 1 AS a UNION SELECT 2 ORDER BY 2`,
		`SELECT 1 AS a UNION SELECT 2 ORDER BY a + 1`,
		`SELECT 1 AS a UNION SELECT 2 ORDER BY a USING >`,
		`SELECT 1 AS a, 'x' AS b UNION SELECT 2, 'y' ORDER BY b DESC, a`,
		`SELECT 1 UNION SELECT 2 LIMIT 1`,
		`SELECT 1 UNION SELECT 2 LIMIT 1 OFFSET 1`,
		`SELECT 1 UNION SELECT 2 ORDER BY 1 LIMIT 1`,
		`(SELECT 1 ORDER BY 1) UNION SELECT 2`,
		`(SELECT 1 LIMIT 1) UNION (SELECT 2 LIMIT 1)`,
		`(SELECT amname FROM pg_am ORDER BY oid LIMIT 1) UNION ALL SELECT relname FROM pg_class`,
		`SELECT amname FROM pg_am UNION SELECT relname FROM pg_class`,
		`SELECT amname FROM pg_am UNION SELECT 'x'`,
		`SELECT amname FROM pg_am UNION SELECT amname FROM pg_am ORDER BY 1`,
		`SELECT amname FROM pg_am UNION SELECT amname FROM pg_am ORDER BY amname COLLATE "C"`,
		`SELECT oid FROM pg_am UNION SELECT oid FROM pg_namespace`,
		`SELECT oid FROM pg_am UNION SELECT amname FROM pg_am`,
		`SELECT amname COLLATE "C" FROM pg_am UNION SELECT amname COLLATE "POSIX" FROM pg_am`,
		`SELECT amname COLLATE "C" FROM pg_am UNION ALL SELECT amname COLLATE "POSIX" FROM pg_am`,
		`SELECT amname FROM pg_am UNION SELECT amname COLLATE "C" FROM pg_am`,
		`SELECT 'a'::text COLLATE "C" UNION SELECT 'b'`,
		`SELECT 'a'::varchar(3) UNION SELECT 'b'::varchar(5)`,
		`SELECT 'a'::varchar(3) UNION SELECT 'b'::varchar(3)`,
		`SELECT (SELECT 1) UNION SELECT 2`,
		`SELECT * FROM (SELECT 1 UNION SELECT 2) s`,
		`SELECT * FROM (SELECT 1 AS a UNION SELECT 2) s WHERE a > 1`,
		`SELECT 1 WHERE 1 IN (SELECT 1 UNION SELECT 2)`,
		`SELECT (SELECT 1 UNION SELECT 2)`,
		`SELECT EXISTS (SELECT 1 UNION SELECT 2)`,
		`SELECT 1 UNION SELECT 2 FOR UPDATE`,
		`(SELECT 1 FROM pg_am FOR UPDATE) UNION SELECT 2`,
		`SELECT * FROM (SELECT 1 INTO t UNION SELECT 2) s`,
		`SELECT 1 UNION SELECT 2 INTO t`,
		`SELECT 1 UNION SELECT 2 UNION SELECT nosuch`,
		`SELECT relacl FROM pg_class UNION SELECT relacl FROM pg_class`,
		`SELECT prosqlbody FROM pg_proc UNION SELECT prosqlbody FROM pg_proc`,
		`SELECT prosqlbody FROM pg_proc UNION ALL SELECT prosqlbody FROM pg_proc`,
		`SELECT oid FROM pg_am UNION SELECT 1 GROUP BY oid`,
		`SELECT count(*) FROM pg_am UNION SELECT 1`,
		`VALUES (1) UNION SELECT 2`,
		`SELECT 1 UNION VALUES (2), (3)`,
		`VALUES (1), (2) UNION ALL VALUES (3) ORDER BY 1`,
	}
}

// lockingCases are whole statements with FOR UPDATE, FOR NO KEY UPDATE, FOR SHARE and FOR KEY SHARE:
// the clause on its own, with OF, NOWAIT and SKIP LOCKED, repeated, pushed down into sub-SELECTs, and
// the errors of the clauses that it may not be used with and of the relations it names.
func lockingCases() []string {
	return []string{
		`SELECT * FROM pg_am FOR UPDATE`,
		`SELECT * FROM pg_am FOR NO KEY UPDATE`,
		`SELECT * FROM pg_am FOR SHARE`,
		`SELECT * FROM pg_am FOR KEY SHARE`,
		`SELECT * FROM pg_am FOR UPDATE NOWAIT`,
		`SELECT * FROM pg_am FOR UPDATE SKIP LOCKED`,
		`SELECT * FROM pg_am FOR SHARE NOWAIT`,
		`SELECT * FROM pg_am FOR UPDATE OF pg_am`,
		`SELECT * FROM pg_am a FOR UPDATE OF a`,
		`SELECT * FROM pg_am a FOR UPDATE OF pg_am`,
		`SELECT * FROM pg_am FOR UPDATE OF nosuch`,
		`SELECT * FROM pg_am FOR UPDATE OF pg_catalog.pg_am`,
		`SELECT * FROM pg_am a, pg_namespace n FOR UPDATE OF a`,
		`SELECT * FROM pg_am a, pg_namespace n FOR UPDATE OF a, n`,
		`SELECT * FROM pg_am a, pg_namespace n FOR UPDATE OF a FOR SHARE OF n`,
		`SELECT * FROM pg_am a, pg_namespace n FOR UPDATE OF a FOR SHARE OF a`,
		`SELECT * FROM pg_am FOR SHARE FOR UPDATE`,
		`SELECT * FROM pg_am FOR UPDATE NOWAIT FOR SHARE SKIP LOCKED`,
		`SELECT * FROM pg_am FOR UPDATE FOR SHARE NOWAIT`,
		`SELECT * FROM pg_am FOR READ ONLY`,
		`SELECT * FROM pg_am a JOIN pg_namespace n ON true FOR UPDATE`,
		`SELECT * FROM pg_am a JOIN pg_namespace n ON true FOR UPDATE OF a`,
		`SELECT * FROM pg_am a JOIN pg_namespace n ON true FOR UPDATE OF n`,
		`SELECT * FROM pg_am a JOIN pg_namespace n USING (oid) FOR UPDATE OF a`,
		`SELECT * FROM (pg_am a JOIN pg_namespace n ON true) j FOR UPDATE OF j`,
		`SELECT * FROM pg_am a JOIN pg_namespace n USING (oid) AS j FOR UPDATE OF j`,
		`SELECT * FROM (SELECT * FROM pg_am) s FOR UPDATE`,
		`SELECT * FROM (SELECT * FROM pg_am) s FOR UPDATE OF s`,
		`SELECT * FROM (SELECT * FROM pg_am) s, pg_namespace n FOR UPDATE OF n`,
		`SELECT * FROM (SELECT * FROM pg_am) s FOR UPDATE OF pg_am`,
		`SELECT * FROM (SELECT * FROM pg_am FOR SHARE) s FOR UPDATE`,
		`SELECT * FROM (SELECT * FROM pg_am FOR UPDATE) s`,
		`SELECT * FROM (SELECT amname FROM pg_am GROUP BY amname) s FOR UPDATE`,
		`SELECT * FROM (SELECT DISTINCT amname FROM pg_am) s FOR UPDATE`,
		`SELECT * FROM (SELECT count(*) FROM pg_am) s FOR UPDATE`,
		`SELECT * FROM (SELECT 1 UNION SELECT 2) s FOR UPDATE`,
		`SELECT * FROM (VALUES (1)) v FOR UPDATE OF v`,
		`SELECT DISTINCT amname FROM pg_am FOR UPDATE`,
		`SELECT DISTINCT ON (amname) amname FROM pg_am FOR SHARE`,
		`SELECT amname FROM pg_am GROUP BY amname FOR UPDATE`,
		`SELECT count(*) FROM pg_am FOR UPDATE`,
		`SELECT count(*) FROM pg_am FOR KEY SHARE`,
		`SELECT 1 FROM pg_am HAVING true FOR UPDATE`,
		`SELECT 1 FROM pg_am HAVING count(*) > 0 FOR NO KEY UPDATE`,
		`SELECT amname FROM pg_am GROUP BY amname HAVING count(*) > 0 FOR UPDATE`,
		`SELECT 1 FROM pg_am GROUP BY ROLLUP (oid) FOR UPDATE`,
		`SELECT 1 FOR UPDATE`,
		`SELECT 1 FOR UPDATE OF pg_am`,
		`SELECT * FROM pg_am FOR UPDATE LIMIT 1`,
		`SELECT * FROM pg_am LIMIT 1 FOR UPDATE`,
		`SELECT * FROM pg_am ORDER BY oid FOR UPDATE`,
		`SELECT * FROM pg_am a WHERE EXISTS (SELECT 1 FROM pg_namespace n FOR UPDATE)`,
		`SELECT (SELECT oid FROM pg_am FOR UPDATE LIMIT 1)`,
		`SELECT * FROM pg_am FOR UPDATE OF pg_am, pg_am`,
		`SELECT * FROM pg_am a, pg_am b FOR NO KEY UPDATE OF b NOWAIT`,
		`SELECT * FROM pg_am FOR UPDATE OF pg_am NOWAIT`,
		`SELECT * FROM pg_am FOR SHARE OF nosuch SKIP LOCKED`,
		`SELECT oid FROM pg_am FOR UPDATE OF pg_am FOR SHARE`,
		`SELECT * FROM pg_am WHERE oid IN (SELECT oid FROM pg_namespace) FOR UPDATE`,
		`SELECT * FROM pg_am WHERE oid IN (SELECT oid FROM pg_namespace) FOR UPDATE OF pg_namespace`,
		`SELECT * FROM pg_am FOR UPDATE OF pg_am FOR UPDATE OF nosuch`,
	}
}

func coerceCases() []string {
	c := each(sel,
		`'1'::int4`, `'abc'::int4`, `1::bool`, `true::int4`, `1::text`, `'x'::varchar(3)`, `'abcdef'::bpchar(3)`,
		`1::int2::int8`, `'a'::name || 'b'`, `'abcdef'::varchar(3)`, `'abc'::char`, `'abc'::char(2)`, `CAST('12' AS int8)`,
		`CAST(1 AS text)`, `int4 '7'`, `'7'::int2`, `'40000'::int2`, `1.5::int4`, `1.5::numeric`, `'t'::bool`,
		`'yes'::bool`, `'maybe'::bool`, `1::oid`, `'-1'::oid`, `'abc'::oid`, `1::float4`, `1::float8`, `1.5::float8`,
		`'1.5'::float8`, `'nan'::float8`, `'x'::nosuch`, `'a'::"char"`, `'abc'::"char"`, `'abc'::varchar(2)::varchar(5)`,
		`1::int4::bool`, `0::bool`, `1::bool::int4`, `'1'::text::int4`, `NULL::int4`, `NULL::text`, `NULL::varchar(3)`,
		`CAST(NULL AS bpchar(3))`, `'2147483648'::int4`, `2147483648::int4`, `1::int8::int2`, `100000::int2`,
		`true::text`, `'abc'::text::name`, `'abc'::bpchar::text`, `1::char`, `1::"char"`, `65::"char"`, `'a'::text::"char"`,
		`'1'::unknown`, `'1'::int4::unknown`)
	return append(c, each(fromClass,
		`relname::text`, `relname::varchar(5)`, `relpages::int8`, `relpages::int2`, `relpages::text`, `relkind::text`,
		`relkind::int4`, `relname::int4`, `oid::int8`, `relfrozenxid::int4`, `relfrozenxid::text`, `relpages::bool`,
		`reltuples::int4`, `relpages::float4`, `relnamespace::int4`)...)
}

func operCases() []string {
	// Every ordered pair of int2, int4, int8, float4, float8 and oid under +.
	types := []string{"int2", "int4", "int8", "float4", "float8", "oid"}
	var c []string
	for _, a := range types {
		for _, b := range types {
			c = append(c, sel("1::"+a+" + 1::"+b))
		}
	}
	c = append(c, each(sel,
		`'1' + '2'`, `1 + true`, `- 'a'`, `@ 'x'`, `- 1`, `- '1'`, `+ 1`, `+ '1'`, `1 + 2 * 3`, `1 = 1`, `'a' = 'b'`,
		`'a' < 1`, `1 < 'a'`, `'a' || 'b'`, `1 || 2`, `'a' || 1`, `1 || 'a'`, `1 % 2`, `1 ^ 2`, `1 << 2`, `1 & 3`,
		`1 = 1.5`, `1.5 + 1`, `1::int2 = 1::int8`, `1 < 2.0::float4`, `true = 1`, `1 OPERATOR(pg_catalog.+) 2`,
		`1 OPERATOR(nosuch.+) 2`, `1 !!! 2`, `~ 1`, `~ '1'`, `'1' ~ '1'`, `ARRAY[1] = ARRAY[1]`, `'a' ~~ 'a'`,
		`'{1}'::int4[] || 1`, `NULL + 1`, `NULL = NULL`, `NULL || NULL`, `- NULL`, `1 + NULL::text`)...)
	return append(c, each(fromClass,
		`relpages + '1'`, `'1' + relpages`, `relfrozenxid < relfrozenxid`, `relname = 'pg_class'`, `relname || 'x'`,
		`relname = relname`, `relname = 'a'::text`, `relpages = reltuples`, `relpages + relpages`, `relname + 1`,
		`relkind = 'r'`, `relkind = 'r'::text`, `oid = 1259`, `oid = relnamespace`, `relpages < 1.5`)...)
}

func funcCases() []string {
	c := each(sel,
		`length(1)`, `nosuch(1)`, `abs('1')`, `lower(1)`, `int4('7')`, `length('abc')`, `lower('ABC')`, `abs(-1)`, `abs(1.5)`,
		`abs(1::int2)`, `abs(1::int8)`, `abs(1::float4)`, `abs(1::float8)`, `abs(true)`, `abs()`, `abs(1, 2)`,
		`pg_catalog.abs(1)`, `nosuch.abs(1)`, `pg_catalog.nosuch(1)`, `round(1.5)`, `round(1::float8)`, `round(1.5, 1)`,
		`substr('abc', 1)`, `substr('abc', 1, 2)`, `substr('abc', '1')`, `substr(1, 1)`, `concat('a', 1)`, `concat()`,
		`concat(NULL)`, `pg_typeof(1)`, `pg_typeof('a')`, `pg_typeof(NULL)`, `power(2, 3)`, `power(2, '3')`,
		`power('2', '3')`, `mod(5, 2)`, `mod(5::int2, 2::int8)`, `int8(1)`, `int2(70000)`, `float8(1)`, `text(1)`,
		`bool(1)`, `bool('t')`, `char_length('a')`, `format('%s', 1)`, `format()`, `format(1)`, `array_length(ARRAY[1], 1)`,
		`array_append(ARRAY[1], 2)`, `array_append(ARRAY[1], 'a')`, `array_cat(ARRAY[1], ARRAY[2])`,
		`array_cat(ARRAY[1], ARRAY['a'::text])`, `repeat('a', 3)`, `repeat('a', '3')`, `nosuch()`, `lower()`,
		`lower('a', 'b')`, `length(NULL)`, `abs(NULL)`, `upper(NULL)`, `coalesce(1)`)
	return append(c, each(fromClass,
		`text(relname)`, `upper(relname)`, `length(relname)`, `lower(relpages)`, `length(relkind)`, `abs(relpages)`,
		`abs(reltuples)`, `abs(relname)`, `pg_typeof(relname)`, `pg_typeof(relpages)`)...)
}

func colrefCases() []string {
	return []string{
		selFrom(`relname`, `pg_class`),
		selFrom(`pg_class.relname`, `pg_class`),
		selFrom(`pg_catalog.pg_class.relname`, `pg_class`),
		selFrom(`c.relname`, `pg_class`),
		selFrom(`c.relname`, `pg_class c`),
		selFrom(`pg_class.relname`, `pg_class c`),
		selFrom(`nosuch`, `pg_class`),
		selFrom(`pg_class.nosuch`, `pg_class`),
		selFrom(`nosuch.relname`, `pg_class`),
		selFrom(`x.y.z`, `pg_class`),
		selFrom(`a.b.c.d`, `pg_class`),
		selFrom(`pg_class`, `pg_class`),
		selFrom(`c`, `pg_class c`),
		selFrom(`relname.foo`, `pg_class`),
		selFrom(`(relname).foo`, `pg_class`),
		selFrom(`relpages`, `pg_class`),
		selFrom(`reltuples`, `pg_class`),
		selFrom(`relkind`, `pg_class`),
		selFrom(`relacl`, `pg_class`),
		selFrom(`relfrozenxid`, `pg_class`),
		selFrom(`oid`, `pg_class`),
		selFrom(`tableoid`, `pg_class`),
		selFrom(`ctid`, `pg_class`),
		selFrom(`xmin`, `pg_class`),
		selFrom(`relname`, `pg_class AS c(a)`),
		selFrom(`a`, `pg_class AS c(a)`),
		selFrom(`c.a`, `pg_class AS c(a)`),
		selFrom(`oid`, `pg_class, pg_type`),
		selFrom(`attrelid`, `pg_class, pg_attribute`),
		selFrom(`pg_class.oid`, `pg_class, pg_type`),
		selFrom(`pg_type.oid`, `pg_class, pg_type`),
		selFrom(`relname`, `pg_class, pg_class`),
		selFrom(`relname`, `pg_class a, pg_class b`),
		selFrom(`a.relname`, `pg_class a, pg_class b`),
		selFrom(`b.relname`, `pg_class a, pg_class b`),
		selFrom(`relpages + 1`, `pg_class`),
		selFrom(`relname = 'a'`, `pg_class`),
		selFrom(`proname`, `pg_proc`),
		selFrom(`pronargs`, `pg_proc`),
		selFrom(`proargtypes`, `pg_proc`),
		selFrom(`attname`, `pg_attribute`),
		selFrom(`attnum`, `pg_attribute`),
		selFrom(`seqtypid`, `pg_sequence`),
		selFrom(`typname`, `pg_type`),
		selFrom(`pg_catalog.pg_type.typname`, `pg_type`),
		selFrom(`pg_proc`, `pg_proc`),
		selFrom(`relname`, `nosuch`),
		selFrom(`relname`, `nosuch.pg_class`),
		selFrom(`relname`, `pg_catalog.pg_class`),
		selFrom(`pg_class.relname`, `pg_catalog.pg_class`),
		selFrom(`pg_catalog.pg_class.relname`, `pg_catalog.pg_class`),
		selFrom(`typelem`, `pg_type AS t`),
		selFrom(`t.typelem`, `pg_type AS t`),
		sel(`relname`),
		sel(`nosuch`),
		sel(`pg_class.relname`),
	}
}

func specialCases() []string {
	c := each(sel,
		`CASE WHEN true THEN 1 ELSE 2 END`, `CASE WHEN true THEN 1 END`, `CASE WHEN 1 THEN 1 END`,
		`CASE 1 WHEN 1 THEN 'a' ELSE 'b' END`, `CASE 1 WHEN 'a' THEN 1 END`, `CASE WHEN true THEN 1 ELSE 'a' END`,
		`CASE WHEN true THEN 1 ELSE 'x'::text END`, `CASE WHEN true THEN 1 ELSE 2.5 END`, `CASE WHEN true THEN 'a' ELSE 'b' END`,
		`CASE WHEN true THEN NULL ELSE NULL END`, `CASE WHEN true THEN 1::int2 ELSE 2::int8 END`,
		`CASE WHEN true THEN 'a'::varchar(3) ELSE 'b'::varchar(3) END`, `CASE true WHEN true THEN 1 END`, `CASE 1 WHEN true THEN 1 END`,
		`COALESCE(1, 2)`, `COALESCE(NULL)`, `COALESCE(NULL, NULL)`, `COALESCE(1, 'a')`, `COALESCE(1, 'x'::text)`,
		`COALESCE('a', 'b')`, `COALESCE(1::int2, 2::int8)`, `COALESCE(1, true)`,
		`NULLIF(1, 2)`, `NULLIF(1, 'a')`, `NULLIF('a', 'b')`, `NULLIF(1, true)`, `NULLIF(NULL, NULL)`, `NULLIF(1::int2, 1::int8)`,
		`GREATEST(1, 2)`, `LEAST(1, 2.5)`, `GREATEST(1, 'x'::text)`, `GREATEST('a', 'b')`, `GREATEST(NULL)`, `GREATEST(1, NULL)`,
		`LEAST(1, true)`,
		`1 BETWEEN 0 AND 2`, `1 BETWEEN 'a' AND 2`, `1 NOT BETWEEN 0 AND 2`, `1 BETWEEN SYMMETRIC 2 AND 0`, `1 BETWEEN true AND 2`,
		`1 IS DISTINCT FROM 2`, `1 IS NOT DISTINCT FROM NULL`, `1 IS DISTINCT FROM 'a'`, `1 IS DISTINCT FROM true`,
		`1 IN (1, 2)`, `1 IN (1, 'a')`, `1 IN (1, 2.5)`, `1 IN (1, true)`, `'a' IN ('a', 'b')`, `1 NOT IN (1, 2)`,
		`1 = ANY (ARRAY[1, 2])`, `1 = ALL (ARRAY[1, 2])`, `1 = ANY ('{1,2}')`, `1 = ANY (1)`, `1 < ANY (ARRAY['a'])`,
		`ARRAY[1, 2]`, `ARRAY[1, 'a']`, `ARRAY[1, true]`, `ARRAY[]`, `ARRAY[]::int4[]`, `ARRAY[NULL]`,
		`ARRAY[ARRAY[1], ARRAY[2]]`, `ARRAY[1, 2.5]`, `ARRAY[1::int2, 2::int8]`,
		`true AND false`, `true OR NULL`, `NOT true`, `1 AND true`, `true AND 'a'`, `NOT 1`, `NOT 'a'`, `NULL AND NULL`,
		`1 IS NULL`, `NULL IS NOT NULL`, `1 IS TRUE`, `true IS NOT UNKNOWN`, `NULL IS UNKNOWN`, `'a' IS FALSE`,
		`CURRENT_USER`, `SESSION_USER`, `USER`, `CURRENT_ROLE`, `CURRENT_DATE`, `CURRENT_TIME`, `CURRENT_TIMESTAMP(3)`,
		`LOCALTIME`, `LOCALTIMESTAMP(2)`, `CURRENT_CATALOG`, `CURRENT_SCHEMA`)
	return append(c, each(fromClass,
		`COALESCE(relname, 'x')`, `relname IS NULL`, `relname IN ('a', 'b')`, `relname BETWEEN 'a' AND 'b'`,
		`CASE relkind WHEN 'r' THEN 1 ELSE 0 END`, `NULLIF(relname, 'x')`, `GREATEST(relpages, 1)`,
		`relpages = ANY (ARRAY[1, 2])`, `ARRAY[relname]`, `relpages IS DISTINCT FROM 1`)...)
}

func collateCases() []string {
	c := each(sel,
		`'a' COLLATE "C"`, `'a' COLLATE "POSIX"`, `'a' COLLATE "default"`, `'a' COLLATE nosuch`, `'a' COLLATE "nosuch"`,
		`1 COLLATE "C"`, `'a' COLLATE "C" = 'b'`, `'a' COLLATE "C" < 'b' COLLATE "POSIX"`, `'a' COLLATE "C" < 'b' COLLATE "C"`,
		`'a' COLLATE "C" || 'b'`, `('a' COLLATE "C") COLLATE "POSIX"`,
		`CASE WHEN true THEN 'a' COLLATE "C" ELSE 'b' COLLATE "POSIX" END`, `COALESCE('a' COLLATE "C", 'b')`,
		`GREATEST('a' COLLATE "C", 'b' COLLATE "POSIX")`, `'a' COLLATE "C" IN ('a' COLLATE "POSIX")`,
		`'a' COLLATE pg_catalog."C"`, `'a' COLLATE "ucs_basic"`, `'a' COLLATE "pg_c_utf8"`, `'a' COLLATE "unicode"`,
		`'a'::text COLLATE "C"`, `'a'::varchar COLLATE "C"`, `'a'::bpchar COLLATE "C"`, `'a'::name COLLATE "C"`,
		`1::text COLLATE "C"`, `ARRAY['a'] COLLATE "C"`, `ARRAY['a' COLLATE "C"]`,
		`ARRAY['a' COLLATE "C", 'b' COLLATE "POSIX"]`, `'a' COLLATE "C" IS DISTINCT FROM 'b' COLLATE "POSIX"`,
		`NULLIF('a' COLLATE "C", 'b' COLLATE "POSIX")`, `'a' COLLATE "C" BETWEEN 'a' AND 'b'`, `length('a' COLLATE "C")`,
		`'a' COLLATE "C" ~~ 'a'`, `upper('a' COLLATE "C") < lower('a' COLLATE "POSIX")`, `NULL COLLATE "C"`,
		`'a' COLLATE "C" = 'b' COLLATE "C" COLLATE "POSIX"`, `lower('A' COLLATE "C")`, `'a' COLLATE pg_catalog."default"`,
		`'a' COLLATE nosuch."C"`, `true COLLATE "C"`, `1.5 COLLATE "C"`, `'a'::"char" COLLATE "C"`, `'a' COLLATE "POSIX" || 'b' COLLATE "C"`)
	return append(c, each(fromClass,
		`relname COLLATE "C"`, `relname < 'a'`, `relname < 'a' COLLATE "C"`, `relname || 'a'`, `relname || relname`,
		`relname::text || 'a'`, `relname::text = relname`, `relname COLLATE "POSIX" = relname`, `relname < 'a' COLLATE "POSIX"`,
		`relkind COLLATE "C"`, `relname::varchar < 'a'`, `lower(relname)`)...)
}

func insertCases() []string {
	return []string{
		// Single-row VALUES, with and without a column list.
		`INSERT INTO pg_description VALUES (1, 2, 3, 'x')`,
		`INSERT INTO pg_description (objoid, classoid, objsubid, description) VALUES (1, 2, 3, 'x')`,
		`INSERT INTO pg_description (description, objoid) VALUES ('x', 1)`,
		`INSERT INTO pg_description (objoid) VALUES (1)`,
		`INSERT INTO pg_description VALUES (1, 2)`,
		`INSERT INTO pg_description DEFAULT VALUES`,
		`INSERT INTO pg_description (objoid, classoid) DEFAULT VALUES`,
		`INSERT INTO pg_description VALUES (1, 2, 3, DEFAULT)`,
		`INSERT INTO pg_description VALUES (1, 2, 3, NULL)`,
		`INSERT INTO pg_description VALUES (1 + 1, 2, 3, 'x' || 'y')`,
		`INSERT INTO pg_description (objoid, objsubid) VALUES (DEFAULT, DEFAULT)`,
		// Multi-row VALUES.
		`INSERT INTO pg_description VALUES (1, 2, 3, 'x'), (4, 5, 6, 'y')`,
		`INSERT INTO pg_description (objoid, description) VALUES (1, 'x'), (2, 'y'), (3, 'z')`,
		`INSERT INTO pg_description VALUES (1, 2, 3, 'x'), (4, 5, 6, DEFAULT)`,
		`INSERT INTO pg_description VALUES (1, 2, 3, NULL), (4, 5, 6, 'y')`,
		`INSERT INTO pg_description VALUES (1, 2, 3, 'x'), (4 + 1, 5, 6, 'y' || 'z')`,
		`INSERT INTO pg_description (objoid, description) VALUES (DEFAULT, 'x'), (1, DEFAULT)`,
		// Coercion to the column type.
		`INSERT INTO pg_class (oid, relname, relnatts) VALUES (1, 'x', 3)`,
		`INSERT INTO pg_class (relname, reltuples) VALUES ('x', 1)`,
		`INSERT INTO pg_class (relname, reltuples) VALUES ('x', 1.5)`,
		`INSERT INTO pg_class (relname, relpages) VALUES ('x', 1::int8)`,
		`INSERT INTO pg_class (relname, relhasindex) VALUES ('x', 'true')`,
		`INSERT INTO pg_class (relname, relkind) VALUES ('x', 'r')`,
		`INSERT INTO pg_class (relname) VALUES ('x'::text)`,
		`INSERT INTO pg_class (relname) VALUES (1::name)`,
		`INSERT INTO pg_class (relname, relpages) VALUES ('x', 3000000000)`,
		`INSERT INTO pg_class (relname, relpages) VALUES ('x', 'abc')`,
		`INSERT INTO pg_class (relname, relhasindex) VALUES ('x', 1)`,
		`INSERT INTO pg_class (relname, relpages) VALUES ('x', true)`,
		`INSERT INTO pg_class (relname, relpages) VALUES ('x', 'abc'::text)`,
		`INSERT INTO pg_class (relname) VALUES (1)`,
		`INSERT INTO pg_class (relname, relnatts) VALUES ('x', 1), ('y', 2.5)`,
		`INSERT INTO pg_class (relname, relnatts) VALUES ('x', 1), ('y', true)`,
		// INSERT ... SELECT.
		`INSERT INTO pg_description SELECT 1, 2, 3, 'x'`,
		`INSERT INTO pg_description SELECT objoid, classoid, objsubid, description FROM pg_description`,
		`INSERT INTO pg_description (objoid, description) SELECT oid, 'x' FROM pg_am`,
		`INSERT INTO pg_description SELECT * FROM pg_description`,
		`INSERT INTO pg_description (description, objoid) SELECT 'x', oid FROM pg_am ORDER BY oid LIMIT 2`,
		`INSERT INTO pg_description SELECT oid, oid, 0, amname FROM pg_am UNION SELECT oid, oid, 1, amname FROM pg_am`,
		`INSERT INTO pg_description (objoid) VALUES (1) LIMIT 1`,
		`INSERT INTO pg_description (objoid) (SELECT oid FROM pg_am)`,
		`INSERT INTO pg_description (objoid, description) SELECT a.oid, b.amname FROM pg_am a JOIN pg_am b ON a.oid = b.oid`,
		`INSERT INTO pg_description (objoid) SELECT count(*) FROM pg_am`,
		`INSERT INTO pg_description (objoid) SELECT 1 WHERE false`,
		`INSERT INTO pg_description (objoid, description) SELECT 1, 2`,
		`INSERT INTO pg_description (objoid, description) SELECT 'a', 'b'`,
		`INSERT INTO pg_description (objoid, description) SELECT 1`,
		`INSERT INTO pg_description (objoid) SELECT 1, 2`,
		`INSERT INTO pg_description (objoid) SELECT amname FROM pg_am`,
		`INSERT INTO pg_description (objoid) SELECT NULL`,
		`INSERT INTO pg_description (objoid, description) SELECT 1, (SELECT amname FROM pg_am LIMIT 1)`,
		`INSERT INTO pg_description (objoid) VALUES ((SELECT oid FROM pg_am LIMIT 1))`,
		`INSERT INTO pg_description (objoid) VALUES ((SELECT oid FROM pg_am LIMIT 1)), (2)`,
		// Finding 16: the target is in the range table but not in the namespace.
		`INSERT INTO pg_description SELECT pg_description.objoid, 1, 0, 'x' FROM pg_am`,
		`INSERT INTO pg_description (objoid) VALUES (pg_description.objoid)`,
		`INSERT INTO pg_description (objoid) VALUES (objoid)`,
		`INSERT INTO pg_description (objoid) VALUES (1), (objoid)`,
		`INSERT INTO pg_description (objoid) VALUES (nosuch)`,
		`INSERT INTO pg_description (objoid) SELECT objoid`,
		`INSERT INTO pg_description (objoid) SELECT oid FROM pg_am WHERE objoid = 1`,
		// The target: alias, schema, OVERRIDING, and what it cannot be.
		`INSERT INTO pg_description AS d (objoid) VALUES (1)`,
		`INSERT INTO pg_catalog.pg_description (objoid) VALUES (1)`,
		`INSERT INTO pg_description OVERRIDING SYSTEM VALUE VALUES (1, 2, 3, 'x')`,
		`INSERT INTO pg_description OVERRIDING USER VALUE VALUES (1, 2, 3, 'x')`,
		`INSERT INTO nosuch VALUES (1)`,
		`INSERT INTO nosuch.pg_description VALUES (1)`,
		`INSERT INTO pg_class_oid_index VALUES (1)`,
		`INSERT INTO pg_description_o_c_o_index VALUES (1)`,
		`INSERT INTO pg_class_oid_index (oid) VALUES (1)`,
		// The column list.
		`INSERT INTO pg_description (nosuch) VALUES (1)`,
		`INSERT INTO pg_description (objoid, nosuch) VALUES (1, 2)`,
		`INSERT INTO pg_description (objoid, objoid) VALUES (1, 2)`,
		`INSERT INTO pg_description (ctid) VALUES (1)`,
		`INSERT INTO pg_description (tableoid) VALUES (1)`,
		`INSERT INTO pg_description (d.objoid) VALUES (1)`,
		`INSERT INTO pg_description AS d (d.objoid) VALUES (1)`,
		`INSERT INTO pg_description (objoid, OBJOID) VALUES (1, 2)`,
		`INSERT INTO pg_description ("objoid") VALUES (1)`,
		`INSERT INTO pg_description ("OBJOID") VALUES (1)`,
		// Counts.
		`INSERT INTO pg_description VALUES (1, 2, 3, 'x', 5)`,
		`INSERT INTO pg_description (objoid) VALUES (1, 2)`,
		`INSERT INTO pg_description (objoid, classoid) VALUES (1)`,
		`INSERT INTO pg_description VALUES (1), (2, 3)`,
		`INSERT INTO pg_description VALUES (1, 2), (3)`,
		`INSERT INTO pg_description (objoid, classoid) VALUES (1, 2), (3, 4, 5)`,
		`INSERT INTO pg_description (objoid) VALUES (1), (2, 3)`,
		`INSERT INTO pg_description (objoid, classoid) VALUES (1, 2), (3)`,
		// DEFAULT where it is not allowed, and aggregates.
		`INSERT INTO pg_description (objoid) VALUES (DEFAULT + 1)`,
		`INSERT INTO pg_description (objoid) VALUES (1), (DEFAULT + 1)`,
		`INSERT INTO pg_description (objoid) VALUES (count(*))`,
		`INSERT INTO pg_description (objoid) VALUES (1), (count(*))`,
		`INSERT INTO pg_description (objoid) VALUES (1), (1 + count(*))`,
		`INSERT INTO pg_description (objoid) VALUES (count(*) OVER ())`,
		`INSERT INTO pg_description (objoid) VALUES (1), (count(*) OVER ())`,
		`INSERT INTO pg_description (objoid, description) SELECT count(*), 'x' FROM pg_am`,
		`INSERT INTO pg_description (objoid, description) SELECT DEFAULT, 'x'`,
		// A ROW expression: the analyzer defers it.
		`INSERT INTO pg_description (objoid, classoid) VALUES (ROW(1, 2))`,
	}
}

func updateCases() []string {
	return []string{
		// SET: coercion, DEFAULT, several columns.
		`UPDATE pg_description SET description = 'x'`,
		`UPDATE pg_description SET description = 'x', objsubid = 1`,
		`UPDATE pg_description SET objsubid = DEFAULT`,
		`UPDATE pg_description SET objsubid = DEFAULT, description = DEFAULT`,
		`UPDATE pg_description SET objsubid = 1 + 2 WHERE objoid = 1`,
		`UPDATE pg_description SET objoid = classoid`,
		`UPDATE pg_description SET objoid = objsubid`,
		`UPDATE pg_description SET objsubid = objsubid + 1`,
		`UPDATE pg_description SET description = description || 'x'`,
		`UPDATE pg_description SET description = 'a' || 'b'`,
		`UPDATE pg_description SET description = NULL`,
		`UPDATE pg_class SET relpages = 1::int8`,
		`UPDATE pg_class SET relnatts = relpages`,
		`UPDATE pg_class SET reltuples = relpages`,
		`UPDATE pg_class SET relhasindex = 'true'`,
		`UPDATE pg_class SET relname = 'x'::text`,
		`UPDATE pg_class SET relkind = 'r'`,
		`UPDATE pg_class SET relpages = 3000000000`,
		`UPDATE pg_class SET relpages = 'abc'`,
		`UPDATE pg_class SET relhasindex = 1`,
		`UPDATE pg_class SET relpages = true`,
		`UPDATE pg_class SET relpages = 'abc'::text`,
		// SET (a, b) = ...
		`UPDATE pg_description SET (objsubid, description) = (1, 'x')`,
		`UPDATE pg_description SET (objsubid, description) = ROW(1, 'x')`,
		`UPDATE pg_description SET (objsubid, description) = (1, DEFAULT)`,
		`UPDATE pg_description SET (objsubid, description) = ROW(DEFAULT, 'x')`,
		`UPDATE pg_description SET (objoid, classoid) = (classoid, objoid)`,
		`UPDATE pg_description SET (objsubid) = ROW(1)`,
		`UPDATE pg_description SET (objsubid, description) = (1, 'x'), objoid = 2`,
		`UPDATE pg_description SET (objsubid, description) = (1)`,
		`UPDATE pg_description SET (objsubid, description) = (1, 2, 3)`,
		`UPDATE pg_description SET (objsubid, description) = ROW(1)`,
		`UPDATE pg_description SET (objsubid, description) = 1`,
		`UPDATE pg_description SET (objsubid) = (1)`,
		`UPDATE pg_description SET (objsubid, description) = (SELECT 1, 'x')`,
		`UPDATE pg_description SET (objsubid, description) = (SELECT 1)`,
		`UPDATE pg_description SET (objsubid, nosuch) = (1, 2)`,
		`UPDATE pg_description SET (objsubid, description) = (1, 2)`,
		// Several assignments to one column.
		`UPDATE pg_description SET description = 'a', description = 'b'`,
		`UPDATE pg_description SET description = 'a', "description" = 'b'`,
		`UPDATE pg_description SET objsubid = 1, description = 'a', objsubid = 2`,
		`UPDATE pg_description SET (objsubid, description) = (1, 'a'), objsubid = 2`,
		`UPDATE pg_description SET (objsubid, objsubid) = (1, 2)`,
		`UPDATE pg_description SET description = 'a', description = 'b', objsubid = 'x'`,
		`UPDATE pg_description SET description = 'a', nosuch = 1, description = 'b'`,
		`UPDATE pg_description SET description = 'a', description = 'b' WHERE nosuch = 1`,
		// The target column.
		`UPDATE pg_description SET nosuch = 1`,
		`UPDATE pg_description SET pg_description.description = 'x'`,
		`UPDATE pg_description d SET d.description = 'x'`,
		`UPDATE pg_description d SET pg_description.description = 'x'`,
		`UPDATE pg_description SET description.x = 1`,
		`UPDATE pg_description SET objsubid[1] = 1`,
		`UPDATE pg_description SET ctid = '(0,1)'`,
		`UPDATE pg_description SET tableoid = 1`,
		`UPDATE pg_description SET oid = 1`,
		`UPDATE pg_description SET description = DEFAULT || 'x'`,
		`UPDATE pg_description SET description = lower(DEFAULT)`,
		`UPDATE pg_description SET description = DEFAULT, nosuch = DEFAULT`,
		// Aggregates.
		`UPDATE pg_description SET objsubid = count(*)`,
		`UPDATE pg_description SET objsubid = max(objsubid)`,
		`UPDATE pg_description SET objsubid = 1 + count(*) FILTER (WHERE true)`,
		`UPDATE pg_description SET objsubid = (SELECT count(*) FROM pg_am)`,
		`UPDATE pg_description SET objsubid = (SELECT count(pg_description.objsubid))`,
		`UPDATE pg_description SET objsubid = 1 WHERE count(*) > 1`,
		// Sub-SELECTs.
		`UPDATE pg_description SET description = (SELECT amname FROM pg_am LIMIT 1)`,
		`UPDATE pg_description SET description = (SELECT amname FROM pg_am a WHERE a.oid = pg_description.objoid)`,
		`UPDATE pg_description SET objsubid = 1 WHERE objoid IN (SELECT oid FROM pg_am)`,
		`UPDATE pg_description SET objsubid = 1 WHERE EXISTS (SELECT 1 FROM pg_am WHERE pg_am.oid = pg_description.objoid)`,
		// FROM.
		`UPDATE pg_description d SET description = a.amname FROM pg_am a WHERE d.objoid = a.oid`,
		`UPDATE pg_description SET description = amname FROM pg_am WHERE objoid = pg_am.oid`,
		`UPDATE pg_description d SET description = a.amname FROM pg_am a, pg_class c WHERE d.objoid = a.oid AND c.relam = a.oid`,
		`UPDATE pg_description d SET description = c.relname FROM pg_am a JOIN pg_class c ON c.relam = a.oid WHERE d.objoid = c.oid`,
		`UPDATE pg_description d SET description = a.amname FROM (SELECT oid, amname FROM pg_am) a WHERE d.objoid = a.oid`,
		`UPDATE pg_description d SET description = a.amname FROM pg_am a LEFT JOIN pg_class c ON c.relam = a.oid WHERE d.objoid = a.oid`,
		`UPDATE pg_description d SET description = a.amname FROM pg_am a CROSS JOIN LATERAL (SELECT a.oid) s WHERE d.objoid = s.oid`,
		`UPDATE pg_class c SET relname = a.amname FROM pg_am a WHERE a.oid = c.relam`,
		`UPDATE pg_am SET amname = 'x' FROM pg_am`,
		`UPDATE pg_am a SET amname = 'x' FROM pg_am b WHERE a.oid = b.oid`,
		`UPDATE pg_am SET amname = oid FROM pg_class`,
		`UPDATE pg_am SET amname = 'x' FROM (SELECT pg_am.oid) s`,
		`UPDATE pg_am SET amname = 'x' FROM LATERAL (SELECT pg_am.oid) s`,
		`UPDATE pg_am SET amname = 'x' FROM pg_class, LATERAL (SELECT pg_am.oid) s`,
		`UPDATE pg_am SET amname = 'x' FROM nosuch`,
		// The target.
		`UPDATE ONLY pg_description SET description = 'x'`,
		`UPDATE pg_description AS d SET description = 'x' WHERE d.objoid = 1`,
		`UPDATE pg_description d SET description = 'x' WHERE pg_description.objoid = 1`,
		`UPDATE pg_catalog.pg_description SET description = 'x'`,
		`UPDATE pg_catalog.pg_description SET description = 'x' WHERE pg_catalog.pg_description.objoid = 1`,
		`UPDATE nosuch SET a = 1`,
		`UPDATE nosuch.pg_description SET description = 'x'`,
		`UPDATE pg_class_oid_index SET oid = 1`,
		// WHERE.
		`UPDATE pg_description SET description = 'x' WHERE objoid`,
		`UPDATE pg_description SET description = 'x' WHERE nosuch = 1`,
		`UPDATE pg_description SET description = 'x' WHERE CURRENT OF c`,
		`UPDATE pg_description SET description = 'x' WHERE objoid = classoid AND objsubid > 0`,
	}
}

func deleteCases() []string {
	return []string{
		`DELETE FROM pg_description`,
		`DELETE FROM pg_description WHERE objoid = 1`,
		`DELETE FROM ONLY pg_description`,
		`DELETE FROM ONLY pg_description WHERE objsubid > 0`,
		`DELETE FROM pg_description AS d WHERE d.objoid = 1`,
		`DELETE FROM pg_description d WHERE objoid = 1`,
		`DELETE FROM pg_catalog.pg_description`,
		`DELETE FROM pg_catalog.pg_description WHERE pg_catalog.pg_description.objoid = 1`,
		`DELETE FROM pg_description WHERE description LIKE 'x%'`,
		`DELETE FROM pg_description WHERE description = 'x' AND objsubid > 0`,
		`DELETE FROM pg_description WHERE true`,
		`DELETE FROM pg_description WHERE false`,
		`DELETE FROM pg_description WHERE NULL`,
		`DELETE FROM pg_description WHERE objoid IN (1, 2, 3)`,
		`DELETE FROM pg_description WHERE objoid IN (SELECT oid FROM pg_am)`,
		`DELETE FROM pg_description WHERE EXISTS (SELECT 1 FROM pg_am WHERE pg_am.oid = pg_description.objoid)`,
		`DELETE FROM pg_description WHERE NOT EXISTS (SELECT 1 FROM pg_am WHERE pg_am.oid = objoid)`,
		`DELETE FROM pg_description WHERE objoid = (SELECT max(oid) FROM pg_am)`,
		`DELETE FROM pg_description WHERE objoid = ANY (SELECT oid FROM pg_am)`,
		`DELETE FROM pg_description WHERE description COLLATE "C" = 'x'`,
		`DELETE FROM pg_description USING pg_am a WHERE objoid = a.oid`,
		`DELETE FROM pg_description d USING pg_am a WHERE d.objoid = a.oid`,
		`DELETE FROM pg_description d USING pg_am a, pg_class c WHERE d.objoid = a.oid AND c.relam = a.oid`,
		`DELETE FROM pg_description d USING pg_am a JOIN pg_class c ON c.relam = a.oid WHERE d.objoid = c.oid`,
		`DELETE FROM pg_description d USING (SELECT oid FROM pg_am) a WHERE d.objoid = a.oid`,
		`DELETE FROM pg_description d USING pg_am a LEFT JOIN pg_class c ON c.relam = a.oid WHERE d.objoid = a.oid`,
		`DELETE FROM pg_description d USING pg_am a CROSS JOIN LATERAL (SELECT a.oid) s WHERE d.objoid = s.oid`,
		`DELETE FROM pg_description d USING pg_am a WHERE d.objoid = a.oid AND a.amtype = 't'`,
		`DELETE FROM pg_am a USING pg_am b WHERE a.oid = b.oid`,
		`DELETE FROM pg_am USING pg_am`,
		`DELETE FROM pg_am USING pg_class WHERE oid = 1`,
		`DELETE FROM pg_am USING (SELECT pg_am.oid) s`,
		`DELETE FROM pg_am USING LATERAL (SELECT pg_am.oid) s`,
		`DELETE FROM pg_am USING pg_class, LATERAL (SELECT pg_am.oid) s`,
		`DELETE FROM pg_am USING nosuch`,
		`delete from nonesuch`,
		`DELETE FROM nosuch.pg_description`,
		`DELETE FROM pg_class_oid_index`,
		`DELETE FROM pg_description WHERE nosuch = 1`,
		`DELETE FROM pg_description WHERE objoid`,
		`DELETE FROM pg_description WHERE objoid = amname`,
		`DELETE FROM pg_description WHERE count(*) > 0`,
		`DELETE FROM pg_description WHERE objoid = (SELECT count(*))`,
		`DELETE FROM pg_description WHERE CURRENT OF c`,
	}
}

func returningCases() []string {
	return []string{
		// The result columns.
		`INSERT INTO pg_description VALUES (1, 2, 3, 'x') RETURNING *`,
		`INSERT INTO pg_description VALUES (1, 2, 3, 'x') RETURNING objoid, description`,
		`INSERT INTO pg_description (objoid, description) VALUES (1, 'x') RETURNING objoid AS a, description AS b`,
		`INSERT INTO pg_description VALUES (1, 2, 3, 'x'), (4, 5, 6, 'y') RETURNING objoid`,
		`INSERT INTO pg_description DEFAULT VALUES RETURNING objoid`,
		`INSERT INTO pg_description AS d VALUES (1, 2, 3, 'x') RETURNING d.*`,
		`UPDATE pg_description SET objsubid = 1 RETURNING *`,
		`UPDATE pg_description SET objsubid = 1 RETURNING objsubid, description`,
		`UPDATE pg_description SET objsubid = 1 WHERE objoid = 1 RETURNING objoid`,
		`UPDATE pg_description d SET objsubid = 1 RETURNING d.*`,
		`DELETE FROM pg_description RETURNING *`,
		`DELETE FROM pg_description WHERE objoid = 1 RETURNING objoid, objsubid`,
		`DELETE FROM pg_description d RETURNING d.objoid`,
		`DELETE FROM pg_class RETURNING relname, relkind`,
		// Expressions: the collation of the list, an unknown literal, a sub-SELECT.
		`DELETE FROM pg_description RETURNING description || 'x'`,
		`UPDATE pg_description SET objsubid = 1 RETURNING description || 'x'`,
		`INSERT INTO pg_description VALUES (1, 2, 3, 'x') RETURNING description || 'x', lower(description)`,
		`DELETE FROM pg_description RETURNING description COLLATE "C"`,
		`DELETE FROM pg_description RETURNING description COLLATE "nosuch"`,
		`DELETE FROM pg_description RETURNING 1`,
		`DELETE FROM pg_description RETURNING 'x'`,
		`DELETE FROM pg_description RETURNING 'x' AS y, NULL`,
		`DELETE FROM pg_description RETURNING objoid + 1`,
		`DELETE FROM pg_description RETURNING objoid::text`,
		`DELETE FROM pg_description RETURNING (SELECT 1)`,
		`DELETE FROM pg_description RETURNING (SELECT amname FROM pg_am WHERE pg_am.oid = pg_description.objoid LIMIT 1)`,
		`DELETE FROM pg_description RETURNING EXISTS (SELECT 1 FROM pg_am WHERE oid = objoid)`,
		`DELETE FROM pg_description RETURNING objoid, objoid`,
		`DELETE FROM pg_description RETURNING *, objoid`,
		`DELETE FROM pg_description RETURNING nosuch`,
		`DELETE FROM pg_description RETURNING objoid, nosuch`,
		// Aggregates and the like are not allowed.
		`DELETE FROM pg_description RETURNING count(*)`,
		`UPDATE pg_description SET objsubid = 1 RETURNING max(objsubid)`,
		`INSERT INTO pg_description VALUES (1, 2, 3, 'x') RETURNING 1 + count(*)`,
		`DELETE FROM pg_description RETURNING (SELECT count(pg_description.objoid))`,
		`DELETE FROM pg_description RETURNING (SELECT count(*) FROM pg_am)`,
		// FROM and USING columns.
		`UPDATE pg_description d SET description = a.amname FROM pg_am a WHERE d.objoid = a.oid RETURNING a.amname, a.oid`,
		`UPDATE pg_description d SET description = a.amname FROM pg_am a WHERE d.objoid = a.oid RETURNING *`,
		`UPDATE pg_description d SET description = a.amname FROM pg_am a WHERE d.objoid = a.oid RETURNING d.*, a.*`,
		`UPDATE pg_description SET description = amname FROM pg_am RETURNING amname`,
		`DELETE FROM pg_description d USING pg_am a WHERE d.objoid = a.oid RETURNING a.amname`,
		`DELETE FROM pg_description USING pg_am RETURNING pg_am.oid, objoid`,
		`DELETE FROM pg_description USING pg_am RETURNING oid`,
		`DELETE FROM pg_description USING pg_am RETURNING *`,
		// INSERT: the namespace is the target alone.
		`INSERT INTO pg_description (objoid, description) SELECT oid, amname FROM pg_am RETURNING *`,
		`INSERT INTO pg_description (objoid, description) SELECT oid, amname FROM pg_am RETURNING pg_am.oid`,
		`INSERT INTO pg_description (objoid, description) SELECT oid, amname FROM pg_am RETURNING amname`,
		`INSERT INTO pg_description (objoid, description) SELECT oid, amname FROM pg_am RETURNING objoid`,
		`INSERT INTO pg_description (objoid, description) SELECT oid, amname FROM pg_am RETURNING (SELECT 1)`,
		`INSERT INTO pg_description (objoid) VALUES (1), (2) RETURNING objoid, description`,
		`INSERT INTO pg_description (objoid) VALUES (1) RETURNING *`,
		// OLD and NEW.
		`UPDATE pg_description SET objsubid = 1 RETURNING old.objsubid, new.objsubid`,
		`UPDATE pg_description SET objsubid = 1 RETURNING old.*`,
		`UPDATE pg_description SET objsubid = 1 RETURNING new.*`,
		`UPDATE pg_description SET objsubid = 1 RETURNING old.*, new.*`,
		`UPDATE pg_description SET objsubid = 1 RETURNING old.objsubid AS o, new.objsubid AS n, objsubid`,
		`UPDATE pg_description SET objsubid = 1 RETURNING OLD.objsubid, NEW.objsubid`,
		`DELETE FROM pg_description RETURNING old.objoid, new.objoid`,
		`DELETE FROM pg_description RETURNING old.*`,
		`INSERT INTO pg_description VALUES (1, 2, 3, 'x') RETURNING old.objoid, new.objoid`,
		`INSERT INTO pg_description VALUES (1, 2, 3, 'x') RETURNING new.*`,
		`UPDATE pg_description SET objsubid = 1 RETURNING old.nosuch`,
		`UPDATE pg_description SET objsubid = 1 RETURNING pg_description.objsubid, old.objsubid`,
		`UPDATE pg_description SET objsubid = old.objsubid + 1 RETURNING objsubid`,
		`UPDATE pg_description SET objsubid = 1 WHERE old.objsubid = 1`,
		`DELETE FROM pg_description WHERE new.objoid = 1`,
		`UPDATE pg_description SET objsubid = 1 RETURNING (SELECT old.objsubid)`,
		`UPDATE pg_description SET objsubid = 1 RETURNING (SELECT new.objsubid + count(*) FROM pg_am)`,
		`UPDATE pg_description SET objsubid = 1 RETURNING old.objsubid || 'x'`,
		`UPDATE pg_description SET objsubid = 1 RETURNING old.description || new.description`,
		// WITH (OLD AS o, NEW AS n).
		`UPDATE pg_description SET objsubid = 1 RETURNING WITH (OLD AS o, NEW AS n) o.objsubid, n.objsubid`,
		`UPDATE pg_description SET objsubid = 1 RETURNING WITH (OLD AS o) o.*, new.objsubid`,
		`UPDATE pg_description SET objsubid = 1 RETURNING WITH (NEW AS n) n.objsubid, old.objsubid`,
		`UPDATE pg_description SET objsubid = 1 RETURNING WITH (OLD AS o, NEW AS n) old.objsubid`,
		`UPDATE pg_description SET objsubid = 1 RETURNING WITH (OLD AS o, NEW AS n) *`,
		`DELETE FROM pg_description RETURNING WITH (OLD AS o) o.objoid`,
		`INSERT INTO pg_description VALUES (1, 2, 3, 'x') RETURNING WITH (NEW AS n) n.objoid`,
		`INSERT INTO pg_description VALUES (1, 2, 3, 'x') RETURNING WITH (OLD AS o, NEW AS n) o.objoid, n.objoid`,
		`UPDATE pg_description SET objsubid = 1 RETURNING WITH (OLD AS o, OLD AS p) o.objsubid`,
		`UPDATE pg_description SET objsubid = 1 RETURNING WITH (NEW AS n, NEW AS m) n.objsubid`,
		`UPDATE pg_description SET objsubid = 1 RETURNING WITH (OLD AS o, NEW AS o) o.objsubid`,
		`UPDATE pg_description SET objsubid = 1 RETURNING WITH (OLD AS pg_description) objsubid`,
		`UPDATE pg_description d SET objsubid = 1 RETURNING WITH (NEW AS d) objsubid`,
		`UPDATE pg_description SET objsubid = 1 FROM pg_am a RETURNING WITH (OLD AS a) objsubid`,
		`UPDATE pg_description SET objsubid = 1 RETURNING WITH (OLD AS new) new.objsubid`,
		`UPDATE pg_description SET objsubid = 1 RETURNING WITH (NEW AS old, OLD AS new) old.objsubid, new.objsubid`,
		`UPDATE pg_description SET objsubid = 1 RETURNING WITH (OLD AS o) n.objsubid`,
		// A target or FROM item named old or new masks the default alias.
		`DELETE FROM pg_description AS old RETURNING old.objoid`,
		`DELETE FROM pg_description AS old RETURNING old.*, new.objoid`,
		`UPDATE pg_description AS new SET objsubid = 1 RETURNING new.objsubid, old.objsubid`,
		`UPDATE pg_description AS old SET objsubid = 1 RETURNING WITH (OLD AS o) o.objsubid, old.objsubid`,
		`UPDATE pg_description SET description = old.amname FROM pg_am AS old RETURNING old.oid`,
		`UPDATE pg_description SET description = new.amname FROM pg_am AS new RETURNING new.oid, old.objoid`,
		`DELETE FROM pg_description USING pg_am AS old RETURNING old.oid`,
		`DELETE FROM pg_description USING pg_am AS old, pg_am AS new RETURNING old.oid, new.oid`,
		`INSERT INTO pg_description AS old VALUES (1, 2, 3, 'x') RETURNING old.objoid, new.objoid`,
		`UPDATE pg_description d SET objsubid = 1 RETURNING WITH (OLD AS d2) d.objsubid, d2.objsubid`,
		// System columns.
		`UPDATE pg_description SET objsubid = 1 RETURNING ctid`,
		`UPDATE pg_description SET objsubid = 1 RETURNING old.ctid, new.ctid`,
		`UPDATE pg_description SET objsubid = 1 RETURNING tableoid, old.tableoid`,
		`DELETE FROM pg_description RETURNING old.ctid`,
		`DELETE FROM pg_description RETURNING xmin, cmin, xmax, cmax`,
		`INSERT INTO pg_description VALUES (1, 2, 3, 'x') RETURNING new.ctid, old.tableoid`,
		`INSERT INTO pg_description VALUES (1, 2, 3, 'x') RETURNING tableoid, ctid`,
		`UPDATE pg_description SET objsubid = 1 RETURNING oid`,
		`UPDATE pg_description SET objsubid = 1 RETURNING old.oid`,
		`UPDATE pg_class SET relpages = 1 RETURNING oid, old.oid, new.relpages`,
		// The relation by its name, also when an old or new item is of the same relation.
		`INSERT INTO pg_description VALUES (1, 2, 3, 'x') RETURNING pg_catalog.pg_description.objoid`,
		`UPDATE pg_description SET objsubid = 1 RETURNING pg_catalog.pg_description.objoid`,
		`DELETE FROM pg_description RETURNING pg_catalog.pg_description.objoid, pg_description.objoid`,
		`DELETE FROM pg_description RETURNING pg_catalog.pg_description.*`,
		`UPDATE pg_description SET objsubid = 1 RETURNING pg_catalog.pg_description.nosuch`,
		`DELETE FROM pg_description d RETURNING pg_catalog.pg_description.objoid`,
		`UPDATE pg_description SET objsubid = 1 RETURNING pg_catalog.pg_class.oid`,
		`UPDATE pg_description SET objsubid = 1 RETURNING pg_am.oid`,
		`UPDATE pg_description SET objsubid = 1 RETURNING pg_catalog.pg_description.objsubid, old.objsubid, new.objsubid`,
		// Whole-row references are not supported in pqlite yet.
		`DELETE FROM pg_description RETURNING pg_description`,
		`UPDATE pg_description SET objsubid = 1 RETURNING old`,
		// The clause of an UPDATE is analyzed before its SET list.
		`UPDATE pg_description SET nosuch = 1 RETURNING nosuch2`,
		`UPDATE pg_description SET objsubid = 'x' RETURNING nosuch`,
		`UPDATE pg_description SET description = 'a', description = 'b' RETURNING nosuch`,
		`UPDATE pg_description SET description = 'a', description = 'b' RETURNING objoid`,
		`UPDATE pg_description SET objsubid = 1 WHERE nosuch = 1 RETURNING nosuch2`,
		`DELETE FROM pg_description WHERE nosuch = 1 RETURNING nosuch2`,
	}
}

func foldCases() []string {
	return each(sel,
		`1 + 1`, `1 + 2 * 3`, `1 / 0`, `1.0 / 0`, `'a' || 'b'`, `- 1`, `2147483647 + 1`, `2147483648 + 1`, `1 / 2`, `5 % 3`,
		`1 = 1`, `1 = 2`, `NULL + 1`, `NULL = NULL`, `true AND false`, `true AND NULL`, `false AND NULL`, `true OR NULL`,
		`false OR NULL`, `NOT NULL::bool`, `NOT true`, `1 IS NULL`, `NULL IS NULL`, `CASE WHEN true THEN 1 ELSE 1/0 END`,
		`CASE WHEN false THEN 1/0 ELSE 2 END`, `CASE WHEN 1/0 = 1 THEN 1 END`, `1/0 = 1 OR true`, `true OR 1/0 = 1`,
		`COALESCE(1, 1/0)`, `COALESCE(NULL, 2)`, `NULLIF(1, 1)`, `NULLIF(1, 2)`, `GREATEST(1, 2)`, `LEAST(1, NULL)`, `abs(-5)`,
		`length('abc')`, `lower('ABC')`, `'abc'::varchar(2)`, `'1'::int4 + 1`, `'abc'::int4`, `1::bool`, `ARRAY[1, 2]`,
		`ARRAY[1, 2] = ARRAY[1, 2]`, `1 = ANY (ARRAY[1, 2])`, `1 IN (2, 3)`, `1 BETWEEN 0 AND 2`, `'a' < 'b'`, `1.5 + 1`,
		`1e0 + 1`, `0.1 + 0.2`, `1::float8 / 3`, `-1::float8`, `'NaN'::float8 = 'NaN'::float8`, `1::int2 + 1::int2`,
		`32767::int2 + 1::int2`, `1 << 40`, `1 << 2`, `true AND 1/0 = 1`, `false AND 1/0 = 1`, `1 IS DISTINCT FROM NULL`,
		`NULL::int4 IS NOT DISTINCT FROM NULL`, `'abc' COLLATE "C" < 'abd'`, `'x'::text || 1`, `1 + '2'`, `1 + '2.5'`,
		`ARRAY[1, NULL]`, `NOT (1 = 1)`, `(1 + 1) * (2 + 2)`, `- (-1)`, `2 ^ 10`, `10 % 0`, `1::int8 / 0`, `1.5::float8 / 0`)
}

type recorder struct {
	t    *testing.T
	ctx  context.Context
	conn *pgconn.PgConn
}

func TestRecord(t *testing.T) {
	ctx := context.Background()
	port := os.Getenv("PQLITE_REFPG_PORT")
	if port == "" {
		port = "55432"
	}
	conn, err := pgconn.Connect(ctx, "host=127.0.0.1 port="+port+" user=postgres dbname=postgres sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	r := &recorder{t: t, ctx: ctx, conn: conn}
	ver := string(r.scalar("SELECT version()"))
	if !strings.HasPrefix(ver, "PostgreSQL 18.7 ") {
		t.Fatalf("server is %q, want PostgreSQL 18.7", ver)
	}
	if n := string(r.scalar("SELECT count(*) FROM pg_proc WHERE oid >= 16384")); n != "0" {
		t.Fatalf("server has %s user functions, want 0", n)
	}
	hdr := fmt.Sprintf("# Recorded from %s\n# by `go test -tags pgrecord -run TestRecord ./internal/analyze` (record_test.go) on %s. Do not edit.\n"+
		"# sql ok name typeoid typmod tree value | sql err sqlstate position message detail hint\n"+
		"# tree is the shape dump of the first target expression, - if it has a node the typed tree lacks;\n"+
		"# value is - (not run), \\N (NULL), the text, or error(sqlstate)=message.\n",
		ver, time.Now().UTC().Format("2006-01-02"))
	qhdr := fmt.Sprintf("# Recorded from %s\n# by `go test -tags pgrecord -run TestRecord ./internal/analyze` (record_test.go) on %s. Do not edit.\n"+
		"# sql ok names typeoids typmods tree - | sql err sqlstate position message detail hint\n"+
		"# names are the quoted result column names joined by \",\", typeoids and typmods the integers joined by \",\";\n"+
		"# tree is the shape dump of the whole Query, - if it cannot be stored as a view or has a node the typed tree lacks.\n",
		ver, time.Now().UTC().Format("2006-01-02"))
	dhdr := fmt.Sprintf("# Recorded from %s\n# by `go test -tags pgrecord -run TestRecord ./internal/analyze` (record_test.go) on %s. Do not edit.\n"+
		"# sql ok names typeoids typmods tree - | sql err sqlstate position message detail hint\n"+
		"# names are the quoted RETURNING column names joined by \",\", typeoids and typmods the integers joined by \",\";\n"+
		"# tree is the shape dump of the whole Query as stored in the body of a SQL function, - if it has a node the typed tree lacks.\n",
		ver, time.Now().UTC().Format("2006-01-02"))
	only := map[string]bool{}
	for _, n := range strings.Split(os.Getenv("PQLITE_RECORD"), ",") {
		if n != "" {
			only[n] = true
		}
	}
	filter := len(only) > 0
	for _, f := range refCases() {
		if filter && !only[f.name] {
			continue
		}
		delete(only, f.name)
		seen := map[string]bool{}
		var b strings.Builder
		if f.query {
			if isDML(f.sqls[0]) {
				b.WriteString(dhdr)
			} else {
				b.WriteString(qhdr)
			}
			if f.name == "errors" {
				b.WriteString(errorsHeader())
			}
		} else {
			b.WriteString(hdr)
		}
		for _, sql := range f.sqls {
			if seen[sql] {
				t.Fatalf("%s: duplicate case %q", f.name, sql)
			}
			seen[sql] = true
			if f.query {
				b.WriteString(r.qrecord(sql) + "\n")
			} else {
				b.WriteString(r.record(sql, f.value && strings.HasSuffix(sql, " AS x")) + "\n")
			}
		}
		if err := os.WriteFile(filepath.Join("testdata", "ref", f.name+".tsv"), []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: %d rows", f.name, len(f.sqls))
	}
	for n := range only {
		t.Errorf("PQLITE_RECORD names the unknown file %q", n)
	}
}

func (r *recorder) scalar(sql string) []byte {
	res := r.conn.ExecParams(r.ctx, sql, nil, nil, nil, nil).Read()
	if res.Err != nil {
		r.t.Fatal(res.Err)
	}
	return res.Rows[0][0]
}

func q(s string) string { return strconv.Quote(s) }

// record runs the probes of one case and returns its row.
func (r *recorder) record(sql string, value bool) string {
	if !isSelect(sql) || strings.Contains(sql, ";") {
		r.t.Fatalf("case %q is not a single SELECT", sql)
	}
	sd, err := r.conn.Prepare(r.ctx, "", sql, nil)
	if err != nil {
		var pe *pgconn.PgError
		if !errors.As(err, &pe) {
			r.t.Fatalf("%s: %v", sql, err)
		}
		return strings.Join([]string{q(sql), "err", pe.Code, strconv.Itoa(int(pe.Position)), q(pe.Message), q(pe.Detail), q(pe.Hint)}, "\t")
	}
	if len(sd.Fields) != 1 {
		r.t.Fatalf("%s: %d result columns, want 1", sql, len(sd.Fields))
	}
	f := sd.Fields[0]
	tree := r.tree(sql)
	val := "-"
	if value {
		val = r.value(sql)
	}
	return strings.Join([]string{q(sql), "ok", q(f.Name), strconv.Itoa(int(f.DataTypeOID)), strconv.Itoa(int(f.TypeModifier)), tree, val}, "\t")
}

// viewAction stores the case as a temp view in a transaction that is rolled back, and returns the
// ev_action of its rule. cols, when not empty, are the names of the view's columns. The error is
// that of CREATE VIEW; any other failure ends the test.
func (r *recorder) viewAction(sql string, cols []string) (string, error) {
	if _, err := r.conn.Exec(r.ctx, "BEGIN").ReadAll(); err != nil {
		r.t.Fatal(err)
	}
	defer func() {
		if _, err := r.conn.Exec(r.ctx, "ROLLBACK").ReadAll(); err != nil {
			r.t.Fatal(err)
		}
	}()
	create := "CREATE TEMP VIEW _v"
	if len(cols) > 0 {
		create += "(" + strings.Join(cols, ", ") + ")"
	}
	if _, err := r.conn.Exec(r.ctx, create+" AS "+sql).ReadAll(); err != nil {
		return "", err
	}
	res := r.conn.ExecParams(r.ctx, "SELECT ev_action FROM pg_rewrite WHERE ev_class = '_v'::regclass", nil, nil, nil, nil).Read()
	if res.Err != nil || len(res.Rows) != 1 {
		r.t.Fatalf("%s: reading ev_action: %v, %d rows", sql, res.Err, len(res.Rows))
	}
	return string(res.Rows[0][0]), nil
}

// tree returns the shape of the first target expression of the case, "-" if it has a node the
// typed tree lacks.
func (r *recorder) tree(sql string) string {
	evAction, err := r.viewAction(sql, nil)
	if err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
	shape, err := evActionShape(evAction)
	var un *unsupportedNode
	if errors.As(err, &un) {
		return "-"
	}
	if err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
	return q(shape)
}

// value runs the case and returns its text value.
func (r *recorder) value(sql string) string {
	res := r.conn.ExecParams(r.ctx, sql, nil, nil, nil, nil).Read()
	var pe *pgconn.PgError
	switch {
	case errors.As(res.Err, &pe):
		return "error(" + pe.Code + ")=" + q(pe.Message)
	case res.Err != nil:
		r.t.Fatalf("%s: %v", sql, res.Err)
	case res.Rows[0][0] == nil:
		return `\N`
	}
	return q(string(res.Rows[0][0]))
}

// bodyAction stores the case as the body of a temp SQL function in a transaction that is rolled
// back, and returns its prosqlbody. Any failure ends the test.
func (r *recorder) bodyAction(sql string) string {
	if _, err := r.conn.Exec(r.ctx, "BEGIN").ReadAll(); err != nil {
		r.t.Fatal(err)
	}
	defer func() {
		if _, err := r.conn.Exec(r.ctx, "ROLLBACK").ReadAll(); err != nil {
			r.t.Fatal(err)
		}
	}()
	if _, err := r.conn.Exec(r.ctx, "SET LOCAL check_function_bodies = off").ReadAll(); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.conn.Exec(r.ctx, "CREATE FUNCTION pg_temp._f() RETURNS void LANGUAGE sql BEGIN ATOMIC "+sql+"; END").ReadAll(); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
	res := r.conn.ExecParams(r.ctx, "SELECT prosqlbody FROM pg_proc WHERE proname = '_f' AND pronamespace = pg_my_temp_schema()", nil, nil, nil, nil).Read()
	if res.Err != nil || len(res.Rows) != 1 {
		r.t.Fatalf("%s: reading prosqlbody: %v, %d rows", sql, res.Err, len(res.Rows))
	}
	return string(res.Rows[0][0])
}

// qrecord runs the probes of one case of a query file and returns its row.
func (r *recorder) qrecord(sql string) string {
	if !isQuery(sql) || strings.Contains(sql, ";") {
		r.t.Fatalf("case %q is not a single SELECT", sql)
	}
	sd, err := r.conn.Prepare(r.ctx, "", sql, nil)
	if err != nil {
		var pe *pgconn.PgError
		if !errors.As(err, &pe) {
			r.t.Fatalf("%s: %v", sql, err)
		}
		return strings.Join([]string{q(sql), "err", pe.Code, strconv.Itoa(int(pe.Position)), q(pe.Message), q(pe.Detail), q(pe.Hint)}, "\t")
	}
	var names, oids, mods, cols []string
	dup := false
	seen := map[string]bool{}
	for i, f := range sd.Fields {
		names = append(names, q(f.Name))
		oids = append(oids, strconv.Itoa(int(f.DataTypeOID)))
		mods = append(mods, strconv.Itoa(int(f.TypeModifier)))
		cols = append(cols, "c"+strconv.Itoa(i+1))
		dup = dup || seen[f.Name]
		seen[f.Name] = true
	}
	if !dup {
		cols = nil
	}
	tree := "-"
	if isDML(sql) {
		shape, err := sqlBodyQueryShape(r.bodyAction(sql))
		var un *unsupportedNode
		switch {
		case err == nil:
			tree = q(shape)
		case !errors.As(err, &un):
			r.t.Fatalf("%s: %v", sql, err)
		}
	} else if evAction, err := r.viewAction(sql, cols); err == nil {
		shape, err := evActionQueryShape(evAction, dup)
		var un *unsupportedNode
		switch {
		case err == nil:
			tree = q(shape)
		case !errors.As(err, &un):
			r.t.Fatalf("%s: %v", sql, err)
		}
	}
	return strings.Join([]string{q(sql), "ok", strings.Join(names, ","), strings.Join(oids, ","), strings.Join(mods, ","), tree, "-"}, "\t")
}
