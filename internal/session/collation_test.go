package session

import "testing"

// TestIndeterminateCollationComparison: comparing two columns whose implicit collations conflict is 42P22 when a row
// is compared, as texteq, text_lt and bpchareq do with check_collation_set; no row, or a NULL operand, gives no error.
func TestIndeterminateCollationComparison(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, `CREATE TABLE col_ic (a text COLLATE "C", b text COLLATE "POSIX", c char(3) COLLATE "C", d char(3) COLLATE "POSIX", n text COLLATE "C")`,
		`INSERT INTO col_ic VALUES ('a', 'b', 'a', 'b', NULL)`, `CREATE TABLE col_ie (a text COLLATE "C", b text COLLATE "POSIX")`)
	for _, sql := range []string{
		`SELECT a < b FROM col_ic`,
		`SELECT a = b FROM col_ic`,
		`SELECT a <> b FROM col_ic`,
		`SELECT a >= b FROM col_ic`,
		`SELECT c < d FROM col_ic`,
		`SELECT c = d FROM col_ic`,
		`SELECT a FROM col_ic WHERE a < b`,
	} {
		_, err := run(s, sql)
		pe := errOf(t, err)
		if pe.Code != "42P22" || pe.Message != "could not determine which collation to use for string comparison" || pe.Hint != "Use the COLLATE clause to set the collation explicitly." {
			t.Errorf("%s: error %s %q hint %q", sql, pe.Code, pe.Message, pe.Hint)
		}
	}
	// An explicit collation settles the conflict, and a NULL or a missing row never reaches the function.
	wantOne(t, s, `SELECT a < b COLLATE "C" FROM col_ic`, "t")
	wantOne(t, s, `SELECT count(*) FROM col_ie WHERE a < b`, "0")
	if got := cellOrNull(t, s, `SELECT b < n FROM col_ic`); got != "NULL" {
		t.Errorf("a NULL operand: got %s", got)
	}
}

// TestIndeterminateCollationSubselect: the test expression of ANY, IN and NOT IN over a sub-select is a comparison that is
// 42P22 too. An equality over a sub-select that does not use the outer query is a hashed SubPlan, whose error is the hash
// function's ("string hashing"), raised for a row of the sub-select and not for an empty one; the other tests, and a
// sub-select that uses the outer query, compare.
func TestIndeterminateCollationSubselect(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, `CREATE TABLE col_is (a text COLLATE "C", b text COLLATE "POSIX", c char(3) COLLATE "C", d char(3) COLLATE "POSIX")`,
		`INSERT INTO col_is VALUES ('a', 'b', 'a', 'b')`, `CREATE TABLE col_ix (a text COLLATE "C", b text COLLATE "POSIX")`)
	for sql, what := range map[string]string{
		`SELECT a = ANY (SELECT b FROM col_is) FROM col_is`:                                "hashing",
		`SELECT a IN (SELECT b FROM col_is) FROM col_is`:                                   "hashing",
		`SELECT a NOT IN (SELECT b FROM col_is) FROM col_is`:                               "hashing",
		`SELECT c = ANY (SELECT d FROM col_is) FROM col_is`:                                "hashing",
		`SELECT a FROM col_is WHERE a IN (SELECT b FROM col_is)`:                           "hashing",
		`SELECT a = ANY (SELECT b FROM col_is UNION ALL SELECT b FROM col_is) FROM col_is`: "hashing",
		`SELECT a < ANY (SELECT b FROM col_is) FROM col_is`:                                "comparison",
		`SELECT a <> ALL (SELECT b FROM col_is) FROM col_is`:                               "comparison",
		`SELECT c < ALL (SELECT d FROM col_is) FROM col_is`:                                "comparison",
		`SELECT a = ANY (SELECT b FROM col_is i WHERE i.a = col_is.a) FROM col_is`:         "comparison",
	} {
		_, err := run(s, sql)
		pe := errOf(t, err)
		if pe.Code != "42P22" || pe.Message != "could not determine which collation to use for string "+what || pe.Hint != "Use the COLLATE clause to set the collation explicitly." {
			t.Errorf("%s: error %s %q hint %q", sql, pe.Code, pe.Message, pe.Hint)
		}
	}
	// An explicit collation settles the conflict; an empty sub-select, and no outer row, hash and compare nothing.
	wantOne(t, s, `SELECT a = ANY (SELECT b COLLATE "C" FROM col_is) FROM col_is`, "f")
	wantOne(t, s, `SELECT a = ANY (SELECT b FROM col_ix) FROM col_is`, "f")
	wantOne(t, s, `SELECT count(*) FROM col_ix WHERE a IN (SELECT b FROM col_is)`, "0")
	wantOne(t, s, `SELECT count(*) FROM col_is WHERE a < ANY (SELECT b FROM col_ix)`, "0")
}

