package session

import (
	"context"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestDateTimeTable: date, timestamp and timestamptz columns store days and microseconds that sort, group and
// de-duplicate as SQLite compares integers, with the infinities at the ends; output follows DateStyle and
// TimeZone.
func TestDateTimeTable(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET TimeZone = 'America/Los_Angeles'")
	mustRun(t, s, "CREATE TABLE dt_t (id int PRIMARY KEY, d date, ts timestamp, tz timestamptz)")
	mustRun(t, s, `INSERT INTO dt_t VALUES
		(1, '2024-03-10', '2024-03-10 02:30:00', '2024-03-10 02:30:00-08'),
		(2, 'infinity', '-infinity', 'infinity'),
		(3, '-infinity', 'infinity', '-infinity'),
		(4, '0044-03-15 BC', '0044-03-15 12:00:00.5 BC', '0044-03-15 12:00:00.5+00 BC'),
		(5, '2000-01-01', '2000-01-01', '2000-01-01 00:00:00+00'),
		(6, NULL, NULL, NULL),
		(7, '2000-01-01', '2000-01-01 00:00:00', '1999-12-31 16:00:00-08')`)
	for _, c := range []struct{ sql, want string }{
		{"SELECT d FROM dt_t ORDER BY d, id", "[[-infinity] [0044-03-15 BC] [2000-01-01] [2000-01-01] [2024-03-10] [infinity] []]"},
		{"SELECT ts FROM dt_t ORDER BY ts DESC NULLS LAST, id", "[[infinity] [2024-03-10 02:30:00] [2000-01-01 00:00:00] [2000-01-01 00:00:00] [0044-03-15 12:00:00.5 BC] [-infinity] []]"},
		{"SELECT tz FROM dt_t ORDER BY tz, id", "[[-infinity] [0044-03-15 04:07:02.5-07:52:58 BC] [1999-12-31 16:00:00-08] [1999-12-31 16:00:00-08] [2024-03-10 03:30:00-07] [infinity] []]"},
		{"SELECT d, count(*) FROM dt_t GROUP BY d ORDER BY d", "[[-infinity 1] [0044-03-15 BC 1] [2000-01-01 2] [2024-03-10 1] [infinity 1] [ 1]]"},
		{"SELECT count(DISTINCT tz), count(DISTINCT ts), min(d), max(d) FROM dt_t", "[[5 5 -infinity infinity]]"},
	} {
		if got := fmt.Sprint(mustRun(t, s, c.sql).sets[0].rows); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.sql, got, c.want)
		}
	}

	// The same stored values print in every DateStyle and TimeZone.
	for _, c := range []struct{ datestyle, zone, want string }{
		{"ISO, MDY", "UTC", "[[2024-03-10 2024-03-10 02:30:00 2024-03-10 10:30:00+00]]"},
		{"SQL, DMY", "Asia/Jakarta", "[[10/03/2024 10/03/2024 02:30:00 10/03/2024 17:30:00 WIB]]"},
		{"Postgres, MDY", "America/New_York", "[[03-10-2024 Sun Mar 10 02:30:00 2024 Sun Mar 10 06:30:00 2024 EDT]]"},
		{"German", "Europe/Berlin", "[[10.03.2024 10.03.2024 02:30:00 10.03.2024 11:30:00 CET]]"},
		{"ISO, YMD", "Asia/Kolkata", "[[2024-03-10 2024-03-10 02:30:00 2024-03-10 16:00:00+05:30]]"},
	} {
		mustRun(t, s, fmt.Sprintf("SET DateStyle = '%s'; SET TimeZone = '%s'", c.datestyle, c.zone))
		if got := fmt.Sprint(mustRun(t, s, "SELECT d, ts, tz FROM dt_t WHERE id = 1").sets[0].rows); got != c.want {
			t.Errorf("DateStyle %s, TimeZone %s: %s, want %s", c.datestyle, c.zone, got, c.want)
		}
	}
	mustRun(t, s, "RESET DateStyle; RESET TimeZone")

	// A primary key and a unique column compare as PostgreSQL does: 'infinity' twice is a duplicate, and so are two
	// spellings of one instant.
	mustRun(t, s, "CREATE TABLE dt_k (d date PRIMARY KEY, tz timestamptz UNIQUE)")
	mustRun(t, s, "INSERT INTO dt_k VALUES ('infinity', '2000-01-01 00:00:00+00'), ('2024-03-10', 'infinity')")
	_, err := run(s, "INSERT INTO dt_k VALUES ('infinity', '1999-12-31 16:00:00-08')")
	wantErr(t, err, pgerr.UniqueViolation, `duplicate key value violates unique constraint "dt_k_pkey"`)
	_, err = run(s, "INSERT INTO dt_k VALUES ('2025-01-01', '1999-12-31 16:00:00-08')")
	if pe := wantErr(t, err, pgerr.UniqueViolation, `duplicate key value violates unique constraint "dt_k_tz_key"`); pe.Detail != "Key (tz)=(2000-01-01 00:00:00+00) already exists." {
		t.Errorf("detail %q", pe.Detail)
	}
	// An input that PostgreSQL refuses.
	_, err = run(s, "INSERT INTO dt_k VALUES ('2023-02-29', NULL)")
	wantErr(t, err, pgerr.DatetimeFieldOverflow, `date/time field value out of range: "2023-02-29"`)

	// A foreign key between columns of one type.
	mustRun(t, s, "CREATE TABLE dt_f (d date REFERENCES dt_k)")
	mustRun(t, s, "INSERT INTO dt_f VALUES ('2024-03-10')")
	_, err = run(s, "INSERT INTO dt_f VALUES ('2024-03-11')")
	wantErr(t, err, pgerr.ForeignKeyViolation, `insert or update on table "dt_f" violates foreign key constraint "dt_f_d_fkey"`)

	// The catalog column that the view pg_roles shows and psql \du reads (initdb creates the view, which this
	// database does not have).
	if got := fmt.Sprint(mustRun(t, s, "SELECT rolname, rolvaliduntil FROM pg_authid WHERE rolname = 'postgres'").sets[0].rows); got != "[[postgres ]]" {
		t.Errorf("pg_authid: %s", got)
	}
}

