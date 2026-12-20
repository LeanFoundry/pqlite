package ddl

import (
	"context"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// createTrigger is CreateTriggerFiringOn (trigger.c:180) for plain BEFORE/AFTER INSERT/UPDATE/DELETE
// triggers on regular tables. CONSTRAINT triggers, INSTEAD OF, BEFORE TRUNCATE, REFERENCING
// transition tables and triggers on views or other non-table relations fail with 0A000.
func createTrigger(ctx context.Context, x *Ctx, n *nodes.CreateTrigStmt) error {
	if n.IsConstraint {
		return notYetPlural("CONSTRAINT triggers")
	}
	if n.TransitionRels != nil && len(n.TransitionRels.Items) > 0 {
		return notYetPlural("trigger REFERENCING transition tables")
	}
	if n.Timing == nodes.TRIGGER_TYPE_INSTEAD {
		return notYetPlural("INSTEAD OF triggers")
	}

	rel, err := openRelation(ctx, x, n.Relation)
	if err != nil {
		return err
	}
	if err := validateRelationKind(rel); err != nil {
		return err
	}
	if !x.AllowSystemTableMods && isSystemClass(rel) {
		return pgerr.New(pgerr.InsufficientPrivilege, `permission denied: "%s" is a system catalog`, rel.Name)
	}
	switch rel.Kind {
	case 'r':
	case 'v':
		return notYetPlural("triggers on views")
	case 'p':
		if n.Row {
			return notYetPlural("row triggers on partitioned tables")
		}
	case 'f':
		return notYetPlural("triggers on foreign tables")
	default:
		pe := pgerr.New(pgerr.WrongObjectType, `relation "%s" cannot have triggers`, rel.Name)
		pe.Detail = notSupportedDetail(rel.Kind)
		return pe
	}

	tgtype := n.Timing | n.Events
	if n.Row {
		tgtype |= catalog.TriggerTypeRow
	}
	if tgtype&catalog.TriggerTypeRow != 0 && tgtype&catalog.TriggerTypeTruncate != 0 {
		return pgerr.New(pgerr.FeatureNotSupported, "TRUNCATE FOR EACH ROW triggers are not supported")
	}
	if tgtype&catalog.TriggerTypeTruncate != 0 && n.Timing == nodes.TRIGGER_TYPE_BEFORE {
		return notYetPlural("BEFORE TRUNCATE triggers")
	}

	var tgattr []int16
	if n.Columns != nil && len(n.Columns.Items) > 0 {
		attrs, err := x.Tx.Attributes(ctx, rel.OID)
		if err != nil {
			return err
		}
		for _, it := range n.Columns.Items {
			colName := it.(*nodes.String).Str
			idx := slices.IndexFunc(attrs, func(a *catalog.Attribute) bool { return a.Name == colName && !a.IsDropped })
			if idx < 0 {
				return pgerr.New(pgerr.UndefinedColumn, `column "%s" of relation "%s" does not exist`, colName, rel.Name)
			}
			attnum := attrs[idx].Num
			if slices.Contains(tgattr, attnum) {
				return pgerr.New(pgerr.DuplicateColumn, `column "%s" specified more than once`, colName)
			}
			tgattr = append(tgattr, attnum)
		}
	}

	var qual string
	var when analyze.Expr
	if n.WhenClause != nil {
		if when, err = x.Analyzer().TransformTriggerWhen(ctx, x.SQL, n.WhenClause, rel, tgtype); err != nil {
			return err
		}
		if qual, err = analyze.MarshalNode(when); err != nil {
			return err
		}
	}

	fn, err := lookupTriggerFunc(ctx, x, n.Funcname)
	if err != nil {
		return err
	}

	existing, err := x.Tx.TriggerByName(ctx, rel.OID, n.Trigname)
	if err != nil {
		return err
	}
	if existing != nil {
		if !n.Replace {
			return pgerr.New(pgerr.DuplicateObject, `trigger "%s" for relation "%s" already exists`, n.Trigname, rel.Name)
		}
		if existing.IsInternal || existing.ParentID != 0 {
			return pgerr.New(pgerr.DuplicateObject, `trigger "%s" for relation "%s" is an internal or a child trigger`, n.Trigname, rel.Name)
		}
		if existing.Constraint != 0 {
			return pgerr.New(pgerr.DuplicateObject, `trigger "%s" for relation "%s" is a constraint trigger`, n.Trigname, rel.Name)
		}
	}

	var tgargs []byte
	var nargs int16
	if n.Args != nil {
		nargs = int16(len(n.Args.Items))
		for _, it := range n.Args.Items {
			tgargs = append(tgargs, it.(*nodes.String).Str...)
			tgargs = append(tgargs, 0)
		}
	}

	tr := &catalog.Trigger{
		RelID:   rel.OID,
		Name:    n.Trigname,
		Foid:    fn.OID,
		Type:    tgtype,
		Enabled: catalog.TriggerFiresOrigin,
		NArgs:   nargs,
		Attr:    tgattr,
		Args:    tgargs,
		Qual:    qual,
	}
	if existing != nil {
		tr.OID = existing.OID
		if err := x.Tx.UpdateTrigger(ctx, tr); err != nil {
			return err
		}
	} else {
		if tr.OID, err = x.Tx.NewOID(ctx); err != nil {
			return err
		}
		if err := x.Tx.InsertTrigger(ctx, tr); err != nil {
			return err
		}
	}

	if !rel.HasTriggers {
		if err := x.Tx.SetRelHasTriggers(ctx, rel.OID, true); err != nil {
			return err
		}
	}

	myself := catalog.ObjectAddress{ClassID: triggerRelationID, ObjectID: tr.OID}
	if existing != nil {
		if _, err := x.Tx.DeleteDependencies(ctx, myself); err != nil {
			return err
		}
	}
	if err := x.Tx.RecordDependencies(ctx, myself, catalog.DepNormal, catalog.ObjectAddress{ClassID: procedureRelationID, ObjectID: fn.OID}); err != nil {
		return err
	}
	if err := x.Tx.RecordDependencies(ctx, myself, catalog.DepAuto, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: rel.OID}); err != nil {
		return err
	}
	if when != nil {
		if err := recordOnTriggerWhen(ctx, x.Tx, myself, when, rel.OID); err != nil {
			return err
		}
	}
	if len(tgattr) > 0 {
		colRefs := make([]catalog.ObjectAddress, len(tgattr))
		for i, attnum := range tgattr {
			colRefs[i] = catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: rel.OID, SubID: int32(attnum)}
		}
		if err := x.Tx.RecordDependencies(ctx, myself, catalog.DepNormal, colRefs...); err != nil {
			return err
		}
	}
	return nil
}

