package pgtypes

import (
	"encoding/binary"
	"fmt"
	"math"
	"sync"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// A value of a composite type, named or not, is the record blob of record.go: its header holds the names and the type
// OIDs of the fields, so that a value needs no catalog to be read as a record. The codec of a named composite type
// adds the checks that the type makes: record_in, record_recv and the key of record_cmp.

// CompositeField is one live column of a composite type. AttNum is its attribute number in the type's pg_attribute
// rows; this package does not use it.
type CompositeField struct {
	Name   string
	OID    uint32
	TypMod int32
	AttNum int16
	Coll   uint32 // the collation of the column, which a selection of the field has
	// Constrained says that the field is of a domain that has a NOT NULL or a CHECK: record_in and record_recv test the field with it,
	// which a codec cannot do, so the text of the type is refused.
	Constrained bool
}

// refuseConstrained is the 0A000 for the text or the binary value of a composite type that has a constrained domain field.
func refuseConstrained(fields []CompositeField) error {
	for _, f := range fields {
		if f.Constrained {
			return pgerr.Unsupported("text input of a composite type that has a field of a domain with constraints")
		}
	}
	return nil
}

// CompositeHeader is the record header of the fields.
func CompositeHeader(fields []CompositeField) []byte {
	names := make([]string, len(fields))
	oids := make([]uint32, len(fields))
	for i, f := range fields {
		names[i], oids[i] = f.Name, f.OID
	}
	return RecordHeader(names, oids)
}

// CompositeType is the codec of the composite type oid, whose live fields are fields, with the codec types[i] for
// fields[i]: record_in, record_out, record_recv and record_send (rowtypes.c), compared by RecordKey.
func CompositeType(oid uint32, fields []CompositeField, types []Type) Type {
	return compositeTyp(oid, fields, types)
}

// CompositeArrayType is the codec of the array type oid of the composite type elem.
func CompositeArrayType(oid, elem uint32, fields []CompositeField, types []Type) Type {
	elemType := sync.OnceValue(func() *typ { return compositeTyp(elem, fields, types) })
	return arrayTypeOf(oid, elem, fmt.Sprintf("composite array %d", oid), elemType)
}

// IsComposite says that t is the codec of a composite type or of RECORD: its values are record blobs.
func IsComposite(t Type) bool {
	tt, ok := t.(*typ)
	return ok && tt.composite
}

func compositeTyp(oid uint32, fields []CompositeField, types []Type) *typ {
	name := fmt.Sprintf("composite %d", oid)
	header := CompositeHeader(fields)
	resolve := func(o uint32) (Type, error) {
		for i, f := range fields {
			if f.OID == o {
				return types[i], nil
			}
		}
		return nil, pgerr.New(pgerr.InternalError, "pgtypes: type %d is not a field of %s", o, name)
	}
	return &typ{
		oid: oid, name: name, storage: "BLOB", cmp: Key, composite: true,
		in: func(s string, _ int32, e *Env) (Datum, error) {
			vals, err := recordIn(s, fields, types, e)
			if err != nil {
				return nil, err
			}
			return AppendRecord(header, vals)
		},
		out: func(d Datum, e *Env) (string, error) { return RecordOut(d, e, nil) },
		recv: func(m *msgBuf, _ int32, e *Env) (Datum, error) {
			vals, err := recordRecv(m, fields, types, e)
			if err != nil {
				return nil, err
			}
			return AppendRecord(header, vals)
		},
		send: RecordSend,
		key: func(d Datum) ([]byte, error) {
			b, ok := d.([]byte)
			if !ok {
				return nil, badDatum(name, d)
			}
			return RecordKey(b, resolve, false)
		},
	}
}

// recordIn is the scan of record_in (rowtypes.c:74): the field values of the text s, nil for an empty field.
func recordIn(s string, fields []CompositeField, types []Type, e *Env) ([]Datum, error) {
	if err := refuseConstrained(fields); err != nil {
		return nil, err
	}
	malformed := func(detail string) error {
		pe := pgerr.New(pgerr.InvalidTextRepresentation, "malformed record literal: \"%s\"", s)
		pe.Detail = detail
		return pe
	}
	p := 0
	for p < len(s) && isSpace(s[p]) {
		p++
	}
	if p >= len(s) || s[p] != '(' {
		return nil, malformed("Missing left parenthesis.")
	}
	p++
	vals := make([]Datum, len(fields))
	var buf []byte
	for i, f := range fields {
		if i > 0 {
			if p < len(s) && s[p] == ',' {
				p++
			} else {
				return nil, malformed("Too few columns.")
			}
		}
		if p < len(s) && (s[p] == ',' || s[p] == ')') {
			continue // an empty field is NULL
		}
		buf = buf[:0]
		inquote := false
		for inquote || p >= len(s) || !(s[p] == ',' || s[p] == ')') {
			if p >= len(s) {
				return nil, malformed("Unexpected end of input.")
			}
			ch := s[p]
			p++
			switch {
			case ch == '\\':
				if p >= len(s) {
					return nil, malformed("Unexpected end of input.")
				}
				buf = append(buf, s[p])
				p++
			case ch == '"':
				if !inquote {
					inquote = true
				} else if p < len(s) && s[p] == '"' {
					buf = append(buf, '"')
					p++
				} else {
					inquote = false
				}
			default:
				buf = append(buf, ch)
			}
		}
		v, err := types[i].In(string(buf), f.TypMod, e)
		if err != nil {
			return nil, err
		}
		vals[i] = v
	}
	if p >= len(s) || s[p] != ')' {
		return nil, malformed("Too many columns.")
	}
	p++
	for p < len(s) && isSpace(s[p]) {
		p++
	}
	if p < len(s) {
		return nil, malformed("Junk after right parenthesis.")
	}
	return vals, nil
}

// recordRecv is record_recv (rowtypes.c:480): the field values of the message m.
func recordRecv(m *msgBuf, fields []CompositeField, types []Type, e *Env) ([]Datum, error) {
	if err := refuseConstrained(fields); err != nil {
		return nil, err
	}
	n, err := m.u32()
	if err != nil {
		return nil, err
	}
	if int32(n) != int32(len(fields)) {
		return nil, pgerr.New(pgerr.DatatypeMismatch, "wrong number of columns: %d, expected %d", int32(n), len(fields))
	}
	vals := make([]Datum, len(fields))
	for i, f := range fields {
		oid, err := m.u32()
		if err != nil {
			return nil, err
		}
		if oid != f.OID {
			return nil, pgerr.New(pgerr.DatatypeMismatch, "binary data has type %d (%s) instead of expected %d (%s) in record column %d",
				oid, typeName(oid), f.OID, typeName(f.OID), i+1)
		}
		l, err := m.u32()
		if err != nil {
			return nil, err
		}
		itemlen := int32(l)
		if itemlen < -1 || int64(itemlen) > int64(m.left()) {
			return nil, pgerr.New(pgerr.InvalidBinaryRepresentation, "insufficient data left in message")
		}
		if itemlen == -1 {
			continue
		}
		p, _ := m.bytes(int(itemlen))
		var d Datum
		done := true
		if tt, ok := types[i].(*typ); ok {
			d, done, err = tt.recvPartial(p, f.TypMod, e)
		} else {
			d, err = types[i].Recv(p, f.TypMod, e)
		}
		if err != nil {
			return nil, err
		}
		if !done {
			return nil, pgerr.New(pgerr.InvalidBinaryRepresentation, "improper binary format in record column %d", i+1)
		}
		vals[i] = d
	}
	return vals, nil
}

// RecordSend is record_send (rowtypes.c:687): the number of fields, then for each the type OID and either -1 or the
// length and the bytes of the field's send function. The field types come from the header of the record d.
func RecordSend(d Datum, e *Env) ([]byte, error) {
	blob, ok := d.([]byte)
	if !ok {
		return nil, badDatum("record", d)
	}
	r, err := NewRecordReader(blob)
	if err != nil {
		return nil, err
	}
	b := binary.BigEndian.AppendUint32(nil, uint32(len(r.Fields)))
	for _, f := range r.Fields {
		b = binary.BigEndian.AppendUint32(b, f.OID)
		v, ok := r.Next()
		if !ok {
			if err := r.Err(); err != nil {
				return nil, err
			}
			return nil, badRecord("fewer values than fields")
		}
		if v == nil {
			b = binary.BigEndian.AppendUint32(b, 0xffffffff)
			continue
		}
		var p []byte
		if f.OID == pgoid.RECORDOID {
			p, err = RecordSend(v, e)
		} else {
			ft, found, rerr := Resolve(f.OID, e)
			if rerr != nil {
				return nil, rerr
			}
			if !found {
				return nil, pgerr.Unsupported("type with OID %d", f.OID)
			}
			p, err = ft.Send(v, e)
		}
		if err != nil {
			return nil, err
		}
		b = binary.BigEndian.AppendUint32(b, uint32(len(p)))
		b = append(b, p...)
	}
	r.Next() // finds a byte after the last value
	return b, r.Err()
}

// RecordKey is the order-preserving key of the record blob: comparing two keys bytewise gives the order of record_cmp
// (rowtypes.c) and equal keys are the records that record_eq finds equal. Each field is 0x01 and its key, or 0x02 for
// NULL, which record_cmp puts after every value, and two NULLs are equal; the fields end with 0x00. resolve gives the
// codec of a field type. With eq, a field type that has no equality operator is refused with the message of
// record_eq, otherwise the key of the field type decides.
func RecordKey(blob []byte, resolve func(oid uint32) (Type, error), eq bool) ([]byte, error) {
	r, err := NewRecordReader(blob)
	if err != nil {
		return nil, err
	}
	key := make([]byte, 0, min(len(blob)+len(blob)/2+16, MaxArrayKey))
	for _, f := range r.Fields {
		var elemKey func([]byte, Datum) ([]byte, error)
		if f.OID != pgoid.RECORDOID {
			if eq && !HasEqualityOperator(f.OID) {
				return nil, pgerr.New(pgerr.UndefinedFunction, "could not identify an equality operator for type %s", typeName(f.OID))
			}
			t, err := resolve(f.OID)
			if err != nil {
				return nil, err
			}
			if elemKey, err = elementKey(t); err != nil {
				return nil, err
			}
		}
		v, ok := r.Next()
		if !ok {
			if err := r.Err(); err != nil {
				return nil, err
			}
			return nil, badRecord("fewer values than fields")
		}
		switch {
		case v == nil:
			key = append(key, 2)
		case f.OID == pgoid.RECORDOID:
			sub, isBlob := v.([]byte)
			if !isBlob {
				return nil, badDatum("record", v)
			}
			k, err := RecordKey(sub, resolve, eq)
			if err != nil {
				return nil, err
			}
			key = append(append(key, 1), k...)
		default:
			if key, err = elemKey(append(key, 1), v); err != nil {
				return nil, err
			}
		}
		if len(key) > MaxArrayKey {
			return nil, pgerr.New(pgerr.ProgramLimitExceeded, "record is too large to compare or sort: its sort key passes %d bytes", MaxArrayKey)
		}
	}
	r.Next() // finds a byte after the last value
	if r.Err() != nil {
		return nil, r.Err()
	}
	return append(key, 0), nil
}

// RecordValues is the fields and the values of the record blob.
func RecordValues(blob []byte) ([]RecordField, []Datum, error) {
	r, err := NewRecordReader(blob)
	if err != nil {
		return nil, nil, err
	}
	vals := make([]Datum, 0, len(r.Fields))
	for range r.Fields {
		v, ok := r.Next()
		if !ok {
			if err := r.Err(); err != nil {
				return nil, nil, err
			}
			return nil, nil, badRecord("fewer values than fields")
		}
		vals = append(vals, v)
	}
	r.Next() // finds a byte after the last value
	return r.Fields, vals, r.Err()
}

// skipRecordHeader gives the number of fields of the record blob and the bytes after its header, without keeping the
// names.
func skipRecordHeader(b []byte) (rest []byte, n int, err error) {
	if len(b) < 2 || b[0] != recordVersion {
		return nil, 0, badRecord("no header")
	}
	b = b[1:]
	cnt, k := binary.Uvarint(b)
	if k <= 0 || cnt > uint64(len(b)) {
		return nil, 0, badRecord("field count")
	}
	b = b[k:]
	for i := uint64(0); i < cnt; i++ {
		_, k := binary.Uvarint(b)
		if k <= 0 {
			return nil, 0, badRecord("cut in the type of field %d", i+1)
		}
		b = b[k:]
		l, k := binary.Uvarint(b)
		if k <= 0 || l > uint64(len(b)-k) {
			return nil, 0, badRecord("cut in the name of field %d", i+1)
		}
		b = b[k+int(l):]
	}
	return b, int(cnt), nil
}

// valueLen is the length of the first value of b: its tag and payload.
func valueLen(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, badRecord("cut before a value")
	}
	switch b[0] {
	case recNull:
		return 1, nil
	case recInt, recFloat:
		if len(b) < 9 {
			return 0, badRecord("cut in a value")
		}
		return 9, nil
	case recText, recBlob:
		l, k := binary.Uvarint(b[1:])
		if k <= 0 || l > uint64(len(b)-1-k) {
			return 0, badRecord("cut in a value")
		}
		return 1 + k + int(l), nil
	}
	return 0, badRecord("tag %d in a value", b[0])
}

