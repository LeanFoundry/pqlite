package analyze

import (
	"context"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// TestMakeOpVar covers operators on columns, which a recorded row needs ColumnRef for.
func TestMakeOpVar(t *testing.T) {
	const src = "SELECT relfrozenxid < relfrozenxid AS x FROM pg_class"
	p := testAnalyzer(t).state(context.Background(), src, nil, ExprKindSelectTarget)
	v := func(typ, coll uint32) *Var { return &Var{RT: 1, Att: 2, Type: typ, TypMod: -1, Coll: coll, Loc: 7} }
	unknown := func() *Const { return &Const{Type: pgoid.UNKNOWNOID, TypMod: -1, Val: "1", Loc: 30} }

	// xid has no < operator.
	_, err := p.makeOp(opName{name: "<"}, v(pgoid.XIDOID, 0), v(pgoid.XIDOID, 0), 20)
	pe, ok := err.(*pgerr.Error)
	if !ok || pe.Code != pgerr.UndefinedFunction || pe.Position != 21 || pe.Message != "operator does not exist: xid < xid" ||
		pe.Hint != "No operator matches the given name and argument types. You might need to add explicit type casts." {
		t.Errorf("xid < xid: got %#v", err)
	}

	tests := []struct {
		name        string
		op          string
		left, right Expr
		opno        uint32
		argTypes    []uint32
	}{
		{"name = unknown", "=", v(pgoid.NAMEOID, 950), unknown(), 93, []uint32{pgoid.NAMEOID, pgoid.NAMEOID}},
		{"name || unknown", "||", v(pgoid.NAMEOID, 950), unknown(), 654, []uint32{pgoid.TEXTOID, pgoid.TEXTOID}},
		{"int4 + unknown", "+", v(pgoid.INT4OID, 0), unknown(), 551, []uint32{pgoid.INT4OID, pgoid.INT4OID}},
		{"unknown + int4", "+", unknown(), v(pgoid.INT4OID, 0), 551, []uint32{pgoid.INT4OID, pgoid.INT4OID}},
		{"int4 = int8", "=", v(pgoid.INT4OID, 0), v(pgoid.INT8OID, 0), 15, []uint32{pgoid.INT4OID, pgoid.INT8OID}},
	}
	for _, tc := range tests {
		e, err := p.makeOp(opName{name: tc.op}, tc.left, tc.right, 20)
		op, ok := e.(*OpExpr)
		if err != nil || !ok {
			t.Errorf("%s: got %v, %v", tc.name, e, err)
			continue
		}
		var got []uint32
		for _, a := range op.Args {
			got = append(got, ExprType(a))
		}
		if op.OpNo != tc.opno || len(got) != 2 || got[0] != tc.argTypes[0] || got[1] != tc.argTypes[1] || op.Loc != 20 {
			t.Errorf("%s: got opno %d args %v loc %d, want opno %d args %v", tc.name, op.OpNo, got, op.Loc, tc.opno, tc.argTypes)
		}
	}
}
