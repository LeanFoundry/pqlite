package session

import (
	"strings"
	"testing"
)

// TestCompositeStorageFence: a composite value reaches a table column only as NULL, and a text literal is read and
// shown through the type's record codec.
func TestCompositeStorageFence(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TYPE cv AS (a int, b text)`)
	mustRun(t, s, `CREATE TABLE cv_t (id int PRIMARY KEY, c cv)`)
	mustRun(t, s, `INSERT INTO cv_t VALUES (1, NULL)`)
	mustRun(t, s, `INSERT INTO cv_t(id, c) VALUES (2, NULL)`)
	for _, sql := range []string{
		`INSERT INTO cv_t(id, c) VALUES (3, '(1,a)'::cv)`,
		`INSERT INTO cv_t(id, c) VALUES (3, '(1,a)')`,
		`UPDATE cv_t SET c = '(1,a)'::cv`,
		`INSERT INTO cv_t(id) VALUES (1) ON CONFLICT (id) DO UPDATE SET c = '(1,a)'::cv`,
	} {
		_, err := run(s, sql)
		if pe := errOf(t, err); pe.Code != "0A000" || pe.Message != "storing a composite value in a table column is not supported in pqlite yet" {
			t.Errorf("%s: error %s %q, want 0A000 storing a composite value", sql, pe.Code, pe.Message)
		}
	}
	mustRun(t, s, `UPDATE cv_t SET c = NULL`)
	_, err := run(s, `CREATE TABLE cv_a (c cv[])`)
	if pe := errOf(t, err); pe.Code != "0A000" || pe.Message != "type _cv is not supported in pqlite yet" {
		t.Errorf("CREATE TABLE with cv[]: error %s %q", pe.Code, pe.Message)
	}
	cell := func(sql string) string {
		t.Helper()
		c := mustRun(t, s, sql)
		if len(c.sets) != 1 || len(c.sets[0].rows) != 1 {
			t.Fatalf("%s: %d sets", sql, len(c.sets))
		}
		return c.sets[0].rows[0][0]
	}
	if got := cell(`SELECT '( 1 ,"a b")'::cv::text`); got != `(1,"a b")` {
		t.Errorf("composite literal shows as %s", got)
	}
	if got := cell(`SELECT '{"(1,a)",NULL}'::cv[]::text`); got != `{"(1,a)",NULL}` {
		t.Errorf("composite array literal shows as %s", got)
	}
}

// cellOrNull runs a query of one value and returns it, "NULL" for a NULL.
func cellOrNull(t *testing.T, s *Session, sql string) string {
	t.Helper()
	c, err := run(s, sql)
	if err != nil {
		return "error: " + err.Error()
	}
	if len(c.sets) != 1 || len(c.sets[0].rows) != 1 {
		t.Fatalf("%s: %d sets", sql, len(c.sets))
	}
	if c.sets[0].nils[0][0] {
		return "NULL"
	}
	return c.sets[0].rows[0][0]
}

// TestRowInAndDistinct: IN and IS [NOT] DISTINCT FROM between ROW constructors compare the entries pair by pair, each
// pair coerced as its own operator does, as PostgreSQL 18.7 answers.
func TestRowInAndDistinct(t *testing.T) {
	s := open(t, nil)
	for _, c := range []struct{ sql, want string }{
		{`SELECT ROW(1,NULL) IN (ROW(1,2))`, "NULL"},
		{`SELECT ROW(1,2.0) IN (ROW(1,2))`, "t"},
		{`SELECT ROW(1,'x') IN (ROW('1','x'))`, "t"},
		{`SELECT ROW(1,'x') IN (ROW(2,'x'), ROW('1','x'))`, "t"},
		{`SELECT ROW(1,'x') NOT IN (ROW(2,'x'), ROW('1','y'))`, "t"},
		{`SELECT ROW(1,'x') IS DISTINCT FROM ROW('1','x')`, "f"},
		{`SELECT ROW('2020-01-01'::date) IS DISTINCT FROM ROW('2020-01-01')`, "f"},
		{`SELECT ROW(1,'a') IS DISTINCT FROM ROW(1.0,'a')`, "f"},
		{`SELECT ROW(1,2) IS NOT DISTINCT FROM ROW(1,'2')`, "t"},
		{`SELECT ROW(1,NULL) IS DISTINCT FROM ROW(1,NULL)`, "f"},
		{`SELECT ROW(1,NULL) IS DISTINCT FROM ROW(1,2)`, "t"},
		{`SELECT ROW(1,2) IS DISTINCT FROM ROW(1)`, "error: unequal number of entries in row expressions"},
	} {
		if got := cellOrNull(t, s, c.sql); got != c.want {
			t.Errorf("%s: got %s, want %s", c.sql, got, c.want)
		}
	}
}

// TestRowToText: an anonymous record has a text form like a composite value, and a ROW expression nests in a cast.
func TestRowToText(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TYPE ci_in AS (b int, c text)`)
	mustRun(t, s, `CREATE TYPE ci AS (a int, r ci_in)`)
	mustRun(t, s, `CREATE TYPE ci_t AS (a int, r text)`)
	for _, c := range []struct{ sql, want string }{
		{`SELECT ROW(1,'a')::text`, `(1,a)`},
		{`SELECT ROW(1,'a') || 'z'`, `(1,a)z`},
		{`SELECT concat(ROW(1,'a'))`, `(1,a)`},
		{`SELECT ROW(1, ROW(2,'x'))::ci::text`, `(1,"(2,x)")`},
		{`SELECT ROW(1, ROW(2,'x'))::ci_t::text`, `(1,"(2,x)")`},
		{`SELECT ROW(1, ROW(2,'x')::ci_in)::text`, `(1,"(2,x)")`},
	} {
		if got := cellOrNull(t, s, c.sql); got != c.want {
			t.Errorf("%s: got %s, want %s", c.sql, got, c.want)
		}
	}
}

