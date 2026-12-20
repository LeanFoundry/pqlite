package pgfunc

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func init() {
	// The send functions of the types of the golden statements: each is the Send of the codec of its
	// type (int.c:98 and :351, int8.c:94, oid.c:71, float.c:350 and :567, varlena.c:499 and :628,
	// name.c:106, char.c:105, bool.c:188, varchar.c:251 and :548).
	for _, r := range []struct {
		oid int32
		typ uint32
	}{
		{pgoid.F_BOOLSEND, pgoid.BOOLOID},
		{pgoid.F_INT2SEND, pgoid.INT2OID},
		{pgoid.F_INT4SEND, pgoid.INT4OID},
		{pgoid.F_INT8SEND, pgoid.INT8OID},
		{pgoid.F_OIDSEND, pgoid.OIDOID},
		{pgoid.F_FLOAT4SEND, pgoid.FLOAT4OID},
		{pgoid.F_FLOAT8SEND, pgoid.FLOAT8OID},
		{pgoid.F_TEXTSEND, pgoid.TEXTOID},
		{pgoid.F_VARCHARSEND, pgoid.VARCHAROID},
		{pgoid.F_BPCHARSEND, pgoid.BPCHAROID},
		{pgoid.F_NAMESEND, pgoid.NAMEOID},
		{pgoid.F_CHARSEND, pgoid.CHAROID},
		{pgoid.F_BYTEASEND, pgoid.BYTEAOID},
	} {
		Register(r.oid, send(r.typ))
	}
}

// send is the send function of the type with the given OID: its binary output as a bytea.
func send(typ uint32) Func {
	return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		t, err := lookupType(typ, c.Env)
		if err != nil {
			return nil, err
		}
		return t.Send(args[0], c.Env)
	}
}

// lookupType returns the codec of the type with the given OID: an enum type is found through env, and RECORD is the
// anonymous composite type, which is no registry entry.
func lookupType(oid uint32, env *pgtypes.Env) (pgtypes.Type, error) {
	if oid == pgoid.RECORDOID {
		return pgtypes.RecordType(oid), nil
	}
	t, ok, err := pgtypes.Resolve(oid, env)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, "pgfunc: type %d is not known", oid)
	}
	return t, nil
}