// lookupTriggerFunc resolves a 0-argument trigger function by name and checks that it returns type trigger,
// matching LookupFuncName(stmt->funcname, 0, NULL, false) + return-type check in CreateTriggerFiringOn (trigger.c:681).
func lookupTriggerFunc(ctx context.Context, x *Ctx, funcname *nodes.List) (*catalog.Proc, error) {
	parts := dropNames(funcname)
	var schema, name string
	switch len(parts) {
	case 1:
		name = parts[0]
	case 2:
		schema, name = parts[0], parts[1]
	case 3:
		if parts[0] != x.Analyzer().Database {
			return nil, pgerr.New(pgerr.FeatureNotSupported, "cross-database references are not implemented: %s", nameListToString(parts))
		}
		schema, name = parts[1], parts[2]
	default:
		return nil, pgerr.New(pgerr.SyntaxError, "improper qualified name (too many dotted names): %s", nameListToString(parts))
	}
	cands, err := x.Tx.FuncCandidates(ctx, x.Path, schema, name)
	if err != nil {
		return nil, err
	}
	var funcs []*catalog.Proc
	for _, p := range cands {
		if p.Kind != 'p' {
			funcs = append(funcs, p)
		}
	}
	var fn *catalog.Proc
	for _, p := range catalog.DistinctProcs(funcs) {
		if p.NArgs == 0 {
			fn = p
			break
		}
	}
	if fn == nil {
		return nil, pgerr.New(pgerr.UndefinedFunction, "function %s() does not exist", nameListToString(parts))
	}
	if fn.RetType != pgoid.TRIGGEROID {
		return nil, pgerr.New(pgerr.InvalidObjectDefinition, "function %s must return type trigger", nameListToString(parts))
	}
	return fn, nil
}

