package session

import "testing"

// guc.c keeps one stack entry per setting per transaction: SET survives
// COMMIT, SET LOCAL never survives, a SET after a SET LOCAL wins, and
// ROLLBACK undoes everything. The cases use application_name, which is "base"
// before each transaction and "" after RESET.
func TestTransactionScopes(t *testing.T) {
	for _, c := range []struct {
		name          string
		stmts         []string
		in, committed string // the value at the end of the transaction, and after COMMIT
	}{
		{"set", []string{"SET application_name = 'x'"}, "x", "x"},
		{"local", []string{"SET LOCAL application_name = 'x'"}, "x", "base"},
		{"set then local", []string{"SET application_name = 'x'", "SET LOCAL application_name = 'y'"}, "y", "x"},
		{"local then set", []string{"SET LOCAL application_name = 'y'", "SET application_name = 'x'"}, "x", "x"},
		{"local twice", []string{"SET LOCAL application_name = 'y'", "SET LOCAL application_name = 'z'"}, "z", "base"},
		{"set twice", []string{"SET application_name = 'x'", "SET application_name = 'y'"}, "y", "y"},
		{"set local set", []string{"SET application_name = 'x'", "SET LOCAL application_name = 'y'", "SET application_name = 'z'"}, "z", "z"},
		{"local set local", []string{"SET LOCAL application_name = 'x'", "SET application_name = 'y'", "SET LOCAL application_name = 'z'"}, "z", "y"},
		{"reset", []string{"RESET application_name"}, "", ""},
		{"set reset", []string{"SET application_name = 'x'", "RESET application_name"}, "", ""},
		{"local reset", []string{"SET LOCAL application_name = 'y'", "RESET application_name"}, "", ""},
		{"set to default", []string{"SET application_name = 'x'", "SET application_name TO DEFAULT"}, "", ""},
		{"reset all", []string{"SET application_name = 'x'", "RESET ALL"}, "", ""},
		{"set local reset all", []string{"SET LOCAL application_name = 'x'", "RESET ALL"}, "", ""},
		{"set from current", []string{"SET LOCAL application_name = 'x'", "SET application_name FROM CURRENT"}, "x", "x"},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, commit := range []bool{true, false} {
				s := open(t, nil)
				mustRun(t, s, "SET application_name = 'base'")
				s.BeginTx()
				for _, st := range c.stmts {
					mustRun(t, s, st)
				}
				if got := show(t, s, "application_name"); got != c.in {
					t.Errorf("in the transaction: %q, want %q", got, c.in)
				}
				want := "base"
				if commit {
					s.commitTx()
					want = c.committed
				} else {
					s.AbortTx()
				}
				if got := show(t, s, "application_name"); got != want {
					t.Errorf("commit=%v: after the transaction %q, want %q", commit, got, want)
				}
				if got := paramMap(s.Params())["application_name"]; got != want {
					t.Errorf("commit=%v: Params() has %q, want %q", commit, got, want)
				}
			}
		})
	}
}

// RESET ALL in a transaction goes back to the reset values, which a server-wide
// setting changes, and ROLLBACK brings back the SET before the transaction.
func TestResetAllInTransaction(t *testing.T) {
	s := openWith(t, Config{Settings: map[string]string{"statement_timeout": "5s"}}, nil)
	mustRun(t, s, "SET work_mem = '1MB'")
	s.BeginTx()
	mustRun(t, s, "SET work_mem = '2MB'")
	mustRun(t, s, "SET statement_timeout = 1")
	mustRun(t, s, "RESET ALL")
	if got := show(t, s, "work_mem"); got != "4MB" {
		t.Errorf("work_mem after RESET ALL = %q, want 4MB", got)
	}
	if got := show(t, s, "statement_timeout"); got != "5s" {
		t.Errorf("statement_timeout after RESET ALL = %q, want 5s", got)
	}
	s.AbortTx()
	if got := show(t, s, "work_mem"); got != "1MB" {
		t.Errorf("work_mem after ROLLBACK = %q, want 1MB", got)
	}
}

// The whole string of a simple query is one transaction when none is open.
func TestImplicitTransaction(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET application_name = 'base'")
	// SET LOCAL lives until the end of the string.
	c := mustRun(t, s, "SET LOCAL application_name = 'y'; SHOW application_name")
	if got := c.sets[0].rows[0][0]; got != "y" {
		t.Errorf("SHOW in the same string = %q, want y", got)
	}
	if got := show(t, s, "application_name"); got != "base" {
		t.Errorf("after the string: %q, want base", got)
	}
	// An error undoes the string's earlier SETs.
	_, err := run(s, "SET application_name = 'x'; SET nonexistent = 1")
	wantErr(t, err, "42704", `unrecognized configuration parameter "nonexistent"`)
	if got := show(t, s, "application_name"); got != "base" {
		t.Errorf("after the failed string: %q, want base", got)
	}
	if s.TxStatus() != 'I' {
		t.Errorf("TxStatus after the failed string = %c, want I", s.TxStatus())
	}
}

