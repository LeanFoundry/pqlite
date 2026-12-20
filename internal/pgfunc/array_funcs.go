package pgfunc

import (
	"bytes"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func init() {
	Register(pgoid.F_ARRAY_LENGTH, arrayDimFunc(func(r *pgtypes.ArrayReader, dim int) int64 { return int64(r.Dims[dim]) }))
	Register(pgoid.F_ARRAY_LOWER, arrayDimFunc(func(r *pgtypes.ArrayReader, dim int) int64 { return int64(r.Lbounds[dim]) }))
	Register(pgoid.F_ARRAY_UPPER, arrayDimFunc(func(r *pgtypes.ArrayReader, dim int) int64 {
		return int64(r.Dims[dim]) + int64(r.Lbounds[dim]) - 1
	}))
	Register(pgoid.F_CARDINALITY, arrayCardinality)
	Register(pgoid.F_ARRAY_NDIMS, arrayNdims)
	Register(pgoid.F_ARRAY_DIMS, arrayDims)
	RegisterNonStrict(pgoid.F_ARRAY_POSITION_ANYCOMPATIBLEARRAY_ANYCOMPATIBLE, arrayPosition)
	RegisterNonStrict(pgoid.F_ARRAY_POSITION_ANYCOMPATIBLEARRAY_ANYCOMPATIBLE_INT4, arrayPosition)
	RegisterNonStrict(pgoid.F_ARRAY_POSITIONS, arrayPositions)
	RegisterNonStrict(pgoid.F_ARRAY_APPEND, arrayAppend)
	RegisterNonStrict(pgoid.F_ARRAY_PREPEND, arrayPrepend)
	RegisterNonStrict(pgoid.F_ARRAY_REMOVE, arrayRemove)
	Register(pgoid.F_ARRAY_TO_STRING_ANYARRAY_TEXT, arrayToString)
	RegisterNonStrict(pgoid.F_ARRAY_TO_STRING_ANYARRAY_TEXT_TEXT, arrayToString)
	RegisterNonStrict(pgoid.F_STRING_TO_ARRAY_TEXT_TEXT, stringToArray)
	RegisterNonStrict(pgoid.F_STRING_TO_ARRAY_TEXT_TEXT_TEXT, stringToArray)
	Register(pgoid.F_ARRAY_EQ, arrayCompare(true, func(c int) bool { return c == 0 }))
	Register(pgoid.F_ARRAY_NE, arrayCompare(true, func(c int) bool { return c != 0 }))
	Register(pgoid.F_ARRAY_LT, arrayCompare(false, func(c int) bool { return c < 0 }))
	Register(pgoid.F_ARRAY_GT, arrayCompare(false, func(c int) bool { return c > 0 }))
	Register(pgoid.F_ARRAY_LE, arrayCompare(false, func(c int) bool { return c <= 0 }))
	Register(pgoid.F_ARRAY_GE, arrayCompare(false, func(c int) bool { return c >= 0 }))
	Register(pgoid.F_OIDVECTOREQ, oidvectorCompare(func(c int) bool { return c == 0 }))
	Register(pgoid.F_OIDVECTORNE, oidvectorCompare(func(c int) bool { return c != 0 }))
	Register(pgoid.F_OIDVECTORLT, oidvectorCompare(func(c int) bool { return c < 0 }))
	Register(pgoid.F_OIDVECTORGT, oidvectorCompare(func(c int) bool { return c > 0 }))
	Register(pgoid.F_OIDVECTORLE, oidvectorCompare(func(c int) bool { return c <= 0 }))
	Register(pgoid.F_OIDVECTORGE, oidvectorCompare(func(c int) bool { return c >= 0 }))
	Register(pgoid.F_BTARRAYCMP, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		cmp, err := arrayOrder(c.Env, args, false)
		return int64(cmp), err
	})
	Register(pgoid.F_ARRAYOVERLAP, arrayContain(false, false))
	Register(pgoid.F_ARRAYCONTAINS, arrayContain(true, true))
	Register(pgoid.F_ARRAYCONTAINED, arrayContain(true, false))
}

// readerOf reads the array in args[i], which is not NULL.
func readerOf(args []pgtypes.Datum, i int) (*pgtypes.ArrayReader, error) {
	raw, err := argBytes(args, i)
	if err != nil {
		return nil, err
	}
	return pgtypes.NewArrayReader(raw)
}

