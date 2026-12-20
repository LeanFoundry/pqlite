// Package compat runs client libraries against pqlite. It imports nothing
// from internal/: each test starts a server process through tests/harness.
// Today that is pgx; the types covered are those of the extended protocol
// codecs (bool, integers, floats, text types, name, "char", bytea, oid and
// the one-dimensional arrays of some of them), not numeric, date or time.
package compat

import (
	"os"
	"testing"

	"github.com/LeanFoundry/pqlite/tests/harness"
)

func TestMain(m *testing.M) {
	os.Exit(harness.RunMain(m))
}
