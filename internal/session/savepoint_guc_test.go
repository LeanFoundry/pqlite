package session

import (
	"strings"
	"testing"
)

// gucSteps runs the statements of a script, one per query string. A step "? name=value" is a SHOW of the setting,
// which must print the value. The scripts are those of tests/golden/tx/savepoint_guc.sql, with more levels.
func gucSteps(t *testing.T, s *Session, steps ...string) {
	t.Helper()
	for i, st := range steps {
		q, ok := strings.CutPrefix(st, "? ")
		if !ok {
			mustRun(t, s, st)
			continue
		}
		name, want, _ := strings.Cut(q, "=")
		if got := show(t, s, name); got != want {
			t.Errorf("after %v: %s is %q, want %q", steps[:i], name, got, want)
		}
	}
}

// Each savepoint is a GUC nest level (NewGUCNestLevel, guc.c:2235): ROLLBACK TO restores what the settings were
// when the savepoint was made, and RELEASE merges the changes into the level below (AtEOXact_GUC, guc.c:2262).
func TestSavepointGUC(t *testing.T) {
	const app = "? application_name="
	for _, c := range []struct {
		name  string
		steps []string
	}{
		{"rollback to restores", []string{
			"SET application_name = 'tx_base'",
			"BEGIN", "SAVEPOINT a", "SET application_name = 'tx_inner'", app + "tx_inner",
			"ROLLBACK TO a", app + "tx_base", "COMMIT", app + "tx_base"}},
		{"nested levels", []string{
			"SET application_name = 'tx_base'",
			"BEGIN", "SET application_name = 'tx_one'", "SAVEPOINT a", "SET application_name = 'tx_two'",
			"SAVEPOINT b", "SET application_name = 'tx_three'", app + "tx_three",
			"ROLLBACK TO b", app + "tx_two", "ROLLBACK TO a", app + "tx_one", "COMMIT", app + "tx_one"}},
		{"a level that only an inner one changed", []string{
			"SET application_name = 'tx_base'",
			"BEGIN", "SAVEPOINT a", "SAVEPOINT b", "SET application_name = 'tx_deep'",
			"ROLLBACK TO a", app + "tx_base", "ROLLBACK TO a", app + "tx_base", "COMMIT", app + "tx_base"}},
		{"the same savepoint again", []string{
			"SET application_name = 'tx_base'",
			"BEGIN", "SAVEPOINT a", "SET application_name = 'tx_1'", "ROLLBACK TO a", "SET application_name = 'tx_2'",
			"ROLLBACK TO a", app + "tx_base", "COMMIT"}},
		{"release and commit keep SET", []string{
			"BEGIN", "SAVEPOINT a", "SET application_name = 'tx_kept'", "RELEASE a", app + "tx_kept",
			"COMMIT", app + "tx_kept", "RESET application_name"}},
		{"release of two levels at once", []string{
			"BEGIN", "SAVEPOINT a", "SAVEPOINT b", "SET application_name = 'tx_kept'", "RELEASE a", app + "tx_kept",
			"COMMIT", app + "tx_kept", "RESET application_name"}},
		{"commit with savepoints open keeps SET", []string{
			"BEGIN", "SAVEPOINT a", "SAVEPOINT b", "SET application_name = 'tx_kept'",
			"COMMIT", app + "tx_kept", "RESET application_name"}},
		{"release and rollback restore", []string{
			"SET application_name = 'tx_base'",
			"BEGIN", "SAVEPOINT a", "SET application_name = 'tx_gone'", "RELEASE a", app + "tx_gone",
			"ROLLBACK", app + "tx_base"}},
		{"rollback with savepoints open restores", []string{
			"SET application_name = 'tx_base'",
			"BEGIN", "SET application_name = 'tx_one'", "SAVEPOINT a", "SET application_name = 'tx_two'",
			"ROLLBACK", app + "tx_base"}},
		{"set local released", []string{
			"SET application_name = 'tx_base'",
			"BEGIN", "SAVEPOINT a", "SET LOCAL application_name = 'tx_local'", app + "tx_local",
			"RELEASE a", app + "tx_local", "COMMIT", app + "tx_base"}},
		{"set local rolled back", []string{
			"SET application_name = 'tx_base'",
			"BEGIN", "SAVEPOINT a", "SET LOCAL application_name = 'tx_local'",
			"ROLLBACK TO a", app + "tx_base", "COMMIT", app + "tx_base"}},
		{"set local released onto set", []string{
			"SET application_name = 'tx_base'",
			"BEGIN", "SET application_name = 'tx_set'", "SAVEPOINT a", "SET LOCAL application_name = 'tx_local'",
			"RELEASE a", app + "tx_local", "COMMIT", app + "tx_set"}},
		{"set and set local in different levels", []string{
			"SET application_name = 'tx_base'",
			"BEGIN", "SET application_name = 'tx_set'", "SAVEPOINT a", "SET LOCAL application_name = 'tx_local'",
			"SAVEPOINT b", "SET application_name = 'tx_set_b'", "RELEASE b", app + "tx_set_b",
			"ROLLBACK TO a", app + "tx_set", "COMMIT", app + "tx_set"}},
		{"set then set local in one level", []string{
			"SET application_name = 'tx_base'",
			"BEGIN", "SAVEPOINT a", "SET application_name = 'tx_set'", "SET LOCAL application_name = 'tx_local'",
			"RELEASE a", app + "tx_local", "COMMIT", app + "tx_set"}},
		{"set local over a set of the level below", []string{
			"SET application_name = 'tx_base'",
			"BEGIN", "SAVEPOINT a", "SAVEPOINT b", "SET LOCAL application_name = 'tx_local'", "RELEASE b",
			"SET application_name = 'tx_set'", "ROLLBACK TO a", app + "tx_base", "COMMIT", app + "tx_base"}},
		{"an integer setting", []string{
			"BEGIN", "SAVEPOINT a", "SET work_mem = '8MB'", "? work_mem=8MB", "ROLLBACK TO a", "? work_mem=4MB",
			"SET work_mem = '16MB'", "RELEASE a", "COMMIT", "? work_mem=16MB", "RESET work_mem"}},
		{"reset in a savepoint", []string{
			"SET application_name = 'tx_base'",
			"BEGIN", "SAVEPOINT a", "RESET application_name", app,
			"ROLLBACK TO a", app + "tx_base", "COMMIT", app + "tx_base"}},
		{"transaction mode before the savepoint", []string{
			"BEGIN", "SET TRANSACTION ISOLATION LEVEL SERIALIZABLE", "SAVEPOINT a", "ROLLBACK TO a",
			"? transaction_isolation=serializable", "RELEASE a", "? transaction_isolation=serializable", "COMMIT",
			"? transaction_isolation=read committed"}},
		{"read only", []string{
			"BEGIN", "SAVEPOINT a", "SET TRANSACTION READ ONLY", "? transaction_read_only=on",
			"ROLLBACK TO a", "? transaction_read_only=off", "COMMIT", "? transaction_read_only=off"}},
		{"read only before the savepoint", []string{
			"BEGIN READ ONLY", "SAVEPOINT a", "ROLLBACK TO a", "? transaction_read_only=on", "RELEASE a",
			"? transaction_read_only=on", "COMMIT"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			gucSteps(t, open(t, nil), c.steps...)
		})
	}
}

