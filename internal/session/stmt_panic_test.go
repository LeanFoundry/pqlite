package session

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// A panic in the analysis of a statement is an ERROR XX000 that ends that statement as any error does: the session
// goes on, a transaction block is failed, and the stack goes to the server log.
func TestStatementPanicIsAnError(t *testing.T) {
	var logs []string
	s := openWith(t, Config{Log: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }}, nil)
	inject := func() { afterBegin = func(*sqlitex.Conn) { panic("injected") } }
	t.Cleanup(func() { afterBegin = nil })

	inject()
	_, err := run(s, "SELECT 1")
	wantErr(t, err, "XX000", "pqlite internal error: injected")
	if len(logs) != 1 || !strings.Contains(logs[0], "injected") || !strings.Contains(logs[0], "goroutine") {
		t.Errorf("log = %q, want the panic and its stack", logs)
	}
	afterBegin = nil
	if got := mustRun(t, s, "SELECT 1").sets[0].rows[0][0]; got != "1" {
		t.Errorf("SELECT 1 after the panic = %q", got)
	}

	mustRun(t, s, "BEGIN")
	inject()
	_, err = run(s, "SELECT 1")
	wantErr(t, err, "XX000", "pqlite internal error: injected")
	afterBegin = nil
	if got := s.TxStatus(); got != 'E' {
		t.Errorf("status of the block = %c, want E", got)
	}
	mustRun(t, s, "ROLLBACK")
	if got := s.TxStatus(); got != 'I' {
		t.Errorf("status after ROLLBACK = %c, want I", got)
	}

	inject()
	wantErr(t, s.Parse(context.Background(), "", "SELECT 1", nil), "XX000", "pqlite internal error: injected")
	afterBegin = nil
	if err := s.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.Parse(context.Background(), "", "SELECT 1", nil); err != nil {
		t.Errorf("Parse after the panic: %v", err)
	}
}
