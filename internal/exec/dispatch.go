// Package exec runs the SQL that the rewriter emits: the functions behind the pgi, pgv and pga
// callbacks of SQLite.
package exec

import (
	"context"
	"database/sql/driver"
	"io"
	"math"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// fnCtx returns the function context of the statement that c is running, which the caller keeps in
// c.Data. Without one, the caller has a bug.
func fnCtx(c *sqlitex.Conn) (*pgfunc.Ctx, error) {
	if x, ok := c.Data.(*pgfunc.Ctx); ok && x != nil {
		return x, nil
	}
	return nil, pgerr.New(pgerr.InternalError, "no function context on the connection")
}

func errUnsupported(oid int64) error {
	return pgerr.Unsupported("function with OID %d", oid)
}

// Dispatch is sqlitex.Dispatch, the function behind pgi, pgg and pgv. A positive oid is a pg_proc
// function of package pgfunc: a strict one gives NULL, without being called, when an argument is
// NULL (execExprInterp.c:942). A negative oid is a helper (pgfunc.Helper).
func Dispatch(c *sqlitex.Conn, oid int64, args []driver.Value) (driver.Value, error) {
	x, err := fnCtx(c)
	if err != nil {
		return nil, err
	}
	if c.Pinned() {
		pinned := *x
		pinned.Env = pgtypes.DefaultEnv()
		x = &pinned
	}
	ds, err := datums(args)
	if err != nil {
		return nil, err
	}
	var d pgtypes.Datum
	switch {
	case oid < 0:
		d, err = pgfunc.Helper(x, oid, ds)
	case oid <= math.MaxInt32:
		var ok bool
		if d, ok, err = x.Call(uint32(oid), 0, ds); !ok && err == nil {
			var bound bool
			if bound, err = bindC(c, uint32(oid)); bound {
				d, ok, err = x.Call(uint32(oid), 0, ds)
			}
		}
		if !ok && err == nil && x.User != nil {
			d, err = x.User(uint32(oid), ds)
			ok = true
		}
		if !ok && err == nil {
			err = errUnsupported(oid)
		}
	default:
		err = errUnsupported(oid)
	}
	if err != nil {
		return nil, err
	}
	return value(d)
}

// bindC binds the function of pg_proc row oid if the row is of language C and its library and symbol
// are registered, and reports whether it did; the error of the lookup query (a cancel, for one) is
// returned. A CHECK, index or default that SQLite stored calls the function by OID without a plan,
// which would have bound it, so after a restart the first call binds here.
func bindC(c *sqlitex.Conn, oid uint32) (bool, error) {
	r, err := c.Query(context.Background(), "SELECT proisstrict, prosrc, probin FROM pg_proc WHERE oid = ? AND prolang = ?", int64(oid), int64(pgoid.ClanguageId))
	if err != nil {
		return false, err
	}
	defer r.Close()
	row := make([]driver.Value, 3)
	if err := r.Next(row); err == io.EOF {
		return false, nil
	} else if err != nil {
		return false, err
	}
	strict, _ := row[0].(int64)
	src, _ := row[1].(string)
	probin, _ := row[2].(string)
	return pgfunc.BindCProc(oid, probin, src, strict != 0), nil
}

// AggDispatch is sqlitex.AggDispatch, the function behind pga: oid is a pg_proc aggregate or a
// negative helper id with an aggregate form (pgfunc.LookupAgg). An unknown negative id is the
// error of pgfunc.Helper.
func AggDispatch(c *sqlitex.Conn, oid int64) (sqlitex.Aggregate, error) {
	x, err := fnCtx(c)
	if err != nil {
		return nil, err
	}
	distinct := oid > 0 && oid&pgfunc.AggDistinct != 0
	moving := oid > 0 && oid&pgfunc.AggMoving != 0
	if oid > 0 {
		oid &^= pgfunc.AggDistinct | pgfunc.AggMoving
	}
	mk, ok := pgfunc.LookupAgg(oid)
	if !ok {
		if oid < 0 {
			return nil, pgerr.New(pgerr.InternalError, "unknown helper %d", oid)
		}
		return nil, errUnsupported(oid)
	}
	agg := mk()
	if moving && agg.Inverse == nil {
		agg = pgfunc.MovingAgg(mk)
	}
	if distinct {
		agg = pgfunc.DistinctAgg(agg)
	}
	return &aggregate{x, agg, oid}, nil
}

// aggregate adapts a pgfunc.Agg to sqlitex.Aggregate.
type aggregate struct {
	x   *pgfunc.Ctx
	agg pgfunc.Agg
	oid int64
}

func datums(args []driver.Value) ([]pgtypes.Datum, error) {
	ds := make([]pgtypes.Datum, len(args))
	for i, a := range args {
		d, err := datum(a)
		if err != nil {
			return nil, err
		}
		ds[i] = d
	}
	return ds, nil
}

func (a *aggregate) Step(args []driver.Value) error {
	ds, err := datums(args)
	if err != nil {
		return err
	}
	return a.agg.Step(a.x, ds)
}

func (a *aggregate) Inverse(args []driver.Value) error {
	if a.agg.Inverse == nil {
		return pgerr.New(pgerr.FeatureNotSupported, "aggregate with OID %d does not support a moving window frame", a.oid)
	}
	ds, err := datums(args)
	if err != nil {
		return err
	}
	return a.agg.Inverse(a.x, ds)
}

func (a *aggregate) Value() (driver.Value, error) {
	d, err := a.agg.Value(a.x)
	if err != nil {
		return nil, err
	}
	return value(d)
}

// Final tells the aggregate that SQLite is done with it.
func (a *aggregate) Final() {
	if a.agg.Final != nil {
		a.agg.Final(a.x)
	}
}

// datum converts a value that SQLite gave to a Datum. The stored forms of pgtypes are the values
// that SQLite holds (nil, int64, float64, string, []byte), so nothing changes but the check.
func datum(v driver.Value) (pgtypes.Datum, error) {
	switch v.(type) {
	case nil, int64, float64, string, []byte:
		return v, nil
	}
	return nil, pgerr.New(pgerr.InternalError, "SQLite value of type %T", v)
}

// value converts a Datum to a value for SQLite, the inverse of datum.
func value(d pgtypes.Datum) (driver.Value, error) {
	switch d.(type) {
	case nil, int64, float64, string, []byte:
		return d, nil
	}
	return nil, pgerr.New(pgerr.InternalError, "function result of type %T", d)
}
