package pgtypes

import (
	"encoding/binary"
	"math"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// A record value is the whole row of a table, view, sub-select, CTE or VALUES list, which only the json functions can
// read. Its stored form is a header, which the rewriter writes as a constant, and the values:
//
//	version byte (recordVersion)
//	uvarint field count
//	for each field: uvarint type OID, uvarint name length, name
//	for each field: tag byte and payload: recNull; recInt, 8 bytes big endian; recFloat, 8 bytes of the IEEE bits;
//	    recText and recBlob, uvarint length and bytes
//
// The type OID of a field is that of the column, 2249 for a field that is a record itself.
const recordVersion = 1

const (
	recNull byte = iota
	recInt
	recFloat
	recText
	recBlob
)

// RecordField is the name and the type OID of one field of a record.
type RecordField struct {
	Name string
	OID  uint32
}

func badRecord(format string, args ...any) error {
	return pgerr.New(pgerr.InternalError, "invalid stored record: "+format, args...)
}

// RecordHeader is the header of a record with the given field names and type OIDs.
func RecordHeader(names []string, oids []uint32) []byte {
	b := []byte{recordVersion}
	b = binary.AppendUvarint(b, uint64(len(names)))
	for i, n := range names {
		b = binary.AppendUvarint(b, uint64(oids[i]))
		b = binary.AppendUvarint(b, uint64(len(n)))
		b = append(b, n...)
	}
	return b
}

// AppendRecord is the record of header, with one value for each of its fields. A value is nil, int64, float64, string
// or []byte.
func AppendRecord(header []byte, vals []Datum) ([]byte, error) {
	fields, _, err := readRecordHeader(header)
	if err != nil {
		return nil, err
	}
	if len(fields) != len(vals) {
		return nil, pgerr.New(pgerr.InternalError, "a record of %d fields was given %d values", len(fields), len(vals))
	}
	b := append(make([]byte, 0, len(header)+9*len(vals)), header...)
	for _, v := range vals {
		if b, err = appendRecordValue(b, v); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// appendRecordValue appends the tag and the payload of one value.
func appendRecordValue(b []byte, v Datum) ([]byte, error) {
	switch v := v.(type) {
	case nil:
		b = append(b, recNull)
	case int64:
		b = binary.BigEndian.AppendUint64(append(b, recInt), uint64(v))
	case float64:
		b = binary.BigEndian.AppendUint64(append(b, recFloat), math.Float64bits(v))
	case string:
		b = append(binary.AppendUvarint(append(b, recText), uint64(len(v))), v...)
	case []byte:
		b = append(binary.AppendUvarint(append(b, recBlob), uint64(len(v))), v...)
	default:
		return nil, pgerr.New(pgerr.InternalError, "a record cannot hold a %T", v)
	}
	return b, nil
}

// readRecordHeader parses the header at the start of b and gives the fields and the bytes after it.
func readRecordHeader(b []byte) ([]RecordField, []byte, error) {
	if len(b) < 2 || b[0] != recordVersion {
		return nil, nil, badRecord("no header")
	}
	b = b[1:]
	n, k := binary.Uvarint(b)
	if k <= 0 || n > uint64(len(b)) {
		return nil, nil, badRecord("field count")
	}
	b = b[k:]
	fields := make([]RecordField, 0, n)
	for i := uint64(0); i < n; i++ {
		oid, k := binary.Uvarint(b)
		if k <= 0 || oid > math.MaxUint32 {
			return nil, nil, badRecord("cut in the type of field %d", i+1)
		}
		b = b[k:]
		l, k := binary.Uvarint(b)
		if k <= 0 || l > uint64(len(b)-k) {
			return nil, nil, badRecord("cut in the name of field %d", i+1)
		}
		fields = append(fields, RecordField{Name: string(b[k : k+int(l)]), OID: uint32(oid)})
		b = b[k+int(l):]
	}
	return fields, b, nil
}

// RecordReader reads the stored form of a record field by field. The header is checked when it is made; the values are
// checked as they are read, and Err says whether the reading ended on a bad value.
type RecordReader struct {
	Fields []RecordField
	rest   []byte
	i      int
	err    error
}

// NewRecordReader parses the header of the stored form of a record.
func NewRecordReader(b []byte) (*RecordReader, error) {
	fields, rest, err := readRecordHeader(b)
	if err != nil {
		return nil, err
	}
	return &RecordReader{Fields: fields, rest: rest}, nil
}

// Next returns the value of the next field, nil for a NULL. ok is false after the last field, or at a value that is
// cut: see Err.
func (r *RecordReader) Next() (d Datum, ok bool) {
	if r.err != nil {
		return nil, false
	}
	if r.i >= len(r.Fields) {
		if len(r.rest) != 0 {
			r.err = badRecord("%d bytes after the last value", len(r.rest))
		}
		return nil, false
	}
	r.i++
	if len(r.rest) == 0 {
		r.err = badRecord("cut before value %d", r.i)
		return nil, false
	}
	tag, b := r.rest[0], r.rest[1:]
	switch tag {
	case recNull:
		r.rest = b
		return nil, true
	case recInt, recFloat:
		if len(b) < 8 {
			r.err = badRecord("cut in value %d", r.i)
			return nil, false
		}
		u := binary.BigEndian.Uint64(b)
		r.rest = b[8:]
		if tag == recInt {
			return int64(u), true
		}
		return math.Float64frombits(u), true
	case recText, recBlob:
		l, k := binary.Uvarint(b)
		if k <= 0 || l > uint64(len(b)-k) {
			r.err = badRecord("cut in value %d", r.i)
			return nil, false
		}
		p := b[k : k+int(l)]
		r.rest = b[k+int(l):]
		if tag == recBlob {
			return append([]byte{}, p...), true
		}
		return string(p), true
	}
	r.err = badRecord("tag %d in value %d", tag, r.i)
	return nil, false
}

// Err is the error that ended the reading, nil after the last field.
func (r *RecordReader) Err() error { return r.err }

// RecordType is the codec of a whole row as a result column, with the type OID oid that the analyzer gave it: that of
// the row type of a table, or RECORD. It is not in the registry, so that every other use of a record keeps failing
// where it is checked. Out is record_out (rowtypes.c:355) and send is record_send (RecordSend); the input and receive
// functions do not exist for an anonymous composite type (record_in, rowtypes.c:75, gives the same error for RECORD).
func RecordType(oid uint32) Type {
	notImplemented := func() error {
		return pgerr.New(pgerr.FeatureNotSupported, "input of anonymous composite types is not implemented")
	}
	return &typ{
		oid: oid, name: "record", storage: "BLOB", cmp: Native, composite: true,
		in:   func(string, int32, *Env) (Datum, error) { return nil, notImplemented() },
		out:  func(d Datum, e *Env) (string, error) { return RecordOut(d, e, nil) },
		recv: func(*msgBuf, int32, *Env) (Datum, error) { return nil, notImplemented() },
		send: RecordSend,
	}
}

// RegNamer gives the name that the output function of the reg* type regType prints for oid, ok false for the number.
type RegNamer func(regType, oid uint32) (name string, ok bool, err error)

// RecordOut is record_out: the stored record d as (field,field), a NULL field empty, a field quoted when it is empty
// or holds a double quote, a backslash, a parenthesis, a comma or white space, with the quote and the backslash
// doubled. Each field is written by the output function of its type with the settings of e; names, if not nil, gives
// the name of a reg* field.
func RecordOut(d Datum, e *Env, names RegNamer) (string, error) {
	blob, ok := d.([]byte)
	if !ok {
		return "", badDatum("record", d)
	}
	r, err := NewRecordReader(blob)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteByte('(')
	for i, f := range r.Fields {
		if i > 0 {
			b.WriteByte(',')
		}
		v, ok := r.Next()
		if !ok {
			if err := r.Err(); err != nil {
				return "", err
			}
			return "", badRecord("fewer values than fields")
		}
		if v == nil {
			continue
		}
		var s string
		named := false
		if oid, isInt := v.(int64); isInt && names != nil && IsReg(f.OID) {
			if s, named, err = names(f.OID, uint32(oid)); err != nil {
				return "", err
			}
		}
		if !named {
			if f.OID == pgoid.RECORDOID {
				s, err = RecordOut(v, e, names)
			} else {
				ft, found, rerr := Resolve(f.OID, e)
				if rerr != nil {
					return "", rerr
				}
				if !found {
					return "", pgerr.Unsupported("type with OID %d", f.OID)
				}
				s, err = ft.Out(v, e)
			}
			if err != nil {
				return "", err
			}
		}
		writeRecordField(&b, s)
	}
	r.Next() // finds a byte after the last value
	if err := r.Err(); err != nil {
		return "", err
	}
	b.WriteByte(')')
	return b.String(), nil
}

// writeRecordField writes s as record_out does (rowtypes.c:411).
func writeRecordField(b *strings.Builder, s string) {
	if s != "" && !strings.ContainsAny(s, "\"\\(),\t\n\v\f\r ") {
		b.WriteString(s)
		return
	}
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		if s[i] == '"' || s[i] == '\\' {
			b.WriteByte(s[i])
		}
		b.WriteByte(s[i])
	}
	b.WriteByte('"')
}