// valueOffset is the position in b of value i, counted from 0, of the record blob b.
func valueOffset(b []byte, i int) (int, error) {
	rest, n, err := skipRecordHeader(b)
	if err != nil {
		return 0, err
	}
	if i < 0 || i >= n {
		return 0, pgerr.New(pgerr.InternalError, "field %d is not in a record of %d fields", i+1, n)
	}
	off := len(b) - len(rest)
	for j := 0; j < i; j++ {
		l, err := valueLen(b[off:])
		if err != nil {
			return 0, err
		}
		off += l
	}
	return off, nil
}

// RecordFieldAt is the value of field i, counted from 0, of the record blob; nil for NULL. It does not read the
// names of the header.
func RecordFieldAt(blob []byte, i int) (Datum, error) {
	off, err := valueOffset(blob, i)
	if err != nil {
		return nil, err
	}
	l, err := valueLen(blob[off:])
	if err != nil {
		return nil, err
	}
	v := blob[off : off+l]
	switch v[0] {
	case recInt:
		return int64(binary.BigEndian.Uint64(v[1:])), nil
	case recFloat:
		return math.Float64frombits(binary.BigEndian.Uint64(v[1:])), nil
	case recText, recBlob:
		_, k := binary.Uvarint(v[1:])
		if v[0] == recBlob {
			return append([]byte{}, v[1+k:]...), nil
		}
		return string(v[1+k:]), nil
	}
	return nil, nil
}

