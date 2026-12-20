package session

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// joinRows is the rows of the one result set that c holds, as text: columns joined by "|" (NULL is empty), rows by ";".
func joinRows(c *capture) string {
	if len(c.sets) == 0 {
		return ""
	}
	var rows []string
	for _, r := range c.sets[0].rows {
		rows = append(rows, strings.Join(r, "|"))
	}
	return strings.Join(rows, ";")
}

// EXECUTE evaluates its arguments as constants coerced to the declared types as an assignment does, and answers with
// the tag of the statement that it runs (ExecuteQuery, prepare.c:150).
func TestExecute(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE ex (id int PRIMARY KEY, t text, n numeric)", "CREATE SEQUENCE exs",
		"PREPARE ins (int, text, numeric) AS INSERT INTO ex VALUES ($1, $2, $3) RETURNING id",
		"PREPARE sel (int) AS SELECT id, t, n FROM ex WHERE id >= $1 ORDER BY id",
		"PREPARE upd AS UPDATE ex SET n = n * 2 WHERE id = 1",
		"PREPARE del (int) AS DELETE FROM ex WHERE id = $1",
		"PREPARE noargs AS SELECT count(*) FROM ex")
	for _, c := range []struct{ sql, tag, rows string }{
		{"EXECUTE ins(1, 'a', 1.5)", "INSERT 0 1", "1"},
		{"EXECUTE ins(2, NULL, 2)", "INSERT 0 1", "2"},
		{"EXECUTE ins (3, 'c', '3.25')", "INSERT 0 1", "3"},
		{"EXECUTE sel(2)", "SELECT 2", "2||2;3|c|3.25"},
		{"EXECUTE sel(1 + 1)", "SELECT 2", "2||2;3|c|3.25"},
		{"EXECUTE sel('2')", "SELECT 2", "2||2;3|c|3.25"},
		{"EXECUTE sel(abs(-3))", "SELECT 1", "3|c|3.25"},
		{"EXECUTE sel(nextval('exs')::int + 1)", "SELECT 2", "2||2;3|c|3.25"}, // an argument that writes
		{"EXECUTE upd", "UPDATE 1", ""},
		{"EXECUTE noargs", "SELECT 1", "3"},
		{"EXECUTE del(3)", "DELETE 1", ""},
	} {
		got := mustRun(t, s, c.sql)
		if len(got.tags) != 1 || got.tags[0] != c.tag {
			t.Errorf("%s: tags %v, want %s", c.sql, got.tags, c.tag)
		}
		if rows := joinRows(got); rows != c.rows {
			t.Errorf("%s: rows %q, want %q", c.sql, rows, c.rows)
		}
	}
	wantOne(t, s, "SELECT n FROM ex WHERE id = 1", "3.0")
	wantOne(t, s, "SELECT currval('exs')", "1")
	for _, c := range []struct{ sql, code, msg string }{
		{"EXECUTE noargs()", "42601", `syntax error at or near ")"`},
		{"EXECUTE sel(2, 3)", "42601", `wrong number of parameters for prepared statement "sel"`},
		{"EXECUTE sel", "42601", `wrong number of parameters for prepared statement "sel"`},
		{"EXECUTE noargs(1)", "42601", `wrong number of parameters for prepared statement "noargs"`},
		{"EXECUTE nosuch(1)", "26000", `prepared statement "nosuch" does not exist`},
		{"EXECUTE sel('x')", "22P02", `invalid input syntax for type integer: "x"`},
		{"EXECUTE sel(true)", "42804", "parameter $1 of type boolean cannot be coerced to the expected type integer"},
		{"EXECUTE sel(id)", "42703", `column "id" does not exist`},
		{"EXECUTE sel(count(*))", "42803", "aggregate functions are not allowed in EXECUTE parameters"},
		{"EXECUTE sel((SELECT 1))", "0A000", "cannot use subquery in EXECUTE parameter"},
		{"EXECUTE ins(2, 'dup', 0)", "23505", `duplicate key value violates unique constraint "ex_pkey"`},
	} {
		wantSQLErr(t, s, c.sql, c.code, c.msg)
	}
	_, err := run(s, "EXECUTE sel(2, 3)")
	if pe := errOf(t, err); pe.Detail != "Expected 1 parameters but got 2." {
		t.Errorf("DETAIL %q", pe.Detail)
	}
	_, err = run(s, "EXECUTE sel('x')")
	if pe := errOf(t, err); pe.Position != 13 {
		t.Errorf("position %d, want 13", pe.Position)
	}
	// A statement that is not a query is not supported in pqlite yet.
	mustParse(t, s, "st", "SET application_name = 'x'")
	wantSQLErr(t, s, "EXECUTE st", "0A000", "this form of EXECUTE is not supported in pqlite yet")
}

