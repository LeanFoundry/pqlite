package pgfunc

import (
	"fmt"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func init() {
	RegisterNonStrict(pgoid.F_ARRAY_CAT, arrayCat)
}

// detailed is an error of the given SQLSTATE with a DETAIL line.
func detailed(code, msg, detail string, args ...any) error {
	err := pgerr.New(code, "%s", msg)
	err.Detail = fmt.Sprintf(detail, args...)
	return err
}

// elemBuilder starts an array of the element type that is the first argument of a helper.
func elemBuilder(env *pgtypes.Env, id int64, args []pgtypes.Datum) (*pgtypes.ArrayBuilder, pgtypes.ElemClass, error) {
	if len(args) < 1 {
		return nil, 0, badArgs(id, "the element type first")
	}
	oid, err := argInt(args, 0)
	if err != nil {
		return nil, 0, err
	}
	t, err := lookupType(uint32(oid), env)
	if err != nil {
		return nil, 0, err
	}
	class := pgtypes.ElemClassOf(t.Storage())
	if class == 0 {
		return nil, 0, pgerr.New(pgerr.InternalError, "pgfunc: type %d has no array form", oid)
	}
	return pgtypes.NewArrayBuilder(uint32(oid), class), class, nil
}

// arrayConstruct is helper -50: a one-dimensional array of the elements after the element type
// (ExecEvalArrayExpr, execExprInterp.c:3416, the case without multidims). A NULL is a NULL element.
// An integer that stands for a float, which SQLite stores that way, is read as one.
func arrayConstruct(env *pgtypes.Env, args []pgtypes.Datum) (pgtypes.Datum, error) {
	b, class, err := elemBuilder(env, HelperArray, args)
	if err != nil {
		return nil, err
	}
	for _, d := range args[1:] {
		if err := b.Append(storedAs(class, d)); err != nil {
			return nil, err
		}
	}
	return b.Finish1D()
}

// storedAs is d as the elements of class are stored: an integer that stands for a float is a float.
func storedAs(class pgtypes.ElemClass, d pgtypes.Datum) pgtypes.Datum {
	if v, ok := d.(int64); ok && class == pgtypes.ClassFloat {
		return float64(v)
	}
	return d
}

// arrayConstructMD is helper -51: an array whose elements are arrays (ExecEvalArrayExpr,
// execExprInterp.c:3465, the case with multidims). A NULL or empty sub-array is skipped, and it is
// an error unless every sub-array is NULL or empty, which gives the empty array.
func arrayConstructMD(env *pgtypes.Env, args []pgtypes.Datum) (pgtypes.Datum, error) {
	b, _, err := elemBuilder(env, HelperArrayMD, args)
	if err != nil {
		return nil, err
	}
	elemOID := uint32(args[0].(int64))
	var subs []*pgtypes.ArrayReader
	haveEmpty := false
	for i, d := range args[1:] {
		if d == nil {
			haveEmpty = true
			continue
		}
		raw, err := argBytes(args, i+1)
		if err != nil {
			return nil, err
		}
		r, err := pgtypes.NewArrayReader(raw)
		if err != nil {
			return nil, err
		}
		if r.ElemOID != elemOID {
			return nil, detailed(pgerr.DatatypeMismatch, "cannot merge incompatible arrays",
				"Array with element type %s cannot be included in ARRAY construct with element type %s.",
				pgtypes.TypeName(r.ElemOID), pgtypes.TypeName(elemOID))
		}
		if len(r.Dims) == 0 {
			haveEmpty = true
			continue
		}
		if len(subs) == 0 {
			if len(r.Dims)+1 > pgtypes.MaxDim {
				return nil, pgerr.New(pgerr.ProgramLimitExceeded, "number of array dimensions (%d) exceeds the maximum allowed (%d)",
					len(r.Dims)+1, pgtypes.MaxDim)
			}
		} else if !slices.Equal(subs[0].Dims, r.Dims) || !slices.Equal(subs[0].Lbounds, r.Lbounds) {
			return nil, errMatchingDims()
		}
		subs = append(subs, r)
	}
	if haveEmpty {
		if len(subs) == 0 {
			return b.Finish(nil, nil)
		}
		return nil, errMatchingDims()
	}
	for _, r := range subs {
		if err := appendAll(b, r); err != nil {
			return nil, err
		}
	}
	dims := append([]int32{int32(len(subs))}, subs[0].Dims...)
	lbounds := append([]int32{1}, subs[0].Lbounds...)
	return b.Finish(dims, lbounds)
}

func errMatchingDims() error {
	return pgerr.New(pgerr.ArraySubscriptError, "multidimensional arrays must have array expressions with matching dimensions")
}

// The kinds of the steps that helper -52 applies to an element, each given as four integers: the kind
// and three parameters, 0 where the kind has fewer.
const (
	ArrayStepFunc1 = 1 // a cast function of one argument: its OID
	ArrayStepFunc2 = 2 // a cast function of the value and the typmod: its OID, the typmod
	ArrayStepFunc3 = 3 // a cast function of the value, the typmod and isExplicit: its OID, the typmod, 0 or 1
	ArrayStepIO    = 4 // an I/O conversion: the source type OID, the target type OID
)

// arrayCoerce is helper -52, ExecEvalArrayCoerce (execExprInterp.c:3641): each element goes through
// the steps, innermost first, which are the element expression of the ArrayCoerceExpr; the
// dimensions and lower bounds stay. A NULL element goes through them too: a strict function gives
// NULL for it. With no step the array is the same elements under the other element type.
func arrayCoerce(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) < 2 || (len(args)-2)%4 != 0 {
		return nil, badArgs(HelperArrayCoerce, "the element type, an array and steps of four integers")
	}
	b, class, err := elemBuilder(c.Env, HelperArrayCoerce, args[:1])
	if err != nil {
		return nil, err
	}
	if args[1] == nil {
		return nil, nil
	}
	raw, err := argBytes(args, 1)
	if err != nil {
		return nil, err
	}
	r, err := pgtypes.NewArrayReader(raw)
	if err != nil {
		return nil, err
	}
	steps := make([]int64, len(args)-2)
	for i := range steps {
		if steps[i], err = argInt(args, i+2); err != nil {
			return nil, err
		}
	}
	if len(steps) == 0 {
		if r.Class != class {
			return nil, pgerr.New(pgerr.InternalError, "pgfunc: a conversion of elements of class %d to class %d needs a function", r.Class, class)
		}
		if err := appendAll(b, r); err != nil {
			return nil, err
		}
		return b.Finish(r.Dims, r.Lbounds)
	}
	for {
		d, _, ok := r.Next()
		if !ok {
			break
		}
		for i := 0; i < len(steps); i += 4 {
			if d, err = arrayStep(c, steps[i:i+4], d); err != nil {
				return nil, err
			}
		}
		if err := b.Append(storedAs(class, d)); err != nil {
			return nil, err
		}
	}
	if r.Err() != nil {
		return nil, r.Err()
	}
	return b.Finish(r.Dims, r.Lbounds)
}