// arrayDimFunc is array_length, array_lower and array_upper (arrayfuncs.c:1706, :1733, :1763): NULL for
// an empty array and for a dimension that the array does not have.
func arrayDimFunc(of func(r *pgtypes.ArrayReader, dim int) int64) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		r, err := readerOf(args, 0)
		if err != nil {
			return nil, err
		}
		dim, err := argInt(args, 1)
		if err != nil {
			return nil, err
		}
		if len(r.Dims) == 0 || dim <= 0 || dim > int64(len(r.Dims)) {
			return nil, nil
		}
		return of(r, int(dim-1)), nil
	}
}

// arrayCardinality is cardinality, array_cardinality (arrayfuncs.c:1790): the number of elements, 0 for
// an empty array.
func arrayCardinality(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	r, err := readerOf(args, 0)
	if err != nil {
		return nil, err
	}
	return int64(r.N), nil
}

// arrayNdims is array_ndims (arrayfuncs.c:1652): NULL for an empty array.
func arrayNdims(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	r, err := readerOf(args, 0)
	if err != nil || len(r.Dims) == 0 {
		return nil, err
	}
	return int64(len(r.Dims)), nil
}

// arrayDims is array_dims (arrayfuncs.c:1668): "[lower:upper]" for each dimension, NULL for an empty array.
func arrayDims(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	r, err := readerOf(args, 0)
	if err != nil || len(r.Dims) == 0 {
		return nil, err
	}
	var sb strings.Builder
	for i, d := range r.Dims {
		sb.WriteString("[" + strconv.Itoa(int(r.Lbounds[i])) + ":" + strconv.FormatInt(int64(d)+int64(r.Lbounds[i])-1, 10) + "]")
	}
	return sb.String(), nil
}

// elemMatcher compares the elements of an array of the type with oid with a value.
type elemMatcher struct {
	t     pgtypes.Type
	class pgtypes.ElemClass
}

func newElemMatcher(r *pgtypes.ArrayReader, env *pgtypes.Env) (elemMatcher, error) {
	t, err := lookupType(r.ElemOID, env)
	if err == nil && !pgtypes.HasEqualityOperator(r.ElemOID) {
		// lookup_type_cache finds no equality operator (array_position_common, array_userfuncs.c:1362)
		err = pgerr.New(pgerr.UndefinedFunction, "could not identify an equality operator for type %s", pgtypes.TypeName(r.ElemOID))
	}
	return elemMatcher{t, r.Class}, err
}

// equal is the equality operator of the element type, for two values that are not NULL: a number by
// value, so that 1.0 equals 1.00, and a bpchar without its trailing blanks (storedOrder).
func (m elemMatcher) equal(a, b pgtypes.Datum) (bool, error) {
	c, err := storedOrder(m.t, []pgtypes.Datum{storedAs(m.class, a), storedAs(m.class, b)})
	return c == 0, err
}

// errMultiDimSearch is the refusal of a search in an array of more than one dimension
// (array_userfuncs.c:1362).
func errMultiDimSearch() error {
	return pgerr.New(pgerr.FeatureNotSupported, "searching for elements in multidimensional arrays is not supported")
}

// arrayPosition is array_position (array_userfuncs.c:1336): the subscript of the first element at or
// after the start that is equal to the value, a NULL value finding a NULL element. NULL when there is none.
func arrayPosition(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if args[0] == nil {
		return nil, nil
	}
	r, err := readerOf(args, 0)
	if err != nil {
		return nil, err
	}
	if len(r.Dims) > 1 {
		return nil, errMultiDimSearch()
	}
	if len(r.Dims) < 1 || args[1] == nil && r.Nulls == 0 {
		return nil, nil
	}
	min := int64(r.Lbounds[0])
	if len(args) == 3 {
		if args[2] == nil {
			return nil, pgerr.New(pgerr.NullValueNotAllowed, "initial position must not be null")
		}
		if min, err = argInt(args, 2); err != nil {
			return nil, err
		}
	}
	m, err := newElemMatcher(r, c.Env)
	if err != nil {
		return nil, err
	}
	pos := int64(r.Lbounds[0]) - 1
	for {
		d, null, ok := r.Next()
		if !ok {
			return nil, r.Err()
		}
		if pos++; pos < min {
			continue
		}
		if null || args[1] == nil {
			if null && args[1] == nil {
				return pos, nil
			}
			continue
		}
		if eq, err := m.equal(args[1], d); eq || err != nil {
			return pos, err
		}
	}
}

