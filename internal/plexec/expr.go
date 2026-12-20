package plexec

import (
	"context"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/plpgsql"
)

// selectLen is the length of the "SELECT " that the parser puts before an expression.
const selectLen = len("SELECT ")

// layout settles the parameters of the statements that are prepared from now on: the variables, then the fields
// of each record variable that has been assigned, with the shape that the record has now, then each record as a whole. Both the layout and the shape key are known only when a record changes, which is when it is
// made again.
func (fr *frame) layout() {
	if fr.shapeSet {
		return
	}
	ptypes := make([]uint32, 0, len(fr.f.vars))
	var key strings.Builder
	for _, v := range fr.f.vars {
		t := fr.typeOf(v)
		if v.Dyn {
			key.WriteString("d" + strconv.Itoa(v.Slot) + ":" + strconv.FormatUint(uint64(t), 10) + ";")
		}
		ptypes = append(ptypes, t)
	}
	fr.recBase = fr.recBase[:0]
	for k, r := range fr.recs {
		fr.recBase = append(fr.recBase, len(ptypes)-len(fr.f.vars))
		if r == nil {
			continue
		}
		key.WriteString(strconv.Itoa(k))
		for _, c := range r.Cols {
			key.WriteString(":" + c.Name + ":" + strconv.FormatUint(uint64(c.Type), 10))
			ptypes = append(ptypes, c.Type)
		}
		key.WriteByte(';')
	}
	fr.recWhole = fr.recWhole[:0]
	for range fr.recs {
		fr.recWhole = append(fr.recWhole, len(ptypes)-len(fr.f.vars))
		ptypes = append(ptypes, pgoid.RECORDOID)
	}
	fr.ptypes, fr.shape, fr.shapeSet = ptypes, key.String(), true
}

// typeOf is the type of a variable: its declared one, or the one of the value that it holds now if it takes that.
func (fr *frame) typeOf(v *Var) uint32 {
	if dt, ok := fr.dyn[v.Slot]; ok && v.Dyn {
		return dt
	}
	return v.Type
}

// params are the values of the parameters of the layout.
func (fr *frame) params() []Datum {
	fr.layout()
	out := make([]Datum, len(fr.ptypes))
	i := copy(out, fr.vals)
	for _, r := range fr.recs {
		if r != nil {
			i += copy(out[i:], r.Vals)
		}
	}
	for _, r := range fr.recs {
		if r != nil && !r.Empty {
			out[i] = r.blob()
		}
		i++ // a record that has no row is NULL as a whole
	}
	return out
}

// prepare asks the host for the statement sql, which stands at byte off of the body.
func (fr *frame) prepare(ctx context.Context, sc *scope, sql string, off int) (*Prepared, error) {
	fr.layout()
	key := ""
	if fr.f.def.OID != 0 {
		var relid uint32
		if fr.td != nil {
			relid = fr.td.RelID
		}
		key = "pl:" + strconv.FormatUint(uint64(fr.f.def.OID), 10) + ":" + strconv.FormatUint(uint64(relid), 10) + ":" +
			strconv.Itoa(off) + ":" + fr.shape + "\x00" + sql
	}
	return fr.h.Prepare(ctx, PrepareReq{Key: key, SQL: sql, ParamTypes: fr.ptypes, Resolve: fr.resolver(sc), Conflict: fr.f.conflict})
}

// resolver is the ColumnRefHook of the statements of a scope: the variables, the fields of records and the
// variables that a label or the function name qualifies.
func (fr *frame) resolver(sc *scope) Resolver {
	return func(names []string, loc int) (*Ref, error) {
		var v *Var
		switch len(names) {
		case 1:
			v = sc.lookupVar(names[0])
		case 2:
			if v = sc.qualified(names[0], names[1]); v == nil {
				if rec := sc.lookupVar(names[0]); rec != nil && names[1] == "*" && rec.Fields != nil {
					return &Ref{Slot: rec.Slot, Type: rec.Type, TypMod: rec.TypMod}, nil // r.* of a composite variable
				} else if rec != nil && rec.Rec != 0 {
					return fr.fieldRef(rec, names[1])
				} else if rec != nil && rec.Fields != nil {
					return compFieldRef(rec, names[1])
				}
			}
		case 3: // label.record.field
			if rec := sc.qualified(names[0], names[1]); rec != nil && rec.Rec != 0 {
				return fr.fieldRef(rec, names[2])
			} else if rec != nil && rec.Fields != nil {
				return compFieldRef(rec, names[2])
			}
			return nil, nil
		default:
			return nil, nil
		}
		if v == nil {
			return nil, nil
		}
		if v.Rec != 0 {
			return fr.wholeRef(v)
		}
		return &Ref{Slot: v.Slot, Type: fr.typeOf(v), TypMod: v.TypMod}, nil
	}
}

