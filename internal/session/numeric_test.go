package session

import (
	"fmt"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestNumericTable: a numeric column of a table is stored as text with its display scale, and
// compares, sorts and groups by value.
func TestNumericTable(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE num_t (id int, n numeric, m numeric(10,2))")
	mustRun(t, s, "INSERT INTO num_t VALUES (1, 2.50, 1), (2, 'NaN', 1.005), (3, 1.0, NULL), (4, 'Infinity', 2), (5, 1.00, 3), (6, '-Infinity', 4), (7, -1.5, 5), (8, NULL, 6), (9, 10, 7)")
	for _, c := range []struct{ sql, want string }{
		{"SELECT n FROM num_t ORDER BY n, id", "[[-Infinity] [-1.5] [1.0] [1.00] [2.50] [10] [Infinity] [NaN] []]"},
		{"SELECT n FROM num_t ORDER BY n DESC NULLS LAST, id", "[[NaN] [Infinity] [10] [2.50] [1.0] [1.00] [-1.5] [-Infinity] []]"},
		{"SELECT id FROM num_t WHERE n = 1 ORDER BY id", "[[3] [5]]"},
		{"SELECT id FROM num_t WHERE n > 2.5 ORDER BY id", "[[2] [4] [9]]"},
		{"SELECT id FROM num_t WHERE n IN (1, 2.5, 'NaN') ORDER BY id", "[[1] [2] [3] [5]]"},
		{"SELECT id FROM num_t WHERE n IS DISTINCT FROM 1.000 ORDER BY id", "[[1] [2] [4] [6] [7] [8] [9]]"},
		{"SELECT id FROM num_t WHERE n BETWEEN -2 AND 2 ORDER BY id", "[[3] [5] [7]]"},
		{"SELECT id FROM num_t a WHERE n IN (SELECT m FROM num_t WHERE id < 3) ORDER BY id", "[[3] [5]]"},
		{"SELECT a.id, b.id FROM num_t a JOIN num_t b ON a.n = b.n WHERE a.id < b.id", "[[3 5]]"},
		{"SELECT count(*) FROM num_t a JOIN num_t b ON a.n = b.id", "[[2]]"},
		{"SELECT m, count(*) FROM num_t GROUP BY m ORDER BY m", "[[1.00 1] [1.01 1] [2.00 1] [3.00 1] [4.00 1] [5.00 1] [6.00 1] [7.00 1] [ 1]]"},
		{"SELECT n, count(*) FROM num_t GROUP BY n ORDER BY n", "[[-Infinity 1] [-1.5 1] [1.0 2] [2.50 1] [10 1] [Infinity 1] [NaN 1] [ 1]]"},
		{"SELECT count(DISTINCT n) FROM num_t", "[[7]]"},
		{"SELECT GREATEST(n, 5), LEAST(n, 5) FROM num_t WHERE id IN (1, 2, 9) ORDER BY id", "[[5 2.50] [NaN 5] [10 5]]"},
	} {
		if got := fmt.Sprint(mustRun(t, s, c.sql).sets[0].rows); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.sql, got, c.want)
		}
	}
	mustRun(t, s, "UPDATE num_t SET m = 0 WHERE n = 1")
	mustRun(t, s, "DELETE FROM num_t WHERE n < 0")
	if got := fmt.Sprint(mustRun(t, s, "SELECT id, m FROM num_t ORDER BY id").sets[0].rows); got != "[[1 1.00] [2 1.01] [3 0.00] [4 2.00] [5 0.00] [8 6.00] [9 7.00]]" {
		t.Errorf("rows after UPDATE and DELETE: %s", got)
	}
}

