package analyze

import (
	"context"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func TestSelectCandidate(t *testing.T) {
	p := testAnalyzer(t).state(context.Background(), "", nil, ExprKindSelectTarget)
	const (
		unk = pgoid.UNKNOWNOID
		i2  = pgoid.INT2OID
		i4  = pgoid.INT4OID
		i8  = pgoid.INT8OID
		f8  = pgoid.FLOAT8OID
		txt = pgoid.TEXTOID
		b   = pgoid.BOOLOID
	)
	type args = []uint32
	tests := []struct {
		name   string
		inputs args
		cands  []args
		want   int // index of the chosen candidate, or -1
	}{
		{"1 most exact matches", args{i4, unk}, []args{{i4, txt}, {i8, txt}}, 0},
		{"1 no exact match keeps all", args{i4}, []args{{i2}, {i2}}, -1},
		{"2 preferred type of the category", args{i4}, []args{{i8}, {f8}}, 1},
		{"2 a preferred type of another category does not count", args{i4}, []args{{b}, {txt}}, -1},
		{"3 no unknown input and nothing left", args{i4}, []args{{i2}, {i8}}, -1},
		{"4 string wins at an unknown input", args{unk}, []args{{i4}, {txt}}, 1},
		{"4 string wins whatever the order", args{unk}, []args{{txt}, {i4}}, 0},
		{"4 preferred type of the category wins", args{unk}, []args{{i4}, {f8}}, 1},
		{"4 all of one category and none preferred", args{unk}, []args{{i2}, {i8}}, -1},
		{"4 conflict without a string gives up", args{unk}, []args{{i4}, {b}}, -1},
		{"4 conflict abandons the stage, 5 decides", args{unk, i8}, []args{{b, i8}, {f8, i8}}, 1},
		{"5 unknown takes the one known type", args{unk, i4}, []args{{i8, b}, {i4, i4}}, 1},
		{"5 known types that differ", args{unk, i4, i8}, []args{{b, i4, i8}, {f8, i4, i8}}, -1},
		{"5 two candidates accept it", args{unk, i2}, []args{{i4, i4}, {i8, i8}}, -1},
	}
	for _, tc := range tests {
		var cands []*candidate
		for i, a := range tc.cands {
			cands = append(cands, &candidate{oid: uint32(i + 1), args: a})
		}
		got, err := p.funcSelectCandidate(tc.inputs, cands)
		idx := -1
		if got != nil {
			idx = int(got.oid) - 1
		}
		if err != nil || idx != tc.want {
			t.Errorf("%s: got %d, %v, want %d", tc.name, idx, err, tc.want)
		}
	}
}
