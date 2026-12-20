package analyze

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

var update = flag.Bool("update", false, "rewrite the testdata/dump snapshots, for the cases that match a recorded row")

// dumpCases are the statements of testdata/dump/<area>.txt. Each of them but the fold ones is a
// statement of testdata/ref/<area>.tsv, so that -update can check its shape against PostgreSQL's
// before it writes the locations and values, which the recorded rows do not have.
func dumpCases(area string) []string {
	switch area {
	case "coerce":
		return []string{
			`SELECT '1'::int4 AS x`,
			`SELECT 'abc'::int4 AS x`,
			`SELECT 1::bool AS x`,
			`SELECT 'x'::varchar(3) AS x`,
			`SELECT 'abcdef'::bpchar(3) AS x`,
			`SELECT 1::int2::int8 AS x`,
			`SELECT 'a'::name || 'b' AS x`,
			`SELECT CAST('12' AS int8) AS x`,
			`SELECT '40000'::int2 AS x`,
			`SELECT '1'::int4::unknown AS x`,
			`SELECT '1'::text::int4 AS x`,
			`SELECT NULL::varchar(3) AS x`,
			`SELECT relname::varchar(5) AS x FROM pg_class`,
			`SELECT relfrozenxid::int4 AS x FROM pg_class`,
			`SELECT relpages::bool AS x FROM pg_class`,
		}
	case "oper":
		return []string{
			`SELECT 1::int2 + 1::int8 AS x`,
			`SELECT 1::int4 + 1::float8 AS x`,
			`SELECT 1::oid + 1::int4 AS x`,
			`SELECT '1' + '2' AS x`,
			`SELECT - 1 AS x`,
			`SELECT 1 + 2 * 3 AS x`,
			`SELECT 'a' || 1 AS x`,
			`SELECT 'a' < 1 AS x`,
			`SELECT 1 OPERATOR(pg_catalog.+) 2 AS x`,
			`SELECT 1 !!! 2 AS x`,
			`SELECT relname || 'x' AS x FROM pg_class`,
			`SELECT relpages + '1' AS x FROM pg_class`,
			`SELECT relname = 'pg_class' AS x FROM pg_class`,
			`SELECT relfrozenxid < relfrozenxid AS x FROM pg_class`,
		}
	case "func":
		return []string{
			`SELECT length('abc') AS x`,
			`SELECT abs('1') AS x`,
			`SELECT abs(1::int2) AS x`,
			`SELECT lower(1) AS x`,
			`SELECT pg_catalog.abs(1) AS x`,
			`SELECT nosuch.abs(1) AS x`,
			`SELECT substr('abc', 1, 2) AS x`,
			`SELECT concat('a', 1) AS x`,
			`SELECT pg_typeof(NULL) AS x`,
			`SELECT power(2, '3') AS x`,
			`SELECT int2(70000) AS x`,
			`SELECT upper(NULL) AS x`,
			`SELECT lower() AS x`,
			`SELECT abs(relpages) AS x FROM pg_class`,
			`SELECT text(relname) AS x FROM pg_class`,
		}
	case "colref":
		return []string{
			`SELECT relname AS x FROM pg_class`,
			`SELECT c.relname AS x FROM pg_class c`,
			`SELECT pg_class.relname AS x FROM pg_class c`,
			`SELECT nosuch AS x FROM pg_class`,
			`SELECT oid AS x FROM pg_class`,
			`SELECT ctid AS x FROM pg_class`,
			`SELECT a AS x FROM pg_class AS c(a)`,
			`SELECT oid AS x FROM pg_class, pg_type`,
			`SELECT attrelid AS x FROM pg_class, pg_attribute`,
			`SELECT b.relname AS x FROM pg_class a, pg_class b`,
			`SELECT relpages + 1 AS x FROM pg_class`,
			`SELECT pg_catalog.pg_class.relname AS x FROM pg_class`,
			`SELECT a.b.c.d AS x FROM pg_class`,
			`SELECT relname AS x`,
			`SELECT pg_class.relname AS x`,
		}
	case "special":
		return []string{
			`SELECT CASE 1 WHEN 1 THEN 'a' ELSE 'b' END AS x`,
			`SELECT CASE WHEN true THEN 1 END AS x`,
			`SELECT CASE WHEN 1 THEN 1 END AS x`,
			`SELECT CASE WHEN true THEN 1 ELSE 'a' END AS x`,
			`SELECT COALESCE(1, 2) AS x`,
			`SELECT NULLIF(1, 2) AS x`,
			`SELECT GREATEST(1, 2) AS x`,
			`SELECT 1 BETWEEN 0 AND 2 AS x`,
			`SELECT 1 NOT BETWEEN 0 AND 2 AS x`,
			`SELECT 1 BETWEEN SYMMETRIC 2 AND 0 AS x`,
			`SELECT 1 IS DISTINCT FROM 2 AS x`,
			`SELECT 1 IS NOT DISTINCT FROM NULL AS x`,
			`SELECT 1 IN (1, 2) AS x`,
			`SELECT 1 NOT IN (1, 2) AS x`,
			`SELECT NOT true AS x`,
			`SELECT true AND false AS x`,
			`SELECT 1 IS NULL AS x`,
			`SELECT true IS NOT UNKNOWN AS x`,
			`SELECT CURRENT_USER AS x`,
			`SELECT CURRENT_DATE AS x`,
			`SELECT COALESCE(relname, 'x') AS x FROM pg_class`,
			`SELECT relname IN ('a', 'b') AS x FROM pg_class`,
			`SELECT CASE relkind WHEN 'r' THEN 1 ELSE 0 END AS x FROM pg_class`,
			`SELECT relpages IS DISTINCT FROM 1 AS x FROM pg_class`,
		}
	case "collate":
		return []string{
			`SELECT 'a' COLLATE "C" AS x`,
			`SELECT 'a' COLLATE "C" = 'b' AS x`,
			`SELECT 'a' COLLATE "C" < 'b' COLLATE "POSIX" AS x`,
			`SELECT 'a' COLLATE "C" || 'b' AS x`,
			`SELECT ('a' COLLATE "C") COLLATE "POSIX" AS x`,
			`SELECT CASE WHEN true THEN 'a' COLLATE "C" ELSE 'b' COLLATE "POSIX" END AS x`,
			`SELECT COALESCE('a' COLLATE "C", 'b') AS x`,
			`SELECT 'a'::text COLLATE "C" AS x`,
			`SELECT length('a' COLLATE "C") AS x`,
			`SELECT 'a' COLLATE "C" = 'b' COLLATE "C" COLLATE "POSIX" AS x`,
			`SELECT relname COLLATE "C" AS x FROM pg_class`,
			`SELECT relname < 'a' AS x FROM pg_class`,
			`SELECT relname || 'a' AS x FROM pg_class`,
			`SELECT relname COLLATE "POSIX" = relname AS x FROM pg_class`,
			`SELECT relname < 'a' COLLATE "POSIX" AS x FROM pg_class`,
			`SELECT lower(relname) AS x FROM pg_class`,
		}
	case "fold":
		return []string{
			`SELECT 1 + 2 * 3`,
			`SELECT 1 / 0`,
			`SELECT CASE WHEN 1=1 THEN 1 ELSE 1/0 END`,
			`SELECT CASE WHEN relpages > 0 THEN 1/0 END FROM pg_class`,
			`SELECT 1/0 = 1 OR true`,
			`SELECT '12'::text::int4`,
			`SELECT relpages > 0 AND true FROM pg_class`,
			`SELECT NOT (relpages = 1) FROM pg_class`,
			`SELECT relpages + NULL::int4 FROM pg_class`,
			`SELECT COALESCE(NULL, relpages, 2) FROM pg_class`,
			`SELECT CASE WHEN relpages > 0 THEN 1 WHEN true THEN 2 ELSE 3 END FROM pg_class`,
			`SELECT NULLIF(relpages, NULL) FROM pg_class`,
			`SELECT relname COLLATE "POSIX" FROM pg_class`,
		}
	case "from":
		return []string{
			`SELECT * FROM pg_am a, pg_namespace n`,
			`SELECT * FROM pg_am AS a(x, y)`,
			`SELECT * FROM (SELECT 1 AS a)`,
			`SELECT * FROM (SELECT 1 AS a, 2 AS b) s(x)`,
			`SELECT s.a FROM (SELECT amname AS a FROM pg_am) s`,
			`SELECT * FROM pg_am a LEFT JOIN pg_namespace n ON a.oid = n.oid`,
			`SELECT * FROM pg_am a FULL JOIN pg_namespace n ON a.oid = n.oid`,
			`SELECT * FROM pg_am a JOIN pg_namespace n USING (oid)`,
			`SELECT * FROM pg_am a FULL JOIN pg_namespace n USING (oid)`,
			`SELECT oid, amname, nspname FROM pg_am NATURAL JOIN pg_namespace`,
			`SELECT * FROM pg_am a JOIN pg_namespace n USING (oid) AS u`,
			`SELECT * FROM (pg_am a JOIN pg_namespace n ON true) AS j(c1, c2)`,
			`SELECT * FROM (SELECT 1::int4 AS k) a FULL JOIN (SELECT 2::int2 AS k) b USING (k)`,
			`SELECT a.oid, n.nspname, l.lanname FROM pg_am a LEFT JOIN pg_namespace n ON a.oid = n.oid FULL JOIN pg_language l ON n.oid = l.oid`,
			`SELECT * FROM pg_am a RIGHT JOIN (pg_namespace n LEFT JOIN pg_language l ON n.oid = l.oid) ON a.oid = n.oid`,
			`SELECT * FROM pg_am a, LATERAL (SELECT a.oid AS x) s`,
			`SELECT * FROM pg_am a LEFT JOIN LATERAL (SELECT a.oid AS x) s ON true`,
			`SELECT * FROM pg_am a, LATERAL (SELECT * FROM pg_namespace n, LATERAL (SELECT a.oid AS q) z) s`,
			`SELECT 1 FROM pg_class_oid_index`,
		}
	case "target":
		return []string{
			`SELECT 1, 2 AS b, 'x'`,
			`SELECT 'a' AS u, NULL AS v, 1 AS w`,
			`SELECT * FROM (SELECT 'a' AS u, NULL AS v) s`,
			`SELECT amname::text FROM pg_am`,
			`SELECT CASE WHEN true THEN 1 END`,
			`SELECT length('a'), pg_catalog.length('a'), upper('a')`,
			`SELECT current_date`,
			`SELECT amname COLLATE "C" FROM pg_am`,
			`SELECT amname, amname FROM pg_am`,
			`SELECT ctid, tableoid FROM pg_am`,
			`SELECT a.* FROM pg_am a`,
			`SELECT a.*, a.* FROM pg_am a`,
			`SELECT *, 1 AS one FROM pg_am`,
			`SELECT amname FROM (SELECT 1 AS z) s, pg_am a`,
			`SELECT GREATEST(1, 2), LEAST(1, 2)`,
		}
	case "clause":
		return []string{
			`SELECT 1 WHERE true`,
			`SELECT 1 WHERE 'true'`,
			`SELECT 1 FROM pg_am WHERE amname = 'x' AND oid > 1 OR amtype = 'i'`,
			`SELECT 1 FROM pg_am a JOIN pg_namespace n ON a.oid = n.oid WHERE a.oid > 1`,
			`SELECT * FROM (SELECT oid FROM pg_am WHERE amname = 'heap') s WHERE oid > 1`,
			`SELECT 1 FROM pg_am WHERE amname COLLATE "C" = 'x'`,
			`SELECT 1 FROM pg_am a LEFT JOIN pg_namespace n ON true WHERE n.oid IS NULL`,
			`SELECT oid FROM pg_am a FULL JOIN pg_namespace n USING (oid) WHERE oid = 1`,
			`SELECT 1 LIMIT NULL`,
			`SELECT 1 LIMIT 1 OFFSET 2`,
			`SELECT 1 LIMIT '1'`,
			`SELECT 1 LIMIT 1::int2`,
			`SELECT 1 LIMIT 1 + 1`,
			`SELECT 1 FETCH FIRST ROW ONLY`,
			`SELECT * FROM (SELECT amname FROM pg_am LIMIT 2 OFFSET 1) s WHERE amname = 'x'`,
			`SELECT * FROM pg_am a, LATERAL (SELECT 1 AS x LIMIT a.oid) s`,
			`SELECT 1 FROM pg_am WHERE amnam = 'x'`,
			`SELECT 1 LIMIT true`,
		}
	case "sort":
		return []string{
			`SELECT amname FROM pg_am ORDER BY amname`,
			`SELECT amname FROM pg_am ORDER BY 1`,
			`SELECT amname FROM pg_am ORDER BY amname DESC NULLS LAST`,
			`SELECT amname FROM pg_am ORDER BY amname USING >`,
			`SELECT amname FROM pg_am ORDER BY amname USING !!!`,
			`SELECT amname FROM pg_am ORDER BY oid`,
			`SELECT amname AS oid FROM pg_am ORDER BY oid`,
			`SELECT amname AS n, oid AS n FROM pg_am ORDER BY n`,
			`SELECT amname FROM pg_am ORDER BY amname COLLATE "C"`,
			`SELECT amname FROM pg_am ORDER BY 2`,
			`SELECT 'a' ORDER BY 1`,
			`SELECT prosqlbody FROM pg_proc ORDER BY prosqlbody`,
			`SELECT DISTINCT amname FROM pg_am ORDER BY amname`,
			`SELECT DISTINCT amname FROM pg_am ORDER BY oid`,
			`SELECT DISTINCT * FROM pg_am`,
			`SELECT DISTINCT ON (amname) amname, oid FROM pg_am ORDER BY amname, oid`,
			`SELECT DISTINCT ON (oid, amname) amname FROM pg_am ORDER BY oid`,
			`SELECT DISTINCT ON (oid, amname) amname FROM pg_am ORDER BY amname, oid`,
		}
	case "group":
		return []string{
			`SELECT amtype, amname FROM pg_am GROUP BY amtype, amname`,
			`SELECT amname FROM pg_am GROUP BY 1`,
			`SELECT amname FROM pg_am GROUP BY 2`,
			`SELECT amname AS n, oid AS n FROM pg_am GROUP BY n`,
			`SELECT amname || 'x' FROM pg_am GROUP BY amname || 'x'`,
			`SELECT relpages + 1 FROM pg_class GROUP BY relpages`,
			`SELECT relpages FROM pg_class GROUP BY relpages + 1`,
			`SELECT amtype FROM pg_am GROUP BY (amname, amtype)`,
			`SELECT amtype, amname FROM pg_am GROUP BY amtype, amname ORDER BY amname DESC, amtype`,
			`SELECT amname FROM pg_am GROUP BY amname HAVING amname > 'a'`,
			`SELECT amname FROM pg_am GROUP BY amname ORDER BY oid`,
			`SELECT 1 FROM pg_am HAVING true`,
			`SELECT * FROM pg_am GROUP BY amname`,
			`SELECT * FROM (SELECT amtype, amname FROM pg_am GROUP BY amtype) s`,
			`SELECT oid FROM pg_am a FULL JOIN pg_namespace n USING (oid) GROUP BY oid`,
			`SELECT a.oid FROM pg_am a FULL JOIN pg_namespace n USING (oid) GROUP BY oid`,
			`SELECT n.nspname FROM pg_am a LEFT JOIN pg_namespace n ON a.oid = n.oid GROUP BY n.nspname`,
			`SELECT w FROM pg_am a(x, y, z, w) GROUP BY w`,
		}
	case "agg":
		return []string{
			`SELECT count(*) FROM pg_am`,
			`SELECT count(DISTINCT amname) FROM pg_am`,
			`SELECT amtype, count(*) AS c FROM pg_am GROUP BY amtype HAVING count(*) > 1`,
			`SELECT count(*) FILTER (WHERE oid > 1) FROM pg_am`,
			`SELECT string_agg(DISTINCT amname, ',' ORDER BY amname) FROM pg_am`,
			`SELECT string_agg(amname, ',' ORDER BY oid DESC) FROM pg_am`,
			`SELECT string_agg(DISTINCT amname, ',' ORDER BY oid) FROM pg_am`,
			`SELECT amname, count(*) FROM pg_am`,
			`SELECT count(count(*)) FROM pg_am`,
			`SELECT max(oid) FROM pg_am WHERE count(*) > 1`,
			`SELECT * FROM pg_am a, LATERAL (SELECT count(a.oid) AS c) s`,
			`SELECT max(amname COLLATE "C") FROM pg_am`,
			`SELECT string_agg(amname COLLATE "C", amname COLLATE "POSIX") FROM pg_am`,
			`SELECT max(n.nspname) FROM pg_am a LEFT JOIN pg_namespace n ON a.oid = n.oid`,
			`SELECT count() FROM pg_am`,
			`SELECT string_agg(amname ORDER BY amname, ',') FROM pg_am`,
			`SELECT mode() FROM pg_am`,
			`SELECT array_agg(DISTINCT prosqlbody) FROM pg_proc`,
			`SELECT max(relpages) + relpages FROM pg_class`,
		}
	case "sublink":
		return []string{
			`SELECT (SELECT 1)`,
			`SELECT (SELECT amname FROM pg_am LIMIT 1) || 'x'`,
			`SELECT (SELECT amname COLLATE "C" FROM pg_am LIMIT 1)`,
			`SELECT (SELECT (SELECT (SELECT a.oid))) FROM pg_am a`,
			`SELECT (SELECT a.amname FROM pg_namespace n) FROM pg_am a`,
			`SELECT EXISTS (SELECT oid, amname FROM pg_am)`,
			`SELECT oid NOT IN (SELECT oid FROM pg_namespace) FROM pg_am`,
			`SELECT oid < ALL (SELECT oid FROM pg_namespace) FROM pg_am`,
			`SELECT amname COLLATE "C" = ANY (SELECT amname COLLATE "POSIX" FROM pg_am) FROM pg_am`,
			`SELECT amname FROM pg_am WHERE oid = (SELECT max(oid) FROM pg_namespace)`,
			`SELECT amname FROM pg_am LIMIT (SELECT 1)`,
			`SELECT amname FROM pg_am a LIMIT (SELECT a.oid)`,
			`SELECT 1 FROM pg_am a JOIN pg_namespace n ON EXISTS (SELECT 1 WHERE a.oid = n.oid)`,
			`SELECT * FROM pg_am a, LATERAL (SELECT (SELECT a.oid) AS c) s`,
			`SELECT (SELECT 1, 2)`,
			`SELECT oid IN (SELECT oid, amname FROM pg_am) FROM pg_am`,
			`SELECT amname IN (SELECT oid FROM pg_am) FROM pg_am`,
		}
	case "values":
		return []string{
			`VALUES (1)`,
			`VALUES (1, 'a'), (2, 'b')`,
			`VALUES (1), (2147483648)`,
			`VALUES (1::int2), (2::int8)`,
			`VALUES (1), (NULL)`,
			`VALUES ((SELECT 1))`,
			`VALUES (1), (2) ORDER BY column1 DESC`,
			`VALUES (1) ORDER BY column1 + 1`,
			`VALUES (1), (2) LIMIT 1 OFFSET 1`,
			`VALUES ('a' COLLATE "C"), ('b')`,
			`VALUES ('a' COLLATE "C"), ('b' COLLATE "POSIX")`,
			`VALUES (1, 2), (3)`,
			`VALUES (1) FOR UPDATE`,
			`VALUES (count(*))`,
			`SELECT * FROM (VALUES (1, 'a')) v(a)`,
			`SELECT * FROM pg_am a, LATERAL (VALUES (a.oid), (a.oid)) v(x)`,
			`SELECT * FROM (VALUES (1)) v JOIN (VALUES (1)) w USING (column1)`,
			`SELECT 1 IN (VALUES (1), (2))`,
		}
	case "setop":
		return []string{
			`SELECT 1 UNION SELECT 2`,
			`SELECT 1 UNION ALL SELECT 2`,
			`SELECT 1 INTERSECT ALL SELECT 2`,
			`SELECT 1 EXCEPT SELECT 2`,
			`SELECT 1 UNION SELECT 2 INTERSECT SELECT 3`,
			`SELECT 1 UNION (SELECT 2 UNION ALL SELECT 3)`,
			`SELECT 1 UNION SELECT 2147483648`,
			`SELECT 1 UNION SELECT NULL`,
			`SELECT 1 AS a, 'x' AS b UNION SELECT 2, 'y' ORDER BY b DESC, a`,
			`SELECT 1 UNION SELECT 2 ORDER BY 1 LIMIT 1`,
			`(SELECT 1 ORDER BY 1) UNION SELECT 2`,
			`SELECT 1 AS a UNION SELECT 2 ORDER BY a + 1`,
			`SELECT amname FROM pg_am UNION SELECT 'x'`,
			`SELECT amname COLLATE "C" FROM pg_am UNION SELECT amname COLLATE "POSIX" FROM pg_am`,
			`SELECT 'a'::varchar(3) UNION SELECT 'b'::varchar(3)`,
			`SELECT oid FROM pg_am UNION SELECT amname FROM pg_am`,
			`SELECT 1, 2 UNION SELECT 3`,
			`SELECT * FROM (SELECT 1 AS a UNION SELECT 2) s WHERE a > 1`,
			`SELECT (SELECT 1 UNION SELECT 2)`,
			`VALUES (1), (2) UNION ALL VALUES (3) ORDER BY 1`,
		}
	case "insert":
		return []string{
			`INSERT INTO pg_description VALUES (1, 2, 3, 'x')`,
			`INSERT INTO pg_description (description, objoid) VALUES ('x', 1)`,
			`INSERT INTO pg_description DEFAULT VALUES`,
			`INSERT INTO pg_description VALUES (1, 2, 3, DEFAULT)`,
			`INSERT INTO pg_description VALUES (1, 2, 3, 'x'), (4, 5, 6, 'y')`,
			`INSERT INTO pg_description (objoid, description) VALUES (DEFAULT, 'x'), (1, DEFAULT)`,
			`INSERT INTO pg_class (relname, reltuples) VALUES ('x', 1)`,
			`INSERT INTO pg_description (objoid, description) SELECT oid, 'x' FROM pg_am`,
			`INSERT INTO pg_description (description, objoid) SELECT 'x', oid FROM pg_am ORDER BY oid LIMIT 2`,
			`INSERT INTO pg_description (objoid) VALUES (1) LIMIT 1`,
			`INSERT INTO pg_description AS d (objoid) VALUES (1)`,
			`INSERT INTO pg_description OVERRIDING SYSTEM VALUE VALUES (1, 2, 3, 'x')`,
			`INSERT INTO pg_description SELECT pg_description.objoid, 1, 0, 'x' FROM pg_am`,
			`INSERT INTO pg_description (objoid) VALUES (count(*))`,
			`INSERT INTO pg_description (objoid) VALUES (1), (DEFAULT + 1)`,
			`INSERT INTO pg_class (relname, relhasindex) VALUES ('x', 1)`,
		}
	case "update":
		return []string{
			`UPDATE pg_description SET description = 'x'`,
			`UPDATE pg_description SET description = 'x', objsubid = 1`,
			`UPDATE pg_description SET objsubid = DEFAULT, description = DEFAULT`,
			`UPDATE pg_description SET objoid = classoid`,
			`UPDATE pg_class SET relhasindex = 'true'`,
			`UPDATE pg_description SET (objsubid, description) = (1, DEFAULT)`,
			`UPDATE pg_description SET (objoid, classoid) = (classoid, objoid)`,
			`UPDATE pg_description SET description = 'a', description = 'b'`,
			`UPDATE pg_description SET pg_description.description = 'x'`,
			`UPDATE pg_description SET ctid = '(0,1)'`,
			`UPDATE pg_description SET description = (SELECT amname FROM pg_am a WHERE a.oid = pg_description.objoid)`,
			`UPDATE pg_description d SET description = a.amname FROM pg_am a WHERE d.objoid = a.oid`,
			`UPDATE pg_description d SET description = a.amname FROM pg_am a CROSS JOIN LATERAL (SELECT a.oid) s WHERE d.objoid = s.oid`,
			`UPDATE pg_am SET amname = 'x' FROM LATERAL (SELECT pg_am.oid) s`,
			`UPDATE pg_description AS d SET description = 'x' WHERE d.objoid = 1`,
			`UPDATE pg_description SET objsubid = count(*)`,
		}
	case "delete":
		return []string{
			`DELETE FROM pg_description`,
			`DELETE FROM pg_description WHERE objoid = 1`,
			`DELETE FROM ONLY pg_description WHERE objsubid > 0`,
			`DELETE FROM pg_description d USING pg_am a WHERE d.objoid = a.oid`,
			`DELETE FROM pg_description d USING pg_am a, pg_class c WHERE d.objoid = a.oid AND c.relam = a.oid`,
			`DELETE FROM pg_description WHERE objoid IN (SELECT oid FROM pg_am)`,
			`DELETE FROM pg_am USING LATERAL (SELECT pg_am.oid) s`,
			`DELETE FROM pg_description WHERE count(*) > 0`,
			`delete from nonesuch`,
		}
	case "returning":
		return []string{
			`INSERT INTO pg_description VALUES (1, 2, 3, 'x') RETURNING *`,
			`INSERT INTO pg_description (objoid, description) SELECT oid, amname FROM pg_am RETURNING *`,
			`INSERT INTO pg_description (objoid, description) SELECT oid, amname FROM pg_am RETURNING pg_am.oid`,
			`UPDATE pg_description SET objsubid = 1 RETURNING old.objsubid, new.objsubid`,
			`UPDATE pg_description SET objsubid = 1 RETURNING old.*, new.*`,
			`UPDATE pg_description SET objsubid = 1 RETURNING WITH (OLD AS o, NEW AS n) o.objsubid, n.objsubid`,
			`UPDATE pg_description SET objsubid = 1 RETURNING WITH (OLD AS o, OLD AS p) o.objsubid`,
			`UPDATE pg_description SET objsubid = 1 RETURNING WITH (OLD AS o, NEW AS o) o.objsubid`,
			`UPDATE pg_description d SET description = a.amname FROM pg_am a WHERE d.objoid = a.oid RETURNING d.*, a.*`,
			`UPDATE pg_description SET description = old.amname FROM pg_am AS old RETURNING old.oid`,
			`DELETE FROM pg_description AS old RETURNING old.*, new.objoid`,
			`DELETE FROM pg_description RETURNING description || 'x'`,
			`DELETE FROM pg_description RETURNING 'x'`,
			`DELETE FROM pg_description RETURNING count(*)`,
			`DELETE FROM pg_description RETURNING objoid, objoid`,
			`UPDATE pg_description SET objsubid = 1 RETURNING old.ctid, new.ctid`,
			`DELETE FROM pg_description RETURNING pg_catalog.pg_description.objoid, pg_description.objoid`,
			`UPDATE pg_description SET objsubid = 1 RETURNING (SELECT new.objsubid + count(*) FROM pg_am)`,
			`UPDATE pg_description SET nosuch = 1 RETURNING nosuch2`,
		}
	case "locking":
		return []string{
			`SELECT * FROM pg_am FOR UPDATE`,
			`SELECT * FROM pg_am FOR KEY SHARE`,
			`SELECT * FROM pg_am FOR UPDATE SKIP LOCKED`,
			`SELECT * FROM pg_am a FOR UPDATE OF a`,
			`SELECT * FROM pg_am a FOR UPDATE OF pg_am`,
			`SELECT * FROM pg_am FOR UPDATE OF pg_catalog.pg_am`,
			`SELECT * FROM pg_am a, pg_namespace n FOR UPDATE OF a FOR SHARE OF n`,
			`SELECT * FROM pg_am a, pg_namespace n FOR UPDATE OF a FOR SHARE OF a`,
			`SELECT * FROM pg_am FOR UPDATE NOWAIT FOR SHARE SKIP LOCKED`,
			`SELECT * FROM pg_am a JOIN pg_namespace n USING (oid) FOR UPDATE OF a`,
			`SELECT * FROM (pg_am a JOIN pg_namespace n ON true) j FOR UPDATE OF j`,
			`SELECT * FROM (SELECT * FROM pg_am) s FOR UPDATE`,
			`SELECT * FROM (SELECT * FROM pg_am FOR SHARE) s FOR UPDATE`,
			`SELECT * FROM (SELECT * FROM pg_am FOR UPDATE) s`,
			`SELECT * FROM (SELECT DISTINCT amname FROM pg_am) s FOR UPDATE`,
			`SELECT * FROM (VALUES (1)) v FOR UPDATE OF v`,
			`SELECT amname FROM pg_am GROUP BY amname FOR UPDATE`,
			`SELECT count(*) FROM pg_am FOR UPDATE`,
			`SELECT 1 FROM pg_am HAVING true FOR UPDATE`,
			`SELECT 1 FROM pg_am GROUP BY ROLLUP (oid) FOR UPDATE`,
			`SELECT 1 FOR UPDATE`,
			`SELECT (SELECT oid FROM pg_am FOR UPDATE LIMIT 1)`,
		}
	}
	panic("no dump cases for " + area)
}

