//go:build pqlite_regress

package server

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgfunc"
)

func TestRegressFunctionsLinked(t *testing.T) {
	if _, ok := pgfunc.LookupC("regress", "binary_coercible"); !ok {
		t.Fatal("a build of package server with pqlite_regress lacks binary_coercible")
	}
}
