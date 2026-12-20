package exec

import (
	"context"
	"database/sql/driver"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

// Namer gives the catalog name of an object that a reg* column holds, which the output function of
// package pgtypes prints as a number (regprocout, regproc.c:136; regclassout, :943; regtypeout, :1247).
// ok is false when the Namer has no name for the type or the object: the column then prints as
// pgtypes does.
type Namer interface {
	RegName(ctx context.Context, regType, oid uint32) (name string, ok bool, err error)
}

// RowDescription is the RowDescription of a result: SendRowDescriptionMessage (printtup.c:166) with
// the origin table and column of each entry, and text format for every column.
func RowDescription(cols []rewrite.Column) []wire.Column {
	out := make([]wire.Column, len(cols))
	for i, c := range cols {
		typ, mod := c.WireType()
		out[i] = wire.Column{
			Name: []byte(c.Name), TableOID: c.TableOID, TableAttributeNumber: uint16(c.AttNum),
			DataTypeOID: typ, DataTypeSize: c.TypLen, TypeModifier: mod,
		}
	}
	return out
}

// ColumnFormat is the format code of column i for the format codes of a Bind: none means text, one applies to
// every column, else there is one per column.
func ColumnFormat(formats []int16, i int) int16 {
	switch len(formats) {
	case 0:
		return 0
	case 1:
		return formats[0]
	}
	return formats[i]
}

// encCol is one column of an encoder: its codec, whether it is sent in binary, and the buffer that holds its text.
type encCol struct {
	typ    pgtypes.Type
	oid    uint32
	reg    bool
	row    bool // a record: the value is its stored form, which record_out writes
	binary bool
	buf    []byte
}

// encoder turns the rows of SQLite into the values of DataRow messages, the text or binary format of printtup
// (printtup.c:304). It keeps one output slice and one buffer per column for every row, so the slice
// that row returns is valid until the next call: DataRow must have sent it by then.
type encoder struct {
	ctx   context.Context
	env   *pgtypes.Env
	names Namer
	cols  []encCol
	out   [][]byte
	err   error // the first column in order with a format code that is neither 0 nor 1, or code 1 and no send function: the first row fails (printtup_prepare_info)
}

// Encoder encodes the rows of a result as DataRow carries them, with the settings of env.
type Encoder struct{ e *encoder }

// NewEncoder is the encoder of cols, binary for the columns whose format code in formats is 1 (see newEncoder).
func NewEncoder(ctx context.Context, cols []rewrite.Column, env *pgtypes.Env, names Namer, formats []int16) (*Encoder, error) {
	e, err := newEncoder(ctx, cols, env, names, formats)
	return &Encoder{e}, err
}

// Row encodes the values of a row of the result as SQLite gives them; what it returns is valid until the next call.
func (e *Encoder) Row(row []driver.Value) ([][]byte, error) { return e.e.row(row) }

// newEncoder returns the encoder of cols, binary for the columns whose format code is 1 (ColumnFormat of
// formats) and text for the others. A type without a codec is an error. A code that is neither 0 nor 1 and a type
// without a binary output function are not: the first row fails with 22023 or 42883, whichever column comes
// first, and a result without rows does not (printtup_prepare_info, printtup.c:250).
func newEncoder(ctx context.Context, cols []rewrite.Column, env *pgtypes.Env, names Namer, formats []int16) (*encoder, error) {
	e := &encoder{ctx: ctx, env: env, names: names, cols: make([]encCol, len(cols)), out: make([][]byte, len(cols))}
	for i, c := range cols {
		c.Type, _ = c.WireType()
		var t pgtypes.Type
		if c.Row {
			t = pgtypes.RecordType(c.Type)
		} else {
			var ok bool
			var err error
			t, ok, err = pgtypes.Resolve(c.Type, env)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, pgerr.Unsupported("type with OID %d", c.Type)
			}
		}
		// The buffer is not nil, so that an empty text is an empty value and not NULL.
		f := ColumnFormat(formats, i)
		e.cols[i] = encCol{typ: t, oid: c.Type, reg: pgtypes.IsReg(c.Type), row: c.Row, binary: f == 1, buf: make([]byte, 0, 32)}
		if e.err != nil {
			continue
		}
		if f != 0 && f != 1 {
			e.err = pgerr.New(pgerr.InvalidParameterValue, "unsupported format code: %d", f)
		} else if _, send := t.Binary(); f == 1 && !send {
			_, e.err = t.Send(nil, env) // the error of the type
		}
	}
	return e, nil
}

// row encodes the first len(cols) values of row: nil is NULL. SQLite may return more values than the
// result has columns (an empty target list selects NULL, R24).
func (e *encoder) row(row []driver.Value) ([][]byte, error) {
	if e.err != nil {
		return nil, e.err
	}
	if len(row) < len(e.cols) {
		return nil, pgerr.New(pgerr.InternalError, "SQLite returned %d columns for a result of %d", len(row), len(e.cols))
	}
	for i := range e.cols {
		c := &e.cols[i]
		v := row[i]
		if v == nil {
			e.out[i] = nil
			continue
		}
		if c.binary {
			b, err := c.typ.Send(v, e.env) // a reg* column is its OID: no name lookup
			if err != nil {
				return nil, err
			}
			if b == nil {
				b = []byte{} // an empty value is not NULL
			}
			e.out[i] = b
			continue
		}
		if c.row && e.names != nil {
			// The reg* fields of a record print their names, as in a column of their own.
			s, err := pgtypes.RecordOut(v, e.env, func(regType, oid uint32) (string, bool, error) {
				return e.names.RegName(e.ctx, regType, oid)
			})
			if err != nil {
				return nil, err
			}
			c.buf = append(c.buf[:0], s...)
			e.out[i] = c.buf
			continue
		}
		if c.reg && e.names != nil {
			if oid, ok := v.(int64); ok {
				name, found, err := e.names.RegName(e.ctx, c.oid, uint32(oid))
				if err != nil {
					return nil, err
				}
				if found {
					c.buf = append(c.buf[:0], name...)
					e.out[i] = c.buf
					continue
				}
			}
		}
		s, err := c.typ.Out(v, e.env)
		if err != nil {
			return nil, err
		}
		c.buf = append(c.buf[:0], s...)
		e.out[i] = c.buf
	}
	return e.out, nil
}
