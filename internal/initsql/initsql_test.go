package initsql

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sched"
	"github.com/LeanFoundry/pqlite/internal/session"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/testdb"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

func TestMain(m *testing.M) { os.Exit(testdb.Main(m)) }

func TestSplit(t *testing.T) {
	for _, c := range []struct {
		name, src string
		want      []string
	}{
		{"two statements", "SELECT 1;\n\nSELECT 2;\n\n", []string{"SELECT 1;", "SELECT 2;"}},
		{"no blank line after the last", "SELECT 1;\n\nSELECT 2;", []string{"SELECT 1;", "SELECT 2;"}},
		{"no terminator", "SELECT 1", []string{"SELECT 1"}},
		{"empty and blank", " \n\n\t\n", nil},
		// A ; that no blank line follows does not end the statement.
		{"semicolon and newline", "SELECT 1;\nSELECT 2;\n\n", []string{"SELECT 1;\nSELECT 2;"}},
		{"semicolon and space", "SELECT 1; \n\nSELECT 2;\n\n", []string{"SELECT 1; \n\nSELECT 2;"}},
		{"more blank lines", "SELECT 1;\n\n\n\nSELECT 2;\n\n", []string{"SELECT 1;", "SELECT 2;"}},
		{"BEGIN ATOMIC body", "CREATE FUNCTION f() RETURNS int\nBEGIN ATOMIC\n  SELECT 1;\n  SELECT 2;\nEND;\n\nSELECT 3;\n\n",
			[]string{"CREATE FUNCTION f() RETURNS int\nBEGIN ATOMIC\n  SELECT 1;\n  SELECT 2;\nEND;", "SELECT 3;"}},
		{"dollar quote", "CREATE FUNCTION f() RETURNS int AS $$\n  SELECT 1;\n  SELECT 2;\n$$ LANGUAGE sql;\n\nSELECT 3;\n\n",
			[]string{"CREATE FUNCTION f() RETURNS int AS $$\n  SELECT 1;\n  SELECT 2;\n$$ LANGUAGE sql;", "SELECT 3;"}},
		// The rule is textual, as in the standalone backend: it does not know quotes.
		{"blank line in a dollar quote", "SELECT $$a;\n\nb$$;\n\n", []string{"SELECT $$a;", "b$$;"}},
		{"comment before a statement", "-- one\n/* two\n   /* nested */ */\nSELECT 1;\n\n", []string{"-- one\n/* two\n   /* nested */ */\nSELECT 1;"}},
		// A chunk with nothing but comments is an empty query.
		{"comment only", "SELECT 1;\n\n-- the end\n", []string{"SELECT 1;"}},
		// An unterminated comment is a statement, so that the parser reports it, as PostgreSQL does.
		{"unterminated comment", "SELECT 1;\n\n/* never closed\n", []string{"SELECT 1;", "/* never closed"}},
		{"unterminated nested comment", "/* a /* b */\nSELECT 1;\n\n", []string{"/* a /* b */\nSELECT 1;"}},
		{"comment to the end of the file", "SELECT 1;\n\n-- the end", []string{"SELECT 1;"}},
		{"comment with a semicolon", "-- a;\n\nSELECT 1;\n\n", []string{"SELECT 1;"}},
	} {
		if got := Split(c.src); !slices.Equal(got, c.want) {
			t.Errorf("%s: Split(%q) = %q, want %q", c.name, c.src, got, c.want)
		}
	}
}

