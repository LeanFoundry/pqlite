//go:build pqlite_regress

package regressshim

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// fakeSession answers BinaryCoercible for the pairs in yes and records the last call.
type fakeSession struct {
	pgfunc.SessionInfo
	yes       map[[2]uint32]bool
	src, targ uint32
}

func (f *fakeSession) BinaryCoercible(src, target uint32) (bool, error) {
	f.src, f.targ = src, target
	return f.yes[[2]uint32{src, target}], nil
}

func TestBinaryCoercible(t *testing.T) {
	fn, ok := pgfunc.LookupC("regress", "binary_coercible")
	if !ok {
		t.Fatal("binary_coercible is not registered")
	}
	s := &fakeSession{yes: map[[2]uint32]bool{{25, 1043}: true}}
	c := &pgfunc.Ctx{Session: s}
	for _, tc := range []struct {
		src, target int64
		want        int64
	}{{25, 1043, 1}, {1043, 25, 0}, {23, 26, 0}} {
		got, err := fn(c, []pgtypes.Datum{tc.src, tc.target})
		if err != nil || got != tc.want || s.src != uint32(tc.src) || s.targ != uint32(tc.target) {
			t.Errorf("binary_coercible(%d, %d) = %v, %v with %d, %d; want %d", tc.src, tc.target, got, err, s.src, s.targ, tc.want)
		}
	}
}

func TestShimOthers(t *testing.T) {
	fn, _ := pgfunc.LookupC("regress", "expanded_record_identity")
	if got, err := fn(&pgfunc.Ctx{}, []pgtypes.Datum{"x"}); err != nil || got != "x" {
		t.Errorf("expanded_record_identity('x') = %v, %v", got, err)
	}
	for _, sym := range []string{"expanded_record_info", "expanded_record_field_text"} {
		fn, ok := pgfunc.LookupC("regress", sym)
		if !ok {
			t.Fatalf("%s is not registered", sym)
		}
		if _, err := fn(&pgfunc.Ctx{}, []pgtypes.Datum{"x", int64(1)}); err == nil || err.Error() != "composite types are not supported in pqlite yet" {
			t.Errorf("%s: error %v", sym, err)
		}
	}
}
