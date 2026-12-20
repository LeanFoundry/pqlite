// Package conc checks connection limits, queueing and timeouts against a
// running pqlite process. The server runs short timeouts set with -c.
//
// The tests rely on a test-only SQL function that exists only in a build with
// -tags pqlite_regress (WP1.7), which the harness builds:
//
//	pqlite_test_read(ms integer)   a read statement: holds a read slot and
//	                               waits ms milliseconds.
//
// The wait runs inside the SQLite statement: the function is a registered SQL
// function (a callback) that polls the statement's cancel flag, so a cancel
// request and statement_timeout end it through sqlitex's interrupt path and not
// through a Go sleep outside SQLite. Writes are plain UPDATE and INSERT.
package conc

import (
	"os"
	"testing"

	"github.com/LeanFoundry/pqlite/tests/harness"
)

func TestMain(m *testing.M) {
	os.Exit(harness.RunMain(m))
}