// TestNumericOnConflict: ON CONFLICT on a numeric key finds the row that is equal by value, for a column
// target, a constraint name, a NULLS NOT DISTINCT key and a composite key, and keeps the stored text of the
// existing row (tests/golden/types/numeric/keys.out).
func TestNumericOnConflict(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE num_oc (id numeric PRIMARY KEY, v numeric(10,2) UNIQUE, n numeric UNIQUE NULLS NOT DISTINCT)")
	mustRun(t, s, "INSERT INTO num_oc VALUES (1, 1.50, 1.0), (2.00, 2.50, 2.0), (3, NULL, NULL)")
	for _, c := range []struct{ sql, rows, tag string }{
		{"INSERT INTO num_oc VALUES (1.000, 100, 100) ON CONFLICT (id) DO NOTHING", "", "INSERT 0 0"},
		{"INSERT INTO num_oc VALUES (2.000, 101, 101) ON CONFLICT (id) DO UPDATE SET n = excluded.n RETURNING id, v, n", "[[2.00 2.50 101]]", "INSERT 0 1"},
		{"INSERT INTO num_oc VALUES (50, 1.5, 50) ON CONFLICT ON CONSTRAINT num_oc_v_key DO UPDATE SET n = excluded.n RETURNING id, v, n", "[[1 1.50 50]]", "INSERT 0 1"},
		{"INSERT INTO num_oc VALUES (2.0, 51, 51) ON CONFLICT ON CONSTRAINT num_oc_pkey DO NOTHING", "", "INSERT 0 0"},
		{"INSERT INTO num_oc VALUES (52, 52, NULL) ON CONFLICT (n) DO NOTHING", "", "INSERT 0 0"},
		{"INSERT INTO num_oc VALUES (4, 4, NULL) ON CONFLICT DO NOTHING", "", "INSERT 0 0"},
		{"INSERT INTO num_oc VALUES (5.0, 5, 5) ON CONFLICT (id) DO UPDATE SET n = excluded.n RETURNING id, n", "[[5.0 5]]", "INSERT 0 1"},
	} {
		if c.rows == "" {
			if got := mustRun(t, s, c.sql); len(got.sets) != 0 || fmt.Sprint(got.tags) != "["+c.tag+"]" {
				t.Errorf("%s: %d result sets, tags %v, want none and [%s]", c.sql, len(got.sets), got.tags, c.tag)
			}
			continue
		}
		if rows, tag := returned(t, s, c.sql); rows != c.rows || tag != c.tag {
			t.Errorf("%s:\n got %s, %s\nwant %s, %s", c.sql, rows, tag, c.rows, c.tag)
		}
	}
	// A conflict on another key than the target's is the error of that key, with the new row's text.
	_, err := run(s, "INSERT INTO num_oc VALUES (70, 1.5, 70) ON CONFLICT (id) DO NOTHING")
	if pe := wantErr(t, err, pgerr.UniqueViolation, `duplicate key value violates unique constraint "num_oc_v_key"`); pe.Detail != "Key (v)=(1.50) already exists." {
		t.Errorf("detail %q", pe.Detail)
	}
	// Two rows of one statement that are equal by value: the second hit is 21000.
	_, err = run(s, "INSERT INTO num_oc VALUES (1, 61, 61), (1.0, 62, 62) ON CONFLICT (id) DO UPDATE SET n = excluded.n")
	wantErr(t, err, pgerr.CardinalityViolation, "ON CONFLICT DO UPDATE command cannot affect row a second time")
	if got := fmt.Sprint(mustRun(t, s, "SELECT id, v, n FROM num_oc ORDER BY id").sets[0].rows); got != "[[1 1.50 50] [2.00 2.50 101] [3  ] [5.0 5.00 5]]" {
		t.Errorf("rows after the statements: %s", got)
	}
	mustRun(t, s, "CREATE TABLE num_oc2 (a int, b numeric, PRIMARY KEY (a, b))")
	mustRun(t, s, "INSERT INTO num_oc2 VALUES (2, 1.0)")
	if got := mustRun(t, s, "INSERT INTO num_oc2 VALUES (2, 1.000) ON CONFLICT (a, b) DO NOTHING"); fmt.Sprint(got.tags) != "[INSERT 0 0]" {
		t.Errorf("composite: tags %v", got.tags)
	}
}

