package pgfunc

import (
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func init() {
	// oideq, oidne, oidlt, oidle, oidgt, oidge (oid.c:301-355). An oid is stored as the int64 of its
	// unsigned 32-bit value, so the order is the numeric one.
	registerCompare([6]int32{pgoid.F_OIDEQ, pgoid.F_OIDNE, pgoid.F_OIDLT, pgoid.F_OIDLE, pgoid.F_OIDGT, pgoid.F_OIDGE})
	Register(pgoid.F_OID, un(i8tooid))       // i8tooid, int8.c:1383
	Register(pgoid.F_INT8_OID, un(identity)) // oidtoi8, int8.c:1396
}

// i8tooid is the cast int8 to oid: 0 to 2^32-1.
func i8tooid(a int64) (int64, error) {
	if a < 0 || a > 1<<32-1 {
		return 0, errOidRange()
	}
	return a, nil
}