// arrayStep applies one step of helper -52 to an element.
func arrayStep(c *Ctx, step []int64, d pgtypes.Datum) (pgtypes.Datum, error) {
	var in []pgtypes.Datum
	switch step[0] {
	case ArrayStepFunc1:
		in = []pgtypes.Datum{d}
	case ArrayStepFunc2:
		in = []pgtypes.Datum{d, step[2]}
	case ArrayStepFunc3:
		in = []pgtypes.Datum{d, step[2], step[3]}
	case ArrayStepIO:
		return ioCast(c, []pgtypes.Datum{step[1], step[2], d})
	default:
		return nil, badArgs(HelperArrayCoerce, "a known kind of step")
	}
	v, ok, err := c.Call(uint32(step[1]), 0, in)
	if err == nil && !ok {
		err = pgerr.New(pgerr.InternalError, "pgfunc: function %d is not implemented", step[1])
	}
	return v, err
}

// arraySubscripts reads the array of args[at] and the integers after it. ok is false when the array or
// any subscript is NULL, which gives NULL (array_subscript_check_subscripts, arraysubs.c:197).
func arraySubscripts(args []pgtypes.Datum, at int) (r *pgtypes.ArrayReader, ok bool, err error) {
	if slices.Contains(args, nil) {
		return nil, false, nil
	}
	raw, err := argBytes(args, at)
	if err != nil {
		return nil, false, err
	}
	r, err = pgtypes.NewArrayReader(raw)
	return r, err == nil, err
}

