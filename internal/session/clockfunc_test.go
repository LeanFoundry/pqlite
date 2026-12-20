package session

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestClockFunctions: now() and CURRENT_TIMESTAMP are the transaction start, so they are the same in a block
// and in the defaults of the rows that the block inserts; clock_timestamp() is the time of the call.
func TestClockFunctions(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ck (id int, a timestamptz DEFAULT now(), b timestamptz DEFAULT CURRENT_TIMESTAMP, c timestamp DEFAULT LOCALTIMESTAMP(0), d date DEFAULT CURRENT_DATE)")
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "INSERT INTO ck (id) VALUES (1)")
	time.Sleep(5 * time.Millisecond)
	mustRun(t, s, "INSERT INTO ck (id) VALUES (2)")
	for _, c := range []struct{ sql, want string }{
		{"SELECT count(DISTINCT a) FROM ck", "1"},
		{"SELECT count(*) FROM ck WHERE a = now() AND b = now() AND c = LOCALTIMESTAMP(0) AND d = CURRENT_DATE", "2"},
		{"SELECT now() = transaction_timestamp() AND now() <= statement_timestamp() AND statement_timestamp() <= clock_timestamp()", "t"},
		{"SELECT clock_timestamp() >= now()", "t"},
	} {
		if got := mustRun(t, s, c.sql).sets[0].rows[0][0]; got != c.want {
			t.Errorf("%s = %s, want %s", c.sql, got, c.want)
		}
	}
	// The statement start moves from one statement of the block to the next; the transaction start does not.
	a := mustRun(t, s, "SELECT now(), statement_timestamp()").sets[0].rows[0]
	time.Sleep(3 * time.Millisecond)
	b := mustRun(t, s, "SELECT now(), statement_timestamp()").sets[0].rows[0]
	if a[0] != b[0] || a[1] == b[1] {
		t.Errorf("now() %s then %s, statement_timestamp() %s then %s", a[0], b[0], a[1], b[1])
	}
	mustRun(t, s, "COMMIT")
}

// TestTimestampPrecisionWarning: a precision above 6 is reduced to 6 with a WARNING that points at the
// precision, in a query and in DDL; a plan that warned is not cached, so the next run warns again.
func TestTimestampPrecisionWarning(t *testing.T) {
	s := open(t, nil)
	const q = "SELECT '2024-02-29 13:45:01.123456'::timestamp(7)"
	for i := 0; i < 2; i++ {
		c := mustRun(t, s, q)
		if len(c.notices) != 1 {
			t.Fatalf("run %d: %d notices, want 1", i+1, len(c.notices))
		}
		n := c.notices[0]
		if n.Severity != "WARNING" || n.Code != "22023" || n.Message != "TIMESTAMP(7) precision reduced to maximum allowed, 6" || n.Position != 38 {
			t.Errorf("run %d: notice %s %s %q at %d", i+1, n.Severity, n.Code, n.Message, n.Position)
		}
		if got := c.sets[0].rows[0][0]; got != "2024-02-29 13:45:01.123456" {
			t.Errorf("run %d: value %s", i+1, got)
		}
	}
	c := mustRun(t, s, "SELECT CURRENT_TIMESTAMP(9)")
	if len(c.notices) != 1 || c.notices[0].Message != "TIMESTAMP(9) WITH TIME ZONE precision reduced to maximum allowed, 6" {
		t.Errorf("CURRENT_TIMESTAMP(9): notices %v", c.notices)
	}
	c = mustRun(t, s, "CREATE TABLE tpw (a timestamp(7), b timestamptz(8))")
	if len(c.notices) != 2 || c.notices[0].Message != "TIMESTAMP(7) precision reduced to maximum allowed, 6" ||
		c.notices[1].Message != "TIMESTAMP(8) WITH TIME ZONE precision reduced to maximum allowed, 6" || c.notices[0].Position != 21 {
		t.Errorf("CREATE TABLE: notices %v", c.notices)
	}
	if got := mustRun(t, s, "SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = 'tpw'::regclass AND attnum > 0 ORDER BY attnum").sets[0].rows; got[0][0] != "timestamp(6) without time zone" || got[1][0] != "timestamp(6) with time zone" {
		t.Errorf("column types %v", got)
	}
	_, err := run(s, "SELECT '2024-01-01'::timestamp(-1)")
	wantErr(t, err, "42601", `syntax error at or near "-"`)
}