// The error of a statement undoes the settings of its savepoint at once, so that ParameterStatus goes out with the
// error's ReadyForQuery (AbortSubTransaction, xact.c:5374); the later ROLLBACK TO or ROLLBACK finds nothing to undo.
func TestFailedTxGUC(t *testing.T) {
	for _, end := range []string{"ROLLBACK TO a", "ROLLBACK"} {
		s := open(t, nil)
		gucSteps(t, s, "SET application_name = 'tx_base'", "BEGIN", "SAVEPOINT a", "SET application_name = 'tx_failed'")
		_, err := run(s, "SELECT 1 / 0")
		wantErr(t, err, "22012", "division by zero")
		if got := paramMap(s.Params())["application_name"]; got != "tx_base" {
			t.Errorf("%s: application_name is %q after the error, want tx_base", end, got)
		}
		_, err = run(s, "SET application_name = 'tx_refused'")
		wantErr(t, err, "25P02", errFailedTxMsg)
		gucSteps(t, s, end, "? application_name=tx_base")
		if end != "ROLLBACK" {
			gucSteps(t, s, "SET application_name = 'tx_after'", "COMMIT", "? application_name=tx_after")
		}
		gucSteps(t, s, "RESET application_name")
	}
}

// An error undoes only the settings of the savepoint it happened in; those of the levels below stay until their
// own ROLLBACK TO, and ROLLBACK TO an outer savepoint after the error undoes them as before.
func TestFailedTxGUCNested(t *testing.T) {
	s := open(t, nil)
	gucSteps(t, s, "SET application_name = 'tx_base'", "BEGIN", "SET application_name = 'tx_one'", "SAVEPOINT a",
		"SET application_name = 'tx_two'", "SAVEPOINT b", "SET application_name = 'tx_three'")
	_, err := run(s, "SELECT 1 / 0")
	wantErr(t, err, "22012", "division by zero")
	if got := paramMap(s.Params())["application_name"]; got != "tx_two" {
		t.Errorf("application_name is %q after the error, want tx_two", got)
	}
	gucSteps(t, s, "ROLLBACK TO b", "? application_name=tx_two", "ROLLBACK TO a", "? application_name=tx_one", "COMMIT",
		"? application_name=tx_one", "RESET application_name")
}