// arrayElem is helper -53, array_get_element (arrayfuncs.c:1820): the element at the subscripts, NULL
// when their number is not the number of dimensions, one is out of range or the element is NULL.
func arrayElem(args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) < 2 {
		return nil, badArgs(HelperArrayElem, "an array and its subscripts")
	}
	r, ok, err := arraySubscripts(args, 0)
	if !ok || err != nil {
		return nil, err
	}
	nsub := len(args) - 1
	if len(r.Dims) != nsub {
		return nil, nil
	}
	offset := 0 // ArrayGetOffset (arrayutils.c:31)
	for i := range r.Dims {
		idx, err := argInt(args, i+1)
		if err != nil {
			return nil, err
		}
		lb := int64(r.Lbounds[i])
		if idx < lb || idx >= int64(r.Dims[i])+lb {
			return nil, nil
		}
		offset = offset*int(r.Dims[i]) + int(idx-lb)
	}
	for range offset {
		if _, _, ok := r.NextRaw(); !ok {
			return nil, r.Err()
		}
	}
	d, _, ok := r.Next()
	if !ok {
		return nil, r.Err()
	}
	return d, nil
}

// subscriptsRange is helper -55, the first call of generate_subscripts (arrayfuncs.c:5958): the range of the
// subscripts of a dimension as "lower,upper,reverse" for the table function to count through, NULL when the array
// is empty or the dimension is not one of its dimensions, or any argument is NULL, which are no rows.
func subscriptsRange(args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) != 3 {
		return nil, badArgs(HelperSubscripts, "an array, a dimension and the reverse flag")
	}
	r, ok, err := arraySubscripts(args, 0)
	if !ok || err != nil {
		return nil, err
	}
	dim, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	rev, err := argInt(args, 2)
	if err != nil {
		return nil, err
	}
	if len(r.Dims) == 0 || dim <= 0 || dim > int64(len(r.Dims)) {
		return nil, nil
	}
	lo := int64(r.Lbounds[dim-1])
	return fmt.Sprintf("%d,%d,%d", lo, int64(r.Dims[dim-1])+lo-1, min(rev, 1)), nil
}

// arraySlice is helper -54, array_get_slice (arrayfuncs.c:2030). The first argument has a bit for each
// bound that the slice omits, 2*i for the lower bound of dimension i and 2*i+1 for the upper bound,
// whose arguments are then ignored. A bound beyond the array is cut to it; the result keeps every
// dimension, with lower bounds 1, and is empty when nothing is left of any of them.
func arraySlice(args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) < 4 || len(args)%2 != 0 {
		return nil, badArgs(HelperArraySlice, "the omitted bounds, an array and a lower and an upper bound per dimension")
	}
	mask, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	// Only the bounds that are not omitted can make the result NULL.
	given := slices.Clone(args[1:])
	for i := 0; i < len(given)-1; i++ {
		if mask&(1<<i) != 0 {
			given[i+1] = int64(0)
		}
	}
	r, ok, err := arraySubscripts(given, 0)
	if !ok || err != nil {
		return nil, err
	}
	b := pgtypes.NewArrayBuilder(r.ElemOID, r.Class)
	nsub, ndim := (len(args)-2)/2, len(r.Dims)
	if ndim < nsub || ndim == 0 {
		return b.Finish(nil, nil)
	}
	lower, upper := make([]int64, ndim), make([]int64, ndim)
	for i := range ndim {
		lb, ub := int64(r.Lbounds[i]), int64(r.Dims[i])+int64(r.Lbounds[i])-1
		lower[i], upper[i] = lb, ub
		if i >= nsub {
			continue // dimensions without a subscript are taken whole
		}
		if mask&(1<<(2*i)) == 0 {
			l, err := argInt(args, 2+2*i)
			if err != nil {
				return nil, err
			}
			lower[i] = max(l, lb)
		}
		if mask&(1<<(2*i+1)) == 0 {
			u, err := argInt(args, 3+2*i)
			if err != nil {
				return nil, err
			}
			upper[i] = min(u, ub)
		}
	}
	span := make([]int32, ndim)
	for i := range ndim {
		if lower[i] > upper[i] {
			return b.Finish(nil, nil)
		}
		span[i] = int32(upper[i] - lower[i] + 1)
	}
	// The elements are read in order; the one at position pos is kept when every dimension of it is in range.
	pos := make([]int64, ndim)
	for i := range pos {
		pos[i] = int64(r.Lbounds[i])
	}
	for {
		raw, null, ok := r.NextRaw()
		if !ok {
			break
		}
		keep := true
		for i := range ndim {
			keep = keep && pos[i] >= lower[i] && pos[i] <= upper[i]
		}
		if keep {
			if null {
				b.AppendNull()
			} else {
				b.AppendRaw(raw)
			}
		}
		for i := ndim - 1; i >= 0; i-- { // the next position, last dimension fastest
			if pos[i]++; pos[i] < int64(r.Lbounds[i])+int64(r.Dims[i]) {
				break
			}
			pos[i] = int64(r.Lbounds[i])
		}
	}
	if r.Err() != nil {
		return nil, r.Err()
	}
	lbounds := make([]int32, ndim)
	for i := range lbounds {
		lbounds[i] = 1
	}
	return b.Finish(span, lbounds)
}

