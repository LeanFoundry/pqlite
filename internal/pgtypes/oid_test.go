package pgtypes

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// IsReg is true for the eleven reg* types of oid.go and for nothing else, not even oid.
func TestIsReg(t *testing.T) {
	for _, oid := range []uint32{
		pgoid.REGPROCOID, pgoid.REGPROCEDUREOID, pgoid.REGOPEROID, pgoid.REGOPERATOROID, pgoid.REGCLASSOID,
		pgoid.REGTYPEOID, pgoid.REGNAMESPACEOID, pgoid.REGROLEOID, pgoid.REGCOLLATIONOID, pgoid.REGCONFIGOID,
		pgoid.REGDICTIONARYOID,
	} {
		if !IsReg(oid) {
			t.Errorf("IsReg(%d) is false", oid)
		}
	}
	for _, oid := range []uint32{0, pgoid.OIDOID, pgoid.XIDOID, pgoid.INT4OID, pgoid.TEXTOID, pgoid.REGTYPEARRAYOID} {
		if IsReg(oid) {
			t.Errorf("IsReg(%d) is true", oid)
		}
	}
}
