package exec

import (
	"context"
	"database/sql/driver"
	"encoding/binary"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// A Row column is record_out of the stored record, with the name of a reg* field from the Namer; binary format is
// record_send.
func TestEncodeRecord(t *testing.T) {
	blob, err := pgtypes.AppendRecord(pgtypes.RecordHeader([]string{"a", "r", "t"}, []uint32{pgoid.INT4OID, pgoid.REGTYPEOID, pgoid.TEXTOID}),
		[]pgtypes.Datum{int64(1), int64(23), "x y"})
	if err != nil {
		t.Fatal(err)
	}
	cols := []rewrite.Column{{Name: "s", Type: pgoid.RECORDOID, TypMod: -1, TypLen: -1, Row: true}}
	wantText(t, encode(t, nil, nil, cols, blob), `(1,23,"x y")`)
	n := &fakeNamer{names: map[[2]uint32]string{{pgoid.REGTYPEOID, 23}: "integer"}}
	wantText(t, encode(t, nil, n, cols, blob), `(1,integer,"x y")`)
	wantText(t, encode(t, nil, n, cols, nil), "<NULL>")

	e, err := newEncoder(context.Background(), cols, nil, nil, []int16{1})
	if err != nil {
		t.Fatal(err)
	}
	// record_send: the number of columns, then each column's type OID and its length and value.
	if out, err := e.row([]driver.Value{blob}); err != nil {
		t.Errorf("binary record: %v", err)
	} else if len(out[0]) < 4 || binary.BigEndian.Uint32(out[0]) != 3 {
		t.Errorf("binary record: % x", out[0])
	}
}
