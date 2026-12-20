package catalog

import (
	"context"
	"database/sql/driver"
	"unsafe"
)

// Aggregate is a pg_aggregate row.
type Aggregate struct {
	FnOID                       uint32
	Kind                        byte
	NumDirectArgs               int16
	TransFn, FinalFn, TransType uint32
}

// Opclass is a pg_opclass row.
type Opclass struct {
	OID, Method, Family, InType, Namespace uint32
	Name                                   string
}

// Amop is a pg_amop row.
type Amop struct {
	Family, Left, Right, Method, Opr uint32
	Strategy                         int16
}

// Range is a pg_range row.
type Range struct{ Type, Subtype, Multirange uint32 }

const (
	rangeCols   = "p.rngtypid, p.rngsubtype, p.rngmultitypid"
	aggCols     = "p.aggfnoid, p.aggkind, p.aggnumdirectargs, p.aggtransfn, p.aggfinalfn, p.aggtranstype"
	opclassCols = "p.oid, p.opcmethod, p.opcfamily, p.opcintype, p.opcnamespace, p.opcname"
	amopCols    = "p.amopfamily, p.amoplefttype, p.amoprighttype, p.amopmethod, p.amopopr, p.amopstrategy"
)

func scanAggregate(r []driver.Value) (*Aggregate, error) {
	return &Aggregate{FnOID: u32(r[0]), Kind: char(r[1]), NumDirectArgs: int16(i64(r[2])), TransFn: u32(r[3]),
		FinalFn: u32(r[4]), TransType: u32(r[5])}, nil
}

func scanRange(r []driver.Value) (*Range, error) {
	return &Range{Type: u32(r[0]), Subtype: u32(r[1]), Multirange: u32(r[2])}, nil
}

func sizeRange(r *Range) int {
	if r == nil {
		return 0
	}
	return int(unsafe.Sizeof(*r))
}

var rangeSpec = spec[Range]{"pg_range", rangeCols, scanRange, sizeRange}

func scanOpclass(r []driver.Value) (*Opclass, error) {
	return &Opclass{OID: u32(r[0]), Method: u32(r[1]), Family: u32(r[2]), InType: u32(r[3]), Namespace: u32(r[4]),
		Name: text(r[5])}, nil
}

func scanAmop(r []driver.Value) (*Amop, error) {
	return &Amop{Family: u32(r[0]), Left: u32(r[1]), Right: u32(r[2]), Method: u32(r[3]), Opr: u32(r[4]),
		Strategy: int16(i64(r[5]))}, nil
}

func sizeAggregate(a *Aggregate) int {
	if a == nil {
		return 0
	}
	return int(unsafe.Sizeof(*a))
}

var aggSpec = spec[Aggregate]{"pg_aggregate", aggCols, scanAggregate, sizeAggregate}

// opclassList and amopList are cached lists of rows.
type (
	opclassList []*Opclass
	amopList    []*Amop
)

func sizeOpclasses(l *opclassList) int {
	return int(unsafe.Sizeof(*l)) + len(*l)*(8+int(unsafe.Sizeof(Opclass{})))
}

func sizeAmops(l *amopList) int {
	return int(unsafe.Sizeof(*l)) + len(*l)*(8+int(unsafe.Sizeof(Amop{})))
}

// Aggregate returns the pg_aggregate row of the function fnoid, or nil when it is no aggregate.
func (s *Snapshot) Aggregate(ctx context.Context, fnoid uint32) (*Aggregate, error) {
	return loadOne(ctx, s, key{kind: kAggregate, a: fnoid}, aggSpec, "p.aggfnoid = ?", int64(fnoid))
}

// Range returns the pg_range row of the range type typ or of its multirange type, or nil when typ is
// neither.
func (s *Snapshot) Range(ctx context.Context, typ uint32) (*Range, error) {
	return loadOne(ctx, s, key{kind: kRange, a: typ}, rangeSpec, "p.rngtypid = ? OR p.rngmultitypid = ?", int64(typ), int64(typ))
}

func sizeOpclass(o *Opclass) int {
	if o == nil {
		return 0
	}
	return int(unsafe.Sizeof(*o)) + len(o.Name)
}

var opclassSpec = spec[Opclass]{"pg_opclass", opclassCols, scanOpclass, sizeOpclass}

// Opclass returns the pg_opclass row with the OID oid, or nil when there is none.
func (s *Snapshot) Opclass(ctx context.Context, oid uint32) (*Opclass, error) {
	return loadOne(ctx, s, key{kind: kOpclass, a: oid}, opclassSpec, "p.oid = ?", int64(oid))
}

// DefaultOpclasses returns the default operator classes of the access method am, ordered by OID.
func (s *Snapshot) DefaultOpclasses(ctx context.Context, am uint32) ([]*Opclass, error) {
	k := key{kind: kOpclassAM, a: am}
	if v, ok := s.get(k); ok {
		return *v.(*opclassList), nil
	}
	rows, current, err := fetch(ctx, s, spec[Opclass]{"pg_opclass", opclassCols, scanOpclass, nil}, "p.opcmethod = ? AND p.opcdefault = 1",
		" ORDER BY p.oid", []driver.Value{int64(am)})
	if err != nil {
		return nil, err
	}
	l := opclassList(rows)
	if !current {
		return rows, nil
	}
	return *s.put(k, &l, sizeOpclasses(&l)).(*opclassList), nil
}

// AmopsByOperator returns the search-purpose pg_amop rows of the operator opr, ordered by family.
func (s *Snapshot) AmopsByOperator(ctx context.Context, opr uint32) ([]*Amop, error) {
	k := key{kind: kAmopOpr, a: opr}
	if v, ok := s.get(k); ok {
		return *v.(*amopList), nil
	}
	rows, current, err := fetch(ctx, s, spec[Amop]{"pg_amop", amopCols, scanAmop, nil}, "p.amopopr = ? AND p.amoppurpose = 's'",
		" ORDER BY p.amopfamily, p.oid", []driver.Value{int64(opr)})
	if err != nil {
		return nil, err
	}
	l := amopList(rows)
	if !current {
		return rows, nil
	}
	return *s.put(k, &l, sizeAmops(&l)).(*amopList), nil
}

// amopsByFamily returns every pg_amop row of an operator family.
func (s *Snapshot) amopsByFamily(ctx context.Context, family uint32) ([]*Amop, error) {
	k := key{kind: kAmopFamily, a: family}
	if v, ok := s.get(k); ok {
		return *v.(*amopList), nil
	}
	rows, current, err := fetch(ctx, s, spec[Amop]{"pg_amop", amopCols, scanAmop, nil}, "p.amopfamily = ?",
		" ORDER BY p.oid", []driver.Value{int64(family)})
	if err != nil {
		return nil, err
	}
	l := amopList(rows)
	if !current {
		return rows, nil
	}
	return *s.put(k, &l, sizeAmops(&l)).(*amopList), nil
}

// AmopOperator returns the operator of strategy for the types left and right in the operator family
// (get_opfamily_member), 0 when there is none.
func (s *Snapshot) AmopOperator(ctx context.Context, family, left, right uint32, strategy int16) (uint32, error) {
	amops, err := s.amopsByFamily(ctx, family)
	if err != nil {
		return 0, err
	}
	for _, a := range amops {
		if a.Left == left && a.Right == right && a.Strategy == strategy {
			return a.Opr, nil
		}
	}
	return 0, nil
}