// arrayPositions is array_positions (array_userfuncs.c:1491): the subscripts of every element equal to
// the value, as an int4 array, empty for none; NULL equals NULL.
func arrayPositions(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if args[0] == nil {
		return nil, nil
	}
	r, err := readerOf(args, 0)
	if err != nil {
		return nil, err
	}
	if len(r.Dims) > 1 {
		return nil, errMultiDimSearch()
	}
	b := pgtypes.NewArrayBuilder(pgoid.INT4OID, pgtypes.ClassInteger)
	if len(r.Dims) < 1 || args[1] == nil && r.Nulls == 0 {
		return b.Finish1D()
	}
	m, err := newElemMatcher(r, c.Env)
	if err != nil {
		return nil, err
	}
	pos := int64(r.Lbounds[0]) - 1
	for {
		d, null, ok := r.Next()
		if !ok {
			if r.Err() != nil {
				return nil, r.Err()
			}
			return b.Finish1D()
		}
		pos++
		eq := null && args[1] == nil
		if !null && args[1] != nil {
			if eq, err = m.equal(args[1], d); err != nil {
				return nil, err
			}
		}
		if eq {
			if err := b.Append(pos); err != nil {
				return nil, err
			}
		}
	}
}

// errNotOneDim is the refusal of array_append and array_prepend for an array of more than one dimension
// (array_userfuncs.c:171).
func errNotOneDim() error {
	return pgerr.New(pgerr.DataException, "argument must be empty or one-dimensional array")
}

// arrayAppend is array_append (array_userfuncs.c:140): the element after the last of a one-dimensional
// or empty array, whose lower bound stays. The array is not NULL: the rewriter gives a NULL one as the
// empty array of the element type, which the function cannot know.
func arrayAppend(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	return arrayAdd(args[0], args[1], false)
}

// arrayPrepend is array_prepend (array_userfuncs.c:223): the element before the first, and the lower
// bound of the array stays.
func arrayPrepend(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	return arrayAdd(args[1], args[0], true)
}

func arrayAdd(arr, elem pgtypes.Datum, front bool) (pgtypes.Datum, error) {
	if arr == nil {
		return nil, pgerr.New(pgerr.InternalError, "pgfunc: array_append and array_prepend take the empty array of the element type for a NULL array")
	}
	r, err := readerOf([]pgtypes.Datum{arr}, 0)
	if err != nil {
		return nil, err
	}
	dims, lbounds := []int32{1}, []int32{1}
	switch len(r.Dims) {
	case 0:
	case 1:
		dims, lbounds = []int32{r.Dims[0] + 1}, []int32{r.Lbounds[0]}
		// The subscript of the new first element must fit an int4 (array_userfuncs.c:257); a new last
		// one that does not is refused by Finish.
		if front && r.Lbounds[0] == math.MinInt32 {
			return nil, errInt4Range()
		}
	default:
		return nil, errNotOneDim()
	}
	b := pgtypes.NewArrayBuilder(r.ElemOID, r.Class)
	if front {
		if err := b.Append(storedAs(r.Class, elem)); err != nil {
			return nil, err
		}
	}
	if err := appendAll(b, r); err != nil {
		return nil, err
	}
	if !front {
		if err := b.Append(storedAs(r.Class, elem)); err != nil {
			return nil, err
		}
	}
	return b.Finish(dims, lbounds)
}

// arrayRemove is array_remove (arrayfuncs.c:6680): the array without the elements equal to the value,
// a NULL value removing the NULLs. It is the same array when nothing is removed, and the empty one when
// nothing is left.
func arrayRemove(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if args[0] == nil {
		return nil, nil
	}
	r, err := readerOf(args, 0)
	if err != nil {
		return nil, err
	}
	if r.N <= 0 {
		return args[0], nil
	}
	if len(r.Dims) > 1 {
		return nil, pgerr.New(pgerr.FeatureNotSupported, "removing elements from multidimensional arrays is not supported")
	}
	m, err := newElemMatcher(r, c.Env)
	if err != nil {
		return nil, err
	}
	b := pgtypes.NewArrayBuilder(r.ElemOID, r.Class)
	for {
		d, null, ok := r.Next()
		if !ok {
			break
		}
		match := null && args[1] == nil
		if !null && args[1] != nil {
			var err error
			if match, err = m.equal(args[1], d); err != nil {
				return nil, err
			}
		}
		if !match {
			if err := b.Append(d); err != nil {
				return nil, err
			}
		}
	}
	if r.Err() != nil {
		return nil, r.Err()
	}
	if b.Len() == r.N {
		return args[0], nil
	}
	return b.Finish([]int32{int32(b.Len())}, []int32{r.Lbounds[0]})
}