// appendAll copies the elements of r, in their stored form, to b.
func appendAll(b *pgtypes.ArrayBuilder, r *pgtypes.ArrayReader) error {
	for {
		raw, null, ok := r.NextRaw()
		if !ok {
			return r.Err()
		}
		if null {
			b.AppendNull()
		} else {
			b.AppendRaw(raw)
		}
	}
}

// arrayCat is array_cat (array_userfuncs.c:317), the function of the || operator on two arrays: a
// NULL array gives the other one, an empty array the other one, equal dimensions the elements of the
// first and then of the second, and a difference of one dimension the lesser array as one element at
// the end or the front of the outer dimension.
func arrayCat(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if args[0] == nil {
		return args[1], nil
	}
	if args[1] == nil {
		return args[0], nil
	}
	raw1, err := argBytes(args, 0)
	if err != nil {
		return nil, err
	}
	raw2, err := argBytes(args, 1)
	if err != nil {
		return nil, err
	}
	r1, err := pgtypes.NewArrayReader(raw1)
	if err != nil {
		return nil, err
	}
	r2, err := pgtypes.NewArrayReader(raw2)
	if err != nil {
		return nil, err
	}
	if r1.ElemOID != r2.ElemOID {
		return nil, detailed(pgerr.DatatypeMismatch, "cannot concatenate incompatible arrays",
			"Arrays with element types %s and %s are not compatible for concatenation.",
			pgtypes.TypeName(r1.ElemOID), pgtypes.TypeName(r2.ElemOID))
	}
	n1, n2 := len(r1.Dims), len(r2.Dims)
	if n1 == 0 && n2 > 0 {
		return args[1], nil
	}
	if n2 == 0 {
		return args[0], nil
	}
	if n1 != n2 && n1 != n2-1 && n1 != n2+1 {
		return nil, detailed(pgerr.ArraySubscriptError, "cannot concatenate incompatible arrays",
			"Arrays of %d and %d dimensions are not compatible for concatenation.", n1, n2)
	}
	var dims, lbounds []int32
	if n1 == n2 {
		dims, lbounds = slices.Clone(r1.Dims), slices.Clone(r1.Lbounds)
		dims[0] += r2.Dims[0]
		for i := 1; i < n1; i++ {
			if r1.Dims[i] != r2.Dims[i] || r1.Lbounds[i] != r2.Lbounds[i] {
				return nil, detailed(pgerr.ArraySubscriptError, "cannot concatenate incompatible arrays",
					"Arrays with differing element dimensions are not compatible for concatenation.")
			}
		}
	} else {
		// The array of fewer dimensions is one element of the other, which gains one in its outer
		// dimension.
		outer, inner := r1, r2
		if n1 < n2 {
			outer, inner = r2, r1
		}
		dims, lbounds = slices.Clone(outer.Dims), slices.Clone(outer.Lbounds)
		dims[0]++
		for i := range inner.Dims {
			if inner.Dims[i] != dims[i+1] || inner.Lbounds[i] != lbounds[i+1] {
				return nil, detailed(pgerr.ArraySubscriptError, "cannot concatenate incompatible arrays",
					"Arrays with differing dimensions are not compatible for concatenation.")
			}
		}
	}
	b := pgtypes.NewArrayBuilder(r1.ElemOID, r1.Class)
	if err := appendAll(b, r1); err != nil {
		return nil, err
	}
	if err := appendAll(b, r2); err != nil {
		return nil, err
	}
	return b.Finish(dims, lbounds)
}
