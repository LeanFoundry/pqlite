package plexec

import (
	"context"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/plpgsql"
)

// execReturn is exec_stmt_return: the value is kept, of its own type until the function ends.
func (fr *frame) execReturn(ctx context.Context, sc *scope, s *plpgsql.ReturnStmt) (ctl, error) {
	if s.Expr == nil {
		fr.ret = Ret{}
		return ctlReturn, nil
	}
	if fr.f.def.Trigger {
		return fr.returnTrigger(ctx, sc, s)
	}
	v, col, err := fr.eval(ctx, sc, s.Expr)
	if err != nil {
		return ctlNone, err
	}
	fr.ret, fr.retFrom = Ret{Val: v}, 0
	if v != nil && col.Type != fr.f.def.RetType {
		fr.retFrom = col.Type // the cast is made when the function ends, as plpgsql_exec_function does
	}
	return ctlReturn, nil
}

// returnTrigger is exec_stmt_return of a trigger function, which returns a row: a record variable (NEW, OLD, an alias of
// them or any record that holds a row; one that has none is NULL), NULL, or an expression of a composite type, whose row
// is checked against the table when the function ends (plpgsql_exec_trigger). Any other value that is not NULL is 42804.
func (fr *frame) returnTrigger(ctx context.Context, sc *scope, s *plpgsql.ReturnStmt) (ctl, error) {
	raw := strings.ToLower(strings.TrimSpace(s.Expr.Raw))
	if v := sc.lookupVar(raw); v != nil && v.Rec != 0 {
		fr.ret = Ret{Rec: fr.recs[v.Rec-1]}
		if fr.ret.Rec != nil && fr.ret.Rec.Empty {
			fr.ret = Ret{}
		}
		return ctlReturn, nil
	}
	val, col, err := fr.eval(ctx, sc, s.Expr)
	if err != nil {
		return ctlNone, err
	}
	fr.ret = Ret{}
	if val == nil {
		return ctlReturn, nil
	}
	rec, err := fr.rowOf(ctx, val, col.Type)
	if err != nil {
		return ctlNone, err
	}
	fr.ret = Ret{Rec: rec}
	return ctlReturn, nil
}

// rowOf is the row that the value val of type typ holds, a record value or a value of a composite type; any other type is
// 42804, as in exec_stmt_return.
func (fr *frame) rowOf(ctx context.Context, val Datum, typ uint32) (*Record, error) {
	notRow := pgerr.New(pgerr.DatatypeMismatch, "cannot return non-composite value from function returning composite type")
	var declared []pgtypes.CompositeField // the fields of a named composite type, which have type modifiers
	if typ != pgoid.RECORDOID {
		var err error
		if declared, err = fr.h.CompositeFields(ctx, typ); err != nil {
			return nil, err
		}
		if declared == nil {
			return nil, notRow
		}
	}
	blob, ok := val.([]byte)
	if !ok {
		return nil, notRow
	}
	fields, vals, err := pgtypes.RecordValues(blob)
	if err != nil {
		return nil, err
	}
	r := &Record{Cols: make([]Col, len(fields)), Vals: vals, Anon: typ == pgoid.RECORDOID}
	for i, f := range fields {
		r.Cols[i] = Col{Name: f.Name, Type: f.OID, TypMod: -1}
		if i < len(declared) && declared[i].OID == f.OID {
			r.Cols[i].TypMod = declared[i].TypMod
		}
	}
	return r, nil
}

// resultCols are the columns of a row of the set that the function returns: its OUT parameters, the fields of its
// composite type, or the one column of a scalar (which has no name).
func (fr *frame) resultCols(ctx context.Context) ([]Col, error) {
	f := fr.f
	var cols []Col
	if len(f.outs) > 0 {
		for i, v := range f.outs {
			name := v.Name
			if name == "" {
				name = "column" + strconv.Itoa(i+1)
			}
			cols = append(cols, Col{Name: name, Type: v.Type, TypMod: -1})
		}
		return cols, nil
	}
	fields, err := fr.h.CompositeFields(ctx, f.def.RetType)
	if err != nil {
		return nil, err
	}
	switch {
	case len(fields) > 0:
		for _, fd := range fields {
			cols = append(cols, Col{Name: fd.Name, Type: fd.OID, TypMod: fd.TypMod})
		}
	case f.def.RetType == pgoid.RECORDOID:
		return nil, notYet("RETURN QUERY in a function that returns SETOF record")
	default:
		cols = []Col{{Type: f.def.RetType, TypMod: -1}}
	}
	return cols, nil
}

// execReturnQuery is exec_stmt_return_query: the rows of the query go to the caller as they come, once their columns
// are known to be those of the result (convert_tuples_by_position, with the exact types that build_attrmap_by_position
// asks for).
func (fr *frame) execReturnQuery(ctx context.Context, sc *scope, s *plpgsql.ReturnQueryStmt) error {
	if fr.emit == nil {
		return notYet("a function that returns a set outside FROM")
	}
	want, err := fr.resultCols(ctx)
	if err != nil {
		return err
	}
	p, sql, err := fr.prepareSQL(ctx, sc, s.Query.SQL, s.Query.Offset)
	if err != nil {
		return err
	}
	if err := fr.checkResultCols(ctx, want, p.Cols); err != nil {
		return fr.sqlContext(err, sql)
	}
	cur, err := fr.h.Open(ctx, p, fr.params())
	if err != nil {
		return fr.sqlContext(err, sql)
	}
	defer cur.Close()
	found := false
	for {
		rows, err := cur.Fetch(cursorBatch)
		if err != nil {
			return fr.sqlContext(err, sql)
		}
		if len(rows) == 0 {
			break
		}
		found = true
		for _, row := range rows {
			if err := fr.emit(row); err != nil {
				return err
			}
		}
	}
	fr.setFound(found)
	return nil
}

func (fr *frame) checkResultCols(ctx context.Context, want, got []Col) error {
	const msg = "structure of query does not match function result type"
	if len(want) != len(got) {
		e := pgerr.New(pgerr.DatatypeMismatch, "%s", msg)
		e.Detail = "Number of returned columns (" + strconv.Itoa(len(got)) + ") does not match expected column count (" + strconv.Itoa(len(want)) + ")."
		return e
	}
	for i, w := range want {
		g := got[i]
		if g.Type == w.Type && (w.TypMod < 0 || g.TypMod == w.TypMod) {
			continue
		}
		gn, err := fr.h.TypeName(ctx, g.Type, -1)
		if err != nil {
			return err
		}
		wn, err := fr.h.TypeName(ctx, w.Type, w.TypMod)
		if err != nil {
			return err
		}
		e := pgerr.New(pgerr.DatatypeMismatch, "%s", msg)
		e.Detail = "Returned type " + gn + " does not match expected type " + wn + ` in column "` + w.Name + `" (position ` + strconv.Itoa(i+1) + ")."
		return e
	}
	return nil
}
