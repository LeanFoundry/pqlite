package session

import (
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	oidBool = 16
	oidInt8 = 20
	oidInt4 = 23
	oidText = 25
)

func TestSelectLiterals(t *testing.T) {
	for _, c := range []struct {
		sql   string
		cols  string // names joined by ","
		oids  []uint32
		row   string // values joined by "|"; NULL is "<null>"
		nulls []bool
	}{
		{"SELECT 1", "?column?", []uint32{oidInt4}, "1", nil},
		{"SELECT 'a'", "?column?", []uint32{oidText}, "a", nil},
		{"SELECT 'it''s'", "?column?", []uint32{oidText}, "it's", nil},
		{"SELECT 1 AS one, 'x' y, true, false", "one,y,?column?,?column?", []uint32{oidInt4, oidText, oidBool, oidBool}, "1|x|t|f", nil},
		{"SELECT NULL", "?column?", []uint32{oidText}, "", []bool{true}},
		{"SELECT 1 AS \"X y\"", "X y", []uint32{oidInt4}, "1", nil},
		{"SELECT 2147483647, 2147483648, -2147483648, -2147483649", "?column?,?column?,?column?,?column?",
			[]uint32{oidInt4, oidInt8, oidInt4, oidInt8}, "2147483647|2147483648|-2147483648|-2147483649", nil},
		{"SELECT 9223372036854775807, -9223372036854775807", "?column?,?column?", []uint32{oidInt8, oidInt8}, "9223372036854775807|-9223372036854775807", nil},
		{"SELECT 1 + 2 * 3, (1 + 2) * 3, 10 - 4 - 3", "?column?,?column?,?column?", []uint32{oidInt4, oidInt4, oidInt4}, "7|9|3", nil},
		{"SELECT 7 / 2, -7 / 2, 7 % 3, -7 % 3, 7 % -3", "?column?,?column?,?column?,?column?,?column?",
			[]uint32{oidInt4, oidInt4, oidInt4, oidInt4, oidInt4}, "3|-3|1|-1|1", nil},
		{"SELECT 1 + 2147483648, 2147483647 + (1 + 2147483648)", "?column?,?column?", []uint32{oidInt8, oidInt8}, "2147483649|4294967296", nil},
		{"SELECT -(2 + 3), + 4, - -4", "?column?,?column?,?column?", []uint32{oidInt4, oidInt4, oidInt4}, "-5|4|4", nil},
		{"SELECT current_setting('work_mem')", "current_setting", []uint32{oidText}, "4MB", nil},
		{"SELECT current_setting('nosuch', true), set_config('application_name', 'x', false)", "current_setting,set_config",
			[]uint32{oidText, oidText}, "|x", []bool{true, false}},
		{"SELECT", "", nil, "", nil},
	} {
		t.Run(c.sql, func(t *testing.T) {
			s := open(t, nil)
			cap, err := run(s, c.sql)
			if err != nil {
				t.Fatal(err)
			}
			if len(cap.sets) != 1 || len(cap.sets[0].rows) != 1 {
				t.Fatalf("sets = %+v", cap.sets)
			}
			rs := cap.sets[0]
			if got := strings.Join(rs.cols, ","); got != c.cols {
				t.Errorf("columns %q, want %q", got, c.cols)
			}
			if len(rs.oids) != len(c.oids) {
				t.Errorf("oids %v, want %v", rs.oids, c.oids)
			}
			for i := range c.oids {
				if i < len(rs.oids) && rs.oids[i] != c.oids[i] {
					t.Errorf("column %d has type OID %d, want %d", i, rs.oids[i], c.oids[i])
				}
			}
			if got := strings.Join(rs.rows[0], "|"); got != c.row {
				t.Errorf("row %q, want %q", got, c.row)
			}
			for i, want := range c.nulls {
				if rs.nils[0][i] != want {
					t.Errorf("column %d NULL = %v, want %v", i, rs.nils[0][i], want)
				}
			}
			if len(cap.tags) != 1 || cap.tags[0] != "SELECT 1" {
				t.Errorf("tags %v, want [SELECT 1]", cap.tags)
			}
		})
	}
}