// TestIndeterminateCollationArray: op ANY/ALL (array) over text or bpchar with conflicting implicit collations is 42P22
// "string comparison" when the operator runs for a row, whatever the array is, as ExecEvalScalarArrayOp calls the
// comparison function with the collation 0; a NULL left operand, a NULL element and an empty array never call it.
func TestIndeterminateCollationArray(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, `CREATE TABLE col_ia (a text COLLATE "C", b text COLLATE "POSIX", c char(3) COLLATE "C", d char(3) COLLATE "POSIX", n text COLLATE "C")`,
		`INSERT INTO col_ia VALUES ('a', 'b', 'a', 'b', NULL)`, `CREATE TABLE col_ib (a text COLLATE "C", b text COLLATE "POSIX")`)
	for _, sql := range []string{
		`SELECT a = ANY (ARRAY[b]) FROM col_ia`,
		`SELECT a < ANY (ARRAY[b]) FROM col_ia`,
		`SELECT a <> ALL (ARRAY[b]) FROM col_ia`,
		`SELECT a IN (b) FROM col_ia`,
		`SELECT a NOT IN (b, 'x') FROM col_ia`,
		`SELECT a = ANY (ARRAY[b, b]) FROM col_ia`,
		`SELECT c = ANY (ARRAY[d]) FROM col_ia`,
		`SELECT c < ALL (ARRAY[d]) FROM col_ia`,
		`SELECT a = ANY (ARRAY[n, b]) FROM col_ia`,
		`SELECT a = ANY (ARRAY[NULL, b]) FROM col_ia`,
		`SELECT a = ANY (ARRAY[b]::text[]) FROM col_ia`,
		`SELECT a = ANY (ARRAY[b] || ARRAY['x']) FROM col_ia`,
		`SELECT a = ANY (string_to_array(b, ',')) FROM col_ia`,
		`SELECT a = ANY (ARRAY['x', 'y', 'z', 'a', 'b', 'c', 'd', 'e', 'f', 'g', b]) FROM col_ia`,
		`SELECT a FROM col_ia WHERE a = ANY (ARRAY[b])`,
	} {
		_, err := run(s, sql)
		pe := errOf(t, err)
		if pe.Code != "42P22" || pe.Message != "could not determine which collation to use for string comparison" || pe.Hint != "Use the COLLATE clause to set the collation explicitly." {
			t.Errorf("%s: error %s %q hint %q", sql, pe.Code, pe.Message, pe.Hint)
		}
	}
	if got := cellOrNull(t, s, `SELECT b = ANY (ARRAY[n]) FROM col_ia`); got != "NULL" {
		t.Errorf("a NULL element: got %s", got)
	}
	if got := cellOrNull(t, s, `SELECT n = ANY (ARRAY[b]) FROM col_ia`); got != "NULL" {
		t.Errorf("a NULL left operand: got %s", got)
	}
	wantOne(t, s, `SELECT a = ANY (ARRAY[b COLLATE "C"]) FROM col_ia`, "f")
	wantOne(t, s, `SELECT count(*) FROM col_ib WHERE a = ANY (ARRAY[b])`, "0")
}

