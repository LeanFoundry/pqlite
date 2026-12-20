package pgfunc_test

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// seqSession records the sequence calls and answers with the values of its fields.
type seqSession struct {
	fakeSession
	calls []string
}

func (s *seqSession) NextVal(oid uint32) (int64, error) {
	s.calls = append(s.calls, fmt.Sprint("nextval ", oid))
	return 11, nil
}

func (s *seqSession) CurrVal(oid uint32) (int64, error) {
	s.calls = append(s.calls, fmt.Sprint("currval ", oid))
	return 12, nil
}

func (s *seqSession) LastVal() (int64, error) {
	s.calls = append(s.calls, "lastval")
	return 13, nil
}

func (s *seqSession) TextRegClass(name string) (uint32, error) {
	s.calls = append(s.calls, "regclass "+name)
	return 16401, nil
}

func (s *seqSession) SetVal(oid uint32, v int64, called bool) (int64, error) {
	s.calls = append(s.calls, fmt.Sprint("setval ", oid, " ", v, " ", called))
	if v < 0 {
		return 0, pgerr.New(pgerr.NumericValueOutOfRange, "setval: value %d is out of bounds", v)
	}
	return v, nil
}

// TestSequenceFunctions: nextval, currval, lastval, setval and the text to regclass cast hand the sequence OID and the values to
// the session, and a NULL argument gives NULL without a call, as the strict functions do.
func TestSequenceFunctions(t *testing.T) {
	s := &seqSession{}
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Session: s}
	for _, c := range []struct {
		oid  int32
		args []pgtypes.Datum
		want pgtypes.Datum
		call string
	}{
		{pgoid.F_NEXTVAL, []pgtypes.Datum{int64(16400)}, int64(11), "nextval 16400"},
		{pgoid.F_CURRVAL, []pgtypes.Datum{int64(16400)}, int64(12), "currval 16400"},
		{pgoid.F_LASTVAL, nil, int64(13), "lastval"},
		{pgoid.F_SETVAL_REGCLASS_INT8, []pgtypes.Datum{int64(16400), int64(100)}, int64(100), "setval 16400 100 true"},
		{pgoid.F_SETVAL_REGCLASS_INT8_BOOL, []pgtypes.Datum{int64(16400), int64(100), int64(0)}, int64(100), "setval 16400 100 false"},
		{pgoid.F_SETVAL_REGCLASS_INT8_BOOL, []pgtypes.Datum{int64(16400), int64(100), int64(1)}, int64(100), "setval 16400 100 true"},
		{pgoid.F_REGCLASS, []pgtypes.Datum{"ddl_s"}, int64(16401), "regclass ddl_s"},
		{pgoid.F_REGCLASS, []pgtypes.Datum{nil}, nil, ""},
		{pgoid.F_NEXTVAL, []pgtypes.Datum{nil}, nil, ""},
		{pgoid.F_SETVAL_REGCLASS_INT8, []pgtypes.Datum{int64(16400), nil}, nil, ""},
	} {
		s.calls = nil
		got, ok, err := ctx.Call(uint32(c.oid), 0, c.args)
		if !ok || err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("function %d(%v) = %#v, %v, %v; want %#v", c.oid, c.args, got, ok, err, c.want)
		}
		if want := fmt.Sprint(c.call); (len(s.calls) == 0 && c.call != "") || (len(s.calls) == 1 && s.calls[0] != want) || len(s.calls) > 1 {
			t.Errorf("function %d(%v): calls %v, want %q", c.oid, c.args, s.calls, c.call)
		}
	}
	_, _, err := ctx.Call(pgoid.F_SETVAL_REGCLASS_INT8, 0, []pgtypes.Datum{int64(16400), int64(-1)})
	if pe, ok := err.(*pgerr.Error); !ok || pe.Code != "22003" {
		t.Errorf("setval error %v, want 22003 from the session", err)
	}
}
