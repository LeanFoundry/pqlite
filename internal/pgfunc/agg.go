package pgfunc

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// Agg is one evaluation of an aggregate, for one group or one window: SQLite calls the pga callback
// for each row, and the callback calls Step. Inverse removes the oldest row still in the window and
// is nil when the aggregate cannot; Value is the result (the final function). The arguments are
// those after the aggregate's OID, with NULL as nil: unlike Register, the aggregate sees the NULL
// values itself, because PostgreSQL's strictness of an aggregate is that of its transition function.
// Value is not called when no row came: pga gives NULL. In a window it is called after each row and
// must not consume the state; it can also run while SQLite cleans up after an error. Final, when not
// nil, is called once when SQLite is done with the aggregate, after the last Value or after an error,
// to give back what the state reserved from Ctx.Mem.
type Agg struct {
	Step, Inverse func(c *Ctx, args []pgtypes.Datum) error
	Value         func(c *Ctx) (pgtypes.Datum, error)
	Final         func(c *Ctx)
}

// AggDistinct is the bit that the rewriter sets in the id of an aggregate that has DISTINCT; see
// DistinctAgg. No OID has it.
const AggDistinct = int64(1) << 40

// AggMoving is the bit that the rewriter sets in the id of an aggregate that runs in a window whose
// frame start moves; see MovingAgg. No OID has it.
const AggMoving = int64(1) << 41

type aggEntry struct {
	id int64
	mk func() Agg
}

// aggs holds every aggregate, sorted by id: a pg_proc OID, or a negative helper id.
var aggs []aggEntry

func init() {
	RegisterAgg(pgoid.F_STRING_AGG_TEXT_TEXT, newStringAgg)
	RegisterAgg(pgoid.F_SUM_INT4, newInt4Sum)
	RegisterAgg(pgoid.F_BOOL_AND, func() Agg { return newBoolAgg(func(state, v bool) bool { return state && v }) })
	RegisterAgg(pgoid.F_BOOL_OR, func() Agg { return newBoolAgg(func(state, v bool) bool { return state || v }) })
	registerAgg(HelperSingleRow, newSingleRow)
	registerAgg(HelperFirst, newFirst)
	registerAgg(HelperRowSet, newRowSet)
}

// RegisterAgg adds an aggregate by the OID of its pg_proc entry. mk creates the state of one group.
func RegisterAgg(procOID int32, mk func() Agg) { registerAgg(int64(procOID), mk) }

func registerAgg(id int64, mk func() Agg) {
	i, found := slices.BinarySearchFunc(aggs, id, func(e aggEntry, id int64) int { return cmp.Compare(e.id, id) })
	if found {
		panic(fmt.Sprintf("pgfunc: aggregate %d registered twice", id))
	}
	aggs = slices.Insert(aggs, i, aggEntry{id, mk})
}

// LookupAgg returns the constructor of the aggregate with the given pg_proc OID or helper id.
func LookupAgg(id int64) (mk func() Agg, ok bool) {
	i, found := slices.BinarySearchFunc(aggs, id, func(e aggEntry, id int64) int { return cmp.Compare(e.id, id) })
	if !found {
		return nil, false
	}
	return aggs[i].mk, true
}

// DistinctAgg is the aggregate inner with DISTINCT (process_ordered_aggregate_single and _multi,
// nodeAgg.c:847, 948). Its arguments are the number k of key columns, the k keys, and then those of
// inner. The rewriter sorts the rows by the keys, so a row that has the keys of the row before it is
// skipped. It has no Inverse: PostgreSQL refuses DISTINCT in a window function.
func DistinctAgg(inner Agg) Agg {
	var prev []pgtypes.Datum
	var seen bool
	return Agg{
		Step: func(c *Ctx, args []pgtypes.Datum) error {
			k, _ := args[0].(int64)
			if k < 0 || int(k) >= len(args) {
				return pgerr.New(pgerr.InternalError, "a DISTINCT aggregate takes a key count and as many keys")
			}
			keys, rest := args[1:1+k], args[1+k:]
			if seen && slices.EqualFunc(prev, keys, sameKey) {
				return nil
			}
			prev, seen = slices.Clone(keys), true
			return inner.Step(c, rest)
		},
		Value: inner.Value,
		Final: inner.Final,
	}
}