// TestNumericUniqueMessages: a duplicate numeric key is 23505 with the new row's value in the DETAIL, from INSERT,
// UPDATE and COPY, and a unique index over mixed scales is 23505 at CREATE with the first row's value.
func TestNumericUniqueMessages(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE num_um (id numeric PRIMARY KEY, v numeric(10,2) UNIQUE)")
	mustRun(t, s, "INSERT INTO num_um VALUES (1, 1.50), (2, 2.50)")
	for _, c := range []struct{ sql, index, detail string }{
		{"INSERT INTO num_um VALUES (1.00, 9)", "num_um_pkey", "Key (id)=(1.00) already exists."},
		{"INSERT INTO num_um VALUES (10, 10), (11.0, 11), (10.00, 12)", "num_um_pkey", "Key (id)=(10.00) already exists."},
		{"UPDATE num_um SET id = 1.000 WHERE id = 2", "num_um_pkey", "Key (id)=(1.000) already exists."},
		{"UPDATE num_um SET v = 1.5 WHERE id = 2", "num_um_v_key", "Key (v)=(1.50) already exists."},
		{"INSERT INTO num_um VALUES (3, 'NaN'), (4, 'NaN')", "num_um_v_key", "Key (v)=(NaN) already exists."},
	} {
		_, err := run(s, c.sql)
		if pe := wantErr(t, err, pgerr.UniqueViolation, `duplicate key value violates unique constraint "`+c.index+`"`); pe.Detail != c.detail {
			t.Errorf("%s: detail %q, want %q", c.sql, pe.Detail, c.detail)
		}
	}
	mustRun(t, s, "CREATE TABLE num_ud (id int, n numeric)")
	mustRun(t, s, "INSERT INTO num_ud VALUES (1, 1.0), (2, 2), (3, 1.00), (4, NULL), (5, NULL)")
	_, err := run(s, "CREATE UNIQUE INDEX num_ud_u ON num_ud (n)")
	if pe := wantErr(t, err, pgerr.UniqueViolation, `could not create unique index "num_ud_u"`); pe.Detail != "Key (n)=(1.0) is duplicated." {
		t.Errorf("detail %q", pe.Detail)
	}
	mustRun(t, s, "DELETE FROM num_ud WHERE id = 3")
	mustRun(t, s, "CREATE UNIQUE INDEX num_ud_u ON num_ud (n)")
	_, err = run(s, "INSERT INTO num_ud VALUES (6, 2.000)")
	if pe := wantErr(t, err, pgerr.UniqueViolation, `duplicate key value violates unique constraint "num_ud_u"`); pe.Detail != "Key (n)=(2.000) already exists." {
		t.Errorf("detail %q", pe.Detail)
	}
}

// TestNumericIndexedDistinct: SELECT DISTINCT over an indexed numeric column with the scales 1, 1.0 and 1.00
// inserted in that order prints the first inserted value, as PostgreSQL does (KU2), and the grouping reads the
// index (the plan is checked by TestNumericIndexUsed in package rewrite).
func TestNumericIndexedDistinct(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE num_ixd (n numeric, w int)")
	mustRun(t, s, "INSERT INTO num_ixd VALUES (1, 1), (1.0, 2), (1.00, 3), (2.5, 4), (NULL, 5), (2.50, 6), (NULL, 7)")
	mustRun(t, s, "CREATE INDEX num_ixd_n ON num_ixd (n)")
	for _, c := range []struct{ sql, want string }{
		{"SELECT DISTINCT n FROM num_ixd ORDER BY n", "[[1] [2.5] []]"},
		{"SELECT count(*) FROM (SELECT DISTINCT n FROM num_ixd) s", "[[3]]"},
		{"SELECT DISTINCT n FROM num_ixd WHERE n > 0 ORDER BY n", "[[1] [2.5]]"},
		{"SELECT n, count(*) FROM num_ixd GROUP BY n ORDER BY n", "[[1 3] [2.5 2] [ 2]]"},
		{"SELECT id FROM (SELECT w AS id, n FROM num_ixd) s WHERE n = 1.000 ORDER BY id", "[[1] [2] [3]]"},
	} {
		if got := fmt.Sprint(mustRun(t, s, c.sql).sets[0].rows); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.sql, got, c.want)
		}
	}
}

