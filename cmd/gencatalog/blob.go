package main

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
)

// blob encodes the tables in the format that internal/catalog/bootstrap documents and reads. The
// gzip header carries no timestamp, so the same input gives the same bytes.
func (r *result) blob() ([]byte, error) {
	var out bytes.Buffer
	zw, err := gzip.NewWriterLevel(&out, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	var e encoder
	e.b = append(e.b, "PQBK\x02"...)
	e.uvarint(uint64(len(r.tables)))
	for _, t := range r.tables {
		e.str(t.name)
		e.uvarint(uint64(t.oid))
		e.uvarint(uint64(t.rowTypeOID))
		var flags byte
		if t.shared {
			flags |= 1
		}
		if t.bootstrap {
			flags |= 2
		}
		e.b = append(e.b, flags)
		e.uvarint(uint64(len(t.cols)))
		for _, c := range t.cols {
			e.str(c.Name)
			e.str(c.Type)
			var f byte
			if c.NotNull {
				f |= 1
			}
			switch {
			case c.Default == nil:
			case c.Default.Null:
				f |= 2 | 4
			default:
				f |= 2
			}
			e.b = append(e.b, f)
			if f&6 == 2 {
				e.str(c.Default.S)
			}
		}
		e.uvarint(uint64(len(t.indexes)))
		for _, ix := range t.indexes {
			e.str(ix.name)
			e.uvarint(uint64(ix.oid))
			var f byte
			if ix.unique {
				f |= 1
			}
			if ix.primary {
				f |= 2
			}
			e.b = append(e.b, f)
			e.str(ix.method)
			e.uvarint(uint64(len(ix.keys)))
			for _, k := range ix.keys {
				e.str(k.column)
				e.str(k.opclass)
			}
		}
		e.uvarint(uint64(len(t.rows)))
		for _, row := range t.rows {
			for _, v := range row {
				if v.Null {
					e.uvarint(0)
				} else {
					e.uvarint(uint64(len(v.S)) + 1)
					e.b = append(e.b, v.S...)
				}
			}
		}
		// Hand the catalog to gzip, so the buffer holds one catalog at a time.
		if _, err := zw.Write(e.b); err != nil {
			return nil, err
		}
		e.b = e.b[:0]
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

type encoder struct{ b []byte }

func (e *encoder) uvarint(n uint64) { e.b = binary.AppendUvarint(e.b, n) }

func (e *encoder) str(s string) {
	e.uvarint(uint64(len(s)))
	e.b = append(e.b, s...)
}
