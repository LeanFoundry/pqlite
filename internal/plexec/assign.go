package plexec

import (
	"context"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/plpgsql"
)

// step is one indirection of a target after its variable: a field of a composite value or a subscript of an array.
type step struct {
	field string
	sub   *plpgsql.Expr // the subscript; nil for a field
}

// targetPath is the variable that an assignment or INTO target names, and the fields and subscripts after it.
func targetPath(sc *scope, t plpgsql.Target) (*Var, []step, error) {
	var v *Var
	rest := t.Names[1:]
	if len(t.Names) > 1 {
		if v = sc.qualified(t.Names[0], t.Names[1]); v != nil {
			rest = rest[1:]
		}
	}
	if v == nil {
		v = sc.lookupVar(t.Names[0])
	}
	if v == nil {
		return nil, nil, pgerr.New(pgerr.SyntaxError, `"%s" is not a known variable`, t.Names[0])
	}
	var steps []step
	for _, n := range rest {
		steps = append(steps, step{field: n})
	}
	for _, frag := range t.Subscripts {
		if strings.HasPrefix(frag, ".") {
			steps = append(steps, step{field: frag[1:]})
			continue
		}
		inner := strings.TrimSpace(frag[1 : len(frag)-1])
		if strings.ContainsAny(inner, ":,") {
			return nil, nil, notYet("assignment to a slice or a multidimensional element of an array")
		}
		if n := len(steps); n > 0 && steps[n-1].sub != nil {
			return nil, nil, notYet("assignment to an element of a multidimensional array")
		}
		steps = append(steps, step{sub: &plpgsql.Expr{Raw: inner, SQL: "SELECT " + inner, Offset: t.Offset, Line: t.Line}})
	}
	if v.Const {
		return nil, nil, pgerr.New(pgerr.ErrorInAssignment, `variable "%s" is declared CONSTANT`, v.Name)
	}
	return v, steps, nil
}

// targetVar is the variable that an assignment or INTO target names.
func targetVar(sc *scope, t plpgsql.Target) (*Var, error) {
	v, _, err := targetPath(sc, t)
	return v, err
}

// dest is a target with its fields and subscripts resolved against the types.
type dest struct {
	v     *Var
	rec   *Record // for a field of a record variable: the record, and the position of the field in it
	col   int
	steps []destStep
}

// destStep is a step of a target: the position of a field in the composite type that holds it, or a subscript and the
// class of the elements of the array. typ and typmod are the type of what the step selects.
type destStep struct {
	sub    *plpgsql.Expr
	at     int64
	idx    int
	fields []pgtypes.CompositeField
	class  pgtypes.ElemClass
	typ    uint32
	typmod int32
}

// dest resolves the target t.
func (fr *frame) dest(ctx context.Context, sc *scope, t plpgsql.Target) (*dest, error) {
	v, steps, err := targetPath(sc, t)
	if err != nil {
		return nil, err
	}
	d := &dest{v: v}
	if v.Rec != 0 && len(steps) > 0 {
		if len(steps) > 1 || steps[0].sub != nil {
			return nil, notYet("assignment to a part of a field of a record")
		}
		if d.rec = fr.recs[v.Rec-1]; d.rec == nil {
			return nil, notAssigned(v)
		}
		for i, c := range d.rec.Cols {
			if c.Name == steps[0].field {
				d.col = i
				return d, nil
			}
		}
		return nil, pgerr.New(pgerr.UndefinedColumn, `record "%s" has no field "%s"`, v.Name, steps[0].field)
	}
	typ, fields := v.Type, v.Fields
	for i, st := range steps {
		ds := destStep{sub: st.sub, typmod: -1}
		if st.sub == nil {
			if i > 0 {
				if fields, err = fr.h.CompositeFields(ctx, typ); err != nil {
					return nil, err
				}
			}
			if fields == nil {
				if i == 0 {
					return nil, pgerr.New(pgerr.SyntaxError, `"%s.%s" is not a known variable`, v.Name, st.field)
				}
				name, err := fr.h.TypeName(ctx, typ, -1)
				if err != nil {
					return nil, err
				}
				return nil, pgerr.New(pgerr.DatatypeMismatch, `cannot assign to field "%s" of column "%s" because its type %s is not a composite type`, st.field, v.Name, name)
			}
			ds.idx = -1
			for k, f := range fields {
				if f.Name == st.field {
					ds.idx, ds.typ, ds.typmod = k, f.OID, f.TypMod
				}
			}
			if ds.idx < 0 {
				return nil, pgerr.New(pgerr.UndefinedColumn, `record "%s" has no field "%s"`, v.Name, st.field)
			}
			ds.fields = fields
		} else {
			elem, class, ok, err := fr.h.ArrayElem(ctx, typ)
			if err != nil {
				return nil, err
			}
			if !ok {
				name, err := fr.h.TypeName(ctx, typ, -1)
				if err != nil {
					return nil, err
				}
				return nil, pgerr.New(pgerr.DatatypeMismatch, "cannot subscript type %s because it does not support subscripting", name)
			}
			ds.typ, ds.class = elem, class
		}
		typ, fields = ds.typ, nil
		d.steps = append(d.steps, ds)
	}
	return d, nil
}