// arrayToString is array_to_text and array_to_text_null (varlena.c:5034, :5050): the output of the
// elements joined by the delimiter, row-major. A NULL element is left out, or printed as the null
// string when there is one.
func arrayToString(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if args[0] == nil || args[1] == nil {
		return nil, nil
	}
	r, err := readerOf(args, 0)
	if err != nil {
		return nil, err
	}
	sep, err := argStr(args, 1)
	if err != nil {
		return nil, err
	}
	var null pgtypes.Datum
	if len(args) == 3 {
		null = args[2]
	}
	if r.N == 0 {
		return "", nil
	}
	t, err := lookupType(r.ElemOID, c.Env)
	if err != nil {
		return nil, err
	}
	// The text is built in memory, so its length is taken from the statement's budget as it grows and given back
	// when it is returned (PostgreSQL's limit is the 1 GiB of a string buffer, 54000).
	var held int64
	defer func() { c.Mem.Release(held) }()
	var sb strings.Builder
	printed := false
	for {
		d, isNull, ok := r.Next()
		if !ok {
			break
		}
		var s string
		switch {
		case isNull && null == nil:
			continue
		case isNull:
			s = null.(string)
		default:
			if s, err = t.Out(d, c.Env); err != nil {
				return nil, err
			}
		}
		n := int64(len(s))
		if printed {
			n += int64(len(sep))
		}
		if err := c.Mem.Reserve(n); err != nil {
			return nil, err
		}
		held += n
		if printed {
			sb.WriteString(sep)
		}
		sb.WriteString(s)
		printed = true
	}
	return sb.String(), r.Err()
}

// stringToArray is text_to_array and text_to_array_null (varlena.c:4779, split_text :4894): the fields
// of the string between the delimiter, as a text array. A NULL delimiter splits into characters, an
// empty one leaves the string whole, an empty string has no field; a field that equals the null string
// is NULL.
func stringToArray(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if args[0] == nil {
		return nil, nil
	}
	s, err := argStr(args, 0)
	if err != nil {
		return nil, err
	}
	var null *string
	if len(args) == 3 && args[2] != nil {
		n, err := argStr(args, 2)
		if err != nil {
			return nil, err
		}
		null = &n
	}
	b := pgtypes.NewArrayBuilder(pgoid.TEXTOID, pgtypes.ClassText)
	add := func(field string) error {
		if null != nil && field == *null {
			return b.Append(nil)
		}
		return b.Append(field)
	}
	switch {
	case args[1] == nil:
		for len(s) > 0 {
			_, n := utf8.DecodeRuneInString(s)
			if err := add(s[:n]); err != nil {
				return nil, err
			}
			s = s[n:]
		}
	case s == "":
	default:
		sep, err := argStr(args, 1)
		if err != nil {
			return nil, err
		}
		// Each field goes to the builder as it is found, where strings.Split would hold a slice header for every
		// one of them: 16 bytes for the 1 byte of an empty field.
		for sep != "" {
			i := strings.Index(s, sep)
			if i < 0 {
				break
			}
			if err := add(s[:i]); err != nil {
				return nil, err
			}
			s = s[i+len(sep):]
		}
		if err := add(s); err != nil {
			return nil, err
		}
	}
	return b.Finish1D()
}