// TestAlterTableOfCompositeType: ALTER TABLE, ALTER INDEX and the other ALTER of a relation refuse a composite type,
// which only ALTER TYPE changes.
func TestAlterTableOfCompositeType(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TYPE q1 AS (a int)`)
	for _, sql := range []string{
		`ALTER TABLE q1 RENAME TO r3`,
		`ALTER INDEX q1 RENAME TO r3`,
		`ALTER TABLE q1 SET SCHEMA public`,
	} {
		_, err := run(s, sql)
		if pe := errOf(t, err); pe.Code != "42809" || pe.Message != `"q1" is a composite type` || pe.Hint != "Use ALTER TYPE instead." {
			t.Errorf("%s: error %s %q hint %q", sql, pe.Code, pe.Message, pe.Hint)
		}
	}
	mustRun(t, s, `ALTER TYPE q1 RENAME TO r3`)
}

// TestCompositeSerialField: DefineCompositeType does not transform its column definitions, so serial is no type name in
// them.
func TestCompositeSerialField(t *testing.T) {
	s := open(t, nil)
	for _, sql := range []string{`CREATE TYPE ks AS (a serial)`, `CREATE TYPE ks AS (a bigserial)`} {
		_, err := run(s, sql)
		if pe := errOf(t, err); pe.Code != "42704" || !strings.HasPrefix(pe.Message, `type "`) || !strings.HasSuffix(pe.Message, `serial" does not exist`) || pe.Position != 0 {
			t.Errorf("%s: error %s %q position %d", sql, pe.Code, pe.Message, pe.Position)
		}
	}
	if got := cellOrNull(t, s, `SELECT count(*) FROM pg_class WHERE relkind = 'S'`); got != "0" {
		t.Errorf("sequences left after the refused types: %s", got)
	}
}

// TestCompositeStorageFenceRuntime: where the value of a composite column comes from a column of a query, only a
// non-NULL value is refused, when the statement reads it; a NULL is stored, as it is from a constant.
func TestCompositeStorageFenceRuntime(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TYPE cv AS (a int, b text)`)
	mustRun(t, s, `CREATE TABLE trc (id int PRIMARY KEY, x cv)`)
	mustRun(t, s, `CREATE TABLE trr (id int, x trc)`)
	for _, sql := range []string{
		`INSERT INTO trc VALUES (1, NULL), (2, NULL)`,
		`INSERT INTO trc (id, x) SELECT id + 10, x FROM trc`,
		`UPDATE trc SET x = DEFAULT`,
		`UPDATE trc SET x = u.x FROM trc u WHERE u.id = trc.id`,
		`INSERT INTO trc VALUES (1, NULL) ON CONFLICT (id) DO UPDATE SET x = EXCLUDED.x`,
		`INSERT INTO trr VALUES (1, NULL), (2, NULL)`,
		`INSERT INTO trr (id, x) SELECT id, x FROM trr`,
		`UPDATE trr SET x = DEFAULT`,
	} {
		mustRun(t, s, sql)
	}
	if got := cellOrNull(t, s, `SELECT count(*) FROM trc WHERE x IS NULL`); got != "4" {
		t.Errorf("rows of trc with a NULL: %s, want 4", got)
	}
	for _, sql := range []string{
		`INSERT INTO trc (id, x) SELECT 99, v FROM (SELECT '(1,a)'::cv AS v) s`,
		`INSERT INTO trc VALUES (98, NULL), (99, (SELECT '(1,a)'::cv))`,
		`UPDATE trc SET x = s.v FROM (SELECT '(1,a)'::cv AS v) s`,
		`INSERT INTO trc VALUES (1, NULL) ON CONFLICT (id) DO UPDATE SET x = (SELECT v FROM (SELECT '(1,a)'::cv AS v) s)`,
	} {
		_, err := run(s, sql)
		if pe := errOf(t, err); pe.Code != "0A000" || pe.Message != "storing a composite value in a table column is not supported in pqlite yet" {
			t.Errorf("%s: error %s %q, want 0A000 storing a composite value", sql, pe.Code, pe.Message)
		}
	}
	if got := cellOrNull(t, s, `SELECT count(*) FROM trc`); got != "4" {
		t.Errorf("rows of trc after the refused statements: %s, want 4", got)
	}
}