// Describe of an EXECUTE sends the columns of the statement that its name is now, which another PREPARE of the name
// can have changed since Parse and Bind.
func TestExecuteDescribeFollowsName(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "PREPARE dn AS SELECT 1 AS a")
	mustRun(t, s, "BEGIN") // the portals live as long as the block
	mustParse(t, s, "xd", "EXECUTE dn")
	mustBind(t, s, "xdp", "xd")
	runAll(t, s, "DEALLOCATE dn", "PREPARE dn AS SELECT 'x'::text AS b, 2 AS c")
	if d := describe(t, s, "xd"); !slices.Equal(d.cols, []string{"b:25:-1:0", "c:23:-1:0"}) || !d.rows {
		t.Errorf("Describe S = %+v", d)
	}
	cols, rows, err := s.DescribePortal(context.Background(), "xdp")
	if err != nil || !rows || len(cols) != 2 || string(cols[0].Name) != "b" || string(cols[1].Name) != "c" {
		t.Errorf("Describe P = %v, %v, %v", cols, rows, err)
	}
	got := mustExec(t, s, "xdp")
	if joinRows(got) != "x|2" || len(got.sets[0].cols) != 2 {
		t.Errorf("rows %q, columns %v", joinRows(got), got.sets[0].cols)
	}
	// With no statement of that name the description is empty.
	mustBind(t, s, "xdq", "xd")
	mustRun(t, s, "DEALLOCATE dn")
	if cols, rows, err := s.DescribePortal(context.Background(), "xdq"); err != nil || rows || len(cols) != 0 {
		t.Errorf("Describe P of a name that is gone = %v, %v, %v", cols, rows, err)
	}
	mustRun(t, s, "ROLLBACK")
}

// An argument is evaluated once, also when the statement that runs needs the writer.
func TestExecuteEvaluatesArgumentsOnce(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE ch (id int, t text)", "PREPARE ab (bool) AS INSERT INTO ch VALUES (9, $1::text) RETURNING *")
	if c := mustRun(t, s, "EXECUTE ab(pg_try_advisory_lock(77))"); joinRows(c) != "9|true" || c.tags[0] != "INSERT 0 1" {
		t.Errorf("rows %q tags %v", joinRows(c), c.tags)
	}
	// One lock was taken: the first unlock succeeds, a second one has nothing to release.
	wantOne(t, s, "SELECT pg_advisory_unlock(77)", "t")
	wantOne(t, s, "SELECT pg_advisory_unlock(77)", "f")
}

// The position of an error of the prepared text is not the position in the EXECUTE, and PostgreSQL sends none.
func TestExecuteReplanErrorHasNoPosition(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE rp (a int)", "PREPARE rq AS SELECT a FROM rp", "ALTER TABLE rp RENAME COLUMN a TO b")
	_, err := run(s, "EXECUTE rq")
	if err == nil {
		t.Fatal("no error")
	}
	if pe := errOf(t, err); pe.Code != "42703" && pe.Code != "0A000" || pe.Position != 0 {
		t.Errorf("error %s %q at position %d", pe.Code, pe.Message, pe.Position)
	}
}