func TestSelectArithmeticErrors(t *testing.T) {
	for _, c := range []struct{ sql, code, msg string }{
		{"SELECT 1/0", "22012", "division by zero"},
		{"SELECT 1 % 0", "22012", "division by zero"},
		{"SELECT 2147483648 / 0", "22012", "division by zero"},
		{"SELECT 1 + 2 / (3 - 3)", "22012", "division by zero"},
		{"SELECT 2147483647 + 1", "22003", "integer out of range"},
		{"SELECT -2147483648 - 1", "22003", "integer out of range"},
		{"SELECT 65536 * 32768", "22003", "integer out of range"},
		{"SELECT -2147483648 / -1", "22003", "integer out of range"},
		{"SELECT - (2147483647 + 1 - 1)", "22003", "integer out of range"},
		{"SELECT 9223372036854775807 + 1", "22003", "bigint out of range"},
		{"SELECT -9223372036854775807 - 2", "22003", "bigint out of range"},
		{"SELECT 4294967296 * 4294967296", "22003", "bigint out of range"},
	} {
		_, err := run(open(t, nil), c.sql)
		wantErr(t, err, c.code, c.msg)
	}
	// The int4 minimum modulo -1 is 0, not an error.
	c := mustRun(t, open(t, nil), "SELECT -2147483648 % -1")
	if got := c.sets[0].rows[0][0]; got != "0" {
		t.Errorf("-2147483648 %% -1 = %s, want 0", got)
	}
}