// Without savepoints the error ends the transaction's settings too (AbortTransaction, xact.c:3002), and the
// ROLLBACK that follows has nothing left to undo.
func TestFailedTxGUCTopLevel(t *testing.T) {
	s := open(t, nil)
	gucSteps(t, s, "SET application_name = 'tx_base'", "BEGIN", "SET application_name = 'tx_failed'")
	_, err := run(s, "SELECT 1 / 0")
	wantErr(t, err, "22012", "division by zero")
	if got := paramMap(s.Params())["application_name"]; got != "tx_base" {
		t.Errorf("application_name is %q after the error, want tx_base", got)
	}
	gucSteps(t, s, "ROLLBACK", "? application_name=tx_base", "RESET application_name")
}

// ROLLBACK TO gives back what SET changed, RESET ALL included: a setting that SET had not touched before the
// savepoint is not touched after ROLLBACK TO.
func TestSavepointGUCTouched(t *testing.T) {
	s := open(t, nil)
	v, err := s.find("application_name", false)
	if err != nil {
		t.Fatal(err)
	}
	gucSteps(t, s, "BEGIN", "SAVEPOINT a", "SET application_name = 'tx_inner'")
	if !v.touched {
		t.Error("SET did not touch application_name")
	}
	gucSteps(t, s, "ROLLBACK TO a")
	if v.touched {
		t.Error("application_name is touched after ROLLBACK TO")
	}
	gucSteps(t, s, "SET application_name = 'tx_two'", "RELEASE a", "COMMIT")
	if !v.touched {
		t.Error("application_name is not touched after RELEASE and COMMIT")
	}
	if v.stack != nil || len(s.stacked) != 0 {
		t.Errorf("stack entries left after COMMIT: %v, %d settings", v.stack, len(s.stacked))
	}
	gucSteps(t, s, "RESET application_name")
}

// The stack keeps no entry of a setting that the savepoint's end undid, and the next transaction starts without one.
func TestSavepointGUCNoStackLeft(t *testing.T) {
	s := open(t, nil)
	gucSteps(t, s, "BEGIN", "SAVEPOINT a", "SET application_name = 'tx_inner'", "ROLLBACK TO a")
	if len(s.stacked) != 0 {
		t.Errorf("%d settings with a stack entry after ROLLBACK TO, want 0", len(s.stacked))
	}
	gucSteps(t, s, "ROLLBACK")
	if len(s.stacked) != 0 {
		t.Errorf("%d settings with a stack entry after ROLLBACK, want 0", len(s.stacked))
	}
}