// execAssign is exec_stmt_assign.
func (fr *frame) execAssign(ctx context.Context, sc *scope, s *plpgsql.AssignStmt) error {
	query, shift := fr.assignQuery(s)
	d, err := fr.dest(ctx, sc, s.Target)
	if err != nil {
		return addLine(err, `PL/pgSQL assignment "`+query+`"`)
	}
	val, col, p, err := fr.evalQ(ctx, sc, &s.Expr, "assignment", query, shift)
	if err != nil {
		return err
	}
	err = fr.store(ctx, sc, d, val, col.Type, col.TypMod)
	if pe, ok := asPG(err); ok && isStringLiteral(s.Expr.Raw) && pe.Code != pgerr.StringDataRightTruncation && pe.Code != pgerr.NumericValueOutOfRange {
		return err // PostgreSQL gives a literal its type when it analyses the assignment: an input error is one of the statement
	}
	return fr.assignCast(err, query, p)
}

// isStringLiteral says that raw is one 'string' constant.
func isStringLiteral(raw string) bool {
	raw = strings.TrimSpace(raw)
	return len(raw) >= 2 && raw[0] == '\'' && raw[len(raw)-1] == '\'' && strings.Count(strings.ReplaceAll(raw, "''", ""), "'") == 2
}

// assignCast gives an error of the assignment cast the CONTEXT line of the assignment, as PostgreSQL has the cast in the
// expression of the assignment, if SPI raises it: while it plans the expression, which folds the constants, or runs one
// that is not simple. The NOT NULL error of the target is not one of them, nor is that of a simple expression that p says
// is one that PostgreSQL evaluates outside SPI, nor is the error of a domain in the cast of a simple expression: the planner does
// not fold the CoerceToDomain of a domain that has constraints, so its error comes from the executor.
func (fr *frame) assignCast(err error, query string, p *Prepared) error {
	if pe, ok := asPG(err); ok && pe.Code != pgerr.NullValueNotAllowed && !p.OutsideSPI && !(p.Simple && pe.DataType != "") {
		return addLine(err, `PL/pgSQL assignment "`+query+`"`)
	}
	return err
}

// store is exec_assign_value: the value of type typ becomes the value of the target.
func (fr *frame) store(ctx context.Context, sc *scope, d *dest, val Datum, typ uint32, typmod int32) error {
	if d.rec != nil {
		c := d.rec.Cols[d.col]
		val, err := fr.convert(ctx, val, typ, c.Type, c.TypMod)
		if err != nil {
			return err
		}
		d.rec.Vals[d.col], d.rec.Empty = val, false
		return nil
	}
	if len(d.steps) == 0 {
		return fr.setVar(ctx, d.v, val, typ, typmod)
	}
	for i := range d.steps {
		if e := d.steps[i].sub; e != nil {
			at, err := fr.subscript(ctx, sc, e)
			if err != nil {
				return err
			}
			d.steps[i].at = at
		}
	}
	nv, err := fr.put(ctx, fr.vals[d.v.Slot-1], d.steps, val, typ, d.v.Type, d.v.TypMod)
	if err != nil {
		return err
	}
	fr.vals[d.v.Slot-1] = nv
	return nil
}

// subscript is the value of a subscript of an assignment.
func (fr *frame) subscript(ctx context.Context, sc *scope, e *plpgsql.Expr) (int64, error) {
	v, col, err := fr.eval(ctx, sc, e)
	if err != nil {
		return 0, err
	}
	if v == nil {
		return 0, pgerr.New(pgerr.ArraySubscriptError, "array subscript in assignment must not be null")
	}
	if col.Type != pgoid.INT4OID {
		if v, err = fr.h.Cast(ctx, v, col.Type, pgoid.INT4OID, -1); err != nil {
			return 0, err
		}
	}
	n, _ := v.(int64)
	return n, nil
}