// MovingAgg is the aggregate that mk makes, for a window frame whose start moves. When the aggregate
// has no Inverse, PostgreSQL starts its state again from the rows that are still in the frame
// (nodeWindowAgg.c, eval_windowaggregates); so does this. It keeps the argument rows of the frame in a
// queue, reserved from Ctx.Mem. Step adds a row to the queue and to the live aggregate, Inverse drops
// the oldest row and marks the live aggregate stale, and Value builds a new one from the queue when it
// is stale. An empty frame gives NULL. SQLite hands Step and Inverse copies of the arguments, so the
// queue keeps them as they are.
func MovingAgg(mk func() Agg) Agg {
	var rows [][]pgtypes.Datum
	var sizes []int64
	var held int64
	var inner *Agg
	var stale bool
	drop := func(c *Ctx) {
		if inner != nil && inner.Final != nil {
			inner.Final(c)
		}
		inner = nil
	}
	return Agg{
		Step: func(c *Ctx, args []pgtypes.Datum) error {
			n := int64(24)
			for _, a := range args {
				n += 16
				switch v := a.(type) {
				case string:
					n += int64(len(v))
				case []byte:
					n += int64(len(v))
				}
			}
			if err := c.Mem.Reserve(n); err != nil {
				return err
			}
			held += n
			rows, sizes = append(rows, args), append(sizes, n)
			if stale {
				return nil
			}
			if inner == nil {
				a := mk()
				inner = &a
			}
			return inner.Step(c, args)
		},
		Inverse: func(c *Ctx, _ []pgtypes.Datum) error {
			if len(rows) == 0 {
				return pgerr.New(pgerr.InternalError, "a moving aggregate has no row to remove")
			}
			c.Mem.Release(sizes[0])
			held -= sizes[0]
			rows, sizes, stale = rows[1:], sizes[1:], true
			return nil
		},
		Value: func(c *Ctx) (pgtypes.Datum, error) {
			if len(rows) == 0 {
				return nil, nil
			}
			if stale || inner == nil {
				drop(c)
				a := mk()
				inner, stale = &a, false
				for _, r := range rows {
					if err := inner.Step(c, r); err != nil {
						return nil, err
					}
				}
			}
			return inner.Value(c)
		},
		Final: func(c *Ctx) {
			drop(c)
			c.Mem.Release(held)
			rows, sizes, held, stale = nil, nil, 0, false
		},
	}
}

// sameKey says that two keys, NULL or a stored value of the same type, are equal.
func sameKey(a, b pgtypes.Datum) bool {
	if x, ok := a.([]byte); ok {
		y, ok := b.([]byte)
		return ok && bytes.Equal(x, y)
	}
	return a == b
}

// newStringAgg is string_agg(text, text), string_agg_transfn and string_agg_finalfn
// (varlena.c:5454, 5626). A NULL value is skipped, with its delimiter. The delimiter of the first value is not emitted and
// the later ones are written before their value; a NULL delimiter is empty. When no value was
// added, the result is NULL. The text is kept whole until Value: what it holds is reserved from Ctx.Mem as it
// grows, with the copy that Value returns, and Final gives it back. A window frame that moves needs Inverse,
// which this one does not have.
func newStringAgg() Agg {
	var sb strings.Builder
	var seen bool
	var held, valueHeld int64
	return Agg{
		Step: func(c *Ctx, args []pgtypes.Datum) error {
			if len(args) != 2 {
				return pgerr.New(pgerr.InternalError, "string_agg takes two arguments")
			}
			if args[0] == nil {
				return nil
			}
			value, err := argStr(args, 0)
			if err != nil {
				return err
			}
			var delim string
			if seen && args[1] != nil {
				if delim, err = argStr(args, 1); err != nil {
					return err
				}
			}
			n := int64(len(delim) + len(value))
			if err := c.Mem.Reserve(n); err != nil {
				return err
			}
			held += n
			sb.WriteString(delim)
			sb.WriteString(value)
			seen = true
			return nil
		},
		Value: func(c *Ctx) (pgtypes.Datum, error) {
			if !seen {
				return nil, nil
			}
			if n := int64(sb.Len()); n > valueHeld {
				if err := c.Mem.Reserve(n - valueHeld); err != nil {
					return nil, err
				}
				held += n - valueHeld
				valueHeld = n
			}
			return sb.String(), nil
		},
		Final: func(c *Ctx) {
			c.Mem.Release(held)
			held, valueHeld = 0, 0
		},
	}
}

// newInt4Sum is sum(int4), int4_sum (numeric.c:6714): an int8 sum. The transition state starts as
// NULL, a NULL value leaves it, and the first non-NULL value starts it, so no non-NULL value gives
// NULL. The addition of an int8 and an int4 does not check for overflow. pqlite has no Inverse for
// it yet, so a window frame that moves is refused; PostgreSQL's is int4_avg_accum_inv
// (pg_aggregate.dat:62).
func newInt4Sum() Agg {
	var sum int64
	var seen bool
	return Agg{
		Step: func(_ *Ctx, args []pgtypes.Datum) error {
			if len(args) != 1 {
				return pgerr.New(pgerr.InternalError, "sum takes one argument")
			}
			if args[0] == nil {
				return nil
			}
			v, err := argInt(args, 0)
			if err != nil {
				return err
			}
			sum += v
			seen = true
			return nil
		},
		Value: func(*Ctx) (pgtypes.Datum, error) {
			if !seen {
				return nil, nil
			}
			return sum, nil
		},
	}
}

