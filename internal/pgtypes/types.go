package pgtypes

import (
	"cmp"
	"encoding/binary"
	"fmt"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// Datum is a value in its stored form: nil (SQL NULL), int64, float64, string or []byte. The
// section 6 matrix of the plan says which one each type uses.
type Datum = any

// Env is the session state that changes how values are read or written. A nil *Env means the
// defaults of DefaultEnv; a literal Env{} does not: its ExtraFloatDigits is 0.
type Env struct {
	DateStyle, IntervalStyle string
	Zone                     *pgdt.Zone
	Clock                    *pgdt.Clock // the time stamps of the session; nil outside one
	Abbrevs                  string      // timezone_abbreviations: the name of the set; empty is "Default"
	ExtraFloatDigits         int
	ByteaOutput              string     // "hex" (also when empty) or "escape"
	Enums                    EnumSource // the labels of the enum types; nil where there is no catalog
}

// DefaultEnv returns the settings of a new PostgreSQL 18 session.
func DefaultEnv() *Env {
	return &Env{DateStyle: "ISO, MDY", IntervalStyle: "postgres", Zone: pgdt.UTC, Abbrevs: "Default", ExtraFloatDigits: 1, ByteaOutput: "hex"}
}

func (e *Env) extraFloatDigits() int {
	if e == nil {
		return 1
	}
	return e.ExtraFloatDigits
}

func (e *Env) byteaEscape() bool { return e != nil && e.ByteaOutput == "escape" }

// CompareKind says how a type is compared and sorted in SQLite (plan, section 6).
type CompareKind int

const (
	// Native: SQLite's comparison of the stored values is PostgreSQL's ordering.
	Native CompareKind = iota
	// NativeRTrim: Native with SQLite's RTRIM collation (trailing spaces ignored).
	NativeRTrim
	// Key: Key returns order-preserving bytes.
	Key
	// None: no ordering.
	None
)

// Type is the codec of one PostgreSQL type.
//
// typmod is -1 when there is none. Recv and Send handle the payload of a binary value without its
// 4-byte length. Datum arguments of Out and Send must be in the stored form of the type; a
// different Go type is an XX000 error.
type Type interface {
	OID() uint32
	Storage() string // "INTEGER" | "REAL" | "TEXT" | "BLOB" | "" (no type)
	In(text string, typmod int32, e *Env) (Datum, error)
	Out(d Datum, e *Env) (string, error)
	Recv(b []byte, typmod int32, e *Env) (Datum, error)
	Send(d Datum, e *Env) ([]byte, error)
	Binary() (recv, send bool) // whether Recv and Send exist: aclitem has neither
	Compare() CompareKind
	Key(d Datum) ([]byte, error) // order-preserving bytes; only when Compare()==Key
}

// registry holds every type, sorted by OID. Each family file adds its types in init; no map is
// built (plan, section 4).
var registry []Type

func register(t Type) {
	i, found := slices.BinarySearchFunc(registry, t.OID(), func(a Type, oid uint32) int { return cmp.Compare(a.OID(), oid) })
	if found {
		panic(fmt.Sprintf("pgtypes: OID %d registered twice", t.OID()))
	}
	registry = slices.Insert(registry, i, t)
}

// Lookup returns the type with the given OID.
func Lookup(oid uint32) (Type, bool) {
	i, found := slices.BinarySearchFunc(registry, oid, func(a Type, oid uint32) int { return cmp.Compare(a.OID(), oid) })
	if !found {
		return nil, false
	}
	return registry[i], true
}

// typ is the one implementation of Type. A nil recv or send means the type has no binary form.
type typ struct {
	oid       uint32
	name      string // as format_type prints it, for messages
	storage   string
	cmp       CompareKind
	elem      uint32 // the element type of an array type, not of int2vector and oidvector
	composite bool   // a composite type or RECORD: the value is a record blob

	in   func(s string, typmod int32, e *Env) (Datum, error)
	out  func(d Datum, e *Env) (string, error)
	recv func(m *msgBuf, typmod int32, e *Env) (Datum, error)
	send func(d Datum, e *Env) ([]byte, error)
	key  func(d Datum) ([]byte, error) // only for cmp == Key
}

func (t *typ) OID() uint32          { return t.oid }
func (t *typ) Storage() string      { return t.storage }
func (t *typ) Compare() CompareKind { return t.cmp }

func (t *typ) Binary() (recv, send bool) { return t.recv != nil, t.send != nil }

func (t *typ) In(s string, typmod int32, e *Env) (Datum, error) { return t.in(s, typmod, e) }

func (t *typ) Out(d Datum, e *Env) (string, error) { return t.out(d, e) }

func (t *typ) Recv(b []byte, typmod int32, e *Env) (Datum, error) {
	d, done, err := t.recvPartial(b, typmod, e)
	if err != nil {
		return nil, err
	}
	if !done {
		return nil, pgerr.New(pgerr.InvalidBinaryRepresentation, "incorrect binary data format")
	}
	return d, nil
}

// recvPartial runs the receive function and reports whether it used all of b: an array element
// that does not is a different error from a value that does not.
func (t *typ) recvPartial(b []byte, typmod int32, e *Env) (d Datum, done bool, err error) {
	if t.recv == nil {
		return nil, false, pgerr.New(pgerr.UndefinedFunction, "no binary input function available for type %s", t.name)
	}
	m := &msgBuf{b: b}
	if d, err = t.recv(m, typmod, e); err != nil {
		return nil, false, err
	}
	return d, m.pos == len(b), nil
}

func (t *typ) Send(d Datum, e *Env) ([]byte, error) {
	if t.send == nil {
		return nil, pgerr.New(pgerr.UndefinedFunction, "no binary output function available for type %s", t.name)
	}
	return t.send(d, e)
}

func (t *typ) Key(d Datum) ([]byte, error) {
	if t.key != nil {
		return t.key(d)
	}
	return nil, pgerr.New(pgerr.InternalError, "type %s has no sort key", t.name)
}

// IsArray says that oid is an array type of this package, a type whose values are Array blobs that compare by ArrayKey.
func IsArray(oid uint32) bool {
	t, ok := Lookup(oid)
	return ok && IsArrayType(t)
}

// IsArrayType says that t is the codec of an array type, of an enum type too.
func IsArrayType(t Type) bool {
	tt, ok := t.(*typ)
	return ok && tt.elem != 0
}

// badDatum is the error for a Datum of the wrong Go type or out of range for the type.
func badDatum(t string, d Datum) error {
	return pgerr.New(pgerr.InternalError, "pgtypes: %T %v is not a stored value of type %s", d, d, t)
}

// msgBuf reads a binary message as PostgreSQL's pq_getmsg* functions do.
type msgBuf struct {
	b   []byte
	pos int
}

func (m *msgBuf) left() int { return len(m.b) - m.pos }

// bytes is pq_getmsgbytes.
func (m *msgBuf) bytes(n int) ([]byte, error) {
	if n < 0 || n > m.left() {
		return nil, pgerr.New(pgerr.ProtocolViolation, "insufficient data left in message")
	}
	p := m.b[m.pos : m.pos+n]
	m.pos += n
	return p, nil
}

// byte is pq_getmsgbyte.
func (m *msgBuf) byte() (byte, error) {
	if m.left() < 1 {
		return 0, pgerr.New(pgerr.ProtocolViolation, "no data left in message")
	}
	c := m.b[m.pos]
	m.pos++
	return c, nil
}

func (m *msgBuf) u16() (uint16, error) {
	p, err := m.bytes(2)
	if err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint16(p), nil
}

func (m *msgBuf) u32() (uint32, error) {
	p, err := m.bytes(4)
	if err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint32(p), nil
}

func (m *msgBuf) u64() (uint64, error) {
	p, err := m.bytes(8)
	if err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint64(p), nil
}

// rest is what pq_getmsgtext(buf, buf->len - buf->cursor) reads: everything left.
func (m *msgBuf) rest() []byte {
	p := m.b[m.pos:]
	m.pos = len(m.b)
	return p
}

// NameLookup is the error In returns for a reg* type when the text is neither a number nor "-":
// the name must be looked up in the catalog, which this package does not have.
type NameLookup struct {
	Type uint32 // OID of the reg* type
	Text string
}

func (e *NameLookup) Error() string {
	return fmt.Sprintf("pgtypes: %q is a name; type %d needs the catalog to resolve it", e.Text, e.Type)
}