// open returns a session on a copy of the template database.
func open(t *testing.T) *session.Session {
	t.Helper()
	h, err := session.NewHandler(session.Config{})
	if err != nil {
		t.Fatal(err)
	}
	db, _, _ := testdb.OpenCalls(t, session.Dispatch, exec.AggDispatch)
	sch := sched.New(sched.Config[*sqlitex.Conn]{
		PoolSize:  2,
		OpenRead:  db.OpenReader,
		OpenWrite: func() (*sqlitex.Conn, error) { return db.Writer(), nil },
	})
	t.Cleanup(sch.Close)
	h.SetScheduler(sch)
	h.SetCaches(catalog.NewCache(2<<20), rewrite.NewCache(4<<20))
	s, err := h.Open(context.Background(), wire.Startup{User: "postgres", Database: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close) // runs before sch.Close: the writer goes back first
	return s.(*session.Session)
}

// query returns the first column of the rows of sql.
func query(t *testing.T, s *session.Session, sql string) []string {
	t.Helper()
	r := &rowCollector{}
	if err := s.Simple(context.Background(), sql, r); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return r.rows
}

type rowCollector struct {
	discard
	rows []string
}

func (r *rowCollector) DataRow(v [][]byte) error { r.rows = append(r.rows, string(v[0])); return nil }

func TestRunSkipsAndCounts(t *testing.T) {
	s := open(t)
	src := "-- a table\n" +
		"CREATE TABLE ok1 (a int);\n\n" +
		"CREATE   FUNCTION   f()\nRETURNS int LANGUAGE sql RETURN 1;\n\n" + // not supported in pqlite yet: 0A000
		"SELECT * FROM nosuch;\n\n" + // 42P01
		"SELECT 1 +;\n\n" + // 42601
		// One implicit transaction for the statements of a chunk: the error undoes the first one.
		"CREATE TABLE undone (a int);\nCREATE TABLE ok1 (b int);\n\n" + // 42P07
		"CREATE TABLE ok2 (a int);\n\n"
	skipped, total, err := Run(context.Background(), s, "test.sql", src)
	if err != nil {
		t.Fatal(err)
	}
	want := []Skip{
		{File: "test.sql", Line: 4, First: "CREATE FUNCTION f() RETURNS int LANGUAGE sql RETURN 1;", Code: "0A000"},
		{File: "test.sql", Line: 7, First: "SELECT * FROM nosuch;", Code: "42P01"},
		{File: "test.sql", Line: 9, First: "SELECT 1 +;", Code: "42601"},
		{File: "test.sql", Line: 11, First: "CREATE TABLE undone (a int); CREATE TABLE ok1 (b int);", Code: "42P07"},
	}
	if !slices.Equal(skipped, want) {
		t.Errorf("skipped\n %+v\nwant\n %+v", skipped, want)
	}
	if total != 6 {
		t.Errorf("%d statements, want 6", total)
	}
	got := query(t, s, `SELECT relname FROM pg_class WHERE relname IN ('ok1', 'ok2', 'undone') ORDER BY relname`)
	if !slices.Equal(got, []string{"ok1", "ok2"}) {
		t.Errorf("tables %v, want [ok1 ok2]", got)
	}
}

func TestSkipFirstIsShort(t *testing.T) {
	s := open(t)
	skipped, _, err := Run(context.Background(), s, "long.sql", "SELECT * FROM a_table_with_a_very_long_name, another_table_with_a_long_name, a_third;\n\n")
	if err != nil || len(skipped) != 1 {
		t.Fatalf("Run = %v, %v", skipped, err)
	}
	if want := "SELECT * FROM a_table_with_a_very_long_name, another_table_w"; skipped[0].First != want {
		t.Errorf("First = %q, want %q", skipped[0].First, want)
	}
}

// The cut may fall on a space, which is not kept.
func TestSkipFirstHasNoTrailingSpace(t *testing.T) {
	s := open(t)
	table := strings.Repeat("a", 45)
	skipped, _, err := Run(context.Background(), s, "long.sql", "SELECT 1 FROM "+table+" WHERE true;\n\n")
	if err != nil || len(skipped) != 1 {
		t.Fatalf("Run = %v, %v", skipped, err)
	}
	if want := "SELECT 1 FROM " + table; skipped[0].First != want {
		t.Errorf("First = %q, want %q", skipped[0].First, want)
	}
}

// An error that is not the statement's own stops the run.
func TestRunAbortsOnOtherErrors(t *testing.T) {
	s := open(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	skipped, _, err := Run(ctx, s, "test.sql", "CREATE TABLE a (a int);\n\nCREATE TABLE b (a int);\n\n")
	if err == nil {
		t.Fatalf("Run on a canceled context returned %v and no error", skipped)
	}
	if len(skipped) != 0 {
		t.Errorf("skipped %v, want none: the run was aborted, not skipped", skipped)
	}
}

// The copies of the files in this package are those under third_party/postgres.
func TestEmbeddedFilesMatchVendor(t *testing.T) {
	for _, name := range Files {
		want, err := os.ReadFile(filepath.Join("..", "..", "third_party", "postgres", "src", "backend", "catalog", name))
		if err != nil {
			t.Fatal(err)
		}
		got, err := Read(name)
		if err != nil {
			t.Fatal(err)
		}
		if got != string(want) {
			t.Errorf("%s differs from third_party/postgres: run go generate ./internal/initsql", name)
		}
	}
}

func TestRunUnterminatedComment(t *testing.T) {
	s := open(t)
	skipped, total, err := Run(context.Background(), s, "c.sql", "SELECT 1;\n\n/* never closed\n")
	if err != nil || total != 2 {
		t.Fatalf("Run = %v, %d, %v", skipped, total, err)
	}
	if want := []Skip{{File: "c.sql", Line: 3, First: "/* never closed", Code: "42601"}}; !slices.Equal(skipped, want) {
		t.Errorf("skipped %+v, want %+v", skipped, want)
	}
}

// A failed chunk with a SET in it leaves the search_path as it was, so PostgreSQL, which stops at
// the first error, would have ended there: the rest of the file is skipped without running.
func TestRunStopsAfterFailedSet(t *testing.T) {
	s := open(t)
	src := "CREATE TABLE before1 (a int);\n\n" +
		"SET search_path TO pg_catalog;\nCREATE FUNCTION f() RETURNS int AS 'select 1' LANGUAGE sql;\n\n" + // 42501: creation in pg_catalog
		"CREATE TABLE after1 (a int);\n\n" +
		"SELECT * FROM nosuch;\n\n"
	skipped, total, err := Run(context.Background(), s, "set.sql", src)
	if err != nil || total != 4 {
		t.Fatalf("Run = %v, %d, %v", skipped, total, err)
	}
	want := []Skip{
		{File: "set.sql", Line: 3, First: "SET search_path TO pg_catalog; CREATE FUNCTION f() RETURNS i", Code: "42501"},
		{File: "set.sql", Line: 6, First: "CREATE TABLE after1 (a int);", Code: "-"},
		{File: "set.sql", Line: 8, First: "SELECT * FROM nosuch;", Code: "-"},
	}
	if !slices.Equal(skipped, want) {
		t.Errorf("skipped\n %+v\nwant\n %+v", skipped, want)
	}
	got := query(t, s, `SELECT relname FROM pg_class WHERE relname IN ('before1', 'after1') ORDER BY relname`)
	if !slices.Equal(got, []string{"before1"}) {
		t.Errorf("tables %v, want [before1]", got)
	}
}

// A chunk that fails without a SET, or a SET that works, does not stop the file.
func TestRunGoesOnAfterOtherFailures(t *testing.T) {
	s := open(t)
	src := "SET search_path TO public;\n\nSELECT * FROM nosuch;\n\nCREATE TABLE after2 (a int);\n\n"
	skipped, total, err := Run(context.Background(), s, "go.sql", src)
	if err != nil || total != 3 || len(skipped) != 1 || skipped[0].Code != "42P01" {
		t.Fatalf("Run = %v, %d, %v", skipped, total, err)
	}
}

func TestFatal(t *testing.T) {
	for code, want := range map[string]bool{
		"53000": true, "53100": true, "53200": true, "53300": true, // class 53: no resources
		"57014": true, "57P01": true, // class 57: a cancel or a shutdown
		"58000": true, "58030": true, // system error, I/O error
		"55P03": true, "XX001": true, "XX002": true, // no lock, corrupt data, corrupt index
		"58P01": false, "58P02": false, "58P03": false, // a file that the statement named
		"XX000": false, "0A000": false, "42P01": false, "42601": false, "23505": false,
		"40001": false, "55000": false, "55006": false, "25P02": false, "": false,
	} {
		if got := fatal(code); got != want {
			t.Errorf("fatal(%q) = %v, want %v", code, got, want)
		}
	}
}