// wholeRef is the parameter that stands for the record variable v as a whole: its row as a record value, NULL while it
// has none.
func (fr *frame) wholeRef(v *Var) (*Ref, error) {
	return &Ref{Slot: len(fr.f.vars) + fr.recWhole[v.Rec-1] + 1, Type: pgoid.RECORDOID, TypMod: -1}, nil
}

// notAssigned is the error of a record variable that has no row yet.
func notAssigned(v *Var) error {
	e := pgerr.New(pgerr.ObjectNotInPrerequisiteState, `record "%s" is not assigned yet`, v.Name)
	e.Detail = "The tuple structure of a not-yet-assigned record is indeterminate."
	return e
}

// fieldRef is the parameter that stands for field of the record variable v.
func (fr *frame) fieldRef(v *Var, field string) (*Ref, error) {
	r := fr.recs[v.Rec-1]
	if r == nil {
		return nil, notAssigned(v)
	}
	for i, c := range r.Cols {
		if c.Name == field {
			return &Ref{Slot: len(fr.f.vars) + fr.recBase[v.Rec-1] + i + 1, Type: c.Type, TypMod: c.TypMod}, nil
		}
	}
	e := pgerr.New(pgerr.UndefinedColumn, `record "%s" has no field "%s"`, v.Name, field)
	return nil, e
}

// compFieldRef is the reference to field of the variable v of a composite type.
func compFieldRef(v *Var, field string) (*Ref, error) {
	for i, f := range v.Fields {
		if f.Name == field {
			return &Ref{Slot: v.Slot, Type: v.Type, TypMod: v.TypMod, Field: &v.Fields[i]}, nil
		}
	}
	return nil, pgerr.New(pgerr.UndefinedColumn, `record "%s" has no field "%s"`, v.Name, field)
}

// atQuery is what PostgreSQL does with the position of an error in the text that it analyses (plpgsql_sql_error_callback):
// the text becomes the QUERY of the error and the position moves into it. shift is how many characters of the
// analysed text come before query.
func atQuery(err error, query string, shift int) error {
	pe, ok := asPG(err)
	if !ok || pe.Position <= 0 || pe.InternalQuery != "" {
		return err
	}
	pe.InternalQuery = query
	pe.InternalPosition = max(pe.Position-shift, 1)
	pe.Position = 0
	return pe
}

// sqlContext adds the CONTEXT line of a statement that failed when it ran.
func (fr *frame) sqlContext(err error, sql string) error {
	return addLine(err, `SQL statement "`+sql+`"`)
}

// addLine puts line after the CONTEXT lines that err has, those of the functions that it came from.
func addLine(err error, line string) error {
	pe, ok := asPG(err)
	if !ok {
		return err
	}
	if pe.Where != "" {
		pe.Where += "\n" + line
	} else {
		pe.Where = line
	}
	return pe
}

// prepareSQL prepares the SQL statement sql that stands at byte off of the body. The text it returns is the statement
// without its trailing space.
func (fr *frame) prepareSQL(ctx context.Context, sc *scope, sql string, off int) (*Prepared, string, error) {
	sql = strings.TrimRight(sql, " \t\r\n")
	p, err := fr.prepare(ctx, sc, sql, off)
	if err != nil {
		err = atQuery(err, sql, 0)
		if pe, ok := asPG(err); ok && pe.InternalQuery == "" {
			err = fr.sqlContext(err, sql) // an error without a position, as constant folding raises it, comes with the statement as context
		}
		return nil, sql, err
	}
	return p, sql, nil
}

