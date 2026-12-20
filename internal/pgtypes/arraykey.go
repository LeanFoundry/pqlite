package pgtypes

import (
	"encoding/binary"
	"math"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// MaxArrayKey is the longest sort key of an array: SQLite's limit on the length of a value
// (SQLITE_LIMIT_LENGTH), which a key longer than it could not be returned in.
const MaxArrayKey = 8 << 20

// ArrayKey is the order-preserving key of the stored array b: comparing two keys bytewise gives the
// order of array_cmp (arrayfuncs.c:4019) and equal keys are the arrays that array_eq (arrayfuncs.c:3848)
// finds equal. Each element is 0x01 and its key, or 0x02 for NULL, which array_cmp puts after every
// value; the elements end with 0x00, so that an array that is the start of another sorts first, as the
// count of elements comes next in array_cmp. The dimensions follow in array_cmp's order: their number, the
// size of each, the lower bound of each. The key of an element is self-delimiting: a number is 8 bytes;
// text and bytes have each 0x00 written as 0x00 0xFF and end with 0x00 0x00. limit is the longest key
// allowed; one that passes it is 54000.
func ArrayKey(b []byte, limit int) ([]byte, error) { return ArrayKeyIn(b, limit, nil) }

// ArrayKeyIn is ArrayKey for an array of an enum type too, whose codec env gives.
func ArrayKeyIn(b []byte, limit int, env *Env) ([]byte, error) {
	return arrayKeyIn(b, limit, env, false)
}

// ArrayEqKeyIn is ArrayKeyIn for a test of equality: an element type with no ordering is refused with the
// message of array_eq (lookup_type_cache for the equality operator, arrayfuncs.c:3848), not that of array_cmp.
func ArrayEqKeyIn(b []byte, limit int, env *Env) ([]byte, error) {
	return arrayKeyIn(b, limit, env, true)
}

func arrayKeyIn(b []byte, limit int, env *Env, eq bool) ([]byte, error) {
	r, err := NewArrayReader(b)
	if err != nil {
		return nil, err
	}
	t, ok, err := Resolve(r.ElemOID, env)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, "pgtypes: element type %d is not known", r.ElemOID)
	}
	return arrayKeyOf(r, t, limit, eq)
}

// HasEqualityOperator says that PostgreSQL finds an equality operator for the type oid (lookup_type_cache,
// TYPECACHE_EQ_OPR_FINFO). json, jsonpath, void, unknown and pg_node_tree have none. aclitem has one but no ordering, so
// its compare kind is None and this is not a test of that kind.
func HasEqualityOperator(oid uint32) bool {
	switch oid {
	case pgoid.JSONOID, pgoid.JSONPATHOID, pgoid.VOIDOID, pgoid.UNKNOWNOID, pgoid.PG_NODE_TREEOID:
		return false
	}
	return true
}

// arrayKeyOf is ArrayKey of the array r, whose element type is t.
func arrayKeyOf(r *ArrayReader, t Type, limit int, eq bool) ([]byte, error) {
	if eq && !HasEqualityOperator(t.OID()) {
		return nil, pgerr.New(pgerr.UndefinedFunction, "could not identify an equality operator for type %s", typeName(t.OID()))
	}
	elemKey, err := elementKey(t)
	if err != nil {
		return nil, err
	}
	key := make([]byte, 0, min(len(r.rest)+len(r.rest)/2+16, limit))
	for {
		d, null, ok := r.Next()
		if !ok {
			break
		}
		if null {
			key = append(key, 2)
		} else if key, err = elemKey(append(key, 1), d); err != nil {
			return nil, err
		}
		if len(key) > limit {
			return nil, pgerr.New(pgerr.ProgramLimitExceeded, "array is too large to compare or sort: its sort key passes %d bytes", limit)
		}
	}
	if r.Err() != nil {
		return nil, r.Err()
	}
	key = append(key, 0, byte(len(r.Dims)))
	for _, d := range r.Dims {
		key = binary.BigEndian.AppendUint32(key, uint32(d))
	}
	for _, lb := range r.Lbounds {
		key = binary.BigEndian.AppendUint32(key, uint32(lb)^1<<31)
	}
	return key, nil
}

