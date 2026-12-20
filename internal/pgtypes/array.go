package pgtypes

import (
	"encoding/binary"
	"math"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

const (
	// MaxDim is MAXDIM of PostgreSQL: the most dimensions of an array.
	MaxDim = 6
	// MaxArraySize is the most elements of an array and the largest size of one dimension: MaxAllocSize / sizeof(Datum) in PostgreSQL.
	MaxArraySize = 0x3fffffff / 8
)

// ElemClass says how the elements of a stored array are written. The stored form holds it, so that
// decoding does not need the element type: the registry knows only the types of this package.
// 0 is not a class.
type ElemClass uint8

const (
	ClassInteger ElemClass = iota + 1 // int64, zigzag varint
	ClassFloat                        // float64 or "NaN", 8 bytes
	ClassText                         // string, length and bytes
	ClassBlob                         // []byte, length and bytes
)

// ElemClassOf is the class of the elements of a type with the given Storage; 0 for another storage.
func ElemClassOf(storage string) ElemClass {
	switch storage {
	case "INTEGER":
		return ClassInteger
	case "", "REAL":
		return ClassFloat
	case "TEXT":
		return ClassText
	case "BLOB":
		return ClassBlob
	}
	return 0
}

// Array is the decoded form of an array, oidvector or int2vector value; the package doc describes
// the stored form.
type Array struct {
	ElemOID uint32
	Class   ElemClass
	Dims    []int32 // size of each dimension; empty for an empty array
	Lbounds []int32 // lower bound of each dimension
	Elems   []Datum // row-major; nil is NULL
}

func badArray(format string, args ...any) error {
	return pgerr.New(pgerr.InternalError, "invalid stored array: "+format, args...)
}

// arrayItems is ArrayGetNItems and ArrayCheckBounds: the number of elements of the dimensions, or
// the error PostgreSQL gives. The product is taken in int32 and compared with MaxArraySize at the
// end, so that a 0 after an oversized dimension gives an empty array.
func arrayItems(dims, lbounds []int32) (int, error) {
	n := int64(1)
	for _, d := range dims {
		n *= int64(d)
		if d < 0 || n != int64(int32(n)) {
			return 0, tooBig()
		}
	}
	if len(dims) == 0 {
		n = 0
	}
	if n > MaxArraySize {
		return 0, tooBig()
	}
	for i, d := range dims {
		if int64(d)+int64(lbounds[i]) > math.MaxInt32 || int64(d)+int64(lbounds[i]) < math.MinInt32 {
			return 0, pgerr.New(pgerr.ProgramLimitExceeded, "array lower bound is too large: %d", lbounds[i])
		}
	}
	return int(n), nil
}

// EncodeArray returns the stored form of a. An array without elements is stored as the empty
// array, with no dimensions, as PostgreSQL's array_send writes it.
func EncodeArray(a *Array) ([]byte, error) { return encodeArray(a, false) }

// encodeVector is EncodeArray for an oidvector or int2vector, which keeps its one dimension when
// it is empty.
func encodeVector(a *Array) ([]byte, error) { return encodeArray(a, true) }

func encodeArray(a *Array, vector bool) ([]byte, error) {
	if len(a.Dims) > MaxDim || len(a.Lbounds) != len(a.Dims) {
		return nil, badArray("%d dimensions, %d lower bounds", len(a.Dims), len(a.Lbounds))
	}
	b := NewArrayBuilder(a.ElemOID, a.Class)
	for _, d := range a.Elems {
		if err := b.Append(d); err != nil {
			return nil, err
		}
	}
	return b.finish(a.Dims, a.Lbounds, vector)
}

// ArrayBuilder assembles the stored form of an array element by element, so that no []Datum is
// built: the elements are appended in their stored form and the header is written by Finish, when
// the dimensions are known.
type ArrayBuilder struct {
	elemOID uint32
	class   ElemClass
	body    []byte // the elements that are not NULL
	nulls   []byte // the null bitmap, as far as the last NULL
	n       int    // elements appended
	nnull   int
}

// NewArrayBuilder starts an array of the given element type and class.
func NewArrayBuilder(elemOID uint32, class ElemClass) *ArrayBuilder {
	return &ArrayBuilder{elemOID: elemOID, class: class}
}

// Len is the number of elements appended.
func (b *ArrayBuilder) Len() int { return b.n }

// Size is the number of bytes that the builder holds, for the caller that accounts for memory.
func (b *ArrayBuilder) Size() int { return len(b.body) + len(b.nulls) }

// Append adds an element; nil is NULL.
func (b *ArrayBuilder) Append(d Datum) error {
	if d == nil {
		b.AppendNull()
		return nil
	}
	body, err := appendElem(b.body, b.class, d)
	if err != nil {
		return err
	}
	b.body = body
	b.n++
	return nil
}

// AppendNull adds a NULL element.
func (b *ArrayBuilder) AppendNull() {
	for len(b.nulls) <= b.n/8 {
		b.nulls = append(b.nulls, 0)
	}
	b.nulls[b.n/8] |= 1 << (b.n % 8)
	b.n++
	b.nnull++
}

// AppendRaw adds an element in its stored form, as ArrayReader.NextRaw returns it, from an array
// of the same class.
func (b *ArrayBuilder) AppendRaw(raw []byte) {
	b.body = append(b.body, raw...)
	b.n++
}

// Finish returns the stored form of the array with the given dimensions. No dimensions, or a
// dimension of size 0, give the empty array.
func (b *ArrayBuilder) Finish(dims, lbounds []int32) ([]byte, error) {
	return b.finish(dims, lbounds, false)
}

// FinishVector is Finish for an oidvector or int2vector, which keeps its dimension when it is empty.
func (b *ArrayBuilder) FinishVector(dims, lbounds []int32) ([]byte, error) {
	return b.finish(dims, lbounds, true)
}

// Finish1D returns the stored form of the array as one dimension with lower bound 1.
func (b *ArrayBuilder) Finish1D() ([]byte, error) {
	if b.n == 0 {
		return b.finish(nil, nil, false)
	}
	return b.finish([]int32{int32(b.n)}, []int32{1}, false)
}

func (b *ArrayBuilder) finish(dims, lbounds []int32, vector bool) ([]byte, error) {
	nd := len(dims)
	if nd > MaxDim || len(lbounds) != nd {
		return nil, badArray("%d dimensions, %d lower bounds", nd, len(lbounds))
	}
	n, err := arrayItems(dims, lbounds)
	if err != nil {
		return nil, err
	}
	if n != b.n {
		return nil, badArray("%d elements for dimensions of %d", b.n, n)
	}
	if n == 0 && !vector {
		nd, dims, lbounds = 0, nil, nil
	}
	if b.class < ClassInteger || b.class > ClassBlob {
		return nil, badArray("element class %d", b.class)
	}
	out := make([]byte, 6, 6+8*nd+(n+7)/8+len(b.body))
	out[0], out[1] = byte(nd), byte(b.class)<<1
	binary.BigEndian.PutUint32(out[2:], b.elemOID)
	for i, d := range dims {
		out = binary.BigEndian.AppendUint32(out, uint32(d))
		out = binary.BigEndian.AppendUint32(out, uint32(lbounds[i]))
	}
	if b.nnull > 0 {
		out[1] |= 1
		out = append(out, b.nulls...)
		for i := len(b.nulls); i < (n+7)/8; i++ {
			out = append(out, 0)
		}
	}
	return append(out, b.body...), nil
}

func appendElem(b []byte, class ElemClass, d Datum) ([]byte, error) {
	switch class {
	case ClassInteger:
		if v, ok := d.(int64); ok {
			return binary.AppendVarint(b, v), nil
		}
	case ClassFloat:
		switch v := d.(type) {
		case float64:
			return binary.BigEndian.AppendUint64(b, math.Float64bits(v)), nil
		case string:
			if v == "NaN" {
				return binary.BigEndian.AppendUint64(b, nanBits), nil
			}
		}
	case ClassText:
		if v, ok := d.(string); ok {
			return append(binary.AppendUvarint(b, uint64(len(v))), v...), nil
		}
	case ClassBlob:
		if v, ok := d.([]byte); ok {
			return append(binary.AppendUvarint(b, uint64(len(v))), v...), nil
		}
	}
	return nil, badArray("element %#v does not fit class %d", d, class)
}

// nanBits is the one stored NaN: PostgreSQL's float8 NaN (the canonical quiet NaN).
const nanBits = 0x7ff8000000000000

// elemLen is the number of bytes of the first element in b.
func elemLen(b []byte, class ElemClass) (int, error) {
	switch class {
	case ClassInteger:
		_, n := binary.Varint(b)
		if n <= 0 {
			return 0, badArray("cut or overlong integer")
		}
		return n, nil
	case ClassFloat:
		if len(b) < 8 {
			return 0, badArray("cut float")
		}
		return 8, nil
	case ClassText, ClassBlob:
		l, n := binary.Uvarint(b)
		if n <= 0 || l > uint64(len(b)-n) {
			return 0, badArray("cut or overlong length")
		}
		return n + int(l), nil
	}
	return 0, badArray("element class %d", class)
}

// readElem decodes one element, which is all of b (as elemLen measured it).
func readElem(b []byte, class ElemClass) (Datum, error) {
	switch class {
	case ClassInteger:
		v, _ := binary.Varint(b)
		return v, nil
	case ClassFloat:
		f := math.Float64frombits(binary.BigEndian.Uint64(b))
		if math.IsNaN(f) {
			return "NaN", nil
		}
		return f, nil
	case ClassText, ClassBlob:
		l, n := binary.Uvarint(b)
		p := b[n : n+int(l)]
		if class == ClassBlob {
			return append([]byte{}, p...), nil
		}
		return string(p), nil
	}
	return nil, badArray("element class %d", class)
}

// ArrayReader reads the stored form of an array element by element. The header is checked when it
// is made; the elements are checked as they are read, and Err says whether the reading ended on a
// bad element.
type ArrayReader struct {
	ElemOID uint32
	Class   ElemClass
	Dims    []int32 // size of each dimension; empty for an empty array
	Lbounds []int32 // lower bound of each dimension
	N       int     // number of elements
	Nulls   int     // number of NULL elements
	bitmap  []byte
	rest    []byte // the elements not yet read
	i       int
	err     error
}

// NewArrayReader parses the header of the stored form of an array.
func NewArrayReader(b []byte) (*ArrayReader, error) {
	if len(b) < 6 {
		return nil, badArray("%d bytes is shorter than the header", len(b))
	}
	nd, flags := int(b[0]), b[1]
	if nd > MaxDim {
		return nil, badArray("%d dimensions", nd)
	}
	if flags>>4 != 0 {
		return nil, badArray("flags %#x", flags)
	}
	r := &ArrayReader{ElemOID: binary.BigEndian.Uint32(b[2:]), Class: ElemClass(flags >> 1)}
	if r.Class < ClassInteger || r.Class > ClassBlob {
		return nil, badArray("element class %d", r.Class)
	}
	b = b[6:]
	if len(b) < 8*nd {
		return nil, badArray("cut in the dimensions")
	}
	for i := 0; i < nd; i++ {
		r.Dims = append(r.Dims, int32(binary.BigEndian.Uint32(b[8*i:])))
		r.Lbounds = append(r.Lbounds, int32(binary.BigEndian.Uint32(b[8*i+4:])))
	}
	b = b[8*nd:]
	n, err := arrayItems(r.Dims, r.Lbounds)
	if err != nil {
		return nil, err
	}
	r.N = n
	if flags&1 != 0 {
		if len(b) < (n+7)/8 {
			return nil, badArray("cut in the null bitmap")
		}
		r.bitmap, b = b[:(n+7)/8], b[(n+7)/8:]
		for i := 0; i < len(r.bitmap)*8; i++ {
			if r.bitmap[i/8]&(1<<(i%8)) == 0 {
				continue
			}
			if i >= n {
				return nil, badArray("null bitmap has a bit beyond the last element")
			}
			r.Nulls++
		}
		if r.Nulls == 0 {
			return nil, badArray("null bitmap without a NULL")
		}
	}
	// Every element that is not NULL takes at least one byte: cap what a caller allocates by the data.
	if n-r.Nulls > len(b) {
		return nil, badArray("cut in the elements")
	}
	r.rest = b
	return r, nil
}

// NextRaw returns the next element in its stored form, aliasing the blob; null is true for a NULL,
// which has no bytes. ok is false after the last element, or at an element that is cut: see Err.
func (r *ArrayReader) NextRaw() (raw []byte, null, ok bool) {
	if r.err != nil {
		return nil, false, false
	}
	if r.i >= r.N {
		if len(r.rest) != 0 {
			r.err = badArray("%d bytes after the last element", len(r.rest))
		}
		return nil, false, false
	}
	i := r.i
	r.i++
	if r.bitmap != nil && r.bitmap[i/8]&(1<<(i%8)) != 0 {
		return nil, true, true
	}
	n, err := elemLen(r.rest, r.Class)
	if err != nil {
		r.err = err
		return nil, false, false
	}
	raw, r.rest = r.rest[:n], r.rest[n:]
	return raw, false, true
}

// Next returns the next element: nil with null set for a NULL. ok is false after the last element,
// or at an element that is cut: see Err.
func (r *ArrayReader) Next() (d Datum, null, ok bool) {
	raw, null, ok := r.NextRaw()
	if !ok || null {
		return nil, null, ok
	}
	d, r.err = readElem(raw, r.Class)
	return d, false, r.err == nil
}

// Err is the error that ended the reading, nil after the last element.
func (r *ArrayReader) Err() error { return r.err }

// DecodeArray parses the stored form of an array.
func DecodeArray(b []byte) (*Array, error) {
	r, err := NewArrayReader(b)
	if err != nil {
		return nil, err
	}
	a := &Array{ElemOID: r.ElemOID, Class: r.Class, Dims: r.Dims, Lbounds: r.Lbounds}
	if r.N > 0 {
		a.Elems = make([]Datum, 0, r.N)
	}
	for {
		d, _, ok := r.Next()
		if !ok {
			break
		}
		a.Elems = append(a.Elems, d)
	}
	if r.Err() != nil {
		return nil, r.Err()
	}
	return a, nil
}