// newBoolAgg is bool_and and bool_or: their transition functions booland_statefunc and
// boolor_statefunc (bool.c:300, 312) are strict and the state starts as NULL, so a NULL value is
// skipped, the first non-NULL value is the state, and no non-NULL value gives NULL. step is the
// transition function.
func newBoolAgg(step func(state, v bool) bool) Agg {
	var state, seen bool
	return Agg{
		Step: func(_ *Ctx, args []pgtypes.Datum) error {
			if len(args) != 1 {
				return pgerr.New(pgerr.InternalError, "bool_and and bool_or take one argument")
			}
			if args[0] == nil {
				return nil
			}
			v, err := argInt(args, 0)
			if err != nil {
				return err
			}
			if seen {
				state = step(state, v != 0)
			} else {
				state, seen = v != 0, true
			}
			return nil
		},
		Value: func(*Ctx) (pgtypes.Datum, error) {
			if !seen {
				return nil, nil
			}
			return boolDatum(state), nil
		},
	}
}

// newSingleRow is helper -30, the scalar sub-link: the value of the only row, NULL when there is no
// row, and 21000 at the second row (ExecScanSubPlan, nodeSubplan.c:297). Zero rows rely on pga
// giving NULL when it never had a Step. The rewriter limits the rows to two, so it never reads more.
func newSingleRow() Agg {
	var rows int
	var value pgtypes.Datum
	return Agg{
		Step: func(_ *Ctx, args []pgtypes.Datum) error {
			if len(args) != 1 {
				return badArgs(HelperSingleRow, "one argument")
			}
			if rows++; rows > 1 {
				return pgerr.New(pgerr.CardinalityViolation, "more than one row returned by a subquery used as an expression")
			}
			value = args[0]
			return nil
		},
		Value: func(*Ctx) (pgtypes.Datum, error) { return value, nil },
	}
}

// newFirst is helper -31: the value of the first row of the group, NULL included. SQLite steps the
// rows of a group in input order, so it is the row that PostgreSQL's hashed grouping keeps.
func newFirst() Agg {
	var seen bool
	var value pgtypes.Datum
	return Agg{
		Step: func(_ *Ctx, args []pgtypes.Datum) error {
			if len(args) != 1 {
				return badArgs(HelperFirst, "one argument")
			}
			if !seen {
				seen, value = true, args[0]
			}
			return nil
		},
		Value: func(*Ctx) (pgtypes.Datum, error) { return value, nil },
	}
}

// rowSetHeader is the most bytes that RowSetWriter.Bytes adds to the rows: two uvarints.
const rowSetHeader = 2 * binary.MaxVarintLen64

// newRowSet is helper -32: the rows of a LATERAL sub-select, each argument being a column, in the stored form of
// pgtypes.RowSetWriter, in the order that SQLite steps them. What the writer holds is reserved from Ctx.Mem, as is the
// BLOB that Value makes; Final gives all of it back. No row gives NULL, which pga does by never calling Value. The BLOB
// is one value to SQLite, so it fails with 54000 when it would pass sqlitex.MaxRowSize, which SQLite would refuse as
// "row is too big" without naming the LATERAL sub-select.
func newRowSet() Agg {
	var w *pgtypes.RowSetWriter
	var held int64
	var valueHeld bool
	reserve := func(c *Ctx, n int64) error {
		if err := c.Mem.Reserve(n); err != nil {
			return err
		}
		held += n
		return nil
	}
	return Agg{
		Step: func(c *Ctx, args []pgtypes.Datum) error {
			if w == nil {
				w = pgtypes.NewRowSetWriter(len(args))
			}
			before := w.Size()
			if err := w.Add(args); err != nil {
				return err
			}
			if w.Size()+rowSetHeader > sqlitex.MaxRowSize {
				return pgerr.New(pgerr.ProgramLimitExceeded, "the rows of a LATERAL sub-select for one outer row are too big: maximum size %d bytes", sqlitex.MaxRowSize)
			}
			return reserve(c, int64(w.Size()-before))
		},
		Value: func(c *Ctx) (pgtypes.Datum, error) {
			if w == nil {
				return nil, nil
			}
			blob := w.Bytes()
			if !valueHeld {
				if err := reserve(c, int64(len(blob))); err != nil {
					return nil, err
				}
				valueHeld = true
			}
			return blob, nil
		},
		Final: func(c *Ctx) {
			c.Mem.Release(held)
			held, w, valueHeld = 0, nil, false
		},
	}
}