// TestIndeterminateCollationHashedRow: a hashed SubPlan (an uncorrelated = ANY or IN over a sub-select, of a column or of a
// row) hashes the rows of the sub-select, and its hash function is 42P22 "string hashing" for a column with conflicting
// implicit collations that has a value: BuildSubPlanHash hashes every non-NULL value of a row, whatever its other
// columns are, and the left operand never matters, as it is hashed only when a row of the sub-select has hashed a value
// of that column. A row of NULLs, or an empty sub-select, never hashes it. Each answer is PostgreSQL's.
func TestIndeterminateCollationHashedRow(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: `CREATE TABLE ch_k (a text COLLATE "C", b text COLLATE "POSIX", i int, n text COLLATE "C")`},
		{sql: "INSERT INTO ch_k VALUES ('a', 'b', 1, NULL)"},
		{sql: `CREATE TABLE ch_m (b text COLLATE "POSIX", j int)`},
		{sql: "INSERT INTO ch_m VALUES (NULL, 1), (NULL, 2)"},
		{sql: `CREATE TABLE ch_m2 (b text COLLATE "POSIX", j int)`},
		{sql: "INSERT INTO ch_m2 VALUES ('b', NULL)"},
		{sql: `CREATE TABLE ch_m3 (b text COLLATE "POSIX", j int)`},
		{sql: "INSERT INTO ch_m3 VALUES (NULL, NULL)"},
		{sql: "SELECT (a, i) IN (SELECT b, j FROM ch_m) FROM ch_k", rows: []string{"<null>"}},
		{sql: "SELECT (a, i) IN (SELECT b, j FROM ch_m3) FROM ch_k", rows: []string{"<null>"}},
		{sql: "SELECT (a, i) IN (SELECT b, j FROM ch_m WHERE j = 1) FROM ch_k", rows: []string{"<null>"}},
		{sql: "SELECT (a, i) NOT IN (SELECT b, j FROM ch_m) FROM ch_k", rows: []string{"<null>"}},
		{sql: "SELECT (n, i) IN (SELECT b, j FROM ch_m) FROM ch_k", rows: []string{"<null>"}},
		{sql: "SELECT (a, i) IN (SELECT b, j FROM ch_m WHERE j > 5) FROM ch_k", rows: []string{"f"}},
		{sql: "SELECT a IN (SELECT b FROM ch_m) FROM ch_k", rows: []string{"<null>"}},
		{sql: "SELECT a IN (SELECT b FROM ch_m2 WHERE false) FROM ch_k", rows: []string{"f"}},
		{sql: "SELECT (a, i) IN (SELECT b, j FROM ch_m2) FROM ch_k", code: "42P22", msg: "could not determine which collation to use for string hashing"},
		{sql: "SELECT (n, i) IN (SELECT b, j FROM ch_m2) FROM ch_k", code: "42P22", msg: "could not determine which collation to use for string hashing"},
		{sql: "SELECT (a, i) IN (SELECT b, j + 10 FROM ch_m2) FROM ch_k", code: "42P22", msg: "could not determine which collation to use for string hashing"},
		{sql: "SELECT (i, a) IN (SELECT j + 10, b FROM ch_m2) FROM ch_k", code: "42P22", msg: "could not determine which collation to use for string hashing"},
		{sql: "SELECT (a, 1) = ANY (SELECT b, 1 FROM ch_m2) FROM ch_k", code: "42P22", msg: "could not determine which collation to use for string hashing"},
		// A correlated sub-select, and a test that is no equality, are not hashed: the comparison is the error.
		{sql: "SELECT (a, i) IN (SELECT b, j FROM ch_m2 WHERE j IS NULL OR j = ch_k.i) FROM ch_k", code: "42P22", msg: "could not determine which collation to use for string comparison"},
		{sql: "SELECT (a, i) <> ANY (SELECT b, j FROM ch_m2) FROM ch_k", code: "42P22", msg: "could not determine which collation to use for string comparison"},
	})
}
