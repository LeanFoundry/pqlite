// Package srf holds the table functions that the rewriter puts in the FROM clause for set-returning
// functions: unnest, generate_subscripts and generate_series. It is a package of its own because the databases that tests open
// (testdb) and the one that the server opens set sqlitex.Options.TableFuncs to it.
package srf

import (
	"database/sql/driver"
	"fmt"
	"io"
	"strconv"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// Places is the number of functions that one call runs side by side: the hidden arguments of Unnest.
const Places = 4

// Name is the name of the table function in the temp schema.
const Name = "srf_unnest"

// TableFuncs is Options.TableFuncs: Name, which the rewriter calls as temp.srf_unnest(a1, a2, a3, a4) with
// the columns c1 to c4 and ord.
var TableFuncs = map[string]sqlitex.TableFunc{Name: Unnest}

// MaxRowCols is the most columns of a row set: the arguments that SQLite allows pga, less the helper id.
const MaxRowCols = 998

// rowTiers are the numbers of columns of the table functions srf_rows<K>. A sub-select gets the smallest that holds its
// columns, because SQLite expands every column of a table function inside a parenthesised join and stops at 2000
// columns for a result.
var rowTiers = [...]int{4, 16, 64, 256, 384, 512, 768, MaxRowCols}

func init() {
	for _, k := range rowTiers {
		cols := make([]string, k)
		for i := range cols {
			cols[i] = "c" + strconv.Itoa(i+1)
		}
		TableFuncs[RowsName(k)] = sqlitex.TableFunc{Columns: cols, NArgs: 1, Open: openRows}
	}
}

// RowsName is the name of the table function of the smallest tier that holds n columns; "" for more than MaxRowCols.
// Each is called as temp.srf_rows<K>(rows) with the columns c1 to c<K>, and its argument is the BLOB of
// pgfunc.HelperRowSet, a row set of the LATERAL sub-select that is run once for each row of the items before it, or
// anything else, NULL and 0 included, for no rows.
func RowsName(n int) string {
	for _, k := range rowTiers {
		if n <= k {
			return "srf_rows" + strconv.Itoa(k)
		}
	}
	return ""
}

// openRows reads the rows of a row set. A row has as many values as the sub-select has columns, and the cursor reads the
// columns of the tier beyond that as NULL.
func openRows(_ *sqlitex.Conn, args []driver.Value) (sqlitex.RowSource, error) {
	b, ok := args[0].([]byte)
	if !ok {
		return &rowSet{}, nil
	}
	r, err := pgtypes.NewRowSetReader(b)
	if err != nil {
		return nil, err
	}
	return &rowSet{r: r}, nil
}

type rowSet struct{ r *pgtypes.RowSetReader }

func (s *rowSet) Next() ([]driver.Value, error) {
	if s.r != nil {
		if row, ok := s.r.Next(); ok {
			return row, nil
		}
		if err := s.r.Err(); err != nil {
			return nil, err
		}
	}
	return nil, io.EOF
}

// Unnest runs up to Places functions in step, as ROWS FROM does: one row for each position up to the longest, and NULL
// in the columns of the shorter ones. Each argument is a BLOB, the stored form of an array, whose elements come in
// storage order whatever its dimensions (array_unnest, arrayfuncs.c:6295); a TEXT "lower,upper,reverse" for the
// subscripts of generate_subscripts (arrayfuncs.c:5958); a TEXT that starts with a letter, the descriptor of
// pgfunc.HelperSeries, for generate_series; or anything else, NULL and 0 included, for a place that has
// no rows. The column ord counts the rows from 1. The source holds the arrays it was given and nothing else.
var Unnest = sqlitex.TableFunc{
	Columns: []string{"c1", "c2", "c3", "c4", "ord INTEGER"},
	NArgs:   Places,
	Open: func(_ *sqlitex.Conn, args []driver.Value) (sqlitex.RowSource, error) {
		src := &source{}
		for i, a := range args {
			switch a := a.(type) {
			case []byte:
				r, err := pgtypes.NewArrayReader(a)
				if err != nil {
					return nil, err
				}
				src.places[i] = &elems{r: r}
			case string:
				if a != "" && a[0] >= 'a' && a[0] <= 'z' {
					p, err := pgfunc.NewSeries(a)
					if err != nil {
						return nil, err
					}
					src.places[i] = series{p}
					continue
				}
				p, err := parseRange(a)
				if err != nil {
					return nil, err
				}
				src.places[i] = p
			}
		}
		return src, nil
	},
}

// A place yields the next value of one function, ok false after the last.
type place interface {
	next() (v driver.Value, ok bool, err error)
}

type source struct {
	places [Places]place
	n      int64
}

func (s *source) Next() ([]driver.Value, error) {
	row := make([]driver.Value, Places+1)
	more := false
	for i, p := range s.places {
		if p == nil {
			continue
		}
		v, ok, err := p.next()
		if err != nil {
			return nil, err
		}
		if ok {
			row[i], more = v, true
		}
	}
	if !more {
		return nil, io.EOF
	}
	s.n++
	row[Places] = s.n
	return row, nil
}

// elems is the elements of an array.
type elems struct{ r *pgtypes.ArrayReader }

func (e *elems) next() (driver.Value, bool, error) {
	d, null, ok := e.r.Next()
	switch {
	case !ok:
		return nil, false, e.r.Err()
	case null:
		return nil, true, nil
	}
	return d, true, nil
}

// series is the values of one call of generate_series.
type series struct{ s pgfunc.Series }

func (s series) next() (driver.Value, bool, error) { return s.s.Next() }

// subscripts is the integers from lo to hi, or from hi down to lo.
type subscripts struct {
	lo, hi  int64
	reverse bool
}

func parseRange(s string) (*subscripts, error) {
	var lo, hi, rev int64
	if n, err := fmt.Sscanf(s, "%d,%d,%d", &lo, &hi, &rev); n != 3 {
		return nil, pgerr.New(pgerr.InternalError, "malformed range of subscripts %q: %v", s, err)
	}
	return &subscripts{lo, hi, rev != 0}, nil
}

func (s *subscripts) next() (driver.Value, bool, error) {
	if s.lo > s.hi {
		return nil, false, nil
	}
	if s.reverse {
		s.hi--
		return s.hi + 1, true, nil
	}
	s.lo++
	return s.lo - 1, true, nil
}