// put is cur, whose type is curTyp, with the part that steps name set to val, of type typ: a field of a composite value
// or an element of an array, which is made if cur is NULL.
func (fr *frame) put(ctx context.Context, cur Datum, steps []destStep, val Datum, typ uint32, curTyp uint32, curTypMod int32) (Datum, error) {
	if len(steps) == 0 {
		return fr.convert(ctx, val, typ, curTyp, curTypMod)
	}
	s := &steps[0]
	if s.sub == nil {
		vals := make([]Datum, len(s.fields))
		if cur != nil {
			b, _ := cur.([]byte)
			_, got, err := pgtypes.RecordValues(b)
			if err != nil {
				return nil, err
			}
			copy(vals, got)
		}
		var err error
		if vals[s.idx], err = fr.put(ctx, vals[s.idx], steps[1:], val, typ, s.typ, s.typmod); err != nil {
			return nil, err
		}
		return pgtypes.AppendRecord(pgtypes.CompositeHeader(s.fields), vals)
	}
	a, err := decodeArray(cur)
	if err != nil {
		return nil, err
	}
	var elem Datum
	if len(steps) > 1 && a != nil && s.at >= a.lo && s.at <= a.hi() {
		elem = a.Elems[s.at-a.lo]
	}
	if elem, err = fr.put(ctx, elem, steps[1:], val, typ, s.typ, curTypMod); err != nil {
		return nil, err
	}
	return setElem(a, s, elem)
}

// elemArray is an array that is being assigned to: a one-dimensional one, with its first subscript.
type elemArray struct {
	*pgtypes.Array
	lo int64
}

func (a *elemArray) hi() int64 { return a.lo + int64(len(a.Elems)) - 1 }

// decodeArray is the array cur, or nil for a NULL or empty one.
func decodeArray(cur Datum) (*elemArray, error) {
	if cur == nil {
		return nil, nil
	}
	b, _ := cur.([]byte)
	a, err := pgtypes.DecodeArray(b)
	if err != nil {
		return nil, err
	}
	switch len(a.Dims) {
	case 0:
		return nil, nil
	case 1:
		return &elemArray{Array: a, lo: int64(a.Lbounds[0])}, nil
	}
	return nil, notYet("assignment to an element of a multidimensional array")
}

// setElem is array_set_element for a one-dimensional array: the array a, or none, with the element at s.at set to
// elem. An array grows to take a subscript outside its bounds, and the elements between are NULL.
func setElem(a *elemArray, s *destStep, elem Datum) (Datum, error) {
	lo, hi, oid, class := s.at, s.at, s.typ, s.class
	if a != nil {
		lo, hi, oid, class = min(a.lo, s.at), max(a.hi(), s.at), a.ElemOID, a.Class
	}
	if hi-lo+1 > pgtypes.MaxArraySize {
		return nil, pgerr.New(pgerr.ProgramLimitExceeded, "array size exceeds the maximum allowed (%d)", pgtypes.MaxArraySize)
	}
	b := pgtypes.NewArrayBuilder(oid, class)
	for k := lo; k <= hi; k++ {
		var d Datum
		if k == s.at {
			d = elem
		} else if a != nil && k >= a.lo && k <= a.hi() {
			d = a.Elems[k-a.lo]
		}
		if v, ok := d.(int64); ok && class == pgtypes.ClassFloat {
			d = float64(v) // SQLite keeps a float with no fraction as an integer
		}
		if err := b.Append(d); err != nil {
			return nil, err
		}
	}
	return b.Finish([]int32{int32(hi - lo + 1)}, []int32{int32(lo)})
}

// convert is the assignment cast of val, of type from, to the type typ with the type modifier typmod. A record that goes
// to a composite type is moved field by field, by position.
func (fr *frame) convert(ctx context.Context, val Datum, from uint32, typ uint32, typmod int32) (Datum, error) {
	if val == nil || (from == typ && typmod == -1) {
		return val, nil
	}
	if from == pgoid.RECORDOID {
		fields, err := fr.h.CompositeFields(ctx, typ)
		if err != nil {
			return nil, err
		}
		if b, ok := val.([]byte); ok && fields != nil {
			src, vals, err := pgtypes.RecordValues(b)
			if err != nil {
				return nil, err
			}
			row := make([]Datum, len(src))
			cols := make([]Col, len(src))
			for i, f := range src {
				row[i], cols[i] = vals[i], Col{Type: f.OID, TypMod: -1}
			}
			return fr.moveRow(ctx, fields, cols, row)
		}
	}
	return fr.h.Cast(ctx, val, from, typ, typmod)
}

