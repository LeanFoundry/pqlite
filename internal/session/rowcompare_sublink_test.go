package session

import "testing"

// TestRowCompareSublink: ROW(...) op (SELECT ...) is a ROWCOMPARE sublink, the comparison of the row with the columns of
// the one row of the sub-select: NULL for no row, 21000 for more than one, and the three-valued result of the row comparison.
// Each answer is PostgreSQL's.
func TestRowCompareSublink(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE rc_t (a int, b int, t text)"},
		{sql: "INSERT INTO rc_t VALUES (1, 2, 'x'), (2, 3, 'y'), (1, NULL, 'z'), (NULL, 5, NULL)"},
		{sql: "SELECT ROW(1, 2) = (SELECT 1, 2), ROW(1, 2) <> (SELECT 1, 2)", rows: []string{"t|f"}},
		{sql: "SELECT ROW(1, 2) < (SELECT 1, 3), ROW(1, 2) <= (SELECT 1, 2), ROW(1, 2) > (SELECT 1, 1), ROW(1, 2) >= (SELECT 2, 0)", rows: []string{"t|t|t|f"}},
		{sql: "SELECT ROW(1, NULL) = (SELECT 1, 2), ROW(1, NULL) = (SELECT 2, 2), ROW(1, NULL) < (SELECT 1, 2), ROW(1, NULL) < (SELECT 2, 2), ROW(2, NULL) < (SELECT 1, 2)",
			rows: []string{"<null>|f|<null>|t|f"}},
		{sql: "SELECT ROW(1, 2) <> (SELECT 1, NULL::int), ROW(1, 2) <> (SELECT 2, NULL::int), ROW(1, 2) = (SELECT NULL::int, 2)", rows: []string{"<null>|t|<null>"}},
		{sql: "SELECT ROW(1, 2) = (SELECT a, b FROM rc_t WHERE false)", rows: []string{"<null>"}},
		{sql: "SELECT ROW(1, 2) = (SELECT a, b FROM rc_t)", code: "21000", msg: "more than one row returned by a subquery used as an expression"},
		{sql: "SELECT (a, t) < (SELECT 2, 'x') FROM rc_t ORDER BY a, b", rows: []string{"t", "t", "f", "<null>"}},
		{sql: "SELECT (a, b) = (SELECT x, y FROM (VALUES (1, 2)) v(x, y) WHERE x = rc_t.a) FROM rc_t ORDER BY a, b", rows: []string{"t", "<null>", "<null>", "<null>"}},
		{sql: "SELECT t FROM rc_t WHERE (a, b) >= (SELECT 2, 3)", rows: []string{"y"}},
		{sql: "SELECT ROW(1) = (SELECT 1)", rows: []string{"t"}},
		{sql: "SELECT ROW(1, 2) = (SELECT 1)", code: "42601", msg: "subquery has too few columns", pos: 18},
		{sql: "SELECT ROW(1) = (SELECT 1, 2)", code: "42601", msg: "subquery has too many columns", pos: 15},
		// In RETURNING, a sub-select that reads the table is evaluated before the write.
		{sql: "CREATE TABLE rc_r (a int, b int)"},
		{sql: "INSERT INTO rc_r VALUES (1, 2), (1, 3)"},
		{sql: "INSERT INTO rc_r VALUES (9, 9) RETURNING (a, b) = (SELECT a, b FROM rc_r WHERE a = 1)", code: "21000", msg: "more than one row returned by a subquery used as an expression"},
		{sql: "INSERT INTO rc_r VALUES (9, 9) RETURNING (a, b) = (SELECT a, b FROM rc_r WHERE b = 2), (a, b) = (SELECT a, b FROM rc_r WHERE false)", rows: []string{"f|<null>"}},
		{sql: "SELECT ROW(random()::int, 2) = (SELECT 1, 2)", code: "0A000", msg: "a row comparison with a sub-select and a volatile left operand is not supported in pqlite yet"},
	})
}