// TestDateTimeBinary: date, timestamp and timestamptz parameters in binary and binary results go through
// "SELECT $1" in the four combinations of formats. Every typmod -1 row of internal/pgtypes/testdata/recv.tsv
// (recorded from PostgreSQL 18.7) gives the text and the canonical bytes, and each bad row gives its error at Bind.
func TestDateTimeBinary(t *testing.T) {
	data := readFile(t, "../pgtypes/testdata/recv.tsv")
	s := open(t, nil)
	mustRun(t, s, "SET TimeZone = 'UTC'")
	oids := map[string]uint32{"date": 1082, "timestamp": 1114, "timestamptz": 1184}
	ctx := context.Background()
	ok, bad := map[string]int{}, map[string]int{}
	for _, line := range strings.Split(data, "\n") {
		f := strings.Split(line, "\t")
		if len(f) < 6 || oids[f[0]] == 0 || f[1] != "-1" {
			continue
		}
		mustParse(t, s, "", "SELECT $1", oids[f[0]])
		in, err := hex.DecodeString(f[2])
		if err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		if f[3] == "err" {
			bad[f[0]]++
			msg, err := strconv.Unquote(f[5])
			if err != nil {
				t.Fatalf("%s: %v", line, err)
			}
			wantErr(t, s.Bind(ctx, "", "", []int16{1}, [][]byte{in}, nil), f[4], msg)
			continue
		}
		ok[f[0]]++
		text, _ := strconv.Unquote(f[4])
		canon, _ := hex.DecodeString(f[5])
		for _, fm := range [][2]int16{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
			param, want := []byte(text), text
			if fm[0] == 1 {
				param = in
			}
			if fm[1] == 1 {
				want = string(canon)
			}
			if got := bindPass(t, s, param, fm[0], fm[1]); got != want {
				t.Errorf("%s %s with parameter format %d, result format %d: %q, want %q", f[0], f[2], fm[0], fm[1], got, want)
			}
		}
	}
	for name, want := range map[string]int{"date": 10, "timestamp": 11, "timestamptz": 11} {
		if ok[name] != want || bad[name] != 10 {
			t.Errorf("recv.tsv gave %d good and %d bad %s rows, want %d and 10", ok[name], bad[name], name, want)
		}
	}
	for name, oid := range oids {
		mustParse(t, s, "", "SELECT $1", oid)
		for _, fm := range [][2]int16{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
			if got := bindPass(t, s, nil, fm[0], fm[1]); got != "<null>" {
				t.Errorf("NULL %s with parameter format %d, result format %d: %q", name, fm[0], fm[1], got)
			}
		}
	}

	// A stored value in binary: the column of a table, with the time zone of the session.
	mustRun(t, s, "CREATE TABLE dt_bin (d date, ts timestamp, tz timestamptz)")
	mustRun(t, s, "SET TimeZone = 'Asia/Tokyo'")
	mustParse(t, s, "ins", "INSERT INTO dt_bin VALUES ($1, $2, $3)", 1082, 1114, 1184)
	// 2000-01-02, 2000-01-02 00:00:00.000001 and 2000-01-01 00:00:00 UTC, as PostgreSQL sends them.
	if err := s.Bind(ctx, "", "ins", []int16{1}, [][]byte{{0, 0, 0, 1}, {0, 0, 0, 0x14, 0x1d, 0xd7, 0x60, 1}, {0, 0, 0, 0, 0, 0, 0, 0}}, nil); err != nil {
		t.Fatal(err)
	}
	mustExec(t, s, "")
	mustSync(t, s)
	if got := fmt.Sprint(mustRun(t, s, "SELECT d, ts, tz FROM dt_bin").sets[0].rows); got != "[[2000-01-02 2000-01-02 00:00:00.000001 2000-01-01 09:00:00+09]]" {
		t.Errorf("stored values: %s", got)
	}
	mustParse(t, s, "sel", "SELECT d, ts, tz FROM dt_bin")
	if err := s.Bind(ctx, "", "sel", nil, nil, []int16{1, 1, 1}); err != nil {
		t.Fatal(err)
	}
	rows, _ := rowsAndTag(t, mustExec(t, s, ""))
	if len(rows) != 1 || rows[0] != "\x00\x00\x00\x01|\x00\x00\x00\x14\x1d\xd7\x60\x01|\x00\x00\x00\x00\x00\x00\x00\x00" { // rowsAndTag joins columns with |
		t.Errorf("stored values in binary: %q", rows)
	}
}

