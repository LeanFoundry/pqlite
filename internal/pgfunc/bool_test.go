package pgfunc_test

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// The expected values follow bool.c of PostgreSQL 18.7: false sorts before true.

func TestBool(t *testing.T) {
	// For (a, b) = (0, 0), (0, 1), (1, 0), (1, 1), each operator's answer.
	ops := []struct {
		oid  int32
		want [4]int64
	}{
		{pgoid.F_BOOLEQ, [4]int64{1, 0, 0, 1}},
		{pgoid.F_BOOLNE, [4]int64{0, 1, 1, 0}},
		{pgoid.F_BOOLLT, [4]int64{0, 1, 0, 0}},
		{pgoid.F_BOOLLE, [4]int64{1, 1, 0, 1}},
		{pgoid.F_BOOLGT, [4]int64{0, 0, 1, 0}},
		{pgoid.F_BOOLGE, [4]int64{1, 0, 1, 1}},
	}
	pairs := [4][2]int64{{0, 0}, {0, 1}, {1, 0}, {1, 1}}
	var cases []fcase
	for _, op := range ops {
		for i, p := range pairs {
			cases = append(cases, fcase{op.oid, args(p[0], p[1]), op.want[i], ""})
		}
		cases = append(cases, fcase{op.oid, args(int64(1), nil), nil, ""})
	}
	cases = append(cases,
		// int4_bool: not zero is true (int.c); bool_int4: 0 or 1
		fcase{pgoid.F_BOOL_INT4, args(int64(0)), int64(0), ""},
		fcase{pgoid.F_BOOL_INT4, args(int64(5)), int64(1), ""},
		fcase{pgoid.F_BOOL_INT4, args(int64(-1)), int64(1), ""},
		fcase{pgoid.F_BOOL_INT4, args(int64(minI4)), int64(1), ""},
		fcase{pgoid.F_BOOL_INT4, args(nil), nil, ""},
		fcase{pgoid.F_INT4_BOOL, args(int64(0)), int64(0), ""},
		fcase{pgoid.F_INT4_BOOL, args(int64(1)), int64(1), ""},
		// booltext
		fcase{pgoid.F_TEXT_BOOL, args(int64(1)), "true", ""},
		fcase{pgoid.F_TEXT_BOOL, args(int64(0)), "false", ""},
		fcase{pgoid.F_TEXT_BOOL, args(nil), nil, ""},
	)
	runCases(t, cases)
}
