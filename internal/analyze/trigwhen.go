package analyze

import (
	"context"
	"fmt"
	"reflect"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// TransformTriggerWhen is the WHEN part of CreateTriggerFiringOn (trigger.c:571): the raw condition raw, found
// in src, analyzed over two copies of the relation rel, OLD as range table entry 1 and NEW as 2, and coerced to
// boolean. tgtype is the pg_trigger.tgtype of the trigger: a statement trigger may reference no column, an INSERT
// trigger no OLD and a DELETE trigger no NEW (42P17). A BEFORE trigger may not read NEW system columns (0A000) or generated columns (42P17), nor the whole row of NEW
// when the table has generated columns (42P17); no other trigger may read a system column or a whole row either, which
// PostgreSQL allows, because TriggerWhenQuery cannot run it.
func (a *Analyzer) TransformTriggerWhen(ctx context.Context, src string, raw nodes.Node, rel *catalog.Class, tgtype int16) (Expr, error) {
	sc, err := a.relationScope(ctx, rel)
	if err != nil {
		return nil, err
	}
	newItem := *sc.Items[0]
	newItem.RTIndex = 2
	sc.Items[0].Name, newItem.Name = "old", "new"
	sc.Items[0].Aliased, newItem.Aliased = true, true
	sc.Items = append(sc.Items, &newItem)
	p := a.state(ctx, src, sc, ExprKindTriggerWhen)
	e, err := p.transformExpr(raw)
	if err != nil {
		return nil, err
	}
	if e, err = p.coerceToBoolean(e, "WHEN"); err != nil {
		return nil, err
	}
	if err := p.assignExprCollations(e); err != nil {
		return nil, err
	}
	// The generated columns of NEW, which a BEFORE trigger cannot see yet.
	generated := map[int16]string{}
	if tgtype&catalog.TriggerTypeBefore != 0 {
		attrs, err := a.Cat.Attributes(ctx, rel.OID)
		if err != nil {
			return nil, err
		}
		for _, at := range attrs {
			if at.Generated != 0 {
				generated[at.Num] = at.Name
			}
		}
	}
	// A sub-select is refused, so the Vars of the condition are all of level 0. A whole row and a system column are
	// refused when no Var after them is wrong in the way that PostgreSQL finds, which it checks in order.
	var bad, refused error
	Walk(e, func(n Expr) bool {
		v, ok := n.(*Var)
		if !ok || bad != nil {
			return bad == nil
		}
		switch {
		case tgtype&catalog.TriggerTypeRow == 0:
			bad = p.errAt(pgerr.InvalidObjectDefinition, v.Loc, "statement trigger's WHEN condition cannot reference column values")
		case v.RT == 1 && tgtype&catalog.TriggerTypeInsert != 0:
			bad = p.errAt(pgerr.InvalidObjectDefinition, v.Loc, "INSERT trigger's WHEN condition cannot reference OLD values")
		case v.RT == 2 && tgtype&catalog.TriggerTypeDelete != 0:
			bad = p.errAt(pgerr.InvalidObjectDefinition, v.Loc, "DELETE trigger's WHEN condition cannot reference NEW values")
		case v.RT == 2 && v.Att < 0 && tgtype&catalog.TriggerTypeBefore != 0:
			bad = p.errAt(pgerr.FeatureNotSupported, v.Loc, "BEFORE trigger's WHEN condition cannot reference NEW system columns")
		case v.RT == 2 && v.Att == 0 && len(generated) > 0:
			pe := p.errAt(pgerr.InvalidObjectDefinition, v.Loc, "BEFORE trigger's WHEN condition cannot reference NEW generated columns")
			pe.Detail = "A whole-row reference is used and the table contains generated columns."
			bad = pe
		case v.RT == 2 && generated[v.Att] != "":
			pe := p.errAt(pgerr.InvalidObjectDefinition, v.Loc, "BEFORE trigger's WHEN condition cannot reference NEW generated columns")
			pe.Detail = fmt.Sprintf("Column \"%s\" is a generated column.", generated[v.Att])
			bad = pe
		case v.Att == 0 && refused == nil:
			refused = p.unsupported(v.Loc, "whole-row reference")
		case v.Att < 0 && refused == nil:
			// PostgreSQL takes it, but the condition runs for a row held as parameters (TriggerWhenQuery), which has no system column.
			refused = p.unsupported(v.Loc, "a system column in the WHEN condition of a trigger")
		}
		return false
	})
	if bad == nil {
		bad = refused
	}
	if bad != nil {
		return nil, bad
	}
	return e, nil
}

// TriggerWhenQuery is the query SELECT <WHEN condition> for the stored condition qual of a trigger (tgqual): each column
// of OLD and NEW is the parameter $(rt-1)*width+attnum, where width is the highest attnum of the table, rt 1 for OLD
// and 2 for NEW, so that the condition runs for a row that the caller holds as the values of these parameters. A system
// column has no parameter and is 0A000.
func TriggerWhenQuery(qual string, width int) (*Query, error) {
	n, err := UnmarshalNode(qual)
	if err != nil {
		return nil, err
	}
	e, ok := n.(Expr)
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, "tgqual is a %T", n)
	}
	var bad error
	param := func(v *Var) Expr {
		if v.Att <= 0 {
			bad = pgerr.New(pgerr.FeatureNotSupported, "a system column in the WHEN condition of a trigger is not supported yet")
			return v
		}
		return &Param{ID: (v.RT-1)*width + int(v.Att), Type: v.Type, TypMod: v.TypMod, Coll: v.Coll, Loc: v.Loc}
	}
	if v, ok := e.(*Var); ok {
		e = param(v)
	} else {
		replaceVars(reflect.ValueOf(&e).Elem(), param)
	}
	if bad != nil {
		return nil, bad
	}
	return &Query{CommandType: CmdSelect, JoinTree: &FromExpr{}, TargetList: []*TargetEntry{{Expr: e, ResNo: 1}}}, nil
}

// replaceVars puts repl(v) in the place of every *Var in the tree under x, which it follows through interfaces,
// pointers, structs and slices.
func replaceVars(x reflect.Value, repl func(*Var) Expr) {
	switch x.Kind() {
	case reflect.Interface:
		if x.IsNil() {
			return
		}
		if v, ok := x.Interface().(*Var); ok && x.CanSet() {
			x.Set(reflect.ValueOf(repl(v)))
			return
		}
		replaceVars(x.Elem(), repl)
	case reflect.Pointer:
		if !x.IsNil() {
			replaceVars(x.Elem(), repl)
		}
	case reflect.Struct:
		for i := 0; i < x.NumField(); i++ {
			if x.Type().Field(i).IsExported() {
				replaceVars(x.Field(i), repl)
			}
		}
	case reflect.Slice:
		for i := 0; i < x.Len(); i++ {
			replaceVars(x.Index(i), repl)
		}
	}
}