// Statements the phase-1 literal evaluator refused give PostgreSQL's result now: rows, or the error
// of the analyzer or the rewriter. A want that starts with "ERR " is "ERR code message"; the rows of a
// result are joined by ";" in sorted order, because UNION has no order.
func TestSelectBeyondTheOldLiteralSubset(t *testing.T) {
	for _, c := range []struct{ sql, want string }{
		{"SELECT 1.5", "1.5"},
		{"SELECT 9223372036854775808", "9223372036854775808"},
		{"SELECT 'a' || 'b'", "ab"},
		{"SELECT 1::int", "1"},
		{"SELECT x", `ERR 42703 column "x" does not exist`},
		{"SELECT NULL + 1", "<null>"},
		{"SELECT 1 FROM t", `ERR 42P01 relation "t" does not exist`},
		{"SELECT 1 WHERE true", "1"},
		{"SELECT 1 ORDER BY 1", "1"},
		{"SELECT 1 LIMIT 1", "1"},
		{"SELECT DISTINCT 1", "1"},
		{"SELECT 1 UNION SELECT 2", "1;2"},
		{"VALUES (1)", "1"},
		{"SELECT 1 INTO t UNION SELECT 2", "ERR 0A000 SELECT ... INTO is not supported in pqlite yet"},
		{"SELECT 1 FOR UPDATE", "1"},
		{"SELECT * FROM pg_class", "ERR 0A000 type aclitem[] is not supported in pqlite yet"}, // pg_class.relacl; PostgreSQL returns the rows
		{"SELECT current_setting()", "ERR 42883 function current_setting() does not exist"},
		{"SELECT current_setting(1)", "ERR 42883 function current_setting(integer) does not exist"},
		{"SELECT set_config('a', 1, false)", "ERR 42883 function set_config(unknown, integer, boolean) does not exist"},
		{"SELECT nosuch(1)", "ERR 42883 function nosuch(integer) does not exist"},
		{"SELECT pg_catalog.current_setting('work_mem')", "4MB"},
		{"SELECT 1 < 2", "t"},
	} {
		t.Run(c.sql, func(t *testing.T) {
			got, err := run(open(t, nil), c.sql)
			if strings.HasPrefix(c.want, "ERR ") {
				code, msg, _ := strings.Cut(strings.TrimPrefix(c.want, "ERR "), " ")
				wantErr(t, err, code, msg)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var rows []string
			for _, r := range got.sets[0].rows {
				rows = append(rows, strings.Join(r, "|"))
			}
			for i, null := range got.sets[0].nils {
				if len(null) == 1 && null[0] {
					rows[i] = "<null>"
				}
			}
			slices.Sort(rows)
			if g := strings.Join(rows, ";"); g != c.want {
				t.Errorf("rows %q, want %q", g, c.want)
			}
		})
	}
}

// stepResult is what one query string did: its tags, the notices as
// "SEVERITY CODE message", the error as "CODE message" and the status after it.
type stepResult struct {
	tags    string
	notices string
	err     string
	status  byte
}

func step(t *testing.T, s *Session, sql string) stepResult {
	t.Helper()
	c, err := run(s, sql)
	r := stepResult{tags: strings.Join(c.tags, ","), status: s.TxStatus()}
	var ns []string
	for _, n := range c.notices {
		ns = append(ns, n.Severity+" "+n.Code+" "+n.Message)
	}
	r.notices = strings.Join(ns, ";")
	if err != nil {
		pe := errOf(t, err)
		r.err = pe.Code + " " + pe.Message
	}
	return r
}

const aborted = "25P02 current transaction is aborted, commands ignored until end of transaction block"

func TestTransactionCommands(t *testing.T) {
	for _, c := range []struct {
		name  string
		steps []string
		want  []stepResult
	}{
		{"begin commit", []string{"BEGIN", "SELECT 1", "COMMIT"}, []stepResult{
			{"BEGIN", "", "", 'T'}, {"SELECT 1", "", "", 'T'}, {"COMMIT", "", "", 'I'}}},
		{"begin rollback", []string{"BEGIN", "ROLLBACK"}, []stepResult{{"BEGIN", "", "", 'T'}, {"ROLLBACK", "", "", 'I'}}},
		{"spellings", []string{"START TRANSACTION", "END", "BEGIN TRANSACTION", "ABORT", "BEGIN WORK", "COMMIT WORK", "BEGIN", "ROLLBACK TRANSACTION"}, []stepResult{
			{"START TRANSACTION", "", "", 'T'}, {"COMMIT", "", "", 'I'}, {"BEGIN", "", "", 'T'}, {"ROLLBACK", "", "", 'I'},
			{"BEGIN", "", "", 'T'}, {"COMMIT", "", "", 'I'}, {"BEGIN", "", "", 'T'}, {"ROLLBACK", "", "", 'I'}}},
		{"error in a transaction", []string{"BEGIN", "SELECT 1/0", "SELECT 1", "SELECT 1/0", "ROLLBACK", "SELECT 1"}, []stepResult{
			{"BEGIN", "", "", 'T'}, {"", "", "22012 division by zero", 'E'}, {"", "", aborted, 'E'}, {"", "", aborted, 'E'},
			{"ROLLBACK", "", "", 'I'}, {"SELECT 1", "", "", 'I'}}},
		{"commit of a failed transaction rolls back", []string{"BEGIN", "SELECT 1/0", "COMMIT"}, []stepResult{
			{"BEGIN", "", "", 'T'}, {"", "", "22012 division by zero", 'E'}, {"ROLLBACK", "", "", 'I'}}},
		{"begin in a failed transaction", []string{"BEGIN", "SELECT 1/0", "BEGIN", "END"}, []stepResult{
			{"BEGIN", "", "", 'T'}, {"", "", "22012 division by zero", 'E'}, {"", "", aborted, 'E'}, {"ROLLBACK", "", "", 'I'}}},
		{"syntax error in a transaction", []string{"BEGIN", "SELEC 1", "COMMIT"}, []stepResult{
			{"BEGIN", "", "", 'T'}, {"", "", `42601 syntax error at or near "SELEC"`, 'E'}, {"ROLLBACK", "", "", 'I'}}},
		{"unsupported statement in a transaction", []string{"BEGIN", "ALTER COLLATION t RENAME TO u", "ROLLBACK"}, []stepResult{
			{"BEGIN", "", "", 'T'}, {"", "", "0A000 ALTER COLLATION ... RENAME is not supported in pqlite yet", 'E'}, {"ROLLBACK", "", "", 'I'}}},
		{"begin inside a transaction", []string{"BEGIN", "BEGIN", "COMMIT"}, []stepResult{
			{"BEGIN", "", "", 'T'}, {"BEGIN", "WARNING 25001 there is already a transaction in progress", "", 'T'}, {"COMMIT", "", "", 'I'}}},
		{"commit outside a transaction", []string{"COMMIT", "END"}, []stepResult{
			{"COMMIT", "WARNING 25P01 there is no transaction in progress", "", 'I'}, {"COMMIT", "WARNING 25P01 there is no transaction in progress", "", 'I'}}},
		{"rollback outside a transaction", []string{"ROLLBACK", "ABORT"}, []stepResult{
			{"ROLLBACK", "WARNING 25P01 there is no transaction in progress", "", 'I'}, {"ROLLBACK", "WARNING 25P01 there is no transaction in progress", "", 'I'}}},
		{"set local outside a transaction", []string{"SET LOCAL application_name = 'x'", "BEGIN", "SET LOCAL application_name = 'y'", "COMMIT"}, []stepResult{
			{"SET", "WARNING 25P01 SET LOCAL can only be used in transaction blocks", "", 'I'}, {"BEGIN", "", "", 'T'}, {"SET", "", "", 'T'}, {"COMMIT", "", "", 'I'}}},
		{"transaction options", []string{"BEGIN ISOLATION LEVEL SERIALIZABLE", "BEGIN READ ONLY", "START TRANSACTION READ WRITE", "COMMIT"}, []stepResult{
			{"BEGIN", "", "", 'T'}, {"BEGIN", "WARNING 25001 there is already a transaction in progress", "", 'T'},
			{"START TRANSACTION", "WARNING 25001 there is already a transaction in progress", "", 'T'}, {"COMMIT", "", "", 'I'}}},
		{"unsupported transaction statements", []string{"COMMIT AND CHAIN"}, []stepResult{
			{"", "", "0A000 COMMIT AND CHAIN is not supported in pqlite yet", 'I'}}},
		{"savepoint outside a transaction", []string{"SAVEPOINT a"}, []stepResult{
			{"", "", "25P01 SAVEPOINT can only be used in transaction blocks", 'I'}}},
		{"prepare transaction outside a transaction", []string{"PREPARE TRANSACTION 'x'"}, []stepResult{
			{"ROLLBACK", "WARNING 25P01 there is no transaction in progress", "", 'I'}}},
		{"several statements in one string", []string{"SELECT 1; SELECT 'a'", "SELECT 1; SELECT 1/0; SELECT 2", "SELECT 3"}, []stepResult{
			{"SELECT 1,SELECT 1", "", "", 'I'}, {"SELECT 1", "", "22012 division by zero", 'I'}, {"SELECT 1", "", "", 'I'}}},
		{"begin inside a string", []string{"SELECT 1; BEGIN; SELECT 2", "COMMIT", "BEGIN; SELECT 1; COMMIT", "BEGIN; COMMIT; SELECT 1"}, []stepResult{
			{"SELECT 1,BEGIN,SELECT 1", "", "", 'T'}, {"COMMIT", "", "", 'I'},
			{"BEGIN,SELECT 1,COMMIT", "", "", 'I'}, {"BEGIN,COMMIT,SELECT 1", "", "", 'I'}}},
		{"commit inside a string", []string{"SELECT 1; COMMIT; SELECT 2", "SELECT 1; ROLLBACK"}, []stepResult{
			{"SELECT 1,COMMIT,SELECT 1", "WARNING 25P01 there is no transaction in progress", "", 'I'},
			{"SELECT 1,ROLLBACK", "WARNING 25P01 there is no transaction in progress", "", 'I'}}},
		{"set local in a string", []string{"SET LOCAL application_name = 'x'; SELECT 1"}, []stepResult{{"SET,SELECT 1", "", "", 'I'}}},
		{"error in a string inside a transaction", []string{"BEGIN", "SELECT 1; SELECT 1/0; SELECT 2", "ROLLBACK"}, []stepResult{
			{"BEGIN", "", "", 'T'}, {"SELECT 1", "", "22012 division by zero", 'E'}, {"ROLLBACK", "", "", 'I'}}},
		{"client_min_messages filters warnings", []string{"SET client_min_messages = 'ERROR'", "COMMIT", "SET client_min_messages = warning", "COMMIT"}, []stepResult{
			{"SET", "", "", 'I'}, {"COMMIT", "", "", 'I'},
			{"SET", "", "", 'I'}, {"COMMIT", "WARNING 25P01 there is no transaction in progress", "", 'I'}}},
		{"invalid UTF-8", []string{"BEGIN", "SELECT 1 -- \xff", "ROLLBACK", "SELECT 'x\xc3'", "SELECT 1 /* \xe2\x82 */"}, []stepResult{
			{"BEGIN", "", "", 'T'}, {"", "", "22021 invalid byte sequence for encoding \"UTF8\": 0xff", 'E'}, {"ROLLBACK", "", "", 'I'},
			{"", "", "22021 invalid byte sequence for encoding \"UTF8\": 0xc3 0x27", 'I'},
			{"", "", "22021 invalid byte sequence for encoding \"UTF8\": 0xe2 0x82 0x20", 'I'}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := open(t, nil)
			for i, sql := range c.steps {
				if got := step(t, s, sql); got != c.want[i] {
					t.Errorf("%s:\n got  %+v\n want %+v", sql, got, c.want[i])
				}
			}
		})
	}
}

// A string with several statements is one transaction: an error undoes the
// settings its earlier statements made, and COMMIT or ROLLBACK inside it
// ends that transaction only.
func TestImplicitTransactionSettings(t *testing.T) {
	s := open(t, nil)
	if _, err := run(s, "SET application_name = 'x'; SELECT 1/0"); err == nil {
		t.Fatal("no error")
	}
	if got := show(t, s, "application_name"); got != "" {
		t.Errorf("application_name = %q after the failed string, want empty", got)
	}
	mustRun(t, s, "SET application_name = 'a'; ROLLBACK")
	if got := show(t, s, "application_name"); got != "" {
		t.Errorf("application_name = %q after ROLLBACK in a string, want empty", got)
	}
	if _, err := run(s, "SET application_name = 'b'; COMMIT; SET application_name = 'c'; SELECT 1/0"); err == nil {
		t.Fatal("no error")
	}
	if got := show(t, s, "application_name"); got != "b" {
		t.Errorf("application_name = %q, want b: the error undoes only the SET after COMMIT", got)
	}
	mustRun(t, s, "BEGIN; SET application_name = 'd'")
	mustRun(t, s, "ROLLBACK")
	if got := show(t, s, "application_name"); got != "b" {
		t.Errorf("application_name = %q after ROLLBACK, want b", got)
	}
}

func TestIdleTimeout(t *testing.T) {
	s := open(t, nil)
	if d, _ := s.IdleTimeout(); d != 0 {
		t.Errorf("IdleTimeout outside a transaction = %v, want 0", d)
	}
	mustRun(t, s, "SET idle_in_transaction_session_timeout = '2s'")
	if d, _ := s.IdleTimeout(); d != 0 {
		t.Errorf("IdleTimeout outside a transaction = %v, want 0", d)
	}
	mustRun(t, s, "BEGIN")
	if d, _ := s.IdleTimeout(); d != 2*time.Second {
		t.Errorf("IdleTimeout in a transaction = %v, want 2s", d)
	}
	run(s, "SELECT 1/0")
	if d, _ := s.IdleTimeout(); d != 2*time.Second {
		t.Errorf("IdleTimeout in a failed transaction = %v, want 2s", d)
	}
	mustRun(t, s, "ROLLBACK")
	if d, _ := s.IdleTimeout(); d != 0 {
		t.Errorf("IdleTimeout after ROLLBACK = %v, want 0", d)
	}
	mustRun(t, s, "BEGIN; SET LOCAL idle_in_transaction_session_timeout = 0")
	if d, _ := s.IdleTimeout(); d != 0 {
		t.Errorf("IdleTimeout with the timeout off = %v, want 0", d)
	}
}