// runPrepared prepares and runs the SQL statement sql that stands at byte off of the body, and keeps as many rows of
// it as limit says once the statement is prepared.
func (fr *frame) runPrepared(ctx context.Context, sc *scope, sql string, off int, limit func(*Prepared) int) (*Prepared, Result, error) {
	p, sql, err := fr.prepareSQL(ctx, sc, sql, off)
	if err != nil {
		return nil, Result{}, err
	}
	res, err := fr.h.Run(ctx, p, fr.params(), limit(p))
	if err != nil {
		return nil, Result{}, fr.sqlContext(err, sql)
	}
	return p, res, nil
}

// eval is the value of an expression and the column that it came as.
func (fr *frame) eval(ctx context.Context, sc *scope, e *plpgsql.Expr) (Datum, Col, error) {
	v, col, _, err := fr.evalQ(ctx, sc, e, "expression", e.Raw, selectLen)
	return v, col, err
}

// evalQ is eval for an expression that comes as part of the text query: shift is the number of characters of the
// analysed text, "SELECT " and the expression, that come before the expression in query. It gives the statement that it ran
// as well, for the caller that has to tell what PostgreSQL runs through SPI.
func (fr *frame) evalQ(ctx context.Context, sc *scope, e *plpgsql.Expr, kind, query string, shift int) (Datum, Col, *Prepared, error) {
	line := "PL/pgSQL " + kind + ` "` + query + `"`
	p, err := fr.prepare(ctx, sc, e.SQL, e.Offset)
	if err != nil {
		err = atQuery(err, query, shift)
		if pe, ok := asPG(err); ok && pe.InternalQuery == "" {
			err = addLine(err, line) // an error without a position, as constant folding raises it, comes with the expression as context
		}
		return nil, Col{}, nil, err
	}
	res, err := fr.h.Run(ctx, p, fr.params(), 2)
	if err != nil {
		if p.OutsideSPI {
			return nil, Col{}, nil, err // exec_eval_simple_expr runs it outside SPI, which gives the error no line
		}
		return nil, Col{}, nil, addLine(err, line)
	}
	if len(p.Cols) != 1 {
		if kind == "assignment" {
			return nil, Col{}, nil, addLine(pgerr.New(pgerr.SyntaxError, "assignment source returned %d columns", len(p.Cols)), line)
		}
		return nil, Col{}, nil, inQuery(pgerr.New(pgerr.SyntaxError, "query returned %d columns", len(p.Cols)), query)
	}
	if res.N > 1 || len(res.Rows) > 1 {
		return nil, Col{}, nil, inQuery(pgerr.New(pgerr.CardinalityViolation, "query returned more than one row"), query)
	}
	if len(res.Rows) == 0 {
		return nil, Col{Type: pgoid.UNKNOWNOID, TypMod: -1}, p, nil
	}
	return res.Rows[0][0], p.Cols[0], p, nil
}

// inQuery gives an error the CONTEXT line that PostgreSQL writes for a query that returns the wrong shape.
func inQuery(e error, query string) error {
	return addLine(e, "query: "+query)
}

// evalBool is exec_eval_boolean: NULL is false.
func (fr *frame) evalBool(ctx context.Context, sc *scope, e *plpgsql.Expr) (bool, error) {
	v, col, err := fr.eval(ctx, sc, e)
	if err != nil || v == nil {
		return false, err
	}
	if col.Type != pgoid.BOOLOID {
		if v, err = fr.h.Cast(ctx, v, col.Type, pgoid.BOOLOID, -1); err != nil {
			return false, err
		}
	}
	b, _ := v.(int64)
	return b != 0, nil
}

// assignQuery is the text of an assignment as PostgreSQL parses it, and the number of characters of it that come
// before the expression.
func (fr *frame) assignQuery(s *plpgsql.AssignStmt) (string, int) {
	src := fr.f.def.Src
	end := s.Expr.Offset + len(s.Expr.Raw)
	if s.Target.Offset < 0 || s.Expr.Offset < s.Target.Offset || end > len(src) {
		return s.Expr.Raw, selectLen
	}
	return src[s.Target.Offset:end], selectLen - utf8.RuneCountInString(src[s.Target.Offset:s.Expr.Offset])
}
