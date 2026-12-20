package pgtypes

import (
	"database/sql/driver"
	"encoding/binary"
	"math"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// A row set is the rows of a LATERAL sub-select in one BLOB, which the table function srf_rows<K> reads back (the
// rewriter's rangeTblRef). Its stored form is
//
//	uvarint column count
//	uvarint row count
//	per value, row by row: a tag byte, then
//	  rowNull, nothing; rowInt, the int64 as a zigzag varint; rowFloat, the float64 bits, 8 bytes;
//	  rowText and rowBlob, a uvarint length and the bytes
//
// The row count is in the header so that a sub-select without columns still has its rows.
const (
	rowNull byte = iota
	rowInt
	rowFloat
	rowText
	rowBlob
)

func badRowSet(format string, args ...any) error {
	return pgerr.New(pgerr.InternalError, "invalid row set: "+format, args...)
}

// RowSetWriter collects the rows of a row set.
type RowSetWriter struct {
	cols, rows int
	body       []byte
}

// NewRowSetWriter starts a row set of cols columns.
func NewRowSetWriter(cols int) *RowSetWriter { return &RowSetWriter{cols: cols} }

// Add appends a row of values of the storage classes of SQLite: nil, int64, float64, string and []byte.
func (w *RowSetWriter) Add(row []Datum) error {
	if len(row) != w.cols {
		return badRowSet("a row of %d values in a set of %d columns", len(row), w.cols)
	}
	for _, d := range row {
		switch v := d.(type) {
		case nil:
			w.body = append(w.body, rowNull)
		case int64:
			w.body = binary.AppendVarint(append(w.body, rowInt), v)
		case float64:
			w.body = binary.BigEndian.AppendUint64(append(w.body, rowFloat), math.Float64bits(v))
		case string:
			w.body = append(binary.AppendUvarint(append(w.body, rowText), uint64(len(v))), v...)
		case []byte:
			w.body = append(binary.AppendUvarint(append(w.body, rowBlob), uint64(len(v))), v...)
		default:
			return badRowSet("a value of type %T", d)
		}
	}
	w.rows++
	return nil
}

// Size is the number of bytes that the rows take so far, without the header.
func (w *RowSetWriter) Size() int { return len(w.body) }

// Bytes is the stored form of the row set.
func (w *RowSetWriter) Bytes() []byte {
	b := binary.AppendUvarint(make([]byte, 0, len(w.body)+2*binary.MaxVarintLen64), uint64(w.cols))
	return append(binary.AppendUvarint(b, uint64(w.rows)), w.body...)
}

// RowSetReader reads the rows of a row set.
type RowSetReader struct {
	cols int
	rows uint64
	rest []byte
	err  error
}

// NewRowSetReader parses the header of the stored form of a row set.
func NewRowSetReader(b []byte) (*RowSetReader, error) {
	cols, n := binary.Uvarint(b)
	if n <= 0 {
		return nil, badRowSet("cut in the column count")
	}
	b = b[n:]
	rows, n := binary.Uvarint(b)
	if n <= 0 {
		return nil, badRowSet("cut in the row count")
	}
	b = b[n:]
	// Every value takes at least one byte: cap what a caller allocates by the data.
	if cols > uint64(len(b)) && rows > 0 || cols > 0 && rows > uint64(len(b)) {
		return nil, badRowSet("%d rows of %d columns in %d bytes", rows, cols, len(b))
	}
	return &RowSetReader{cols: int(cols), rows: rows, rest: b}, nil
}

// Next returns the next row; ok is false after the last, or at a row that is cut: see Err.
func (r *RowSetReader) Next() (row []driver.Value, ok bool) {
	if r.err != nil {
		return nil, false
	}
	if r.rows == 0 {
		if len(r.rest) != 0 {
			r.err = badRowSet("%d bytes after the last row", len(r.rest))
		}
		return nil, false
	}
	r.rows--
	row = make([]driver.Value, r.cols)
	for i := range row {
		v, err := r.value()
		if err != nil {
			r.err = err
			return nil, false
		}
		row[i] = v
	}
	return row, true
}

func (r *RowSetReader) value() (driver.Value, error) {
	if len(r.rest) == 0 {
		return nil, badRowSet("cut in a value")
	}
	tag, b := r.rest[0], r.rest[1:]
	switch tag {
	case rowNull:
		r.rest = b
		return nil, nil
	case rowInt:
		v, n := binary.Varint(b)
		if n <= 0 {
			return nil, badRowSet("cut in an integer")
		}
		r.rest = b[n:]
		return v, nil
	case rowFloat:
		if len(b) < 8 {
			return nil, badRowSet("cut in a float")
		}
		r.rest = b[8:]
		return math.Float64frombits(binary.BigEndian.Uint64(b)), nil
	case rowText, rowBlob:
		l, n := binary.Uvarint(b)
		if n <= 0 || l > uint64(len(b)-n) {
			return nil, badRowSet("cut in a string")
		}
		raw := b[n : n+int(l)]
		r.rest = b[n+int(l):]
		if tag == rowText {
			return string(raw), nil
		}
		return append([]byte{}, raw...), nil
	}
	return nil, badRowSet("value tag %d", tag)
}

// Err is the error that ended the reading, nil after the last row.
func (r *RowSetReader) Err() error { return r.err }
