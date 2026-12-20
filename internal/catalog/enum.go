package catalog

import (
	"context"
	"database/sql/driver"
	"slices"
	"unsafe"

	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// Enum is a pg_enum row.
type Enum struct {
	OID, TypID uint32
	Order      float64 // enumsortorder, a float4
	Label      string
}

const enumCols = "p.oid, p.enumtypid, p.enumsortorder, p.enumlabel"

var enumSpec = spec[Enum]{"pg_enum", enumCols, scanEnum, sizeEnum}

func scanEnum(r []driver.Value) (*Enum, error) {
	e := &Enum{OID: u32(r[0]), TypID: u32(r[1]), Label: text(r[3])}
	switch v := r[2].(type) {
	case float64:
		e.Order = v
	case int64:
		e.Order = float64(v)
	}
	return e, nil
}

func sizeEnum(e *Enum) int {
	if e == nil {
		return 0
	}
	return int(unsafe.Sizeof(*e)) + len(e.Label)
}

// Enums returns the pg_enum rows of the enum type typid, in the order of enumsortorder.
func (s *Snapshot) Enums(ctx context.Context, typid uint32) ([]*Enum, error) {
	return loadRows(ctx, s, key{kind: kEnumRows, a: typid}, enumSpec, "p.enumtypid = ?", " ORDER BY p.enumsortorder", int64(typid))
}

// uncommittedEnums is what pg_enum.c keeps in uncommitted_enum_types and uncommitted_enum_values: the enum types
// that CREATE TYPE made in the transaction at the outermost level, and the values that ALTER TYPE ADD VALUE made in
// it on a type that is not one of those. The write Tx holds it, and it ends with the Tx, as PostgreSQL clears the
// tables at the end of the transaction (AtEOXact_Enum).
type uncommittedEnums struct {
	types, values map[uint32]bool
}

// NoteEnumType records the enum type typid as made by this transaction (EnumValuesCreate, pg_enum.c:96).
func (t *Tx) NoteEnumType(typid uint32) {
	if t.enums.types == nil {
		t.enums.types = make(map[uint32]bool)
	}
	t.enums.types[typid] = true
}

// EnumTypeUncommitted is EnumTypeUncommitted (pg_enum.c:687).
func (t *Tx) EnumTypeUncommitted(typid uint32) bool { return t.enums.types[typid] }

// NoteEnumValue records the enum value oid as made by this transaction, so that reading it is unsafe (AddEnumLabel,
// pg_enum.c:593).
func (t *Tx) NoteEnumValue(oid uint32) {
	if t.enums.values == nil {
		t.enums.values = make(map[uint32]bool)
	}
	t.enums.values[oid] = true
	t.memo = nil // the sets that it flags change
}

// enumMemo is the answers of Enum, Codec, ValueCodec and CompositeFields for one generation of the cache.
type enumMemo struct {
	gen    *generation
	sets   map[uint32]*pgtypes.EnumSet
	codecs map[uint32]*codecRow
	values map[uint32]*codecRow
	fields map[uint32][]pgtypes.CompositeField
}

func (s *Snapshot) memoized() *enumMemo {
	if s.memo == nil || s.memo.gen != s.gen {
		s.memo = &enumMemo{gen: s.gen, sets: map[uint32]*pgtypes.EnumSet{}, codecs: map[uint32]*codecRow{}, values: map[uint32]*codecRow{}, fields: map[uint32][]pgtypes.CompositeField{}}
	}
	return s.memo
}

// Enum returns the labels of the enum type typid, none for an empty one, or nil when it is not an enum type. A value that this
// transaction added with ALTER TYPE ADD VALUE is marked Unsafe, which the codec refuses to read
// (check_safe_enum_use, enum.c:67).
func (s *Snapshot) Enum(ctx context.Context, typid uint32) (*pgtypes.EnumSet, error) {
	m := s.memoized()
	if set, ok := m.sets[typid]; ok {
		return set, nil
	}
	set, err := s.enumSet(ctx, typid)
	if err == nil {
		m.sets[typid] = set
	}
	return set, err
}

func (s *Snapshot) enumSet(ctx context.Context, typid uint32) (*pgtypes.EnumSet, error) {
	k := key{kind: kEnumSet, a: typid}
	var set *pgtypes.EnumSet
	if v, ok := s.get(k); ok {
		set = v.(*pgtypes.EnumSet)
	} else {
		rows, current, err := fetch(ctx, s, enumSpec, "p.enumtypid = ?", "", []driver.Value{int64(typid)})
		if err != nil {
			return nil, err
		}
		ty, err := s.Type(ctx, typid)
		if err != nil {
			return nil, err
		}
		if len(rows) > 0 || (ty != nil && ty.Typtype == 'e') { // an enum type without labels has an empty set
			vals := make([]pgtypes.EnumValue, len(rows))
			for i, r := range rows {
				vals[i] = pgtypes.EnumValue{OID: r.OID, Label: r.Label, Order: r.Order}
			}
			set = pgtypes.NewEnumSet(typid, vals)
		}
		if current {
			set = s.put(k, set, sizeEnumSet(set, rows)).(*pgtypes.EnumSet)
		}
	}
	if set == nil || s.enums == nil || len(s.enums.values) == 0 {
		return set, nil
	}
	if !slices.ContainsFunc(set.Values, func(v pgtypes.EnumValue) bool { return s.enums.values[v.OID] }) {
		return set, nil
	}
	vals := slices.Clone(set.Values)
	for i := range vals {
		vals[i].Unsafe = s.enums.values[vals[i].OID]
	}
	return pgtypes.NewEnumSet(typid, vals), nil
}

// sizeEnumSet is what a cached enum set holds: its values, their labels and the label index.
func sizeEnumSet(set *pgtypes.EnumSet, rows []*Enum) int {
	if set == nil {
		return 0
	}
	n := int(unsafe.Sizeof(*set))
	for _, r := range rows {
		n += int(unsafe.Sizeof(pgtypes.EnumValue{})) + 2*len(r.Label) + 48
	}
	return n
}

// codecRow is the cached answer of Codec.
type codecRow struct{ t pgtypes.Type }

// Codec returns the codec of the type oid: the built-in one, or one made for an enum type or for the array type of
// one. ok is false when the type has none.
func (s *Snapshot) Codec(ctx context.Context, oid uint32) (t pgtypes.Type, ok bool, err error) {
	if t, ok := pgtypes.Lookup(oid); ok {
		return t, true, nil
	}
	m := s.memoized()
	if c, ok := m.codecs[oid]; ok {
		return c.t, c.t != nil, nil
	}
	k := key{kind: kCodec, a: oid}
	if v, ok := s.get(k); ok {
		c := v.(*codecRow)
		m.codecs[oid] = c
		return c.t, c.t != nil, nil
	}
	ty, err := s.Type(ctx, oid)
	if err != nil || ty == nil {
		return nil, false, err
	}
	var c codecRow
	switch {
	case ty.Typtype == 'd':
		// A domain stores and prints its values as its base type does; the constraints are checked where a value is
		// converted to the domain.
		base, ok, err := s.Codec(ctx, ty.BaseType)
		if err != nil {
			return nil, false, err
		}
		if ok {
			c.t = pgtypes.DomainType(oid, base)
		}
	case ty.Typtype == 'e':
		c.t = pgtypes.EnumType(oid)
	case ty.Category == 'A' && ty.Elem != 0:
		el, err := s.Type(ctx, ty.Elem)
		if err != nil {
			return nil, false, err
		}
		if el != nil && el.Typtype == 'e' {
			c.t = pgtypes.EnumArrayType(oid, ty.Elem)
		}
	}
	// The row of the type is cached under the snapshot's version, and so is the codec made from it.
	m.codecs[oid] = s.put(k, &c, int(unsafe.Sizeof(c))).(*codecRow)
	return c.t, c.t != nil, nil
}

// InsertEnum adds a pg_enum row.
func (t *Tx) InsertEnum(ctx context.Context, e *Enum) error {
	return t.insertRow(ctx, "pg_enum", enumCols, fill{}, []driver.Value{id(e.OID), id(e.TypID), e.Order, e.Label})
}

// UpdateEnumLabel renames the enum value oid.
func (t *Tx) UpdateEnumLabel(ctx context.Context, oid uint32, label string) error {
	_, err := t.Exec(ctx, `UPDATE pg_enum SET enumlabel = ? WHERE oid = ?`, label, id(oid))
	return err
}

// DeleteEnums removes the pg_enum rows of the enum type typid (EnumValuesDelete, pg_enum.c:316).
func (t *Tx) DeleteEnums(ctx context.Context, typid uint32) error {
	_, err := t.deleteRows(ctx, "pg_enum", "enumtypid = ?", id(typid))
	return err
}