// arrayContain is array_contain_compare (arrayfuncs.c:4415): whether any element of the first array
// is in the second, or with matchall every one. A NULL element is in no array. Only the elements count,
// not the dimensions. The second array is read again for each element of the first, as PostgreSQL scans
// its deconstructed copy. swap makes the right argument the first array, for @>.
func arrayContain(matchall, swap bool) Func {
	return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		a, b := 0, 1
		if swap {
			a, b = 1, 0
		}
		r1, err := readerOf(args, a)
		if err != nil {
			return nil, err
		}
		r2, err := readerOf(args, b)
		if err != nil {
			return nil, err
		}
		if r1.ElemOID != r2.ElemOID {
			return nil, pgerr.New(pgerr.DatatypeMismatch, "cannot compare arrays of different element types")
		}
		m, err := newElemMatcher(r1, c.Env)
		if err != nil {
			return nil, err
		}
		for {
			d1, null, ok := r1.Next()
			if !ok {
				return boolDatum(matchall), r1.Err()
			}
			found := false
			if !null {
				r2, _ := readerOf(args, b)
				for !found {
					d2, null2, ok := r2.Next()
					if !ok {
						if r2.Err() != nil {
							return nil, r2.Err()
						}
						break
					}
					if !null2 {
						if found, err = m.equal(d1, d2); err != nil {
							return nil, err
						}
					}
				}
			}
			if found && !matchall {
				return boolDatum(true), nil
			}
			if !found && matchall {
				return boolDatum(false), nil
			}
		}
	}
}

// arrayOrder is array_cmp (arrayfuncs.c:4019): -1, 0 or 1 for two arrays of one element type, by the
// order of their sort keys. array_eq (arrayfuncs.c:3848) is the same test for equality, eq, which has its own
// message for an element type that has no equality operator.
func arrayOrder(env *pgtypes.Env, args []pgtypes.Datum, eq bool) (int, error) {
	r1, err := readerOf(args, 0)
	if err != nil {
		return 0, err
	}
	r2, err := readerOf(args, 1)
	if err != nil {
		return 0, err
	}
	if r1.ElemOID != r2.ElemOID {
		return 0, pgerr.New(pgerr.DatatypeMismatch, "cannot compare arrays of different element types")
	}
	var k [2][]byte
	for i := range k {
		b, _ := args[i].([]byte)
		if eq {
			k[i], err = pgtypes.ArrayEqKeyIn(b, pgtypes.MaxArrayKey, env)
		} else {
			k[i], err = pgtypes.ArrayKeyIn(b, pgtypes.MaxArrayKey, env)
		}
		if err != nil {
			return 0, err
		}
	}
	return bytes.Compare(k[0], k[1]), nil
}

// arrayCompare is array_eq, array_ne, array_lt, array_gt, array_le and array_ge: ok tells which
// results of arrayOrder are true; eq is true for array_eq and array_ne.
func arrayCompare(eq bool, ok func(c int) bool) Func {
	return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		cmp, err := arrayOrder(c.Env, args, eq)
		return boolDatum(ok(cmp)), err
	}
}

// oidvectorCompare is oidvectoreq, oidvectorne, oidvectorlt, oidvectorgt, oidvectorle and oidvectorge
// (oid.c:372): ok tells which results of the order of the oidvector keys are true.
func oidvectorCompare(ok func(c int) bool) Func {
	return func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		var k [2][]byte
		for i := range k {
			b, err := argBytes(args, i)
			if err != nil {
				return nil, err
			}
			if k[i], err = pgtypes.OidvectorKey(b); err != nil {
				return nil, err
			}
		}
		return boolDatum(ok(bytes.Compare(k[0], k[1]))), nil
	}
}

// oidvectorKey is helper -23: the sort key of an oidvector (pgtypes.OidvectorKey), which GROUP BY, DISTINCT,
// ORDER BY and the comparison operators of a query use in place of the stored vector.
func oidvectorKey(args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) != 1 {
		return nil, badArgs(HelperOidvectorKey, "one oidvector")
	}
	if args[0] == nil {
		return nil, nil
	}
	b, err := argBytes(args, 0)
	if err != nil {
		return nil, err
	}
	return pgtypes.OidvectorKey(b)
}

// arrayKey is helper -22: the sort key of an array (pgtypes.ArrayKey), which GROUP BY, DISTINCT,
// ORDER BY and the comparison operators of a query use in place of the stored array. A second argument, 1,
// says that the key is for = or <>, which refuse an element type with no equality operator in their own words.
func arrayKey(env *pgtypes.Env, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) != 1 && len(args) != 2 {
		return nil, badArgs(HelperArrayKey, "one array and optionally 1")
	}
	if args[0] == nil {
		return nil, nil
	}
	b, err := argBytes(args, 0)
	if err != nil {
		return nil, err
	}
	if len(args) == 2 {
		return pgtypes.ArrayEqKeyIn(b, pgtypes.MaxArrayKey, env)
	}
	return pgtypes.ArrayKeyIn(b, pgtypes.MaxArrayKey, env)
}