// TestDateTimeCopy: COPY FROM and COPY TO of the three types in text, with the infinities, BC dates, a time zone
// in the input and a DateStyle, and the refusal of the binary format, which no type has yet.
func TestDateTimeCopy(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET TimeZone = 'Europe/Berlin'")
	mustRun(t, s, "CREATE TABLE dt_cp (id int, d date, ts timestamp, tz timestamptz)")
	mustFrom(t, s, "COPY dt_cp FROM STDIN", "COPY 5",
		"1\t2024-03-31\t2024-03-31 02:30:00\t2024-03-31 02:30:00\n"+
			"2\tinfinity\t-infinity\t2024-03-31 00:30:00+00\n"+
			"3\t0001-12-31 BC\t0001-12-31 23:59:59.999999 BC\t1900-01-01 00:00:00+01\n"+
			"4\t\\N\t\\N\t\\N\n"+
			"5\tJanuary 8, 1999\t1999-01-08 04:05:06.789\t1999-01-08 04:05:06.789 PST\n")
	want := "1\t2024-03-31\t2024-03-31 02:30:00\t2024-03-31 03:30:00+02\n" +
		"2\tinfinity\t-infinity\t2024-03-31 01:30:00+01\n" +
		"3\t0001-12-31 BC\t0001-12-31 23:59:59.999999 BC\t1900-01-01 00:00:00+01\n" +
		"4\t\\N\t\\N\t\\N\n" +
		"5\t1999-01-08\t1999-01-08 04:05:06.789\t1999-01-08 13:05:06.789+01\n"
	if got := copyOut(t, s, "COPY (SELECT * FROM dt_cp ORDER BY id) TO STDOUT", "COPY 5"); got != want {
		t.Errorf("COPY TO:\n got %q\nwant %q", got, want)
	}
	// The text that COPY TO wrote loads back to the same values, under another DateStyle.
	mustRun(t, s, "CREATE TABLE dt_cp2 (id int, d date, ts timestamp, tz timestamptz)")
	mustFrom(t, s, "COPY dt_cp2 FROM STDIN", "COPY 5", want)
	mustRun(t, s, "SET DateStyle = 'SQL, DMY'")
	if got := copyOut(t, s, "COPY (SELECT * FROM dt_cp2 ORDER BY id) TO STDOUT", "COPY 5"); got !=
		"1\t31/03/2024\t31/03/2024 02:30:00\t31/03/2024 03:30:00 CEST\n"+
			"2\tinfinity\t-infinity\t31/03/2024 01:30:00 CET\n"+
			"3\t31/12/0001 BC\t31/12/0001 23:59:59.999999 BC\t01/01/1900 00:00:00 CET\n"+
			"4\t\\N\t\\N\t\\N\n"+
			"5\t08/01/1999\t08/01/1999 04:05:06.789\t08/01/1999 13:05:06.789 CET\n" {
		t.Errorf("COPY TO under SQL, DMY: %q", got)
	}
	mustRun(t, s, "RESET DateStyle")
	_, err := runFrom(s, "COPY dt_cp FROM STDIN", "6\t2023-02-29\t\\N\t\\N\n")
	wantWhere(t, err, "22008", `date/time field value out of range: "2023-02-29"`, `COPY dt_cp, line 1, column d: "2023-02-29"`)
	_, err = runFrom(s, "COPY dt_cp FROM STDIN", "6\t\\N\t2024-13-01 00:00:00\t\\N\n")
	wantWhere(t, err, "22008", `date/time field value out of range: "2024-13-01 00:00:00"`, `COPY dt_cp, line 1, column ts: "2024-13-01 00:00:00"`)
	for _, format := range []string{"csv", "binary"} {
		c, err := runFrom(s, "COPY dt_cp FROM STDIN (FORMAT "+format+")", "1\t1\t1\t1\n")
		wantErr(t, err, "0A000", `COPY format "`+format+`" is not supported in pqlite yet`)
		if c.inBegun {
			t.Errorf("%s: CopyIn was sent", format)
		}
	}
}

