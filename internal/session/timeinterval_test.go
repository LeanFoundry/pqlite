package session

import (
	"context"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestTimeIntervalBinary: time, timetz and interval parameters in binary and binary results go through
// "SELECT $1" in the four combinations of formats, as TestDateTimeBinary does for the other three types. Every
// typmod -1 row of internal/pgtypes/testdata/recv.tsv (recorded from PostgreSQL 18.7) gives the text and the
// canonical bytes, and each bad row gives its error at Bind.
func TestTimeIntervalBinary(t *testing.T) {
	data := readFile(t, "../pgtypes/testdata/recv.tsv")
	s := open(t, nil)
	mustRun(t, s, "SET TimeZone = 'UTC'")
	oids := map[string]uint32{"time": 1083, "timetz": 1266, "interval": 1186}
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
			// interval_out prints a time part of the minimum that interval_in refuses, on 18.7 too.
			if fm[0] == 0 && strings.Contains(text, "-2562047788:00:54.775808") {
				continue
			}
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
	for name, want := range map[string][2]int{"time": {6, 9}, "timetz": {10, 13}, "interval": {21, 7}} {
		if ok[name] != want[0] || bad[name] != want[1] {
			t.Errorf("recv.tsv gave %d good and %d bad %s rows, want %d and %d", ok[name], bad[name], name, want[0], want[1])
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

	// Stored values in binary, as PostgreSQL sends them: 01:02:03.000004, 01:02:03.000004+05:30 (the zone is
	// the seconds west of Greenwich, -19800) and 1 year 2 mons 3 days 04:05:06.000007.
	mustRun(t, s, "CREATE TABLE ti_bin (t time, tz timetz, iv interval)")
	mustParse(t, s, "ins", "INSERT INTO ti_bin VALUES ($1, $2, $3)", 1083, 1266, 1186)
	tm := []byte{0, 0, 0, 0, 0xdd, 0xe8, 0x78, 0xc4}
	tz := []byte{0, 0, 0, 0, 0xdd, 0xe8, 0x78, 0xc4, 0xff, 0xff, 0xb2, 0xa8}
	iv := []byte{0, 0, 0, 3, 0x6c, 0x8b, 0xc0, 0x87, 0, 0, 0, 3, 0, 0, 0, 0x0e}
	if err := s.Bind(ctx, "", "ins", []int16{1}, [][]byte{tm, tz, iv}, nil); err != nil {
		t.Fatal(err)
	}
	mustExec(t, s, "")
	mustSync(t, s)
	if got := fmt.Sprint(mustRun(t, s, "SELECT t, tz, iv FROM ti_bin").sets[0].rows); got != "[[01:02:03.000004 01:02:03.000004+05:30 1 year 2 mons 3 days 04:05:06.000007]]" {
		t.Errorf("stored values: %s", got)
	}
	mustParse(t, s, "sel", "SELECT t, tz, iv FROM ti_bin")
	if err := s.Bind(ctx, "", "sel", nil, nil, []int16{1, 1, 1}); err != nil {
		t.Fatal(err)
	}
	rows, _ := rowsAndTag(t, mustExec(t, s, ""))
	if want := string(tm) + "|" + string(tz) + "|" + string(iv); len(rows) != 1 || rows[0] != want { // rowsAndTag joins columns with |
		t.Errorf("stored values in binary: %q, want %q", rows, want)
	}
}

// TestTimeIntervalCopy: COPY FROM and COPY TO of a table with all six date/time types in text, and the refusal of
// COPY BINARY in both directions.
func TestTimeIntervalCopy(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET TimeZone = 'Europe/Berlin'")
	mustRun(t, s, "CREATE TABLE ti_cp (id int, d date, t time, tt timetz, ts timestamp, tz timestamptz, iv interval)")
	mustFrom(t, s, "COPY ti_cp FROM STDIN", "COPY 4",
		"1\t2024-03-31\t02:30:00\t02:30:00+01\t2024-03-31 02:30:00\t2024-03-31 02:30:00\t1 year 2 mons 3 days 04:05:06.000007\n"+
			"2\tinfinity\t24:00:00\t23:59:59.999999-12\t-infinity\tinfinity\t-infinity\n"+
			"3\t0001-12-31 BC\t00:00:00\t00:00:00+15:59\t0001-12-31 23:59:59.999999 BC\t1900-01-01 00:00:00+01\t-1 days +00:00:01\n"+
			"4\t\\N\t\\N\t\\N\t\\N\t\\N\t\\N\n")
	want := "1\t2024-03-31\t02:30:00\t02:30:00+01\t2024-03-31 02:30:00\t2024-03-31 03:30:00+02\t1 year 2 mons 3 days 04:05:06.000007\n" +
		"2\tinfinity\t24:00:00\t23:59:59.999999-12\t-infinity\tinfinity\t-infinity\n" +
		"3\t0001-12-31 BC\t00:00:00\t00:00:00+15:59\t0001-12-31 23:59:59.999999 BC\t1900-01-01 00:00:00+01\t-1 days +00:00:01\n" +
		"4\t\\N\t\\N\t\\N\t\\N\t\\N\t\\N\n"
	if got := copyOut(t, s, "COPY (SELECT * FROM ti_cp ORDER BY id) TO STDOUT", "COPY 4"); got != want {
		t.Errorf("COPY TO:\n got %q\nwant %q", got, want)
	}
	// The text that COPY TO wrote loads back to the same values.
	mustRun(t, s, "CREATE TABLE ti_cp2 (id int, d date, t time, tt timetz, ts timestamp, tz timestamptz, iv interval)")
	mustFrom(t, s, "COPY ti_cp2 FROM STDIN", "COPY 4", want)
	if got := copyOut(t, s, "COPY (SELECT * FROM ti_cp2 ORDER BY id) TO STDOUT", "COPY 4"); got != want {
		t.Errorf("COPY TO after reload:\n got %q\nwant %q", got, want)
	}
	for _, col := range []string{"t", "tt", "iv"} {
		_, err := runFrom(s, "COPY ti_cp FROM STDIN", copyRow(col, "x"))
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != "22007" || !strings.HasPrefix(pe.Message, "invalid input syntax for type") {
			t.Errorf("a bad %s: %v", col, err)
		}
	}
	for _, sql := range []string{"COPY ti_cp FROM STDIN (FORMAT binary)", "COPY ti_cp TO STDOUT (FORMAT binary)"} {
		c, err := runFrom(s, sql, "")
		wantErr(t, err, "0A000", `COPY format "binary" is not supported in pqlite yet`)
		if c.inBegun {
			t.Errorf("%s: CopyIn was sent", sql)
		}
	}
}

// copyRow is a line for ti_cp whose column col holds v and whose other columns are NULL.
func copyRow(col, v string) string {
	cols := []string{"d", "t", "tt", "ts", "tz", "iv"}
	f := []string{"5"}
	for _, c := range cols {
		if c == col {
			f = append(f, v)
		} else {
			f = append(f, `\N`)
		}
	}
	return strings.Join(f, "\t") + "\n"
}

// TestTimeIntervalKeys: a primary key, a unique column and a foreign key on date, timestamptz, time and timetz
// columns, and the foreign keys between columns of two date/time types, which pqlite refuses.
func TestTimeIntervalKeys(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET TimeZone = 'Asia/Tokyo'")
	mustRun(t, s, "CREATE TABLE tk_p (d date PRIMARY KEY, tz timestamptz UNIQUE, t time UNIQUE, tt timetz UNIQUE, ts timestamp UNIQUE, iv interval UNIQUE)")
	mustRun(t, s, "INSERT INTO tk_p VALUES ('2024-03-10', '2024-03-10 00:00:00+09', '10:00', '10:00+09', '2024-03-10', '1 mon')")
	mustRun(t, s, "CREATE TABLE tk_c (d date REFERENCES tk_p(d), tz timestamptz REFERENCES tk_p(tz), t time REFERENCES tk_p(t), tt timetz REFERENCES tk_p(tt))")
	mustRun(t, s, "INSERT INTO tk_c VALUES ('2024-03-10', '2024-03-09 15:00:00+00', '10:00', '10:00+09')")
	for _, c := range []struct{ col, val, key string }{
		{"d", "'2024-03-11'", "tk_c_d_fkey"},
		{"tz", "'2024-03-10 00:00:00+00'", "tk_c_tz_fkey"},
		{"t", "'10:00:01'", "tk_c_t_fkey"},
		{"tt", "'10:00+00'", "tk_c_tt_fkey"},
	} {
		_, err := run(s, fmt.Sprintf("INSERT INTO tk_c (%s) VALUES (%s)", c.col, c.val))
		wantErr(t, err, pgerr.ForeignKeyViolation, `insert or update on table "tk_c" violates foreign key constraint "`+c.key+`"`)
	}
	_, err := run(s, "DELETE FROM tk_p")
	wantErr(t, err, pgerr.ForeignKeyViolation, `update or delete on table "tk_p" violates foreign key constraint "tk_c_d_fkey" on table "tk_c"`)

	for _, c := range []struct{ ref, key, msg string }{
		{"timestamp REFERENCES tk_p(d)", "d", "foreign keys between columns of types timestamp without time zone and date are not supported in pqlite yet"},
		{"date REFERENCES tk_p(ts)", "ts", "foreign keys between columns of types date and timestamp without time zone are not supported in pqlite yet"},
		{"timestamptz REFERENCES tk_p(ts)", "ts", "foreign keys between columns of types timestamp with time zone and timestamp without time zone are not supported in pqlite yet"},
		{"interval REFERENCES tk_p(iv)", "iv", "foreign keys on columns of type interval are not supported in pqlite yet"},
	} {
		_, err := run(s, "CREATE TABLE tk_bad (x "+c.ref+")")
		wantErr(t, err, pgerr.FeatureNotSupported, c.msg)
	}
	// time and timetz have no equality operator between them, so the key is not a refusal but PostgreSQL's own error.
	_, err = run(s, "CREATE TABLE tk_bad (x timetz REFERENCES tk_p(t))")
	wantErr(t, err, pgerr.DatatypeMismatch, `foreign key constraint "tk_bad_x_fkey" cannot be implemented`)
}
