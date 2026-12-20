package pgtypes

import (
	"encoding/binary"
	"fmt"
	"math"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// firstGenbkiObjectId is FirstGenbkiObjectId: OIDs below it are the same in every database.
const firstGenbkiObjectID = 10000

func init() {
	for _, c := range []struct {
		oid, elem uint32
		name      string
	}{
		{pgoid.TEXTARRAYOID, pgoid.TEXTOID, "text[]"},
		{pgoid.NAMEARRAYOID, pgoid.NAMEOID, "name[]"},
		{pgoid.OIDARRAYOID, pgoid.OIDOID, "oid[]"},
		{pgoid.CHARARRAYOID, pgoid.CHAROID, `"char"[]`},
		{pgoid.INT2ARRAYOID, pgoid.INT2OID, "smallint[]"},
		{pgoid.INT4ARRAYOID, pgoid.INT4OID, "integer[]"},
		{pgoid.FLOAT4ARRAYOID, pgoid.FLOAT4OID, "real[]"},
		{pgoid.INT8ARRAYOID, pgoid.INT8OID, "bigint[]"},
		{pgoid.BOOLARRAYOID, pgoid.BOOLOID, "boolean[]"},
		{pgoid.FLOAT8ARRAYOID, pgoid.FLOAT8OID, "double precision[]"},
		{pgoid.VARCHARARRAYOID, pgoid.VARCHAROID, "character varying[]"},
		{pgoid.BPCHARARRAYOID, pgoid.BPCHAROID, "character[]"},
		{pgoid.NUMERICARRAYOID, pgoid.NUMERICOID, "numeric[]"},
		{pgoid.BYTEAARRAYOID, pgoid.BYTEAOID, "bytea[]"},
		{pgoid.DATEARRAYOID, pgoid.DATEOID, "date[]"},
		{pgoid.TIMEARRAYOID, pgoid.TIMEOID, "time without time zone[]"},
		{pgoid.TIMESTAMPARRAYOID, pgoid.TIMESTAMPOID, "timestamp without time zone[]"},
		{pgoid.TIMESTAMPTZARRAYOID, pgoid.TIMESTAMPTZOID, "timestamp with time zone[]"},
		{pgoid.TIMETZARRAYOID, pgoid.TIMETZOID, "time with time zone[]"},
		{pgoid.INTERVALARRAYOID, pgoid.INTERVALOID, "interval[]"},
	} {
		register(arrayType(c.oid, c.elem, c.name))
	}
	register(vectorType(pgoid.OIDVECTOROID, pgoid.OIDOID, "oidvector"))
	register(vectorType(pgoid.INT2VECTOROID, pgoid.INT2OID, "int2vector"))
}

// elemOf returns the element type of an array type.
func elemOf(oid uint32) *typ {
	t, ok := Lookup(oid)
	if !ok {
		panic(fmt.Sprintf("pgtypes: element type %d is not registered", oid))
	}
	return t.(*typ)
}

// TypeName is typeName for a caller outside the package.
func TypeName(oid uint32) string { return typeName(oid) }

// typeName is format_type_extended(oid, -1, FORMAT_TYPE_ALLOW_INVALID) for a type of this
// package; the names of other types need the catalog.
func typeName(oid uint32) string {
	if oid == 0 {
		return "-"
	}
	if t, ok := Lookup(oid); ok {
		return t.(*typ).name
	}
	return "???"
}

// arrayType is a one-dimensional or multi-dimensional array of elem, stored as an Array blob.
// Its order is that of array_cmp, through ArrayKey.
func arrayType(oid, elem uint32, name string) *typ {
	return arrayTypeOf(oid, elem, name, func() *typ { return elemOf(elem) })
}

// arrayTypeOf is arrayType for an element type that elemType returns: the registry has the elements of the arrays
// of this package, and an enum type is made when it is asked for.
func arrayTypeOf(oid, elem uint32, name string, elemType func() *typ) *typ {
	return &typ{
		oid: oid, name: name, storage: "BLOB", cmp: Key, elem: elem,
		key: func(d Datum) ([]byte, error) {
			b, ok := d.([]byte)
			if !ok {
				return nil, badDatum(name, d)
			}
			r, err := NewArrayReader(b)
			if err != nil {
				return nil, err
			}
			return arrayKeyOf(r, elemType(), MaxArrayKey, false)
		},
		in: func(s string, typmod int32, e *Env) (Datum, error) {
			return arrayIn(s, elemType(), typmod, e)
		},
		out: func(d Datum, e *Env) (string, error) {
			r, err := readerOf(name, d)
			if err != nil {
				return "", err
			}
			return arrayOut(r, elemType(), e)
		},
		recv: func(m *msgBuf, typmod int32, e *Env) (Datum, error) {
			return arrayRecv(m, elemType(), typmod, e)
		},
		send: func(d Datum, e *Env) ([]byte, error) {
			r, err := readerOf(name, d)
			if err != nil {
				return nil, err
			}
			return arraySend(r, elemType(), e)
		},
	}
}

func readerOf(typ string, d Datum) (*ArrayReader, error) {
	b, ok := d.([]byte)
	if !ok {
		return nil, badDatum(typ, d)
	}
	return NewArrayReader(b)
}

func decodeDatum(typ string, d Datum) (*Array, error) {
	b, ok := d.([]byte)
	if !ok {
		return nil, badDatum(typ, d)
	}
	return DecodeArray(b)
}

// vectorType is oidvector or int2vector: a one-dimensional array with lower bound 0, without NULLs,
// printed as the elements separated by spaces. An int2vector is ordered as an array of int2, an oidvector by
// btoidvectorcmp (OidvectorKey).
func vectorType(oid, elem uint32, name string) *typ {
	valid := func(a *Array) bool {
		if len(a.Dims) != 1 || a.ElemOID != elem {
			return false
		}
		for _, d := range a.Elems {
			if d == nil {
				return false
			}
		}
		return true
	}
	return &typ{
		oid: oid, name: name, storage: "BLOB", cmp: Key,
		key: func(d Datum) ([]byte, error) {
			b, ok := d.([]byte)
			if !ok {
				return nil, badDatum(name, d)
			}
			if elem == pgoid.OIDOID {
				return OidvectorKey(b)
			}
			return ArrayKey(b, MaxArrayKey)
		},
		in: func(s string, _ int32, _ *Env) (Datum, error) {
			a := &Array{ElemOID: elem, Class: ClassInteger, Lbounds: []int32{0}}
			for {
				for len(s) > 0 && isSpace(s[0]) {
					s = s[1:]
				}
				if s == "" {
					break
				}
				var v int64
				var err error
				if elem == pgoid.OIDOID {
					var u uint32
					u, s, err = strtoul32(s, "oid", true)
					v = int64(u)
				} else {
					v, s, err = strtolInt2(s)
				}
				if err != nil {
					return nil, err
				}
				a.Elems = append(a.Elems, v)
			}
			a.Dims = []int32{int32(len(a.Elems))}
			return encodeVector(a)
		},
		out: func(d Datum, e *Env) (string, error) {
			a, err := decodeDatum(name, d)
			if err != nil {
				return "", err
			}
			if !valid(a) {
				return "", pgerr.New(pgerr.DatatypeMismatch, "array is not a valid %s", name)
			}
			parts := make([]string, len(a.Elems))
			for i, v := range a.Elems {
				if parts[i], err = elemOf(elem).out(v, e); err != nil {
					return "", err
				}
			}
			return strings.Join(parts, " "), nil
		},
		recv: func(m *msgBuf, _ int32, e *Env) (Datum, error) {
			b, err := arrayRecv(m, elemOf(elem), -1, e)
			if err != nil {
				return nil, err
			}
			a, err := DecodeArray(b)
			if err != nil {
				return nil, err
			}
			if len(a.Dims) != 1 || a.Lbounds[0] != 0 {
				return nil, pgerr.New(pgerr.InvalidBinaryRepresentation, "invalid %s data", name)
			}
			for _, d := range a.Elems {
				if d == nil {
					return nil, pgerr.New(pgerr.InvalidBinaryRepresentation, "invalid %s data", name)
				}
			}
			return encodeVector(a)
		},
		send: func(d Datum, e *Env) ([]byte, error) {
			r, err := readerOf(name, d)
			if err != nil {
				return nil, err
			}
			return arraySend(r, elemOf(elem), e)
		},
	}
}

// strtolInt2 is one number of int2vectorin: strtol in base 10, which must end at a space or the
// end of the string, and fit in an int16. It returns the rest of the string.
func strtolInt2(s string) (int64, string, error) {
	p := 0
	if s[p] == '-' || s[p] == '+' {
		p++
	}
	first := p
	var v uint64
	overflow := false
	for p < len(s) && s[p] >= '0' && s[p] <= '9' {
		if v > (math.MaxInt64-9)/10 {
			overflow = true
		} else {
			v = v*10 + uint64(s[p]-'0')
		}
		p++
	}
	if p == first {
		return 0, "", invalidSyntax("smallint", s)
	}
	n := int64(v)
	if s[0] == '-' {
		n = -n
	}
	if overflow || n < math.MinInt16 || n > math.MaxInt16 {
		return 0, "", outOfRange("smallint", s)
	}
	if p < len(s) && s[p] != ' ' {
		return 0, "", invalidSyntax("smallint", s)
	}
	return n, s[p:], nil
}

func malformed(s, detail string) error {
	e := pgerr.New(pgerr.InvalidTextRepresentation, "malformed array literal: \"%s\"", s)
	e.Detail = detail
	return e
}

func tooManyDims() error {
	return pgerr.New(pgerr.ProgramLimitExceeded, "number of array dimensions exceeds the maximum allowed (%d)", MaxDim)
}

func tooBig() error {
	return pgerr.New(pgerr.ProgramLimitExceeded, "array size exceeds the maximum allowed (%d)", MaxArraySize)
}

// readDimInt is ReadDimensionInt: a number at s[p:], without leading white space. With no digits
// it returns p unchanged.
func readDimInt(s string, p int) (int, int, error) {
	if p >= len(s) || (s[p] < '0' || s[p] > '9') && s[p] != '-' && s[p] != '+' {
		return 0, p, nil
	}
	q := p
	if s[q] == '-' || s[q] == '+' {
		q++
	}
	first := q
	var v uint64
	overflow := false
	for q < len(s) && s[q] >= '0' && s[q] <= '9' {
		if v > math.MaxUint32 {
			overflow = true
		} else {
			v = v*10 + uint64(s[q]-'0')
		}
		q++
	}
	if q == first {
		return 0, p, nil
	}
	n := int64(v)
	if s[p] == '-' {
		n = -n
	}
	if overflow || n > math.MaxInt32 || n < math.MinInt32 {
		return 0, 0, pgerr.New(pgerr.ProgramLimitExceeded, "array bound is out of integer range")
	}
	return int(n), q, nil
}

// readArrayDimensions is ReadArrayDimensions: the optional [n] or [m:n] items before "=". It
// returns the position after them, and fills dim and lb for the dimensions it read.
func readArrayDimensions(s string, dim, lb []int) (p, ndim int, err error) {
	for {
		for p < len(s) && isSpace(s[p]) {
			p++
		}
		if p >= len(s) || s[p] != '[' {
			return p, ndim, nil
		}
		p++
		if ndim >= MaxDim {
			return 0, 0, tooManyDims()
		}
		q := p
		var i, ub int
		if i, p, err = readDimInt(s, p); err != nil {
			return 0, 0, err
		}
		if p == q {
			return 0, 0, malformed(s, "\"[\" must introduce explicitly-specified array dimensions.")
		}
		if p < len(s) && s[p] == ':' {
			lb[ndim] = i
			p++
			q = p
			if ub, p, err = readDimInt(s, p); err != nil {
				return 0, 0, err
			}
			if p == q {
				return 0, 0, malformed(s, "Missing array dimension value.")
			}
		} else {
			lb[ndim] = 1
			ub = i
		}
		if p >= len(s) || s[p] != ']' {
			return 0, 0, malformed(s, "Missing \"]\" after array dimensions.")
		}
		p++
		if ub < lb[ndim] {
			return 0, 0, pgerr.New(pgerr.ArraySubscriptError, "upper bound cannot be less than lower bound")
		}
		if ub == math.MaxInt32 {
			return 0, 0, pgerr.New(pgerr.ProgramLimitExceeded, "array upper bound is too large: %d", ub)
		}
		// ub - lb + 1 must fit in an int32.
		if n := int64(ub) - int64(lb[ndim]) + 1; n > math.MaxInt32 {
			return 0, 0, tooBig()
		}
		dim[ndim] = ub - lb[ndim] + 1
		ndim++
	}
}

const (
	tokLevelStart = iota
	tokLevelEnd
	tokDelim
	tokElem
	tokElemNull
)

// arrayReader is ReadArrayToken: it cuts the text of an array into tokens.
type arrayReader struct {
	s   string
	p   int
	buf []byte // the unescaped text of the last element
}

func (r *arrayReader) endOfInput() error { return malformed(r.s, "Unexpected end of input.") }

func (r *arrayReader) token() (int, error) {
	r.buf = r.buf[:0]
	p := r.p
	for {
		if p >= len(r.s) {
			return 0, r.endOfInput()
		}
		switch c := r.s[p]; {
		case c == '{':
			r.p = p + 1
			return tokLevelStart, nil
		case c == '}':
			r.p = p + 1
			return tokLevelEnd, nil
		case c == '"':
			return r.quoted(p + 1)
		case c == ',':
			r.p = p + 1
			return tokDelim, nil
		case isSpace(c):
			p++
		default:
			return r.unquoted(p)
		}
	}
}

func (r *arrayReader) quoted(p int) (int, error) {
	for {
		if p >= len(r.s) {
			return 0, r.endOfInput()
		}
		switch c := r.s[p]; c {
		case '\\':
			p++
			if p >= len(r.s) {
				return 0, r.endOfInput()
			}
			r.buf = append(r.buf, r.s[p])
			p++
		case '"':
			// What follows must be a delimiter or a brace, after optional white space.
			for p++; p < len(r.s); p++ {
				if c := r.s[p]; c == ',' || c == '}' || c == '{' {
					r.p = p
					return tokElem, nil
				} else if !isSpace(c) {
					return 0, malformed(r.s, "Incorrectly quoted array element.")
				}
			}
			return 0, r.endOfInput()
		default:
			r.buf = append(r.buf, c)
			p++
		}
	}
}

func (r *arrayReader) unquoted(p int) (int, error) {
	dstlen := 0 // the length without trailing white space
	hasEscapes := false
	for {
		if p >= len(r.s) {
			return 0, r.endOfInput()
		}
		switch c := r.s[p]; c {
		case '{':
			return 0, malformed(r.s, "Unexpected \"{\" character.")
		case '"':
			return 0, malformed(r.s, "Incorrectly quoted array element.")
		case '\\':
			p++
			if p >= len(r.s) {
				return 0, r.endOfInput()
			}
			r.buf = append(r.buf, r.s[p])
			p++
			dstlen = len(r.buf)
			hasEscapes = true
		case ',', '}':
			r.buf = r.buf[:dstlen]
			r.p = p
			if !hasEscapes && foldPrefix(string(r.buf), "null") && len(r.buf) == 4 {
				return tokElemNull, nil
			}
			return tokElem, nil
		default:
			r.buf = append(r.buf, c)
			if !isSpace(c) {
				dstlen = len(r.buf)
			}
			p++
		}
	}
}

// arrayIn is array_in: the text of an array, with the dimensions in front when they are given. It
// returns the stored form.
func arrayIn(s string, elem *typ, typmod int32, e *Env) (Datum, error) {
	var dim, lb [MaxDim]int
	for i := range dim {
		dim[i], lb[i] = -1, 1
	}
	p, ndim, err := readArrayDimensions(s, dim[:], lb[:])
	if err != nil {
		return nil, err
	}
	if ndim == 0 {
		if p >= len(s) || s[p] != '{' {
			return nil, malformed(s, "Array value must start with \"{\" or dimension information.")
		}
	} else {
		if p >= len(s) || s[p] != '=' {
			return nil, malformed(s, "Missing \"=\" after array dimensions.")
		}
		p++
		for p < len(s) && isSpace(s[p]) {
			p++
		}
		if p >= len(s) || s[p] != '{' {
			return nil, malformed(s, "Array contents must start with \"{\".")
		}
	}

	// ReadArrayStr: the tokens up to the matching right brace.
	r := &arrayReader{s: s, p: p}
	dimsGiven := ndim != 0
	frozen := dimsGiven
	expectDelim := false
	var nelems [MaxDim]int
	elems := NewArrayBuilder(elem.oid, ElemClassOf(elem.storage))
	nest := 0
	dimError := func() error {
		if dimsGiven {
			return malformed(s, "Specified array dimensions do not match array contents.")
		}
		return malformed(s, "Multidimensional arrays must have sub-arrays with matching dimensions.")
	}
	for {
		tok, err := r.token()
		if err != nil {
			return nil, err
		}
		switch tok {
		case tokLevelStart:
			if expectDelim {
				return nil, malformed(s, "Unexpected \"{\" character.")
			}
			if nest >= MaxDim {
				return nil, tooManyDims()
			}
			nelems[nest] = 0
			nest++
			if nest > ndim {
				if frozen {
					return nil, dimError()
				}
				ndim = nest
			}
		case tokLevelEnd:
			if nelems[nest-1] > 0 && !expectDelim {
				return nil, malformed(s, "Unexpected \"}\" character.")
			}
			nest--
			if nest > 0 {
				nelems[nest-1]++
			}
			if dim[nest] < 0 {
				dim[nest] = nelems[nest]
			} else if nelems[nest] != dim[nest] {
				return nil, dimError()
			}
			expectDelim = true
		case tokDelim:
			if !expectDelim {
				return nil, malformed(s, "Unexpected \",\" character.")
			}
			expectDelim = false
		case tokElem, tokElemNull:
			if expectDelim {
				return nil, malformed(s, "Unexpected array element.")
			}
			if elems.Len() >= MaxArraySize {
				return nil, tooBig()
			}
			var d Datum
			if tok == tokElem {
				if d, err = elem.in(string(r.buf), typmod, e); err != nil {
					return nil, err
				}
			}
			if err = elems.Append(d); err != nil {
				return nil, err
			}
			frozen = true
			if nest != ndim {
				return nil, dimError()
			}
			nelems[nest-1]++
			expectDelim = true
		}
		if nest == 0 {
			break
		}
	}
	for _, c := range []byte(s[r.p:]) {
		if !isSpace(c) {
			return nil, malformed(s, "Junk after closing right brace.")
		}
	}
	var dims, lbounds []int32
	for i := 0; i < ndim && elems.Len() > 0; i++ {
		dims = append(dims, int32(dim[i]))
		lbounds = append(lbounds, int32(lb[i]))
	}
	return elems.Finish(dims, lbounds)
}

// arrayOut is array_out: braces and commas, the dimensions in front when a lower bound is not 1.
func arrayOut(r *ArrayReader, elem *typ, e *Env) (string, error) {
	if r.N == 0 {
		return "{}", nil
	}
	nd := len(r.Dims)
	var sb strings.Builder
	for _, lb := range r.Lbounds {
		if lb != 1 {
			for i, lb := range r.Lbounds {
				fmt.Fprintf(&sb, "[%d:%d]", lb, int64(lb)+int64(r.Dims[i])-1)
			}
			sb.WriteByte('=')
			break
		}
	}
	sb.WriteByte('{')
	indx := make([]int32, nd)
	j := 0
	for j != -1 {
		for i := j; i < nd-1; i++ {
			sb.WriteByte('{')
		}
		d, null, ok := r.Next()
		if !ok {
			return "", r.Err()
		}
		if null {
			sb.WriteString("NULL")
		} else {
			v, err := elem.out(d, e)
			if err != nil {
				return "", err
			}
			writeArrayElem(&sb, v)
		}
		i := nd - 1
		for ; i >= 0; i-- {
			if indx[i]++; indx[i] < r.Dims[i] {
				sb.WriteByte(',')
				break
			}
			indx[i] = 0
			sb.WriteByte('}')
		}
		j = i
	}
	return sb.String(), nil
}

// writeArrayElem writes an element in quotes when it is empty, "NULL", or has a quote, a backslash,
// a brace, a comma or white space.
func writeArrayElem(sb *strings.Builder, v string) {
	quote := v == "" || len(v) == 4 && foldPrefix(v, "null")
	for i := 0; i < len(v) && !quote; i++ {
		c := v[i]
		quote = c == '"' || c == '\\' || c == '{' || c == '}' || c == ',' || isSpace(c)
	}
	if !quote {
		sb.WriteString(v)
		return
	}
	sb.WriteByte('"')
	for i := 0; i < len(v); i++ {
		if v[i] == '"' || v[i] == '\\' {
			sb.WriteByte('\\')
		}
		sb.WriteByte(v[i])
	}
	sb.WriteByte('"')
}

// arraySend is array_send.
func arraySend(r *ArrayReader, elem *typ, e *Env) ([]byte, error) {
	if elem.send == nil {
		return nil, pgerr.New(pgerr.UndefinedFunction, "no binary output function available for type %s", elem.name)
	}
	b := binary.BigEndian.AppendUint32(nil, uint32(len(r.Dims)))
	hasNull := uint32(0)
	if r.Nulls > 0 {
		hasNull = 1
	}
	b = binary.BigEndian.AppendUint32(b, hasNull)
	b = binary.BigEndian.AppendUint32(b, r.ElemOID)
	for i, d := range r.Dims {
		b = binary.BigEndian.AppendUint32(b, uint32(d))
		b = binary.BigEndian.AppendUint32(b, uint32(r.Lbounds[i]))
	}
	for {
		d, null, ok := r.Next()
		if !ok {
			break
		}
		if null {
			b = binary.BigEndian.AppendUint32(b, 0xffffffff)
			continue
		}
		p, err := elem.send(d, e)
		if err != nil {
			return nil, err
		}
		b = binary.BigEndian.AppendUint32(b, uint32(len(p)))
		b = append(b, p...)
	}
	return b, r.Err()
}

// arrayRecv is array_recv. An array without elements is the empty array, whatever its dimensions.
func arrayRecv(m *msgBuf, elem *typ, typmod int32, e *Env) ([]byte, error) {
	v, err := m.u32()
	if err != nil {
		return nil, err
	}
	ndim := int32(v)
	if ndim < 0 {
		return nil, pgerr.New(pgerr.InvalidBinaryRepresentation, "invalid number of dimensions: %d", ndim)
	}
	if ndim > MaxDim {
		return nil, pgerr.New(pgerr.ProgramLimitExceeded, "number of array dimensions (%d) exceeds the maximum allowed (%d)", ndim, MaxDim)
	}
	flags, err := m.u32()
	if err != nil {
		return nil, err
	}
	if flags != 0 && flags != 1 {
		return nil, pgerr.New(pgerr.InvalidBinaryRepresentation, "invalid array flags")
	}
	et, err := m.u32()
	if err != nil {
		return nil, err
	}
	// Only the OIDs of built-in types are the same everywhere, so only they give a mismatch.
	if et != elem.oid && et < firstGenbkiObjectID && elem.oid < firstGenbkiObjectID {
		return nil, pgerr.New(pgerr.DatatypeMismatch, "binary data has array element type %d (%s) instead of expected %d (%s)",
			et, typeName(et), elem.oid, typeName(elem.oid))
	}
	var dims, lbounds []int32
	for i := int32(0); i < ndim; i++ {
		d, err := m.u32()
		if err != nil {
			return nil, err
		}
		l, err := m.u32()
		if err != nil {
			return nil, err
		}
		dims = append(dims, int32(d))
		lbounds = append(lbounds, int32(l))
	}
	n, err := arrayItems(dims, lbounds)
	if err != nil {
		return nil, err
	}
	if elem.recv == nil {
		return nil, pgerr.New(pgerr.UndefinedFunction, "no binary input function available for type %s", elem.name)
	}
	a := NewArrayBuilder(elem.oid, ElemClassOf(elem.storage))
	if n == 0 {
		return a.Finish(nil, nil)
	}
	for i := 0; i < n; i++ {
		v, err := m.u32()
		if err != nil {
			return nil, err
		}
		itemlen := int32(v)
		if itemlen < -1 || int64(itemlen) > int64(m.left()) {
			return nil, pgerr.New(pgerr.InvalidBinaryRepresentation, "insufficient data left in message")
		}
		if itemlen == -1 {
			a.AppendNull()
			continue
		}
		p, _ := m.bytes(int(itemlen))
		d, done, err := elem.recvPartial(p, typmod, e)
		if err != nil {
			return nil, err
		}
		if !done {
			return nil, pgerr.New(pgerr.InvalidBinaryRepresentation, "improper binary format in array element %d", i+1)
		}
		if err = a.Append(d); err != nil {
			return nil, err
		}
	}
	return a.Finish(dims, lbounds)
}
