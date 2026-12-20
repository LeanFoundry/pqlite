package pgfunc_test

import (
	"errors"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
)

func TestAccountant(t *testing.T) {
	a := pgfunc.NewAccountant(100)
	if err := a.Reserve(60); err != nil {
		t.Fatal(err)
	}
	if err := a.Reserve(40); err != nil {
		t.Fatalf("reserve up to the limit: %v", err)
	}
	err := a.Reserve(1)
	var pe *pgerr.Error
	if !errors.As(err, &pe) || pe.Code != "53200" || pe.Message != "out of memory" || pe.Detail != "" {
		t.Fatalf("reserve over the limit = %v, want 53200 out of memory", err)
	}
	// A refused reservation takes nothing.
	a.Release(40)
	if err := a.Reserve(40); err != nil {
		t.Fatalf("reserve after release: %v", err)
	}
	if err := a.Reserve(1); err == nil {
		t.Fatal("reserve over the limit after release succeeded")
	}
	a.Release(100)
	if err := a.Reserve(100); err != nil {
		t.Fatalf("reserve everything after release: %v", err)
	}
}
