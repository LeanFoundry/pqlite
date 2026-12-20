package server

import (
	"bytes"
	"context"
	"database/sql/driver"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/session"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

var update = flag.Bool("update", false, "rewrite tests/initdb/skipped.txt: go test ./server -run TestInitdbBaseline -update")

const skippedFile = "../tests/initdb/skipped.txt"

// baseline is one initdb that the tests of this file share: it takes seconds.
var baseline struct {
	once     sync.Once
	dir      string
	res      initResult
	duration time.Duration
	err      error
}

// baselineDB runs initdb once, in a directory that TestMain removes, and returns it.
func baselineDB(t *testing.T) string {
	t.Helper()
	baseline.once.Do(func() {
		if baseline.dir, baseline.err = os.MkdirTemp("", "pqlite-initdb"); baseline.err != nil {
			return
		}
		start := time.Now()
		baseline.res, baseline.err = createDatabase(filepath.Join(baseline.dir, "data"), "postgres")
		baseline.duration = time.Since(start)
	})
	if baseline.err != nil {
		t.Fatalf("initdb: %v", baseline.err)
	}
	return filepath.Join(baseline.dir, "data")
}

// queryAll runs a query on the writer of the database in dir and returns every row.
func queryAll(t *testing.T, dir, sql string) [][]driver.Value {
	t.Helper()
	db, err := sqlitex.Open(sqlitex.Options{Path: filepath.Join(dir, DBFile)})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r, err := db.Writer().Query(context.Background(), sql)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	defer r.Close()
	var out [][]driver.Value
	for {
		dest := make([]driver.Value, len(r.Columns()))
		if err := r.Next(dest); err == io.EOF {
			return out
		} else if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		out = append(out, dest)
	}
}

// TestInitdbBaseline checks what initdb leaves and which statements of the system SQL files it
// skipped against tests/initdb/skipped.txt, which a change may only shorten: the run fails when the
// list differs either way. After a change that makes statements succeed, regenerate the file with
// -update and read the diff.
func TestInitdbBaseline(t *testing.T) {
	dir := baselineDB(t)
	if got := queryAll(t, dir, `SELECT value FROM pqlite_meta WHERE key = 'next_oid'`); len(got) != 1 || got[0][0] != int64(16384) {
		t.Errorf("next_oid = %v, want 16384", got)
	}
	var lines []string
	for _, s := range baseline.res.skipped {
		lines = append(lines, s.String())
	}
	got := strings.Join(lines, "\n") + "\n"
	if len(lines) == 0 {
		got = ""
	}
	if *update {
		if err := os.WriteFile(skippedFile, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(skippedFile)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		gl, wl := strings.Split(got, "\n"), strings.Split(string(want), "\n")
		for i := 0; i < len(gl) || i < len(wl); i++ {
			if i >= len(gl) || i >= len(wl) || gl[i] != wl[i] {
				t.Fatalf("%d statements skipped, %d in %s; first difference at line %d:\n got  %q\n want %q",
					len(lines), strings.Count(string(want), "\n"), skippedFile, i+1, at(gl, i), at(wl, i))
			}
		}
	}
	if baseline.res.total == 0 || baseline.res.total < len(lines) {
		t.Errorf("%d statements run, %d skipped", baseline.res.total, len(lines))
	}
}

func at(lines []string, i int) string {
	if i < len(lines) {
		return lines[i]
	}
	return "(end)"
}

// TestInitdbOIDRange: the objects that initdb creates have OIDs from 12192, after the 192
// constraints of catalog.Init, up to 16383, so that the first object of a user gets 16384, as in
// PostgreSQL.
func TestInitdbOIDRange(t *testing.T) {
	dir := baselineDB(t)
	tables := queryAll(t, dir, `SELECT c.relname FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid
		WHERE c.relkind = 'r' AND c.relnamespace = 11 AND a.attname = 'oid' ORDER BY 1`)
	if len(tables) < 40 {
		t.Fatalf("%d catalogs with an oid column", len(tables))
	}
	created := 0
	for _, tb := range tables {
		count := func(cond string) int64 {
			return queryAll(t, dir, fmt.Sprintf(`SELECT count(*) FROM %q WHERE %s`, tb[0], cond))[0][0].(int64)
		}
		if n := count(`oid >= 16384`); n != 0 {
			t.Errorf("%s: %d rows with an OID of 16384 or more", tb[0], n)
		}
		inInit := int64(0)
		if tb[0] == "pg_constraint" {
			inInit = 192
		}
		if n := count(`oid >= 12000 AND oid < 12192`); n != inInit {
			t.Errorf("%s: %d rows with an OID from 12000 to 12191, want %d", tb[0], n, inInit)
		}
		created += int(count(`oid >= 12192`))
	}
	// The views of system_views.sql are among the objects: a floor lower than 12192 or no floor
	// would put them past 16383 (the counter starts at 16384) and initdb would fail.
	if created < 100 {
		t.Errorf("%d objects with an OID from 12192, want those of the views that initdb creates", created)
	}
	// The rows of pg_auth_members that system_functions.sql makes (GRANT ... TO pg_monitor) take the first OIDs.
	members := queryAll(t, dir, `SELECT count(*) FROM pg_auth_members WHERE oid >= 12192`)[0][0].(int64)
	if got := queryAll(t, dir, `SELECT min(oid) FROM pg_class WHERE relkind = 'v'`); members != 3 || got[0][0] != 12192+members {
		t.Errorf("the first view has OID %v after %d pg_auth_members rows, want %d after 3", got[0][0], members, 12192+3)
	}
}

// initdb makes the plpgsql row of pg_extension, and the two views over it that the system SQL files cannot create.
func TestInitdbExtensionViews(t *testing.T) {
	dir := baselineDB(t)
	got := queryAll(t, dir, `SELECT oid, extname, extversion, extowner, extnamespace, extrelocatable FROM pg_extension`)
	if len(got) != 1 || got[0][0].(int64) < 12000 || got[0][0].(int64) > 16383 ||
		fmt.Sprint(got[0][1:]) != "[plpgsql 1.0 10 11 0]" {
		t.Errorf("pg_extension = %v, want the row of plpgsql", got)
	}
	got = queryAll(t, dir, `SELECT l.oid, l.lanname, l.lanowner, l.lanispl, l.lanpltrusted, h.proname, i.proname, v.proname
		FROM pg_language l JOIN pg_proc h ON h.oid = l.lanplcallfoid JOIN pg_proc i ON i.oid = l.laninline JOIN pg_proc v ON v.oid = l.lanvalidator
		WHERE l.lanname = 'plpgsql'`)
	if len(got) != 1 || got[0][0].(int64) < 12000 || got[0][0].(int64) > 16383 ||
		fmt.Sprint(got[0][1:]) != "[plpgsql 10 1 1 plpgsql_call_handler plpgsql_inline_handler plpgsql_validator]" {
		t.Errorf("pg_language plpgsql = %v, want the row of plpgsql with its three functions", got)
	}
	got = queryAll(t, dir, `SELECT description FROM pg_description d JOIN pg_language l ON l.oid = d.objoid WHERE d.classoid = 2612 AND l.lanname = 'plpgsql'`)
	if fmt.Sprint(got) != "[[PL/pgSQL procedural language]]" {
		t.Errorf("the comment of plpgsql = %v", got)
	}
	got = queryAll(t, dir, `SELECT proname, pronamespace, prolang, proisstrict, pronargs, hex(proargtypes), prorettype, probin FROM pg_proc WHERE proname LIKE 'plpgsql\_%' ESCAPE '\' ORDER BY 1`)
	var vecs [3]string
	for i, args := range []string{"", "2281", "26"} {
		v, err := oidVector(args)
		if err != nil {
			t.Fatal(err)
		}
		vecs[i] = fmt.Sprintf("%X", v)
	}
	if fmt.Sprint(got) != fmt.Sprintf("[[plpgsql_call_handler 11 13 0 0 %s 2280 $libdir/plpgsql] [plpgsql_inline_handler 11 13 1 1 %s 2278 $libdir/plpgsql] [plpgsql_validator 11 13 1 1 %s 2278 $libdir/plpgsql]]", vecs[0], vecs[1], vecs[2]) {
		t.Errorf("the functions of plpgsql = %v", got)
	}
	got = queryAll(t, dir, `SELECT DISTINCT typeof(procost), typeof(prorows) FROM pg_proc`)
	if fmt.Sprint(got) != "[[real real]]" {
		t.Errorf("the types of procost and prorows in pg_proc = %v, want real", got)
	}
	got = queryAll(t, dir, `SELECT d.classid, d.deptype, d.refclassid, count(*) FROM pg_depend d
		JOIN pg_language l ON d.classid = 2612 AND d.objid = l.oid AND l.lanname = 'plpgsql'
		GROUP BY 1, 2, 3 UNION ALL
		SELECT d.classid, d.deptype, d.refclassid, count(*) FROM pg_depend d JOIN pg_proc p ON d.classid = 1255 AND d.objid = p.oid AND p.proname LIKE 'plpgsql\_%' ESCAPE '\'
		GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`)
	if fmt.Sprint(got) != "[[1255 e 3079 3] [2612 e 3079 1] [2612 n 1255 3]]" {
		t.Errorf("the pg_depend rows of plpgsql = %v", got)
	}
	if n := queryAll(t, dir, `SELECT count(*) FROM pg_language WHERE oid < 12000`)[0][0]; n != int64(3) {
		t.Errorf("pg_language oid < 12000 count = %v, want 3", n)
	}
	got = queryAll(t, dir, `SELECT relname FROM pg_class WHERE relname IN ('pg_available_extensions', 'pg_prepared_xacts') AND relkind = 'v' ORDER BY 1`)
	if fmt.Sprint(got) != "[[pg_available_extensions] [pg_prepared_xacts]]" {
		t.Errorf("the views = %v, want pg_available_extensions and pg_prepared_xacts", got)
	}
}

// initdb leaves an empty WAL, or none.
func TestInitdbLeavesNoWAL(t *testing.T) {
	dir := baselineDB(t)
	if fi, err := os.Stat(filepath.Join(dir, DBFile+"-wal")); err == nil && fi.Size() != 0 {
		t.Errorf("the WAL is %d bytes after initdb, want 0", fi.Size())
	}
}

// checkpoint, the last step of populate, truncates the WAL (the connection is still open, so
// closing it does not do it).
func TestCheckpointTruncatesWAL(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), DBFile)
	db, err := sqlitex.Open(sqlitex.Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	w := db.Writer()
	for _, q := range []string{"CREATE TABLE t (a)", "INSERT INTO t VALUES (1), (2), (3)"} {
		if _, err := w.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if fi, err := os.Stat(path + "-wal"); err != nil || fi.Size() == 0 {
		t.Fatalf("the WAL before the checkpoint: %v, %v; want a non-empty file", fi, err)
	}
	if err := checkpoint(ctx, w); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path + "-wal"); err != nil || fi.Size() != 0 {
		t.Errorf("the WAL after the checkpoint: %v, %v; want an empty file", fi, err)
	}
}

// A database that cannot be filled is removed, with its WAL and shared memory files.
func TestInitdbFailureRemovesFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	errFill := errors.New("filling failed")
	_, err := createWith(dir, "postgres", func(ctx context.Context, db *sqlitex.DB, h *session.Handler, poolSize int, user string) (initResult, error) {
		if err := catalog.Init(ctx, db.Writer(), catalog.InitOptions{Superuser: user}); err != nil {
			return initResult{}, err
		}
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if _, err := os.Stat(filepath.Join(dir, DBFile+suffix)); err != nil {
				t.Errorf("before the failure: %v", err)
			}
		}
		return initResult{}, errFill
	})
	if !errors.Is(err, errFill) {
		t.Fatalf("createWith returned %v, want the error of the fill", err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if _, err := os.Stat(filepath.Join(dir, DBFile+suffix)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s%s after the failure: %v, want it removed", DBFile, suffix, err)
		}
	}
}

