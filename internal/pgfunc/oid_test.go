package pgfunc_test

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func TestOidCasts(t *testing.T) {
	const errOid = "22003 OID out of range"
	runCases(t, []fcase{
		// i8tooid (int8.c:1383): 0 to 2^32-1. types/int/casts.out has 3000000000::int8::oid,
		// (-1)::int8::oid and 4294967296::int8::oid.
		{pgoid.F_OID, args(int64(0)), int64(0), ""},
		{pgoid.F_OID, args(int64(3000000000)), int64(3000000000), ""},
		{pgoid.F_OID, args(int64(4294967295)), int64(4294967295), ""},
		{pgoid.F_OID, args(int64(4294967296)), nil, errOid},
		{pgoid.F_OID, args(int64(-1)), nil, errOid},
		{pgoid.F_OID, args(nil), nil, ""},
		// oidtoi8 (int8.c:1396): 5::oid::int8
		{pgoid.F_INT8_OID, args(int64(5)), int64(5), ""},
		{pgoid.F_INT8_OID, args(int64(4294967295)), int64(4294967295), ""},
	})
}