// TestRowCompareAnySublink: a row on the left of IN, NOT IN, ANY and ALL over a sub-select compares the row with each row
// of the sub-select, a column at a time (make_row_comparison_op): AND of the equalities for =, OR for <>, and the
// ordering of the first column that differs for the others, with ANY and ALL combining the results as for one column. Each answer is
// PostgreSQL's.
func TestRowCompareAnySublink(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE ra_t (a int, b int)"},
		{sql: "INSERT INTO ra_t VALUES (1, 2), (1, 3), (NULL, 2), (2, NULL)"},
		{sql: "CREATE TABLE ra_s (x int, y int)"},
		{sql: "INSERT INTO ra_s VALUES (1, 2), (2, 3)"},
		{sql: "CREATE TABLE ra_z (x int, y int)"},
		{sql: "SELECT (a, b) IN (SELECT x, y FROM ra_s) FROM ra_t ORDER BY a, b", rows: []string{"t", "f", "<null>", "<null>"}},
		{sql: "SELECT (a, b) NOT IN (SELECT x, y FROM ra_s) FROM ra_t ORDER BY a, b", rows: []string{"f", "t", "<null>", "<null>"}},
		{sql: "SELECT (a, b) = ALL (SELECT x, y FROM ra_s) FROM ra_t ORDER BY a, b", rows: []string{"f", "f", "f", "f"}},
		{sql: "SELECT (a, b) <> ALL (SELECT x, y FROM ra_s) FROM ra_t ORDER BY a, b", rows: []string{"f", "t", "<null>", "<null>"}},
		{sql: "SELECT (a, b) <> ANY (SELECT x, y FROM ra_s) FROM ra_t ORDER BY a, b", rows: []string{"t", "t", "t", "t"}},
		{sql: "SELECT (a, b) < ANY (SELECT x, y FROM ra_s) FROM ra_t ORDER BY a, b", rows: []string{"t", "t", "<null>", "<null>"}},
		{sql: "SELECT (a, b) >= ALL (SELECT x, y FROM ra_s) FROM ra_t ORDER BY a, b", rows: []string{"f", "f", "<null>", "<null>"}},
		{sql: "SELECT (a, b) = ANY (SELECT x, y FROM ra_z) FROM ra_t ORDER BY a, b", rows: []string{"f", "f", "f", "f"}},
		{sql: "SELECT (a, b) <> ALL (SELECT x, y FROM ra_z) FROM ra_t ORDER BY a, b", rows: []string{"t", "t", "t", "t"}},
		{sql: "SELECT (a, b) IN (SELECT x, y FROM ra_s WHERE x = ra_t.a) FROM ra_t ORDER BY a, b", rows: []string{"t", "f", "<null>", "f"}},
		{sql: "SELECT a, b FROM ra_t WHERE (a, b) IN (SELECT x, y FROM ra_s) ORDER BY a, b", rows: []string{"1|2"}},
		{sql: "SELECT a, b FROM ra_t WHERE (a, b) NOT IN (SELECT x, y FROM ra_s) ORDER BY a, b", rows: []string{"1|3"}},
		{sql: "SELECT ROW(a) IN (SELECT x FROM ra_s) FROM ra_t ORDER BY a, b", rows: []string{"t", "t", "t", "<null>"}},
		{sql: "SELECT (a, 'x') IN (SELECT x, 'x' FROM ra_s) FROM ra_t ORDER BY a, b", rows: []string{"t", "t", "t", "<null>"}},
		{sql: "SELECT (a, b) IN (SELECT x, y FROM ra_s UNION ALL SELECT 9, 9) FROM ra_t ORDER BY a, b", rows: []string{"t", "f", "<null>", "<null>"}},
		{sql: "SELECT (a, b) = ANY (SELECT x, y::float8 FROM ra_s) FROM ra_t ORDER BY a, b", rows: []string{"t", "f", "<null>", "<null>"}},
		{sql: "SELECT (a, b) IN (SELECT x, y FROM ra_s) IS NULL FROM ra_t ORDER BY a, b", rows: []string{"f", "f", "t", "t"}},
		{sql: "SELECT count(*) FROM ra_t WHERE (a, b) IN (SELECT x, y FROM ra_s LIMIT 1)", rows: []string{"1"}},
		{sql: "SELECT (a, b) IN (SELECT x FROM ra_s) FROM ra_t", code: "42601", msg: "subquery has too few columns", pos: 15},
		{sql: "SELECT (a, b) IN (SELECT x, y, x FROM ra_s) FROM ra_t", code: "42601", msg: "subquery has too many columns", pos: 15},
		{sql: "SELECT (a, b) = ANY (SELECT x::text, y FROM ra_s) FROM ra_t", code: "42883", msg: "operator does not exist: integer = text", pos: 15},
		{sql: "SELECT (random()::int, b) IN (SELECT x, y FROM ra_s) FROM ra_t", code: "0A000", msg: "ANY/ALL over a sub-select with a volatile left operand is not supported in pqlite yet"},
		// Conflicting implicit collations are 42P22 when a row of the sub-select is compared.
		{sql: `CREATE TABLE ra_c (a text COLLATE "C", b text COLLATE "POSIX")`},
		{sql: "INSERT INTO ra_c VALUES ('a', 'b')"},
		{sql: "SELECT (a, 1) < ANY (SELECT b, 1 FROM ra_c) FROM ra_c", code: "42P22", msg: "could not determine which collation to use for string comparison"},
		{sql: "SELECT (a, a) IN (SELECT a, a FROM ra_c) FROM ra_c", rows: []string{"t"}},
	})
}