// RecordWith is a copy of the record blob with field i, counted from 0, set to d.
func RecordWith(blob []byte, i int, d Datum) ([]byte, error) {
	off, err := valueOffset(blob, i)
	if err != nil {
		return nil, err
	}
	l, err := valueLen(blob[off:])
	if err != nil {
		return nil, err
	}
	b, err := appendRecordValue(append(make([]byte, 0, len(blob)+16), blob[:off]...), d)
	if err != nil {
		return nil, err
	}
	return append(b, blob[off+l:]...), nil
}

// RecordNulls says whether every field of the record blob is NULL and whether none is: the two tests of
// ExecEvalRowNull and ExecEvalRowNotNull (execExprInterp.c:3307). A record with no fields is both.
func RecordNulls(blob []byte) (allNull, noneNull bool, err error) {
	rest, n, err := skipRecordHeader(blob)
	if err != nil {
		return false, false, err
	}
	allNull, noneNull = true, true
	for i := 0; i < n; i++ {
		l, err := valueLen(rest)
		if err != nil {
			return false, false, err
		}
		if rest[0] == recNull {
			noneNull = false
		} else {
			allNull = false
		}
		rest = rest[l:]
	}
	if len(rest) != 0 {
		return false, false, badRecord("%d bytes after the last value", len(rest))
	}
	return allNull, noneNull, nil
}
