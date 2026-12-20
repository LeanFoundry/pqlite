package pgfunc_test

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// TestJSONRegTypes: a reg* value prints as the name of its object, as its output function does, in a scalar, an
// object key and an aggregate; an oid with no object keeps its number. (pqlite has no array of a reg* type.)
func TestJSONRegTypes(t *testing.T) {
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Session: newClientSession(), Mem: pgfunc.NewAccountant(1 << 20)}
	I := func(oid uint32) pgtypes.Datum { return int64(oid) }
	rc, rn, i4 := I(pgoid.REGCLASSOID), I(pgoid.REGNAMESPACEOID), I(pgoid.INT4OID)
	for _, c := range []struct {
		oid  int32
		args []pgtypes.Datum
		want string
	}{
		{pgoid.F_TO_JSON, args(rc, int64(1259)), `"pg_class"`},
		{pgoid.F_TO_JSON, args(rc, int64(99999)), `"99999"`},
		{pgoid.F_JSON_BUILD_ARRAY_ANY, args(rc, int64(1259), rn, int64(2200)), `["pg_class", "public"]`},
		{pgoid.F_JSON_BUILD_OBJECT_ANY, args(rc, int64(1259), i4, int64(1)), `{"pg_class" : 1}`},
	} {
		got, ok, err := ctx.Call(uint32(c.oid), 0, c.args)
		if !ok || err != nil || got != c.want {
			t.Errorf("function %d(%v) = %#v, %v; want %q", c.oid, c.args, got, err, c.want)
		}
	}
	got, err := aggJSON(t, ctx, pgoid.F_JSON_AGG, args(rc, int64(1259)), args(rc, int64(2200)))
	if err != nil || got != `["pg_class", "public"]` {
		t.Errorf("json_agg of regclass: %#v, %v", got, err)
	}
	got, err = aggJSON(t, ctx, pgoid.F_JSON_OBJECT_AGG, args(rc, i4, int64(1259), int64(1)))
	if err != nil || got != `{ "pg_class" : 1 }` {
		t.Errorf("json_object_agg with a regclass key: %#v, %v", got, err)
	}
}