// renderDump is one block of a snapshot: "-- sql", then the full dump of the analyzed (and, for
// fold, folded) expression, or the error. For a query area it is the full dump of the Query.
func renderDump(t *testing.T, a *Analyzer, sql string, fold, query bool) string {
	t.Helper()
	var e Expr
	var q *Query
	var err error
	if query {
		q, err = qrefStatement(a, sql)
	} else {
		e, _, err = refExpr(a, sql)
	}
	if err == nil && fold {
		fa := *a
		fa.Call = fakeCall
		e, err = fa.Fold(t.Context(), e)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "-- %s\n", sql)
	if err != nil {
		pe, ok := err.(*pgerr.Error)
		if !ok {
			t.Fatalf("%s: %v", sql, err)
		}
		fmt.Fprintf(&b, "ERROR %s pos=%d: %s\n", pe.Code, pe.Position, pe.Message)
		if pe.Detail != "" {
			fmt.Fprintf(&b, "DETAIL: %s\n", pe.Detail)
		}
		if pe.Hint != "" {
			fmt.Fprintf(&b, "HINT: %s\n", pe.Hint)
		}
		return b.String()
	}
	if query {
		err = DumpQuery(&b, q, true)
	} else {
		err = Dump(&b, e, true)
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// TestDump compares the full dump of each case with testdata/dump/<area>.txt, which holds the
// blocks of renderDump separated by blank lines. -update rewrites a file, but only when every case
// of the area is a recorded row that the analyzer matches; the fold file is written by hand.
func TestDump(t *testing.T) {
	for _, area := range []string{"coerce", "oper", "func", "colref", "special", "collate", "fold", "from", "target", "clause", "sort", "group", "agg", "sublink", "values", "setop", "locking", "insert", "update", "delete", "returning"} {
		t.Run(area, func(t *testing.T) {
			query := slices.Contains([]string{"from", "target", "clause", "sort", "group", "agg", "sublink", "values", "setop", "locking", "insert", "update", "delete", "returning"}, area)
			a := testAnalyzer(t)
			cases := dumpCases(area)
			blocks := make([]string, len(cases))
			for i, sql := range cases {
				blocks[i] = renderDump(t, a, sql, area == "fold", query)
			}
			path := filepath.Join("testdata", "dump", area+".txt")
			if *update {
				if area == "fold" {
					t.Fatal("testdata/dump/fold.txt is written by hand: its cases have no recorded shape")
				}
				checkRecorded(t, a, area, cases, query)
				if t.Failed() {
					return
				}
				if err := os.WriteFile(path, []byte(strings.Join(blocks, "\n")), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			want := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n\n")
			for i := 0; i < max(len(want), len(blocks)); i++ {
				var got, w string
				if i < len(blocks) {
					got = strings.TrimSuffix(blocks[i], "\n")
				}
				if i < len(want) {
					w = want[i]
				}
				if got != w {
					t.Errorf("case %d differs\n got:\n%s\n want:\n%s", i, got, w)
				}
			}
		})
	}
}

// checkRecorded fails for every case that is not a row of testdata/ref/<area>.tsv or that the
// analyzer does not match; for a query area the whole Query shape is compared.
func checkRecorded(t *testing.T, a *Analyzer, area string, cases []string, query bool) {
	t.Helper()
	var qrows []qrefRow
	var rows []refRow
	if query {
		qrows = readQRef(t, area)
	} else {
		rows = readRef(t, area)
	}
	for _, sql := range cases {
		if query {
			i := slices.IndexFunc(qrows, func(r qrefRow) bool { return r.sql == sql })
			if i < 0 {
				t.Errorf("%s: not a recorded row of %s", sql, area)
				continue
			}
			q, err := qrefStatement(a, sql)
			for _, m := range qrefCompare(qrows[i], q, err) {
				t.Errorf("%s: %s", sql, m)
			}
			continue
		}
		i := slices.IndexFunc(rows, func(r refRow) bool { return r.sql == sql })
		if i < 0 {
			t.Errorf("%s: not a recorded row of %s", sql, area)
			continue
		}
		e, name, err := refExpr(a, sql)
		for _, m := range refCompare(rows[i], e, name, err) {
			t.Errorf("%s: %s", sql, m)
		}
	}
}
