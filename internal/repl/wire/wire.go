// Package wire is the format of a log entry's Data: the entries of the Raft
// log, and the changes that a streaming primary keeps for its replicas.
package wire

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/LeanFoundry/pqlite/replication/engine"
)

// Wire format of a log entry's Data:
//
//	byte    version (1)
//	byte    kind: KindCommand, KindChange, KindInternal
//	int64   proposal time, unix nanoseconds, big endian
//	...     kind specific body
//
// KindCommand: the command bytes.
// KindChange:  uvarint database name length, name, byte change kind,
//
//	uvarint data length, data, uvarint statement count, then per
//	statement uvarint sql length, sql, uvarint arg count, args. A Segments
//	change goes on with uvarint segment count, then per segment uvarint
//	changeset length, changeset, uvarint ddl length, ddl, uvarint arg count,
//	args; then uvarint extra length, extra. Only a pqlite database writes
//	one, and a node without that engine cannot join its cluster.
//
// KindInternal: JSON of the internal operation, which the caller encodes.
const (
	wireVersion = 1

	KindCommand  byte = 1
	KindChange   byte = 2
	KindInternal byte = 3
)

const (
	argNil byte = iota
	argInt
	argFloat
	argString
	argBytes
)

// Entry is a decoded log entry. Internal is the JSON body of a KindInternal entry.
type Entry struct {
	Kind       byte
	ProposedAt time.Time
	Command    []byte
	Internal   []byte
	Database   string
	Change     engine.Change
}

func EncodeHeader(kind byte, at time.Time, sizeHint int) []byte {
	b := make([]byte, 0, 10+sizeHint)
	b = append(b, wireVersion, kind)
	return binary.BigEndian.AppendUint64(b, uint64(at.UnixNano()))
}

func EncodeCommand(at time.Time, cmd []byte) []byte {
	return append(EncodeHeader(KindCommand, at, len(cmd)), cmd...)
}

// EncodeInternal frames the JSON body j of an internal operation.
func EncodeInternal(at time.Time, j []byte) []byte {
	return append(EncodeHeader(KindInternal, at, len(j)), j...)
}

func EncodeChange(at time.Time, database string, c engine.Change) ([]byte, error) {
	b := EncodeHeader(KindChange, at, len(c.Data)+len(database)+16)
	b = binary.AppendUvarint(b, uint64(len(database)))
	b = append(b, database...)
	b = append(b, byte(c.Kind))
	b = binary.AppendUvarint(b, uint64(len(c.Data)))
	b = append(b, c.Data...)
	b = binary.AppendUvarint(b, uint64(len(c.Stmts)))
	for _, s := range c.Stmts {
		b = binary.AppendUvarint(b, uint64(len(s.SQL)))
		b = append(b, s.SQL...)
		var err error
		if b, err = appendArgs(b, s.Args); err != nil {
			return nil, err
		}
	}
	if c.Kind == engine.Segments {
		b = binary.AppendUvarint(b, uint64(len(c.Segs)))
		for _, sg := range c.Segs {
			b = binary.AppendUvarint(b, uint64(len(sg.Changeset)))
			b = append(b, sg.Changeset...)
			b = binary.AppendUvarint(b, uint64(len(sg.DDL)))
			b = append(b, sg.DDL...)
			var err error
			if b, err = appendArgs(b, sg.Args); err != nil {
				return nil, err
			}
		}
		b = binary.AppendUvarint(b, uint64(len(c.Extra)))
		b = append(b, c.Extra...)
	}
	return b, nil
}

// appendArgs appends the count and the values of a statement's arguments.
func appendArgs(b []byte, args []any) ([]byte, error) {
	b = binary.AppendUvarint(b, uint64(len(args)))
	for _, a := range args {
		switch v := a.(type) {
		case nil:
			b = append(b, argNil)
		case int64:
			b = append(b, argInt)
			b = binary.BigEndian.AppendUint64(b, uint64(v))
		case int:
			b = append(b, argInt)
			b = binary.BigEndian.AppendUint64(b, uint64(int64(v)))
		case bool:
			b = append(b, argInt)
			var n uint64
			if v {
				n = 1
			}
			b = binary.BigEndian.AppendUint64(b, n)
		case float64:
			b = append(b, argFloat)
			b = binary.BigEndian.AppendUint64(b, math.Float64bits(v))
		case string:
			b = append(b, argString)
			b = binary.AppendUvarint(b, uint64(len(v)))
			b = append(b, v...)
		case []byte:
			b = append(b, argBytes)
			b = binary.AppendUvarint(b, uint64(len(v)))
			b = append(b, v...)
		case time.Time:
			b = append(b, argString)
			s := v.UTC().Format(time.RFC3339Nano)
			b = binary.AppendUvarint(b, uint64(len(s)))
			b = append(b, s...)
		default:
			return nil, fmt.Errorf("pqlite: unsupported statement argument type %T", a)
		}
	}
	return b, nil
}