// An initdb that allocated an OID of 16384 or more fails; one that stopped lower sets next_oid to 16384.
func TestFinishOIDs(t *testing.T) {
	ctx := context.Background()
	db, err := sqlitex.Open(sqlitex.Options{Path: filepath.Join(t.TempDir(), DBFile)})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	w := db.Writer()
	for _, q := range []string{`CREATE TABLE pqlite_meta (key TEXT PRIMARY KEY NOT NULL, value) WITHOUT ROWID`,
		`INSERT INTO pqlite_meta VALUES ('next_oid', 16385)`} {
		if _, err := w.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := finishOIDs(ctx, w); err == nil || !strings.Contains(err.Error(), "16385") {
		t.Errorf("finishOIDs with next_oid 16385: %v, want an error naming it", err)
	}
	if _, err := w.Exec(ctx, `UPDATE pqlite_meta SET value = 13000`); err != nil {
		t.Fatal(err)
	}
	if err := finishOIDs(ctx, w); err != nil {
		t.Fatal(err)
	}
	r, err := w.Query(ctx, `SELECT value FROM pqlite_meta WHERE key = 'next_oid'`)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	dest := make([]driver.Value, 1)
	if err := r.Next(dest); err != nil || dest[0] != int64(16384) {
		t.Errorf("next_oid = %v (%v), want 16384", dest[0], err)
	}
}

// readyTimeout is the one of tests/harness (server.go:29), which every harness.Start gives initdb
// (R48 of the plan: the bound of TestInitdbTime).
const readyTimeout = 20 * time.Second

func TestInitdbTime(t *testing.T) {
	baselineDB(t)
	t.Logf("initdb took %v; %d of %d statements skipped", baseline.duration, len(baseline.res.skipped), baseline.res.total)
	if baseline.duration >= readyTimeout {
		t.Errorf("initdb took %v, want under %v", baseline.duration, readyTimeout)
	}
}

// Init on two nodes gives the same file, byte for byte: each node of a new cluster makes its own, and a replicated
// change applies only to the rows it was made on.
func TestInitSameFile(t *testing.T) {
	a := baselineDB(t)
	b := t.TempDir()
	if _, _, err := Init(b, "postgres"); err != nil {
		t.Fatal(err)
	}
	fa, err := os.ReadFile(filepath.Join(a, DBFile))
	if err != nil {
		t.Fatal(err)
	}
	fb, err := os.ReadFile(filepath.Join(b, DBFile))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(fa, fb) {
		t.Fatalf("two runs of Init give different files: %d and %d bytes", len(fa), len(fb))
	}
}

// information_schema.views.view_definition is the text of pg_get_viewdef, and NULL for a view that pg_get_viewdef
// refuses (a row comparison with <), so that the view lists every view; pg_get_viewdef itself is 0A000 for it.
func TestInformationSchemaViewDefinition(t *testing.T) {
	src, err := sqlitex.Open(sqlitex.Options{Path: filepath.Join(baselineDB(t), DBFile)})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dir := t.TempDir()
	if _, err := src.Writer().Exec(context.Background(), "VACUUM INTO ?", filepath.Join(dir, DBFile)); err != nil {
		t.Fatal(err)
	}
	_, c := serveDir(t, Config{Dir: dir})
	s2, err := sqlitex.Open(sqlitex.Options{Path: filepath.Join(dir, DBFile)})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	query(t, c, "CREATE TABLE vdt (a int, b text)")
	query(t, c, "CREATE VIEW vdv AS SELECT a FROM vdt WHERE a > 0")
	query(t, c, "CREATE VIEW vdr AS SELECT a FROM vdt WHERE (a, b) < (1, 'x')")
	got := query(t, c, `SELECT table_name || ' ' || coalesce(view_definition, 'NULL')
		FROM information_schema.views WHERE table_name IN ('vdv', 'vdr') ORDER BY table_name`)
	if want := "vdr NULL,vdv  SELECT a\n   FROM vdt\n  WHERE (a > 0);"; got != want {
		t.Errorf("view_definition: %q, want %q", got, want)
	}
	// A view that uses JSON_TABLE is printed, and pqlite_get_viewdef gives the text of pg_get_viewdef.
	query(t, c, `CREATE VIEW vdj AS SELECT a FROM JSON_TABLE(jsonb '[1]', '$[*]' COLUMNS (a int PATH '$')) jt`)
	wantJT := " SELECT a\n   FROM JSON_TABLE(\n            '[1]'::jsonb, '$[*]' AS json_table_path_0\n            COLUMNS (\n                a integer PATH '$'\n            )\n        ) jt;"
	if got := query(t, c, "SELECT pqlite_get_viewdef('vdj'::regclass)"); got != wantJT {
		t.Errorf("pqlite_get_viewdef of a JSON_TABLE view: %q, want %q", got, wantJT)
	}
	if got := query(t, c, "SELECT view_definition FROM information_schema.views WHERE table_name = 'vdj'"); got != wantJT {
		t.Errorf("view_definition of a JSON_TABLE view: %q, want %q", got, wantJT)
	}
	// A JSON_TABLE stored without the names of its columns, as an earlier build wrote it, is refused like the row
	// comparison: NULL in the information schema, which still lists every view.
	query(t, c, `CREATE VIEW vdo AS SELECT * FROM JSON_TABLE(jsonb '[1]', '$[*]' COLUMNS (vdo_col int PATH '$'))`)
	if _, err := s2.Writer().Exec(context.Background(), `UPDATE pg_rewrite SET ev_action = replace(ev_action, ':ColNames ("vdo_col") ', '')
		WHERE ev_class = (SELECT oid FROM pg_class WHERE relname = 'vdo')`); err != nil {
		t.Fatal(err)
	}
	got = query(t, c, `SELECT table_name || ' ' || coalesce(view_definition, 'NULL') FROM information_schema.views
		WHERE table_name IN ('vdo', 'vdr') ORDER BY table_name`)
	if want := "vdo NULL,vdr NULL"; got != want {
		t.Errorf("view_definition of the older JSON_TABLE view: %q, want %q", got, want)
	}
	_, err = c.Exec(context.Background(), "SELECT pg_get_viewdef('vdo'::regclass)").ReadAll()
	if err == nil || !strings.Contains(err.Error(), "pg_get_viewdef of a JSON_TABLE stored by an older pqlite build is not supported in pqlite yet (SQLSTATE 0A000)") {
		t.Errorf("pg_get_viewdef of the older JSON_TABLE view: %v", err)
	}
	_, err = c.Exec(context.Background(), "SELECT pg_get_viewdef('vdr'::regclass)").ReadAll()
	if err == nil || !strings.Contains(err.Error(), "pg_get_viewdef of a row comparison is not supported in pqlite yet (SQLSTATE 0A000)") {
		t.Errorf("pg_get_viewdef of the view: %v", err)
	}
}