// EXECUTE in a transaction block runs in the block and rolls back with it.
func TestExecuteInTransaction(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE exb (id int)", "PREPARE insb (int) AS INSERT INTO exb VALUES ($1)")
	runAll(t, s, "BEGIN", "EXECUTE insb(1)", "EXECUTE insb(2)")
	wantOne(t, s, "SELECT count(*) FROM exb", "2")
	mustRun(t, s, "ROLLBACK")
	wantOne(t, s, "SELECT count(*) FROM exb", "0")
	// A failed EXECUTE fails the block.
	mustRun(t, s, "BEGIN")
	wantSQLErr(t, s, "EXECUTE insb('x')", "22P02", `invalid input syntax for type integer: "x"`)
	wantSQLErr(t, s, "EXECUTE insb(1)", "25P02", "current transaction is aborted, commands ignored until end of transaction block")
	mustRun(t, s, "ROLLBACK")
	// A read-only transaction refuses the INSERT, with its tag.
	mustRun(t, s, "BEGIN READ ONLY")
	wantSQLErr(t, s, "EXECUTE insb(1)", "25006", "cannot execute INSERT in a read-only transaction")
	mustRun(t, s, "ROLLBACK")
}

// EXECUTE over the extended protocol describes the result of the statement it names, answers with that statement's
// tag, and gives its rows the result formats of the portal.
func TestExecuteExtended(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE exe (id int, t text)", "INSERT INTO exe VALUES (1, 'a'), (2, 'b')",
		"PREPARE exsel (int) AS SELECT id, t FROM exe WHERE id >= $1 ORDER BY id",
		"PREPARE exins (int) AS INSERT INTO exe VALUES ($1, 'z')")
	for _, c := range []struct {
		sql, tag string
		cols     []string
		rows     string
	}{
		{"EXECUTE exsel(1)", "SELECT 2", []string{"id:23:-1:1", "t:25:-1:2"}, "1|a;2|b"},
		{"EXECUTE exins(3)", "INSERT 0 1", nil, ""},
	} {
		mustParse(t, s, "xs", c.sql)
		if d := describe(t, s, "xs"); !slices.Equal(d.cols, c.cols) || d.rows != (c.cols != nil) {
			t.Errorf("%s: Describe = %+v, want columns %v", c.sql, d, c.cols)
		}
		mustBind(t, s, "xp", "xs")
		got := mustExec(t, s, "xp")
		if len(got.tags) != 1 || got.tags[0] != c.tag || joinRows(got) != c.rows {
			t.Errorf("%s: tags %v rows %q, want %s %q", c.sql, got.tags, joinRows(got), c.tag, c.rows)
		}
		mustSync(t, s)
		if err := s.CloseStatement("xs"); err != nil {
			t.Fatal(err)
		}
		if err := s.ClosePortal("xp"); err != nil {
			t.Fatal(err)
		}
	}
	wantOne(t, s, "SELECT count(*) FROM exe", "3")
	// A binary result format reaches the rows of the statement that EXECUTE runs: int4 is four bytes.
	mustParse(t, s, "xb", "EXECUTE exsel(2)")
	if err := s.Bind(context.Background(), "xbp", "xb", nil, nil, []int16{1, 0}); err != nil {
		t.Fatal(err)
	}
	got := mustExec(t, s, "xbp")
	if len(got.sets) != 1 || len(got.sets[0].rows) != 2 || got.sets[0].rows[0][0] != "\x00\x00\x00\x02" || got.sets[0].rows[0][1] != "b" {
		t.Errorf("binary result: %+v", got.sets)
	}
}

// An argument of EXECUTE that writes on the writer is kept when the statement is a plain FOR UPDATE, which would
// otherwise register its row locks and let the writer go with a ROLLBACK (S3-1).
func TestExecuteForUpdateArgumentWrites(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE TABLE efu (id int PRIMARY KEY, v int)", "INSERT INTO efu VALUES (1, 0)",
		"CREATE TABLE efulog (x int)",
		"CREATE FUNCTION efuf() RETURNS int LANGUAGE sql VOLATILE AS $$ INSERT INTO efulog VALUES (1) RETURNING 1 $$",
		"PREPARE efuq(int) AS SELECT * FROM efu WHERE id = $1 FOR UPDATE")
	wantOne(t, s, "EXECUTE efuq(efuf())", "1|0")
	wantOne(t, s, "SELECT count(*) FROM efulog", "1")
	runAll(t, s, "BEGIN")
	wantOne(t, s, "EXECUTE efuq(efuf())", "1|0")
	wantOne(t, s, "SELECT count(*) FROM efulog", "2")
	runAll(t, s, "COMMIT")
	wantOne(t, s, "SELECT count(*) FROM efulog", "2")
}
