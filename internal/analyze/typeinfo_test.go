package analyze

import (
	"context"
	"errors"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// TestTypenameTypeByOID: a TypeName without names is an internally generated one whose OID is given
// (LookupTypeNameExtended, parse_type.c:84); its typmod follows the rules of a named type and the
// bounds of an array are not looked at.
func TestTypenameTypeByOID(t *testing.T) {
	a := testAnalyzer(t)
	ctx := context.Background()
	mod := func(n int64) *nodes.List {
		return &nodes.List{Items: []nodes.Node{&nodes.Integer{Ival: n}}}
	}
	for _, c := range []struct {
		name         string
		tn           *nodes.TypeName
		oid          uint32
		typmod       int32
		code, msg    string
		position     int
		wantPosition bool
	}{
		{name: "int4", tn: &nodes.TypeName{TypeOid: pgoid.INT4OID, Loc: nodes.Loc{Start: 3}}, oid: pgoid.INT4OID, typmod: -1},
		{name: "array bounds", tn: &nodes.TypeName{TypeOid: pgoid.INT4OID, ArrayBounds: &nodes.List{Items: []nodes.Node{&nodes.Integer{Ival: -1}}}}, oid: pgoid.INT4OID, typmod: -1},
		{name: "varchar(10)", tn: &nodes.TypeName{TypeOid: pgoid.VARCHAROID, Typmods: mod(10)}, oid: pgoid.VARCHAROID, typmod: 14},
		{name: "no modifier", tn: &nodes.TypeName{TypeOid: pgoid.INT4OID, Typmods: mod(3), Loc: nodes.Loc{Start: 5}}, code: "42601",
			msg: `type modifier is not allowed for type "integer"`, position: 6, wantPosition: true},
		{name: "array of no modifier", tn: &nodes.TypeName{TypeOid: pgoid.INT4OID, Typmods: mod(3), ArrayBounds: &nodes.List{Items: []nodes.Node{&nodes.Integer{Ival: -1}}}},
			code: "42601", msg: `type modifier is not allowed for type "integer[]"`},
		{name: "invalid OID", tn: &nodes.TypeName{}, code: "42704", msg: `type "-" does not exist`},
		{name: "no such type", tn: &nodes.TypeName{TypeOid: 99999}, code: "XX000", msg: "cache lookup failed for type 99999"},
	} {
		oid, typmod, err := a.TypenameType(ctx, "0123456789", c.tn)
		if c.code == "" {
			if err != nil || oid != c.oid || typmod != c.typmod {
				t.Errorf("%s: got %d, %d, %v; want %d, %d", c.name, oid, typmod, err, c.oid, c.typmod)
			}
			continue
		}
		var pe *pgerr.Error
		if !errors.As(err, &pe) || pe.Code != c.code || pe.Message != c.msg || (c.wantPosition && pe.Position != c.position) {
			t.Errorf("%s: got %v; want %s %q at %d", c.name, err, c.code, c.msg, c.position)
		}
	}
}