// dropTrigger is get_object_address_relobject (objectaddress.c:1710) for OBJECT_TRIGGER, with the notices
// of owningrel_does_not_exist_skipping and does_not_exist_skipping (dropcmds.c:243, :365).
func dropTrigger(ctx context.Context, x *Ctx, obj nodes.Node, missingOK bool) (*catalog.ObjectAddress, error) {
	names := dropNames(obj)
	if len(names) < 2 {
		return nil, pgerr.New(pgerr.SyntaxError, "improper qualified name (too few dotted names): %s", nameListToString(names))
	}
	trigname := names[len(names)-1]
	relNames := names[:len(names)-1]
	rv, err := rangeVarFromNameList(relNames)
	if err != nil {
		return nil, err
	}
	rel, err := openRelation(ctx, x, rv)
	if err != nil {
		if pe, ok := err.(*pgerr.Error); ok && missingOK {
			switch pe.Code {
			case pgerr.UndefinedSchema:
				x.notice(pgerr.SuccessfulCompletion, `schema "%s" does not exist, skipping`, rv.Schemaname)
				return nil, nil
			case pgerr.UndefinedTable:
				x.notice(pgerr.SuccessfulCompletion, `relation "%s" does not exist, skipping`, nameListToString(relNames))
				return nil, nil
			}
		}
		return nil, err
	}
	if err := validateRelationKind(rel); err != nil {
		return nil, err
	}
	tr, err := x.Tx.TriggerByName(ctx, rel.OID, trigname)
	if err != nil {
		return nil, err
	}
	if tr == nil {
		if !missingOK {
			return nil, pgerr.New(pgerr.UndefinedObject, `trigger "%s" for table "%s" does not exist`, trigname, rel.Name)
		}
		x.notice(pgerr.SuccessfulCompletion, `trigger "%s" for relation "%s" does not exist, skipping`, trigname, nameListToString(relNames))
		return nil, nil
	}
	if !x.AllowSystemTableMods && isSystemClass(rel) {
		return nil, pgerr.New(pgerr.InsufficientPrivilege, `permission denied: "%s" is a system catalog`, rel.Name)
	}
	return &catalog.ObjectAddress{ClassID: triggerRelationID, ObjectID: tr.OID}, nil
}

// validateRelationKind is validate_relation_kind (table.c:134), which table_openrv makes: an index or a composite
// type is not a table.
func validateRelationKind(rel *catalog.Class) error {
	if rel.Kind != 'i' && rel.Kind != 'I' && rel.Kind != 'c' {
		return nil
	}
	pe := pgerr.New(pgerr.WrongObjectType, `cannot open relation "%s"`, rel.Name)
	pe.Detail = notSupportedDetail(rel.Kind)
	return pe
}

// removeTriggerByID is RemoveTriggerById (trigger.c:1671): deletes the pg_trigger row. The relhastriggers of the
// table stays true when its last trigger goes, as PostgreSQL leaves it for VACUUM to clear.
func removeTriggerByID(ctx context.Context, x *Ctx, oid uint32) error {
	tr, err := x.Tx.TriggerByOID(ctx, oid)
	if err != nil {
		return err
	}
	if tr == nil {
		return pgerr.New(pgerr.InternalError, "could not find tuple for trigger %d", oid)
	}
	return x.Tx.DeleteTrigger(ctx, oid)
}

// enableDisableTrigger is EnableDisableTrigger (trigger.c:1975): updates tgenabled for a named trigger,
// all user triggers (!tgisinternal), or all triggers on rel.
func enableDisableTrigger(ctx context.Context, x *Ctx, rel *catalog.Class, name string, mode byte, userOnly bool) error {
	if name != "" {
		tr, err := x.Tx.TriggerByName(ctx, rel.OID, name)
		if err != nil {
			return err
		}
		if tr == nil {
			return pgerr.New(pgerr.UndefinedObject, `trigger "%s" for table "%s" does not exist`, name, rel.Name)
		}
		return x.Tx.SetTriggerEnabled(ctx, tr.OID, mode)
	}
	trigs, err := x.Tx.TriggersOf(ctx, rel.OID)
	if err != nil {
		return err
	}
	for _, tr := range trigs {
		if userOnly && tr.IsInternal {
			continue
		}
		if err := x.Tx.SetTriggerEnabled(ctx, tr.OID, mode); err != nil {
			return err
		}
	}
	return nil
}