// TestPgSleepStatementTimeout: pg_sleep ends with the error of the statement timeout, long before the sleep.
func TestPgSleepStatementTimeout(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET statement_timeout = 50")
	start := time.Now()
	_, err := run(s, "SELECT pg_sleep(30)")
	wantErr(t, err, "57014", "canceling statement due to statement timeout")
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("pg_sleep(30) ran %v under a 50 ms timeout", d)
	}
	// An infinite sleep lasts until the cancel.
	start = time.Now()
	_, err = run(s, "SELECT pg_sleep('infinity')")
	wantErr(t, err, "57014", "canceling statement due to statement timeout")
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("pg_sleep('infinity') ran %v under a 50 ms timeout", d)
	}
	mustRun(t, s, "SET statement_timeout = 0")
	if got := mustRun(t, s, "SELECT pg_sleep(0.01)").sets[0].rows[0][0]; got != "" {
		t.Errorf("pg_sleep(0.01) = %q", got)
	}
}

// TestPreparedClockReplan pins a difference from PostgreSQL (docs/differences.md): a statement with the literal
// 'now' is planned again at every Execute, so it reads the start of the transaction of the Execute. PostgreSQL
// folds the literal at Parse time. now() is the Execute-time start in both.
func TestPreparedClockReplan(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET TimeZone = 'UTC'")
	mustParse(t, s, "lit", "SELECT 'now'::timestamptz, now()")
	mustSync(t, s) // the Execute below starts a transaction of its own
	parsed := time.Now().UTC().Truncate(time.Microsecond)
	time.Sleep(20 * time.Millisecond)
	if err := s.Bind(context.Background(), "", "lit", nil, nil, nil); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	row, _ := rowsAndTag(t, mustExec(t, s, ""))
	mustSync(t, s)
	lit, now, _ := strings.Cut(row[0], "|") // the columns of a row are joined with "|"
	at, err := time.Parse("2006-01-02 15:04:05.999999-07", lit)
	if err != nil {
		t.Fatalf("'now' = %q: %v", lit, err)
	}
	if !at.After(parsed.Add(20*time.Millisecond)) || lit != now {
		t.Errorf("'now' = %s, now() = %s, Parse at %s: want 'now' = now(), after Parse + 20 ms", lit, now, parsed.Format(time.RFC3339Nano))
	}
}

// TestPrecisionWarningOnce: a statement that needs the writer is analysed twice, and the client gets one
// WARNING, as from PostgreSQL, in the simple protocol and at Execute.
func TestPrecisionWarningOnce(t *testing.T) {
	const warning = "TIMESTAMP(7) precision reduced to maximum allowed, 6"
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE w (t timestamp)")
	c := mustRun(t, s, "INSERT INTO w VALUES ('2024-01-01'::timestamp(7))")
	if len(c.notices) != 1 || c.notices[0].Message != warning {
		t.Errorf("simple INSERT: notices %v, want one WARNING", c.notices)
	}
	mustParse(t, s, "ins", "INSERT INTO w VALUES ('2024-01-01'::timestamp(7))")
	mustSync(t, s)
	if err := s.Bind(context.Background(), "", "ins", nil, nil, nil); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	c = mustExec(t, s, "")
	mustSync(t, s)
	if len(c.notices) != 1 || c.notices[0].Message != warning {
		t.Errorf("INSERT at Execute: notices %v, want one WARNING", c.notices)
	}
}

// TestPrecisionWarningBeforeError: the WARNING of an analysis that then fails is sent before the error.
func TestPrecisionWarningBeforeError(t *testing.T) {
	s := open(t, nil)
	c, err := run(s, "SELECT 'x'::timestamp(7)")
	wantErr(t, err, "22007", `invalid input syntax for type timestamp: "x"`)
	if len(c.notices) != 1 || c.notices[0].Message != "TIMESTAMP(7) precision reduced to maximum allowed, 6" {
		t.Errorf("notices %v, want the WARNING", c.notices)
	}
}
