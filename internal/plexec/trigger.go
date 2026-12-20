package plexec

import (
	"context"
	"fmt"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/plpgsql"
)

// bindTrigger gives the implicit variables of a trigger function the values of the call (plpgsql_exec_trigger,
// pl_exec.c:926).
func (fr *frame) bindTrigger() {
	td, top := fr.td, fr.f.top
	set := func(name string, v Datum) { fr.vals[top.names[name].Slot-1] = v }
	set("tg_name", td.Name)
	set("tg_when", td.When)
	set("tg_level", td.Level)
	set("tg_op", td.Op)
	set("tg_relid", int64(td.RelID))
	set("tg_relname", td.RelName)
	set("tg_table_name", td.RelName)
	set("tg_table_schema", td.Schema)
	set("tg_nargs", int64(len(td.Args)))
	set("tg_argv", argv(td.Args))
	fr.recs[top.names["new"].Rec-1] = td.New
	fr.recs[top.names["old"].Rec-1] = td.Old
	fr.shapeSet = false
}

// argv is the stored form of the text array of the arguments of a trigger, NULL for a trigger without any.
func argv(args []string) Datum {
	if len(args) == 0 {
		return nil
	}
	a := &pgtypes.Array{ElemOID: pgoid.TEXTOID, Class: pgtypes.ClassText}
	a.Dims, a.Lbounds = []int32{int32(len(args))}, []int32{0}
	for _, s := range args {
		a.Elems = append(a.Elems, s)
	}
	b, _ := pgtypes.EncodeArray(a) // the elements are strings
	return b
}

// recordField is the record variable whose field the assignment target t names (NEW.f), nil if it is not one.
func recordField(sc *scope, t plpgsql.Target) *Var {
	if len(t.Names) != 2 || t.HasSubscript || sc.qualified(t.Names[0], t.Names[1]) != nil {
		return nil
	}
	if v := sc.lookupVar(t.Names[0]); v != nil && v.Rec != 0 {
		return v
	}
	return nil
}

// assignField is exec_assign_value for a field of a record variable (NEW.f := ...), which makes done true: the value
// is converted to the type of the field by the assignment cast and replaces it in the record, as the trigger function
// that returns NEW hands the changed row back. The statement that is not that is left to execAssign.
func (fr *frame) assignField(ctx context.Context, sc *scope, s *plpgsql.AssignStmt) (done bool, err error) {
	t := s.Target
	v := recordField(sc, t)
	if v == nil {
		return false, nil
	}
	query, shift := fr.assignQuery(s)
	val, col, p, err := fr.evalQ(ctx, sc, &s.Expr, "assignment", query, shift)
	if err != nil {
		return true, err
	}
	rec, err := fr.assigned(v)
	if err != nil {
		return true, err
	}
	for i, c := range rec.Cols {
		if c.Name != t.Names[1] {
			continue
		}
		if val != nil && (col.Type != c.Type || c.TypMod != -1) {
			if val, err = fr.h.Cast(ctx, val, col.Type, c.Type, c.TypMod); err != nil {
				return true, fr.assignCast(err, query, p)
			}
		}
		rec.Vals[i], rec.Empty = val, false
		return true, nil
	}
	return true, pgerr.New(pgerr.UndefinedColumn, `record "%s" has no field "%s"`, v.Name, t.Names[1])
}

// assigned is the row of the record variable v, 55000 if it has none (OLD in an INSERT trigger).
func (fr *frame) assigned(v *Var) (*Record, error) {
	r := fr.recs[v.Rec-1]
	if r == nil {
		e := pgerr.New(pgerr.ObjectNotInPrerequisiteState, `record "%s" is not assigned yet`, v.Name)
		e.Detail = "The tuple structure of a not-yet-assigned record is indeterminate."
		return nil, e
	}
	return r, nil
}

// checkTriggerRow is the check of plpgsql_exec_trigger (convert_tuples_by_position, attmap.c) on a row that the
// function returns after it gave NEW or OLD the shape of a query: it has the columns of the table, of the same types.
func (fr *frame) checkTriggerRow(ctx context.Context, r *Record) error {
	want := fr.td.New.Cols
	fail := func(detail string, args ...any) error {
		e := pgerr.New(pgerr.DatatypeMismatch, "returned row structure does not match the structure of the triggering table")
		e.Detail = fmt.Sprintf(detail, args...)
		return e
	}
	for i, w := range want {
		if i >= len(r.Cols) {
			break
		}
		if c := r.Cols[i]; c.Type != w.Type || (c.TypMod != w.TypMod && w.TypMod >= 0 && !r.Anon) {
			got, err := fr.h.TypeName(ctx, c.Type, c.TypMod)
			if err != nil {
				return err
			}
			exp, err := fr.h.TypeName(ctx, w.Type, w.TypMod)
			if err != nil {
				return err
			}
			return fail(`Returned type %s does not match expected type %s in column "%s" (position %d).`, got, exp, w.Name, i+1)
		}
	}
	if len(r.Cols) != len(want) {
		return fail("Number of returned columns (%d) does not match expected column count (%d).", len(r.Cols), len(want))
	}
	return nil
}