// moveRow is the value of a composite type with the given fields from the columns of a row, taken by position: a
// missing column is NULL and a surplus one is dropped. A row of none is NULL.
func (fr *frame) moveRow(ctx context.Context, fields []pgtypes.CompositeField, cols []Col, row []Datum) (Datum, error) {
	if row == nil {
		return nil, nil
	}
	vals := make([]Datum, len(fields))
	for i, f := range fields {
		if i < len(row) {
			var err error
			if vals[i], err = fr.convert(ctx, row[i], cols[i].Type, f.OID, f.TypMod); err != nil {
				return nil, err
			}
		}
	}
	return pgtypes.AppendRecord(pgtypes.CompositeHeader(fields), vals)
}

// setVar is exec_assign_value for a variable that is not a record: the value of type typ becomes the value of
// the variable, by the assignment cast to its type.
func (fr *frame) setVar(ctx context.Context, v *Var, val Datum, typ uint32, typmod int32) error {
	if v.Rec != 0 {
		if val != nil {
			return fr.setRecord(ctx, v, val, typ)
		}
		fr.recs[v.Rec-1], fr.shapeSet = nil, false // NULL leaves the record without a row, as at its declaration
		return nil
	}
	if val == nil {
		// A NULL that becomes a value of a domain is tested by it: the cast of exec_assign_value runs for a NULL too.
		if typ != v.Type {
			if err := fr.h.CheckNull(ctx, v.Type, v.TypMod); err != nil {
				return err
			}
		}
		if v.NotNull {
			return pgerr.New(pgerr.NullValueNotAllowed, `null value cannot be assigned to variable "%s" declared NOT NULL`, v.Name)
		}
	} else if typ != v.Type || v.TypMod != -1 {
		var err error
		if val, err = fr.convert(ctx, val, typ, v.Type, v.TypMod); err != nil {
			return err
		}
	}
	fr.vals[v.Slot-1] = val
	return nil
}

// setRecord gives the record variable v the row val, a record value or a value of a composite type typ, as
// exec_move_row_from_datum does: the record has the fields of the value.
func (fr *frame) setRecord(ctx context.Context, v *Var, val Datum, typ uint32) error {
	if typ != pgoid.RECORDOID {
		fields, err := fr.h.CompositeFields(ctx, typ)
		if err != nil {
			return err
		}
		if fields == nil {
			return pgerr.New(pgerr.DatatypeMismatch, "cannot assign non-composite value to a record variable")
		}
	}
	blob, ok := val.([]byte)
	if !ok {
		return pgerr.New(pgerr.DatatypeMismatch, "cannot assign non-composite value to a record variable")
	}
	fields, vals, err := pgtypes.RecordValues(blob)
	if err != nil {
		return err
	}
	r := &Record{Cols: make([]Col, len(fields)), Vals: vals}
	for i, f := range fields {
		r.Cols[i] = Col{Name: f.Name, Type: f.OID, TypMod: -1}
	}
	fr.recs[v.Rec-1], fr.shapeSet = r, false
	return nil
}

// assignRow is exec_move_row: the columns of a row go to the targets of INTO in order, the missing ones as NULL
// and the surplus ones dropped. A single record target takes the whole row, with its shape. row is nil for no
// row, which makes every target NULL.
func (fr *frame) assignRow(ctx context.Context, sc *scope, targets []plpgsql.Target, cols []Col, row []Datum) error {
	dests := make([]*dest, len(targets))
	for i, t := range targets {
		d, err := fr.dest(ctx, sc, t)
		if err != nil {
			return err
		}
		dests[i] = d
	}
	if d := dests[0]; len(dests) == 1 && d.rec == nil && len(d.steps) == 0 {
		switch {
		case d.v.Rec != 0:
			r := &Record{Cols: append([]Col(nil), cols...), Vals: make([]Datum, len(cols))}
			copy(r.Vals, row)
			fr.recs[d.v.Rec-1] = r
			fr.shapeSet = false
			return nil
		case d.v.Fields != nil:
			val, err := fr.moveRow(ctx, d.v.Fields, cols, row)
			fr.vals[d.v.Slot-1] = val
			return err
		}
	}
	for i, d := range dests {
		var val Datum
		typ, typmod := uint32(pgoid.UNKNOWNOID), int32(-1)
		if i < len(row) {
			val, typ, typmod = row[i], cols[i].Type, cols[i].TypMod
		}
		if err := fr.store(ctx, sc, d, val, typ, typmod); err != nil {
			return err
		}
	}
	return nil
}
