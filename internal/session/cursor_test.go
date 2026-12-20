package session

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/spool"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

// formatSink records the format of the columns that a RowDescription announces.
type formatSink struct {
	capture
	formats []int16
	rows    [][][]byte
}

func (f *formatSink) RowDescription(cols []wire.Column) {
	f.capture.RowDescription(cols)
	f.formats = f.formats[:0]
	for _, c := range cols {
		f.formats = append(f.formats, c.Format)
	}
}

func (f *formatSink) DataRow(values [][]byte) error {
	f.rows = append(f.rows, append([][]byte(nil), values...))
	return f.capture.DataRow(values)
}

func TestCursorTagsAndPositions(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE cur_a (a int); INSERT INTO cur_a VALUES (1),(2),(3),(4),(5)`)
	mustRun(t, s, `BEGIN`)
	for _, c := range []struct{ sql, tag, rows string }{
		{`DECLARE c SCROLL CURSOR FOR SELECT a FROM cur_a ORDER BY a`, "DECLARE CURSOR", ""},
		{`FETCH 2 FROM c`, "FETCH 2", "1,2"},
		{`MOVE FORWARD 2 IN c`, "MOVE 2", ""},
		{`FETCH FROM c`, "FETCH 1", "5"},
		{`FETCH FROM c`, "FETCH 0", ""},
		{`FETCH PRIOR FROM c`, "FETCH 1", "5"},
		{`MOVE BACKWARD ALL IN c`, "MOVE 4", ""},
		{`MOVE ABSOLUTE 3 IN c`, "MOVE 1", ""},
		{`FETCH RELATIVE 0 FROM c`, "FETCH 1", "3"},
		{`FETCH ABSOLUTE -2 FROM c`, "FETCH 1", "4"},
		{`FETCH 0 FROM c`, "FETCH 1", "4"},
		{`FETCH FORWARD ALL FROM c`, "FETCH 1", "5"},
		{`CLOSE c`, "CLOSE CURSOR", ""},
		{`DECLARE d CURSOR FOR SELECT 1`, "DECLARE CURSOR", ""},
		{`DECLARE e CURSOR FOR SELECT 1`, "DECLARE CURSOR", ""},
		{`CLOSE ALL`, "CLOSE CURSOR ALL", ""},
	} {
		got := mustRun(t, s, c.sql)
		if len(got.tags) != 1 || got.tags[0] != c.tag {
			t.Errorf("%s: tag %v, want %q", c.sql, got.tags, c.tag)
		}
		var rows []string
		if len(got.sets) > 0 {
			for _, r := range got.sets[0].rows {
				rows = append(rows, strings.Join(r, "|"))
			}
		}
		if strings.Join(rows, ",") != c.rows {
			t.Errorf("%s: rows %v, want %q", c.sql, rows, c.rows)
		}
	}
	mustRun(t, s, `ROLLBACK`)
}

// A cursor keeps no SQLite temp table, which belongs to one connection, and its rows go back to the budget with it.
func TestCursorHoldsNoTempTableAndReleasesBudget(t *testing.T) {
	s := openWith(t, Config{SpoolDir: filepath.Join(t.TempDir(), "spool")}, nil)
	mustRun(t, s, `CREATE TABLE cur_b (a int, b text)`)
	mustRun(t, s, `WITH RECURSIVE t(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM t WHERE n < 3000) INSERT INTO cur_b SELECT n, repeat('x', 200) FROM t`)
	before := s.retain.used
	mustRun(t, s, `BEGIN`)
	mustRun(t, s, `UPDATE cur_b SET b = b WHERE a = 1`) // the transaction takes the writer, whose temp tables the check reads
	mustRun(t, s, `DECLARE big SCROLL CURSOR FOR SELECT a, b FROM cur_b ORDER BY a`)
	if n := tempCursors(t, s.write.Conn); n != 0 {
		t.Errorf("%d temp tables for a cursor, want none", n)
	}
	mustRun(t, s, `DECLARE small CURSOR FOR SELECT a FROM cur_b WHERE a < 5`)
	if s.retain.used <= before {
		t.Errorf("a cursor in memory holds nothing of the budget: %d, was %d", s.retain.used, before)
	}
	// 3000 rows of over 200 bytes do not fit the window of the spool: the rest is in a file, and both ends are reachable.
	if sc := s.sqlCursors["big"]; sc.rows.Len() != 3000 {
		t.Fatalf("the cursor has %d rows, want 3000", sc.rows.Len())
	}
	assertRows(t, rowsText(t, s, `FETCH LAST FROM big`)[:1], [][]string{{"3000", strings.Repeat("x", 200)}})
	assertRows(t, rowsText(t, s, `FETCH ABSOLUTE 1500 FROM big`)[:1], [][]string{{"1500", strings.Repeat("x", 200)}})
	assertRows(t, rowsText(t, s, `FETCH BACKWARD 1 FROM big`)[:1], [][]string{{"1499", strings.Repeat("x", 200)}})
	if files, _ := os.ReadDir(s.spoolDir); len(files) == 0 {
		t.Errorf("no spool file in %s after %d bytes of rows over a window of %d", s.spoolDir, 3000*200, spool.Window)
	}
	mustRun(t, s, `COMMIT`)
	if s.retain.used != before || len(s.sqlCursors) != 0 {
		t.Errorf("after COMMIT the budget holds %d (was %d) and %d cursors stay", s.retain.used, before, len(s.sqlCursors))
	}
	if files, _ := os.ReadDir(s.spoolDir); len(files) != 0 {
		t.Errorf("%d spool files stay after COMMIT", len(files))
	}
	mustRun(t, s, `DECLARE kept CURSOR WITH HOLD FOR SELECT a FROM cur_b ORDER BY a`)
	mustRun(t, s, `CLOSE kept`)
	if s.retain.used != before {
		t.Errorf("after CLOSE the budget holds %d, was %d", s.retain.used, before)
	}
}

// A BINARY cursor sends its rows in binary whatever the FETCH asks for, and its RowDescription says so.
func TestCursorBinary(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `BEGIN; DECLARE b BINARY CURSOR FOR SELECT 258::int4, 'x'::text; DECLARE t CURSOR FOR SELECT 258::int4, 'x'::text`)
	f := &formatSink{}
	if err := s.Simple(context.Background(), `FETCH FROM b`, f); err != nil {
		t.Fatal(err)
	}
	if len(f.formats) != 2 || f.formats[0] != 1 || f.formats[1] != 1 || string(f.rows[0][0]) != "\x00\x00\x01\x02" || string(f.rows[0][1]) != "x" {
		t.Errorf("binary cursor: formats %v, row %q", f.formats, f.rows)
	}
	f = &formatSink{}
	if err := s.Simple(context.Background(), `FETCH FROM t`, f); err != nil {
		t.Fatal(err)
	}
	if f.formats[0] != 0 || string(f.rows[0][0]) != "258" {
		t.Errorf("text cursor: formats %v, row %q", f.formats, f.rows)
	}
}

// FETCH through the extended protocol: Describe of the statement answers the columns of the cursor, and a row limit
// suspends the portal as it does for a query.
func TestCursorExtended(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `BEGIN; DECLARE x CURSOR FOR SELECT 1 AS one, 'a' AS two UNION ALL SELECT 2, 'b' UNION ALL SELECT 3, 'c'`)
	mustParse(t, s, "f", `FETCH 3 FROM x`)
	_, cols, rows, err := s.DescribeStatement(context.Background(), "f")
	if err != nil || !rows || len(cols) != 2 || string(cols[0].Name) != "one" || string(cols[1].Name) != "two" {
		t.Fatalf("Describe: %v, %v, %v", cols, rows, err)
	}
	if err := s.Bind(context.Background(), "p", "f", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	c := &capture{}
	if _, err := s.Execute(context.Background(), "p", 2, c); err != nil {
		t.Fatal(err)
	}
	if len(c.sets) != 1 || len(c.sets[0].rows) != 2 {
		t.Errorf("Execute with a limit of 2 sent %+v", c.sets)
	}
	mustRun(t, s, `ROLLBACK`)
}

// An error of a FETCH fails the cursor, and the savepoint rules drop what a savepoint made.
func TestCursorFailedAndSavepoints(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `BEGIN; DECLARE n NO SCROLL CURSOR FOR SELECT 1 UNION ALL SELECT 2; FETCH 1 FROM n; SAVEPOINT a`)
	_, err := run(s, `FETCH PRIOR FROM n`)
	wantErr(t, err, "55000", "cursor can only scan forward")
	mustRun(t, s, `ROLLBACK TO a`)
	_, err = run(s, `FETCH FROM n`)
	wantErr(t, err, "55000", `portal "n" cannot be run`)
	mustRun(t, s, `ROLLBACK`)

	mustRun(t, s, `BEGIN; SAVEPOINT a; DECLARE m CURSOR FOR SELECT 1; RELEASE a`)
	mustRun(t, s, `FETCH FROM m`)
	mustRun(t, s, `SAVEPOINT b; DECLARE o CURSOR FOR SELECT 1; ROLLBACK TO b`)
	_, err = run(s, `FETCH FROM o`)
	wantErr(t, err, "34000", `cursor "o" does not exist`)
	mustRun(t, s, `ROLLBACK`)
}

// DISCARD ALL closes every cursor, WITH HOLD ones too (PortalHashTableDeleteAll, discard.c:63).
func TestCursorDiscardAll(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `DECLARE d1 CURSOR WITH HOLD FOR SELECT 1`)
	mustRun(t, s, `DISCARD ALL`)
	wantErr(t, errOfRun(s, `FETCH d1`), "34000", `cursor "d1" does not exist`)
}

// PREPARE TRANSACTION after DECLARE ... WITH HOLD fails before it reaches the prepared transactions, as PreCommit_Portals does.
func TestCursorPrepareTransactionHold(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `BEGIN; DECLARE h CURSOR WITH HOLD FOR SELECT 1`)
	wantErr(t, errOfRun(s, `PREPARE TRANSACTION 'x'`), "0A000", "cannot PREPARE a transaction that has created a cursor WITH HOLD")
	mustRun(t, s, `BEGIN; DECLARE n CURSOR FOR SELECT 1`)
	wantErr(t, errOfRun(s, `PREPARE TRANSACTION 'x'`), "55000", "prepared transactions are disabled")
}

func errOfRun(s *Session, sql string) error {
	_, err := run(s, sql)
	return err
}

// A FETCH or MOVE count that does not fit an int4 is a syntax error at the number, as scan.l and gram.y have it.
func TestCursorCountRange(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `BEGIN; DECLARE c SCROLL CURSOR FOR SELECT 1`)
	for _, q := range []string{`FETCH 3000000000 FROM c`, `FETCH FORWARD 2147483648 c`, `FETCH ABSOLUTE 2147483648 c`, `FETCH BACKWARD -2147483649 c`, `MOVE 2147483648 c`} {
		_, err := run(s, q)
		e := errOf(t, err)
		if e.Code != "42601" || !strings.HasPrefix(e.Message, "syntax error at or near") {
			t.Errorf("%s: %s %q, want a syntax error", q, e.Code, e.Message)
		}
		mustRun(t, s, `ROLLBACK; BEGIN; DECLARE c SCROLL CURSOR FOR SELECT 1`)
	}
	mustRun(t, s, `FETCH 2147483647 FROM c`)
}

// A cursor whose rows are in a spool file is read by FETCH ALL, and by a loop that takes a row at a time, with a few
// opens of the file, not one per row.
func TestCursorSpillReadsOpenFewFiles(t *testing.T) {
	s := openWith(t, Config{SpoolDir: t.TempDir()}, nil)
	mustRun(t, s, `
		CREATE FUNCTION csp_loop() RETURNS bigint LANGUAGE plpgsql AS $$
		DECLARE c CURSOR FOR SELECT n, repeat('x', 200) FROM generate_series(1, 3000) n; r record; total bigint := 0;
		BEGIN FOR r IN c LOOP total := total + r.n; END LOOP; RETURN total; END $$;
		CREATE FUNCTION csp_back() RETURNS bigint LANGUAGE plpgsql AS $$
		DECLARE c SCROLL CURSOR FOR SELECT n, repeat('x', 200) FROM generate_series(1, 3000) n; a int; b text; total bigint := 0;
		BEGIN
		  OPEN c; MOVE LAST FROM c;
		  LOOP FETCH PRIOR FROM c INTO a, b; EXIT WHEN NOT FOUND; total := total + a; END LOOP;
		  RETURN total;
		END $$`)
	check := func(what string, f func()) {
		t.Helper()
		before := spool.Opens()
		f()
		got := spool.Opens() - before
		t.Logf("%s: %d opens", what, got)
		if got > 5 {
			t.Errorf("%s opened the spool file %d times, want at most 5", what, got)
		}
	}
	check("FOR over a bound cursor", func() { assertRows(t, rowsText(t, s, `SELECT csp_loop()`), [][]string{{"4501500"}}) })
	check("FETCH PRIOR in a loop", func() { assertRows(t, rowsText(t, s, `SELECT csp_back()`), [][]string{{"4498500"}}) })
	check("FETCH ALL", func() {
		mustRun(t, s, `BEGIN; DECLARE c CURSOR FOR SELECT n, repeat('x', 200) FROM generate_series(1, 3000) n`)
		if got := len(rowsText(t, s, `FETCH ALL FROM c`)); got != 3000 {
			t.Errorf("FETCH ALL gave %d rows, want 3000", got)
		}
		mustRun(t, s, `COMMIT`)
	})
}

// A portal that Bind made and a cursor that DECLARE made share one namespace, as they do in PostgreSQL (CreatePortal): a
// name that one holds is refused to the other.
func TestCursorSharesNamesWithPortals(t *testing.T) {
	s := open(t, nil)
	ctx := context.Background()
	mustRun(t, s, `BEGIN`)
	mustParse(t, s, "q", `SELECT 1`)
	if err := s.Bind(ctx, "c", "q", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := errOfRun(s, `DECLARE c CURSOR FOR SELECT 1`); err == nil || !strings.Contains(err.Error(), `cursor "c" already exists`) {
		t.Fatalf("DECLARE of the name of a portal: %v", err)
	}
	mustRun(t, s, `ROLLBACK; BEGIN; DECLARE d CURSOR FOR SELECT 1`)
	if err := s.Bind(ctx, "d", "q", nil, nil, nil); err == nil || !strings.Contains(err.Error(), `cursor "d" already exists`) {
		t.Fatalf("Bind of the name of a cursor: %v", err)
	}
	mustRun(t, s, `ROLLBACK`)
}

// FETCH of an enum column reads the labels from the catalog that it finds: the cursor kept the number of the label, and a
// cursor WITH HOLD is read after the COMMIT and past other statements.
func TestCursorFetchEnum(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TYPE mood2 AS ENUM ('sad','ok','happy'); CREATE TABLE te (m mood2, a mood2[]); INSERT INTO te VALUES ('ok', '{happy,sad}')`)
	mustRun(t, s, `BEGIN; DECLARE e CURSOR FOR SELECT m, a FROM te`)
	assertRows(t, rowsText(t, s, `FETCH e`), [][]string{{"ok", "{happy,sad}"}})
	mustRun(t, s, `COMMIT; BEGIN; DECLARE h CURSOR WITH HOLD FOR SELECT m FROM te; COMMIT`)
	mustRun(t, s, `SELECT 1`)
	assertRows(t, rowsText(t, s, `FETCH h`), [][]string{{"ok"}})
}