// TestCopyNumeric: COPY FROM and COPY TO of numeric columns in text format keep the display scale and apply the
// typmod (tests/golden/types/numeric/copy.out, recorded from PostgreSQL 18.7), a bad field is 22P02 or 22003 with
// the COPY CONTEXT and loads nothing, and the csv and binary formats are 0A000 in both directions.
func TestCopyNumeric(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE num_cp (id int, a numeric(10,2), b numeric)")
	mustFrom(t, s, "COPY num_cp FROM STDIN", "COPY 8",
		"1\t1.5\t1.50\n2\t-0.005\t0.000\n3\t99999999.99\t123456789012345678901234567890.5\n4\tNaN\tInfinity\n"+
			"5\t\\N\t-Infinity\n6\t  7  \t1e3\n7\t0x10\t1_000.5\n8\t0\t0.0000000000000000000000000001\n")
	if got := copyOut(t, s, "COPY num_cp TO STDOUT", "COPY 8"); got !=
		"1\t1.50\t1.50\n2\t-0.01\t0.000\n3\t99999999.99\t123456789012345678901234567890.5\n4\tNaN\tInfinity\n"+
			"5\t\\N\t-Infinity\n6\t7.00\t1000\n7\t16.00\t1000.5\n8\t0.00\t0.0000000000000000000000000001\n" {
		t.Errorf("COPY TO: %q", got)
	}
	if got := copyOut(t, s, "COPY (SELECT b, a FROM num_cp WHERE id > 3 ORDER BY id) TO STDOUT (NULL 'null')", "COPY 5"); got !=
		"Infinity\tNaN\n-Infinity\tnull\n1000\t7.00\n1000.5\t16.00\n0.0000000000000000000000000001\t0.00\n" {
		t.Errorf("COPY (SELECT) TO: %q", got)
	}
	for _, c := range []struct{ data, code, msg, where string }{
		{"11\t100000000\t1\n", "22003", "numeric field overflow", `COPY num_cp, line 1, column a: "100000000"`},
		{"12\t99999999.995\t1\n", "22003", "numeric field overflow", `COPY num_cp, line 1, column a: "99999999.995"`},
		{"13\tabc\t1\n", "22P02", `invalid input syntax for type numeric: "abc"`, `COPY num_cp, line 1, column a: "abc"`},
		{"14\t1\t1.5x\n", "22P02", `invalid input syntax for type numeric: "1.5x"`, `COPY num_cp, line 1, column b: "1.5x"`},
		{"15\t\t1\n", "22P02", `invalid input syntax for type numeric: ""`, `COPY num_cp, line 1, column a: ""`},
		{"16\tInfinity\t1\n", "22003", "numeric field overflow", `COPY num_cp, line 1, column a: "Infinity"`},
		{"19\t1\t1\n20\t1\t1\n21\t-Infinity\t1\n", "22003", "numeric field overflow", `COPY num_cp, line 3, column a: "-Infinity"`},
	} {
		_, err := runFrom(s, "COPY num_cp FROM STDIN", c.data)
		wantWhere(t, err, c.code, c.msg, c.where)
	}
	if got := count(t, s, "num_cp"); got != "8" {
		t.Errorf("failed COPYs left rows: %s", got)
	}
	// A column list and a typmod: numeric(10,2) rounds half away from zero, plain numeric keeps its scale.
	mustFrom(t, s, "COPY num_cp (id, a) FROM STDIN", "COPY 3", "30\t1.005\n31\t1.015\n32\t-1.005\n")
	if got := fmt.Sprint(mustRun(t, s, "SELECT a, b FROM num_cp WHERE id >= 30 ORDER BY id").sets[0].rows); got != "[[1.01 ] [1.02 ] [-1.01 ]]" {
		t.Errorf("rows of the column list: %s", got)
	}
	// csv and binary: refused before any data moves.
	for _, format := range []string{"csv", "binary"} {
		c, err := runFrom(s, "COPY num_cp FROM STDIN (FORMAT "+format+")", "1\t1\t1\n")
		wantErr(t, err, "0A000", `COPY format "`+format+`" is not supported in pqlite yet`)
		if c.inBegun {
			t.Errorf("%s: CopyIn was sent", format)
		}
		c, err = runCopy(s, "COPY num_cp TO STDOUT (FORMAT "+format+")")
		wantErr(t, err, "0A000", `COPY format "`+format+`" is not supported in pqlite yet`)
		if c.begun || len(c.out) != 0 {
			t.Errorf("%s: COPY TO sent data", format)
		}
	}
}
