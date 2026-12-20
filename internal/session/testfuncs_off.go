//go:build !pqlite_regress

package session

import (
	"context"

	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/wire"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// This build has none of the test-only functions of testfuncs.go.

// Dispatch is the function behind pgi and pgv.
var Dispatch sqlitex.Dispatch = exec.Dispatch

// CreateTestTables creates nothing in this build.
func CreateTestTables(context.Context, *sqlitex.Conn) error { return nil }

// testSelect handles nothing in this build: every statement goes through analysis.
func (s *Session) testSelect(context.Context, *nodes.SelectStmt, wire.Results) (string, bool, error) {
	return "", false, nil
}
