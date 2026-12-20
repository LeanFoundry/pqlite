// Package mem checks the memory gates of the server with the RSS of its
// process: idle, with 128 idle sessions, under a load of 1 MB queries, and
// after the load. Each test starts its own pqlite and the harness watchdog
// kills it above 192 MB.
package mem

import (
	"os"
	"testing"

	"github.com/LeanFoundry/pqlite/tests/harness"
)

func TestMain(m *testing.M) {
	os.Exit(harness.RunMain(m))
}