func TestTxStatusAndAbortedTransaction(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET application_name = 'base'")
	if s.TxStatus() != 'I' {
		t.Fatalf("TxStatus = %c, want I", s.TxStatus())
	}
	s.BeginTx()
	if s.TxStatus() != 'T' {
		t.Fatalf("after BeginTx TxStatus = %c, want T", s.TxStatus())
	}
	mustRun(t, s, "SET application_name = 'x'")
	_, err := run(s, "SET nonexistent = 1")
	wantErr(t, err, "42704", `unrecognized configuration parameter "nonexistent"`)
	if s.TxStatus() != 'E' {
		t.Fatalf("after an error TxStatus = %c, want E", s.TxStatus())
	}
	for _, sql := range []string{"SET application_name = 'y'", "SHOW application_name", "RESET ALL", "SET nonexistent = 1"} {
		_, err = run(s, sql)
		wantErr(t, err, "25P02", "current transaction is aborted, commands ignored until end of transaction block")
	}
	if c, err := run(s, ""); err != nil || c.empties != 1 {
		t.Errorf("empty query in an aborted transaction: %v, %d empty responses", err, c.empties)
	}
	// COMMIT of an aborted transaction rolls it back.
	s.commitTx()
	if s.TxStatus() != 'I' {
		t.Errorf("after commitTx TxStatus = %c, want I", s.TxStatus())
	}
	if got := show(t, s, "application_name"); got != "base" {
		t.Errorf("after COMMIT of an aborted transaction: %q, want base", got)
	}
	// The same through AbortTx.
	s.BeginTx()
	mustRun(t, s, "SET application_name = 'x'")
	run(s, "SET nonexistent = 1")
	s.AbortTx()
	if s.TxStatus() != 'I' || show(t, s, "application_name") != "base" {
		t.Errorf("after ROLLBACK: TxStatus %c, application_name %q", s.TxStatus(), show(t, s, "application_name"))
	}
}

// A transaction starts read-only or not as default_transaction_read_only says;
// SET transaction_read_only lasts for that transaction only.
func TestTransactionReadOnly(t *testing.T) {
	s := open(t, nil)
	s.BeginTx()
	mustRun(t, s, "SET transaction_read_only = on")
	if got := show(t, s, "transaction_read_only"); got != "on" {
		t.Errorf("inside: %q, want on", got)
	}
	s.commitTx()
	s.BeginTx()
	if got := show(t, s, "transaction_read_only"); got != "off" {
		t.Errorf("next transaction: %q, want off", got)
	}
	s.commitTx()
	mustRun(t, s, "SET default_transaction_read_only = on")
	s.BeginTx()
	if got := show(t, s, "transaction_read_only"); got != "on" {
		t.Errorf("with the default on: %q, want on", got)
	}
	s.commitTx()
	_, err := run(s, "RESET transaction_read_only")
	wantErr(t, err, "0A000", `parameter "transaction_read_only" cannot be reset`)
	mustRun(t, s, "RESET ALL")
	if got := show(t, s, "default_transaction_read_only"); got != "off" {
		t.Errorf("after RESET ALL: %q, want off", got)
	}
}

// Params() is what ParameterStatus reports: it follows SET, and a failed SET
// changes nothing.
func TestParamsFollowSettings(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET DateStyle = 'german'")
	mustRun(t, s, "SET TimeZone = 'utc'")
	mustRun(t, s, "SET application_name = 'x'")
	got := paramMap(s.Params())
	for name, want := range map[string]string{"DateStyle": "German, DMY", "TimeZone": "UTC", "application_name": "x"} {
		if got[name] != want {
			t.Errorf("%s = %q, want %q", name, got[name], want)
		}
	}
	before := s.Params()
	run(s, "SET DateStyle = 'nonsense'")
	after := s.Params()
	for i := range before {
		if before[i] != after[i] {
			t.Errorf("a failed SET changed %v to %v", before[i], after[i])
		}
	}
	if names(before) != names(after) {
		t.Errorf("order changed: %s / %s", names(before), names(after))
	}
}

// A syntax error inside a transaction block aborts it like any other error.
func TestParseErrorFailsTransaction(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "SET application_name = 'base'")
	s.BeginTx()
	mustRun(t, s, "SET application_name = 'x'")
	_, err := run(s, "SELEC 1")
	if pe := errOf(t, err); pe.Code != "42601" {
		t.Fatalf("SELEC 1: %s %q, want 42601", pe.Code, pe.Message)
	}
	if s.TxStatus() != 'E' {
		t.Fatalf("after the syntax error TxStatus = %c, want E", s.TxStatus())
	}
	_, err = run(s, "SHOW application_name")
	wantErr(t, err, "25P02", "current transaction is aborted, commands ignored until end of transaction block")
	s.commitTx()
	if got := show(t, s, "application_name"); got != "base" {
		t.Errorf("after COMMIT: %q, want base", got)
	}
}