// ErrShortEntry is the error of an entry or a frame that ends before its fields do.
var ErrShortEntry = errors.New("pqlite: truncated log entry")

// Reader takes the fields of an entry from B. The first failure stays in Err, and every later call returns zero.
type Reader struct {
	B   []byte
	Err error
}

func (r *Reader) Take(n int) []byte {
	if r.Err != nil {
		return nil
	}
	if n < 0 || n > len(r.B) {
		r.Err = ErrShortEntry
		return nil
	}
	out := r.B[:n]
	r.B = r.B[n:]
	return out
}

func (r *Reader) Uvarint() int {
	if r.Err != nil {
		return 0
	}
	v, n := binary.Uvarint(r.B)
	if n <= 0 || v > math.MaxInt32*4 {
		r.Err = ErrShortEntry
		return 0
	}
	r.B = r.B[n:]
	return int(v)
}

func (r *Reader) U64() uint64 {
	b := r.Take(8)
	if b == nil {
		return 0
	}
	return binary.BigEndian.Uint64(b)
}

func (r *Reader) Byte() byte {
	b := r.Take(1)
	if b == nil {
		return 0
	}
	return b[0]
}

// args reads what appendArgs wrote.
func (r *Reader) args() []any {
	var args []any
	n := r.Uvarint()
	for j := 0; j < n && r.Err == nil; j++ {
		switch r.Byte() {
		case argNil:
			args = append(args, nil)
		case argInt:
			args = append(args, int64(r.U64()))
		case argFloat:
			args = append(args, math.Float64frombits(r.U64()))
		case argString:
			args = append(args, string(r.Take(r.Uvarint())))
		case argBytes:
			args = append(args, append([]byte(nil), r.Take(r.Uvarint())...))
		default:
			r.Err = errors.New("pqlite: bad statement argument tag")
		}
	}
	return args
}

// Header returns the kind and the proposal time of the Data of a log entry, without decoding its body.
func Header(data []byte) (kind byte, at time.Time, err error) {
	if len(data) < 10 {
		return 0, time.Time{}, ErrShortEntry
	}
	if data[0] != wireVersion {
		return 0, time.Time{}, fmt.Errorf("pqlite: unknown log entry version %d", data[0])
	}
	return data[1], time.Unix(0, int64(binary.BigEndian.Uint64(data[2:10]))).UTC(), nil
}

// Decode parses the Data of a log entry. The JSON body of a KindInternal entry is returned as it is.
func Decode(data []byte) (Entry, error) {
	var e Entry
	if len(data) < 10 {
		return e, ErrShortEntry
	}
	if data[0] != wireVersion {
		return e, fmt.Errorf("pqlite: unknown log entry version %d", data[0])
	}
	e.Kind = data[1]
	e.ProposedAt = time.Unix(0, int64(binary.BigEndian.Uint64(data[2:10]))).UTC()
	body := data[10:]
	switch e.Kind {
	case KindCommand:
		e.Command = body
	case KindInternal:
		e.Internal = body
	case KindChange:
		r := &Reader{B: body}
		e.Database = string(r.Take(r.Uvarint()))
		e.Change.Kind = engine.ChangeKind(r.Byte())
		e.Change.Data = r.Take(r.Uvarint())
		n := r.Uvarint()
		for i := 0; i < n && r.Err == nil; i++ {
			var s engine.Statement
			s.SQL = string(r.Take(r.Uvarint()))
			s.Args = r.args()
			e.Change.Stmts = append(e.Change.Stmts, s)
		}
		if e.Change.Kind == engine.Segments {
			n := r.Uvarint()
			for i := 0; i < n && r.Err == nil; i++ {
				var sg engine.Segment
				sg.Changeset = r.Take(r.Uvarint())
				sg.DDL = string(r.Take(r.Uvarint()))
				sg.Args = r.args()
				e.Change.Segs = append(e.Change.Segs, sg)
			}
			e.Change.Extra = r.Take(r.Uvarint())
		}
		if r.Err != nil {
			return e, r.Err
		}
	default:
		return e, fmt.Errorf("pqlite: unknown log entry kind %d", e.Kind)
	}
	return e, nil
}