// OidvectorKey is the order-preserving key of the stored oidvector b: btoidvectorcmp (oid.c:317) compares the
// number of elements first, then the oids as unsigned numbers. (An int2vector is ordered as the array of
// its elements, by ArrayKey.)
func OidvectorKey(b []byte) ([]byte, error) {
	r, err := NewArrayReader(b)
	if err != nil {
		return nil, err
	}
	if r.ElemOID != pgoid.OIDOID || len(r.Dims) != 1 || r.Nulls != 0 {
		return nil, pgerr.New(pgerr.DatatypeMismatch, "array is not a valid oidvector")
	}
	key := binary.BigEndian.AppendUint32(make([]byte, 0, 4*(r.N+1)), uint32(r.N))
	for {
		d, _, ok := r.Next()
		if !ok {
			break
		}
		v, isInt := d.(int64)
		if !isInt {
			return nil, badDatum("oidvector", d)
		}
		key = binary.BigEndian.AppendUint32(key, uint32(v))
	}
	return key, r.Err()
}

// elementKey appends the key of an element, a value that is not NULL, of the type t.
func elementKey(t Type) (func(dst []byte, d Datum) ([]byte, error), error) {
	switch t.Compare() {
	case Key:
		return func(dst []byte, d Datum) ([]byte, error) {
			k, err := t.Key(d)
			return appendEscaped(dst, k), err
		}, nil
	case NativeRTrim:
		return func(dst []byte, d Datum) ([]byte, error) {
			s, ok := d.(string)
			if !ok {
				return nil, badDatum(typeName(t.OID()), d)
			}
			return appendEscaped(dst, []byte(strings.TrimRight(s, " "))), nil
		}, nil
	case Native:
		switch t.Storage() {
		case "INTEGER":
			return func(dst []byte, d Datum) ([]byte, error) {
				v, ok := d.(int64)
				if !ok {
					return nil, badDatum(typeName(t.OID()), d)
				}
				return binary.BigEndian.AppendUint64(dst, uint64(v)^1<<63), nil
			}, nil
		case "", "REAL":
			return func(dst []byte, d Datum) ([]byte, error) {
				return binary.BigEndian.AppendUint64(dst, floatKey(d)), nil
			}, nil
		case "TEXT":
			return func(dst []byte, d Datum) ([]byte, error) {
				s, ok := d.(string)
				if !ok {
					return nil, badDatum(typeName(t.OID()), d)
				}
				return appendEscaped(dst, []byte(s)), nil
			}, nil
		case "BLOB":
			return func(dst []byte, d Datum) ([]byte, error) {
				v, ok := d.([]byte)
				if !ok {
					return nil, badDatum(typeName(t.OID()), d)
				}
				return appendEscaped(dst, v), nil
			}, nil
		}
	}
	return nil, pgerr.New(pgerr.UndefinedFunction, "could not identify a comparison function for type %s", typeName(t.OID()))
}

// floatKey is the order-preserving bits of a float: -0 is 0, and NaN, the string "NaN", is above every number
// (float8_cmp_internal, float.h:394).
func floatKey(d Datum) uint64 {
	var bits uint64
	switch v := d.(type) {
	case float64:
		if v == 0 {
			v = 0 // -0 equals 0
		}
		bits = math.Float64bits(v)
	default:
		bits = nanBits
	}
	if bits>>63 == 1 {
		return ^bits
	}
	return bits | 1<<63
}

// appendEscaped appends b with each 0x00 as 0x00 0xFF, then the end 0x00 0x00.
func appendEscaped(dst, b []byte) []byte {
	for _, c := range b {
		if c == 0 {
			dst = append(dst, 0, 0xFF)
		} else {
			dst = append(dst, c)
		}
	}
	return append(dst, 0, 0)
}

// ElementKey is elementKey for other packages: the function that appends the order-preserving key of a value, that
// is not NULL, of the type t, or an error for a type with no comparison.
func ElementKey(t Type) (func(dst []byte, d Datum) ([]byte, error), error) {
	return elementKey(t)
}