// TestDateTimeClockPlanCache: a literal that reads the clock is folded into the plan with the time of the
// transaction, so the plan is not cached; the literal of a fixed date is.
func TestDateTimeClockPlanCache(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET TimeZone = 'UTC'")
	one := func(sql string) string {
		t.Helper()
		return mustRun(t, s, sql).sets[0].rows[0][0]
	}
	before := s.plans.Len()
	one("SELECT '2000-01-01'::date")
	one("SELECT '2000-01-01'::date")
	if s.plans.Len() != before+1 || s.plans.Hits() == 0 {
		t.Fatalf("a fixed literal: %d plans (%d before), %d hits, want one plan and a hit", s.plans.Len(), before, s.plans.Hits())
	}
	before = s.plans.Len()
	for _, lit := range []string{"'now'::timestamptz", "'now'::timestamp", "'today'::date", "'tomorrow'::date", "'yesterday'::timestamp"} {
		hits := s.plans.Hits()
		one("SELECT " + lit)
		one("SELECT " + lit)
		if s.plans.Len() != before || s.plans.Hits() != hits {
			t.Errorf("SELECT %s was cached: %d plans (%d before), %d hits (%d before)", lit, s.plans.Len(), before, s.plans.Hits(), hits)
		}
	}
	// A new transaction has a new start time, which the same text must show; the old plan is not served.
	first := one("SELECT 'now'::timestamptz")
	time.Sleep(3 * time.Millisecond)
	if second := one("SELECT 'now'::timestamptz"); second == first {
		t.Errorf("'now' is %s in two transactions", first)
	}
	// Inside one transaction it does not move.
	mustRun(t, s, "BEGIN")
	a := one("SELECT 'now'::timestamptz")
	time.Sleep(3 * time.Millisecond)
	if b := one("SELECT 'now'::timestamptz"); a != b {
		t.Errorf("'now' moved inside a transaction: %s then %s", a, b)
	}
	mustRun(t, s, "COMMIT")
	// The extended protocol caches by the statement text too: Parse once, Execute in two transactions.
	mustParse(t, s, "now", "SELECT 'now'::timestamptz")
	ext := func() string {
		t.Helper()
		if err := s.Bind(context.Background(), "", "now", nil, nil, nil); err != nil {
			t.Fatalf("Bind: %v", err)
		}
		rows, _ := rowsAndTag(t, mustExec(t, s, ""))
		mustSync(t, s)
		return rows[0]
	}
	e1 := ext()
	time.Sleep(3 * time.Millisecond)
	if e2 := ext(); e2 == e1 {
		t.Errorf("'now' is %s in two transactions of the extended protocol", e1)
	}
	// A plan cached before a clock literal ran is not marked by it: the flag is reset for every plan.
	one("SELECT 'today'::date")
	one("SELECT '2001-01-01'::date")
	hits := s.plans.Hits()
	one("SELECT '2001-01-01'::date")
	if s.plans.Hits() != hits+1 {
		t.Errorf("a fixed literal after a clock literal was not cached")
	}
}

