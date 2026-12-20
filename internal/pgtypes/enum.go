package pgtypes

import (
	"fmt"
	"slices"
	"sort"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// An enum type is stored as the enumsortorder of its label in pg_enum (a float4, held as a float64), which SQLite
// orders as the type is ordered, so the column is compared, indexed and grouped natively. PostgreSQL stores the OID
// of the label and compares the OIDs only where they are known to sort correctly (enum.c); this form needs no such
// test. The labels live in the catalog, which a codec reaches through Env.Enums: the codec of an enum type is
// made for one type OID (EnumType) and has no label of its own, so that RENAME VALUE needs no change to a stored
// value, and a type made later needs no registration.

// EnumValue is one row of pg_enum. Unsafe is set for a value that ALTER TYPE ADD VALUE made in the transaction that
// reads it, on a type that is older than the transaction (check_safe_enum_use, enum.c:67).
type EnumValue struct {
	OID    uint32
	Label  string
	Order  float64
	Unsafe bool
}

// CheckSafe is check_safe_enum_use (enum.c:67): 55P04 for a value that ALTER TYPE ADD VALUE made in this transaction,
// on the enum type typ, whose name only an unsafe value asks e for.
func (v EnumValue) CheckSafe(e *Env, typ uint32) error {
	if !v.Unsafe {
		return nil
	}
	pe := pgerr.New(pgerr.UnsafeNewEnumValueUsage, "unsafe use of new value \"%s\" of enum type %s", v.Label, e.Enums.TypeName(typ))
	pe.Hint = "New enum values must be committed before they can be used."
	return pe
}

// EnumSet is the labels of an enum type, in the order of their enumsortorder.
type EnumSet struct {
	Type   uint32
	Values []EnumValue
	labels map[string]int
}

// NewEnumSet makes the set of the enum type typ from its pg_enum rows, in any order.
func NewEnumSet(typ uint32, values []EnumValue) *EnumSet {
	vs := slices.Clone(values)
	slices.SortFunc(vs, func(a, b EnumValue) int {
		switch {
		case a.Order < b.Order:
			return -1
		case a.Order > b.Order:
			return 1
		}
		return 0
	})
	labels := make(map[string]int, len(vs))
	for i, v := range vs {
		labels[v.Label] = i
	}
	return &EnumSet{Type: typ, Values: vs, labels: labels}
}

// Index returns the position of the label in the order of the type, or -1.
func (s *EnumSet) Index(label string) int {
	if i, ok := s.labels[label]; ok {
		return i
	}
	return -1
}

// ByOrder returns the value with the enumsortorder order.
func (s *EnumSet) ByOrder(order float64) (EnumValue, bool) {
	i := sort.Search(len(s.Values), func(i int) bool { return s.Values[i].Order >= order })
	if i < len(s.Values) && s.Values[i].Order == order {
		return s.Values[i], true
	}
	return EnumValue{}, false
}

// EnumSource is the catalog as the codecs of enum types see it. The session sets Env.Enums to one that reads the
// snapshot of the statement.
type EnumSource interface {
	// Enum returns the labels of the enum type oid, or nil if oid is not an enum type.
	Enum(oid uint32) (*EnumSet, error)
	// Codec returns the codec of an enum type or of an array of one; ok is false for any other OID.
	Codec(oid uint32) (t Type, ok bool, err error)
	// TypeName is format_type_be of an enum type, for the messages.
	TypeName(oid uint32) string
}

// Resolve is Lookup that also finds the enum types and the arrays of them, through e.Enums. A catalog error is
// the error; an OID that no codec has is ok false.
func Resolve(oid uint32, e *Env) (t Type, ok bool, err error) {
	if t, ok := Lookup(oid); ok {
		return t, true, nil
	}
	if e == nil || e.Enums == nil {
		return nil, false, nil
	}
	return e.Enums.Codec(oid)
}

// domainType is the codec of a domain: that of its base type under the domain's OID.
type domainType struct {
	Type
	oid uint32
}

func (d *domainType) OID() uint32 { return d.oid }

// DomainType is the codec of the domain oid over the codec base of its base type (domain_in and domain_recv, domains.c). A value
// reads and prints as the base type's does. The constraints are not checked here: the CoerceToDomain that the analyzer puts
// where a value becomes one of the domain checks them.
func DomainType(oid uint32, base Type) Type { return &domainType{Type: base, oid: oid} }

// BaseOID is the OID of the base type of t when t is the codec of a domain, else its own: where the type of a value decides
// how SQLite compares it, a domain compares as its base type.
func BaseOID(t Type) uint32 {
	if d, ok := t.(*domainType); ok {
		return BaseOID(d.Type)
	}
	return t.OID()
}

// EnumType is the codec of the enum type oid: enum_in, enum_out, enum_recv and enum_send (enum.c).
func EnumType(oid uint32) Type { return enumType(oid) }

func enumType(oid uint32) *typ {
	name := fmt.Sprintf("enum %d", oid)
	set := func(e *Env) (*EnumSet, error) {
		if e == nil || e.Enums == nil {
			return nil, pgerr.New(pgerr.InternalError, "pgtypes: no catalog to read the labels of enum type %d", oid)
		}
		s, err := e.Enums.Enum(oid)
		if err == nil && s == nil {
			err = pgerr.New(pgerr.InternalError, "pgtypes: type %d is not an enum type", oid)
		}
		return s, err
	}
	// lookup is the search of enum_in and enum_recv for a label, and check_safe_enum_use of the row it finds.
	lookup := func(label string, e *Env) (Datum, error) {
		s, err := set(e)
		if err != nil {
			return nil, err
		}
		// A label is a name: at most NAMEDATALEN - 1 bytes.
		i := -1
		if len(label) < 64 {
			i = s.Index(label)
		}
		if i < 0 {
			return nil, pgerr.New(pgerr.InvalidTextRepresentation, "invalid input value for enum %s: \"%s\"", e.Enums.TypeName(oid), label)
		}
		v := s.Values[i]
		if err := v.CheckSafe(e, oid); err != nil {
			return nil, err
		}
		return v.Order, nil
	}
	label := func(d Datum, e *Env) (string, error) {
		s, err := set(e)
		if err != nil {
			return "", err
		}
		var order float64
		switch v := d.(type) {
		case float64:
			order = v
		case int64:
			order = float64(v)
		default:
			return "", badDatum(name, d)
		}
		v, ok := s.ByOrder(order)
		if !ok {
			return "", pgerr.New(pgerr.InvalidBinaryRepresentation, "invalid internal value for enum: %v", order)
		}
		return v.Label, nil
	}
	return &typ{
		oid: oid, name: name, storage: "REAL", cmp: Native,
		in:  func(s string, _ int32, e *Env) (Datum, error) { return lookup(s, e) },
		out: label,
		recv: func(m *msgBuf, _ int32, e *Env) (Datum, error) {
			return lookup(string(m.rest()), e)
		},
		send: func(d Datum, e *Env) ([]byte, error) {
			s, err := label(d, e)
			return []byte(s), err
		},
	}
}

// EnumArrayType is the codec of the array type oid of the enum type elem.
func EnumArrayType(oid, elem uint32) Type {
	return arrayTypeOf(oid, elem, fmt.Sprintf("enum array %d", oid), func() *typ { return enumType(elem) })
}
