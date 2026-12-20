package catalog

import (
	"context"
	"slices"
	"unsafe"

	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// CompositeFields returns the live columns of the composite type typOID, in attnum order: the type made by CREATE TYPE
// ... AS and the row type of a table or view. It returns nil for a type that is not composite. The columns of a
// snapshot generation are answered once.
func (s *Snapshot) CompositeFields(ctx context.Context, typOID uint32) ([]pgtypes.CompositeField, error) {
	m := s.memoized()
	if f, ok := m.fields[typOID]; ok {
		return f, nil
	}
	ty, err := s.Type(ctx, typOID)
	if err != nil || ty == nil || ty.Typtype != 'c' {
		return nil, err
	}
	atts, err := s.Attributes(ctx, ty.Relid)
	if err != nil {
		return nil, err
	}
	fields := make([]pgtypes.CompositeField, 0, len(atts))
	for _, a := range atts {
		if !a.IsDropped {
			fields = append(fields, pgtypes.CompositeField{Name: a.Name, OID: a.TypeID, TypMod: a.TypMod, AttNum: a.Num, Coll: a.Collation})
		}
	}
	m.fields[typOID] = fields
	return fields, nil
}

// ValueCodec is Codec for a value that a query computes or reads: it also gives a codec to a composite type, the row
// type of a table or view, and the array type of one, when every field type has a codec of this kind. A column that
// is declared with such a type is not stored: DDL and COPY keep Codec, which has none for it.
func (s *Snapshot) ValueCodec(ctx context.Context, oid uint32) (t pgtypes.Type, ok bool, err error) {
	if t, ok, err := s.Codec(ctx, oid); ok || err != nil {
		return t, ok, err
	}
	m := s.memoized()
	if c, ok := m.values[oid]; ok {
		return c.t, c.t != nil, nil
	}
	k := key{kind: kValueCodec, a: oid}
	if v, ok := s.get(k); ok {
		c := v.(*codecRow)
		m.values[oid] = c
		return c.t, c.t != nil, nil
	}
	var c codecRow
	if c.t, err = s.valueCodec(ctx, oid); err != nil {
		return nil, false, err
	}
	m.values[oid] = s.put(k, &c, int(unsafe.Sizeof(c))).(*codecRow)
	return c.t, c.t != nil, nil
}

func (s *Snapshot) valueCodec(ctx context.Context, oid uint32) (pgtypes.Type, error) {
	ty, err := s.Type(ctx, oid)
	if err != nil || ty == nil {
		return nil, err
	}
	if ty.Category == 'A' && ty.Elem != 0 {
		el, err := s.Type(ctx, ty.Elem)
		if err != nil || el == nil || el.Typtype != 'c' {
			return nil, err
		}
		fields, types, err := s.compositeCodecs(ctx, ty.Elem)
		if err != nil || types == nil {
			return nil, err
		}
		return pgtypes.CompositeArrayType(oid, ty.Elem, fields, types), nil
	}
	if ty.Typtype != 'c' {
		return nil, nil
	}
	fields, types, err := s.compositeCodecs(ctx, oid)
	if err != nil || types == nil {
		return nil, err
	}
	return pgtypes.CompositeType(oid, fields, types), nil
}

// compositeCodecs is the fields of the composite type oid and the value codec of each: nil codecs when a field has none.
func (s *Snapshot) compositeCodecs(ctx context.Context, oid uint32) ([]pgtypes.CompositeField, []pgtypes.Type, error) {
	fields, err := s.CompositeFields(ctx, oid)
	if err != nil {
		return nil, nil, err
	}
	types := make([]pgtypes.Type, len(fields))
	fields = slices.Clone(fields) // the fields are the memo's
	for i, f := range fields {
		t, ok, err := s.ValueCodec(ctx, f.OID)
		if err != nil || !ok {
			return nil, nil, err
		}
		types[i] = t
		if fields[i].Constrained, err = s.DomainConstrained(ctx, f.OID); err != nil {
			return nil, nil, err
		}
	}
	return fields, types, nil
}