// TestTimeClockPlanCache: a timetz literal without a date takes the offset of the zone on the current date
// (DecodeTimeOnly), and 'now' is the time of the transaction, so those plans are not cached; a time literal,
// and a timetz with its zone, need no date and are. LOCALTIME is read when the plan runs and moves with the
// transaction.
func TestTimeClockPlanCache(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET TimeZone = 'UTC'")
	one := func(sql string) string {
		t.Helper()
		return mustRun(t, s, sql).sets[0].rows[0][0]
	}
	for _, lit := range []string{"'13:45'::time", "'13:45+01'::timetz"} {
		before, hits := s.plans.Len(), s.plans.Hits()
		one("SELECT " + lit)
		one("SELECT " + lit)
		if s.plans.Len() != before+1 || s.plans.Hits() != hits+1 {
			t.Errorf("SELECT %s: %d plans (%d before), %d hits (%d before), want one plan and a hit", lit, s.plans.Len(), before, s.plans.Hits(), hits)
		}
	}
	for _, lit := range []string{"'13:45'::timetz", "'now'::time", "'now'::timetz"} {
		before, hits := s.plans.Len(), s.plans.Hits()
		one("SELECT " + lit)
		one("SELECT " + lit)
		if s.plans.Len() != before || s.plans.Hits() != hits {
			t.Errorf("SELECT %s was cached: %d plans (%d before), %d hits (%d before)", lit, s.plans.Len(), before, s.plans.Hits(), hits)
		}
	}
	first := one("SELECT 'now'::time")
	time.Sleep(3 * time.Millisecond)
	if second := one("SELECT 'now'::time"); second == first {
		t.Errorf("'now'::time is %s in two transactions", first)
	}
	first = one("SELECT LOCALTIME")
	time.Sleep(3 * time.Millisecond)
	if second := one("SELECT LOCALTIME"); second == first {
		t.Errorf("LOCALTIME is %s in two transactions", first)
	}
	mustRun(t, s, "BEGIN")
	a := one("SELECT LOCALTIME")
	time.Sleep(3 * time.Millisecond)
	if b := one("SELECT LOCALTIME"); a != b {
		t.Errorf("LOCALTIME moved inside a transaction: %s then %s", a, b)
	}
	mustRun(t, s, "COMMIT")
}

// TestTimetzWideZone: AT TIME ZONE with an interval or a POSIX name, and an input with a DST modifier, store a
// zone beyond 16 hours, which timetz_out prints (date.c:3205, :3171).
func TestTimetzWideZone(t *testing.T) {
	s := open(t, nil)
	for _, c := range []struct{ sql, want string }{
		{"SELECT '12:00+00'::timetz AT TIME ZONE interval '20 hours'", "08:00:00+20"},
		{"SELECT '12:00+00'::timetz AT TIME ZONE 'UTC+20'", "16:00:00-20"},
		{"SELECT '12:00 +15:00 DST'::timetz", "12:00:00+16"},
		{"SELECT ('12:00+15:59'::timetz AT TIME ZONE interval '-596523 hours -14 minutes -7 seconds')::time", "23:15:09"},
	} {
		if got := mustRun(t, s, c.sql).sets[0].rows[0][0]; got != c.want {
			t.Errorf("%s = %q, want %q", c.sql, got, c.want)
		}
	}
}