// TestCompositeStorageFenceDefaults: a default or a changed column type is a way to store a composite value too, and is
// refused the same way; a NULL default stays.
func TestCompositeStorageFenceDefaults(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TYPE cv AS (a int, b text)`)
	mustRun(t, s, `CREATE TABLE cv_t (id int PRIMARY KEY, c cv, s text)`)
	mustRun(t, s, `CREATE TABLE cv_u (id int PRIMARY KEY)`)
	for _, sql := range []string{
		`CREATE TABLE cv_d (id int, c cv DEFAULT '(1,a)')`,
		`ALTER TABLE cv_u ADD COLUMN c2 cv DEFAULT '(2,b)'`,
		`ALTER TABLE cv_t ALTER COLUMN c SET DEFAULT '(3,c)'`,
	} {
		_, err := run(s, sql)
		if pe := errOf(t, err); pe.Code != "0A000" || pe.Message != "storing a composite value in a table column is not supported in pqlite yet" {
			t.Errorf("%s: error %s %q, want 0A000 storing a composite value", sql, pe.Code, pe.Message)
		}
	}
	_, err := run(s, `ALTER TABLE cv_t ALTER COLUMN s TYPE cv USING s::cv`)
	if pe := errOf(t, err); pe.Code != "0A000" || pe.Message != "changing a column to the composite type cv is not supported in pqlite yet" {
		t.Errorf("ALTER COLUMN TYPE to a composite type: error %s %q, want 0A000", pe.Code, pe.Message)
	}
	mustRun(t, s, `CREATE TABLE cv_n (id int, c cv DEFAULT NULL)`)
	mustRun(t, s, `ALTER TABLE cv_t ALTER COLUMN c SET DEFAULT NULL`)
	mustRun(t, s, `ALTER TABLE cv_u ADD COLUMN c3 cv`)
}
