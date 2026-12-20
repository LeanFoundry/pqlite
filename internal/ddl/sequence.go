package ddl

import (
	"context"
	"database/sql/driver"
	"io"
	"math"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// SeqData is the data row of a sequence, FormData_pg_sequence_data (pg_sequence.h): the columns c1, c2
// and c3 of its SQLite table.
type SeqData struct {
	Last, LogCnt int64
	Called       bool
}

// SequenceOpen is the check of sequence_open (access/sequence/sequence.c:37) on the relation cl: it must be a sequence. ALTER SEQUENCE
// and the sequence functions of the session make it.
func SequenceOpen(cl *catalog.Class) error {
	if cl.Kind == 'S' {
		return nil
	}
	pe := pgerr.New(pgerr.WrongObjectType, `cannot open relation "%s"`, cl.Name)
	pe.Detail = notSupportedDetail(cl.Kind)
	return pe
}

// ReadSequence is read_seq_tuple (sequence.c:1202): the one row of the table of the sequence cl.
func ReadSequence(ctx context.Context, conn *sqlitex.Conn, cl *catalog.Class) (SeqData, error) {
	r, err := conn.Query(ctx, `SELECT c1, c2, c3 FROM `+catalog.PhysTable(cl))
	if err != nil {
		return SeqData{}, err
	}
	defer r.Close()
	dest := make([]driver.Value, 3)
	if err := r.Next(dest); err != nil {
		if err == io.EOF {
			err = pgerr.New(pgerr.InternalError, `bad data in sequence "%s"`, cl.Name)
		}
		return SeqData{}, err
	}
	last, _ := dest[0].(int64)
	logCnt, _ := dest[1].(int64)
	called, _ := dest[2].(int64)
	return SeqData{Last: last, LogCnt: logCnt, Called: called != 0}, nil
}

// WriteSequence writes the row of the sequence cl, which is what nextval_internal and do_setval set in
// place. With insert the table is empty: the fill_seq_with_data (sequence.c:338) of a sequence that
// has a new relfilenumber.
func WriteSequence(ctx context.Context, conn *sqlitex.Conn, cl *catalog.Class, d SeqData, insert bool) error {
	called := int64(0)
	if d.Called {
		called = 1
	}
	sql := `UPDATE ` + catalog.PhysTable(cl) + ` SET c1 = ?, c2 = ?, c3 = ?`
	if insert {
		sql = `INSERT INTO ` + catalog.PhysTable(cl) + ` (c1, c2, c3) VALUES (?, ?, ?)`
	}
	_, err := conn.Exec(ctx, sql, d.Last, d.LogCnt, called)
	return err
}

// defGetInt64 is defGetInt64 (define.c:466): the value of an option as an integer.
func defGetInt64(def *nodes.DefElem) (int64, error) {
	switch v := def.Arg.(type) {
	case nil:
		return 0, pgerr.New(pgerr.SyntaxError, "%s requires a parameter", def.Defname)
	case *nodes.Integer:
		return v.Ival, nil
	case *nodes.Float:
		// int8in (int8.c:49), which says what is wrong with a number that is no int8.
		t, _ := pgtypes.Lookup(pgoid.INT8OID)
		d, err := t.In(v.Fval, -1, pgtypes.DefaultEnv())
		if err != nil {
			return 0, err
		}
		return d.(int64), nil
	}
	return 0, pgerr.New(pgerr.SyntaxError, "%s requires a numeric value", def.Defname)
}

// defGetQualifiedName is defGetQualifiedName (define.c:272): the names of an option.
func defGetQualifiedName(def *nodes.DefElem) ([]string, error) {
	if l, ok := def.Arg.(*nodes.List); ok {
		return dropNames(l), nil
	}
	if def.Arg == nil {
		return nil, pgerr.New(pgerr.SyntaxError, "%s requires a parameter", def.Defname)
	}
	return nil, pgerr.New(pgerr.SyntaxError, "argument of %s must be a qualified name", def.Defname)
}

// conflictingDefElem is errorConflictingDefElem (define.c:370).
func (x *Ctx) conflictingDefElem(def *nodes.DefElem) error {
	pe := pgerr.New(pgerr.SyntaxError, "conflicting or redundant options")
	pe.Position = x.position(def.Loc.Start)
	return pe
}

// initParams is init_params (sequence.c:1269): it processes the options of CREATE or ALTER SEQUENCE into
// the pg_sequence row sf and the data row d, which hold the current values for ALTER and are filled with
// the defaults for CREATE, isInit. It returns whether the options need the sequence to get a new
// relfilenumber, and its OWNED BY option. The errors of forIdentity name the identity column.
func initParams(ctx context.Context, x *Ctx, options *nodes.List, forIdentity, isInit bool, sf *catalog.Sequence, d *SeqData) (needRewrite bool, ownedBy []string, err error) {
	var asType, startValue, restartValue, incrementBy, maxValue, minValue, cacheValue, isCycled *nodes.DefElem
	resetMax, resetMin := false, false
	if options != nil {
		for _, o := range options.Items {
			def := o.(*nodes.DefElem)
			var slot **nodes.DefElem
			switch def.Defname {
			case "as":
				slot = &asType
			case "increment":
				slot = &incrementBy
			case "start":
				slot = &startValue
			case "restart":
				slot = &restartValue
			case "maxvalue":
				slot = &maxValue
			case "minvalue":
				slot = &minValue
			case "cache":
				slot = &cacheValue
			case "cycle":
				slot = &isCycled
			case "owned_by":
				if ownedBy != nil {
					return false, nil, x.conflictingDefElem(def)
				}
				if ownedBy, err = defGetQualifiedName(def); err != nil {
					return false, nil, err
				}
				continue
			case "sequence_name":
				// The parser allows it for identity columns only, and generateSerialExtraStmts takes it out.
				pe := pgerr.New(pgerr.SyntaxError, "invalid sequence option SEQUENCE NAME")
				pe.Position = x.position(def.Loc.Start)
				return false, nil, pe
			default:
				return false, nil, pgerr.New(pgerr.InternalError, `option "%s" not recognized`, def.Defname)
			}
			if *slot != nil {
				return false, nil, x.conflictingDefElem(def)
			}
			*slot = def
			needRewrite = true
		}
	}

	// log_cnt is reset when isInit or when a parameter that affects future nextval allocations changes.
	if isInit {
		d.LogCnt = 0
	}

	if asType != nil {
		tn, ok := asType.Arg.(*nodes.TypeName)
		if !ok {
			return false, nil, pgerr.New(pgerr.SyntaxError, "argument of %s must be a type name", asType.Defname)
		}
		newType, _, err := x.Analyzer().TypenameType(ctx, x.SQL, tn)
		if err != nil {
			return false, nil, err
		}
		if newType != pgoid.INT2OID && newType != pgoid.INT4OID && newType != pgoid.INT8OID {
			if forIdentity {
				return false, nil, pgerr.New(pgerr.InvalidParameterValue, "identity column type must be smallint, integer, or bigint")
			}
			return false, nil, pgerr.New(pgerr.InvalidParameterValue, "sequence type must be smallint, integer, or bigint")
		}
		if !isInit {
			// A limit that was the limit of the old type moves to that of the new one; one that the
			// user chose stays.
			resetMax = sf.TypID == pgoid.INT2OID && sf.Max == math.MaxInt16 || sf.TypID == pgoid.INT4OID && sf.Max == math.MaxInt32 ||
				sf.TypID == pgoid.INT8OID && sf.Max == math.MaxInt64
			resetMin = sf.TypID == pgoid.INT2OID && sf.Min == math.MinInt16 || sf.TypID == pgoid.INT4OID && sf.Min == math.MinInt32 ||
				sf.TypID == pgoid.INT8OID && sf.Min == math.MinInt64
		}
		sf.TypID = newType
	} else if isInit {
		sf.TypID = pgoid.INT8OID
	}

	if incrementBy != nil {
		if sf.Increment, err = defGetInt64(incrementBy); err != nil {
			return false, nil, err
		}
		if sf.Increment == 0 {
			return false, nil, pgerr.New(pgerr.InvalidParameterValue, "INCREMENT must not be zero")
		}
		d.LogCnt = 0
	} else if isInit {
		sf.Increment = 1
	}

	if isCycled != nil {
		sf.Cycle = isCycled.Arg.(*nodes.Boolean).Boolval
		d.LogCnt = 0
	} else if isInit {
		sf.Cycle = false
	}

	// MAXVALUE: a nil argument is NO MAXVALUE.
	if maxValue != nil && maxValue.Arg != nil {
		if sf.Max, err = defGetInt64(maxValue); err != nil {
			return false, nil, err
		}
		d.LogCnt = 0
	} else if isInit || maxValue != nil || resetMax {
		switch {
		case sf.Increment > 0 || resetMax:
			sf.Max = typeMax(sf.TypID)
		default:
			sf.Max = -1
		}
		d.LogCnt = 0
	}
	if err := checkSeqRange(ctx, x, sf.TypID, sf.Max, "MAXVALUE"); err != nil {
		return false, nil, err
	}

	if minValue != nil && minValue.Arg != nil {
		if sf.Min, err = defGetInt64(minValue); err != nil {
			return false, nil, err
		}
		d.LogCnt = 0
	} else if isInit || minValue != nil || resetMin {
		switch {
		case sf.Increment < 0 || resetMin:
			sf.Min = typeMin(sf.TypID)
		default:
			sf.Min = 1
		}
		d.LogCnt = 0
	}
	if err := checkSeqRange(ctx, x, sf.TypID, sf.Min, "MINVALUE"); err != nil {
		return false, nil, err
	}

	if sf.Min >= sf.Max {
		return false, nil, pgerr.New(pgerr.InvalidParameterValue, "MINVALUE (%d) must be less than MAXVALUE (%d)", sf.Min, sf.Max)
	}

	if startValue != nil {
		if sf.Start, err = defGetInt64(startValue); err != nil {
			return false, nil, err
		}
	} else if isInit {
		if sf.Increment > 0 {
			sf.Start = sf.Min
		} else {
			sf.Start = sf.Max
		}
	}
	if sf.Start < sf.Min {
		return false, nil, pgerr.New(pgerr.InvalidParameterValue, "START value (%d) cannot be less than MINVALUE (%d)", sf.Start, sf.Min)
	}
	if sf.Start > sf.Max {
		return false, nil, pgerr.New(pgerr.InvalidParameterValue, "START value (%d) cannot be greater than MAXVALUE (%d)", sf.Start, sf.Max)
	}

	if restartValue != nil {
		if restartValue.Arg != nil {
			if d.Last, err = defGetInt64(restartValue); err != nil {
				return false, nil, err
			}
		} else {
			d.Last = sf.Start
		}
		d.Called = false
		d.LogCnt = 0
	} else if isInit {
		d.Last = sf.Start
		d.Called = false
	}
	// The RESTART value, or the current one if MINVALUE or MAXVALUE changed.
	if d.Last < sf.Min {
		return false, nil, pgerr.New(pgerr.InvalidParameterValue, "RESTART value (%d) cannot be less than MINVALUE (%d)", d.Last, sf.Min)
	}
	if d.Last > sf.Max {
		return false, nil, pgerr.New(pgerr.InvalidParameterValue, "RESTART value (%d) cannot be greater than MAXVALUE (%d)", d.Last, sf.Max)
	}

	if cacheValue != nil {
		if sf.Cache, err = defGetInt64(cacheValue); err != nil {
			return false, nil, err
		}
		if sf.Cache <= 0 {
			return false, nil, pgerr.New(pgerr.InvalidParameterValue, "CACHE (%d) must be greater than zero", sf.Cache)
		}
		d.LogCnt = 0
	} else if isInit {
		sf.Cache = 1
	}
	return needRewrite, ownedBy, nil
}

// typeMax and typeMin are the largest and smallest value of the sequence type typ.
func typeMax(typ uint32) int64 {
	switch typ {
	case pgoid.INT2OID:
		return math.MaxInt16
	case pgoid.INT4OID:
		return math.MaxInt32
	}
	return math.MaxInt64
}

func typeMin(typ uint32) int64 {
	switch typ {
	case pgoid.INT2OID:
		return math.MinInt16
	case pgoid.INT4OID:
		return math.MinInt32
	}
	return math.MinInt64
}

// checkSeqRange is the validation of MAXVALUE or MINVALUE v, which is what, against the sequence type:
// an int8 limit is always in range.
func checkSeqRange(ctx context.Context, x *Ctx, typ uint32, v int64, what string) error {
	if typ == pgoid.INT8OID || v >= typeMin(typ) && v <= typeMax(typ) {
		return nil
	}
	name, err := x.Analyzer().FormatType(ctx, typ)
	if err != nil {
		return err
	}
	return pgerr.New(pgerr.InvalidParameterValue, "%s (%d) is out of range for sequence data type %s", what, v, name)
}

// seqColumns are the columns of a sequence, as DefineSequence (sequence.c:121) lists them.
var seqColumns = []struct {
	name string
	typ  uint32
}{{"last_value", pgoid.INT8OID}, {"log_cnt", pgoid.INT8OID}, {"is_called", pgoid.BOOLOID}}

// createSequence is DefineSequence (sequence.c:121), with the DefineRelation (tablecmds.c:760) and
// heap_create_with_catalog (heap.c:1432) of its relation.
func createSequence(ctx context.Context, x *Ctx, n *nodes.CreateSeqStmt) error {
	// The persistence of the name is adjusted by creationNamespace; the statement's own copy stays as written.
	named := *n.Sequence
	rv := &named
	if n.IfNotExists {
		nsp, err := creationNamespace(ctx, x, rv)
		if err != nil {
			return err
		}
		existing, err := x.Tx.ClassByName(ctx, rv.Relname, nsp)
		if err != nil {
			return err
		}
		if existing != nil {
			x.notice(pgerr.DuplicateTable, `relation "%s" already exists, skipping`, rv.Relname)
			return nil
		}
	}

	var sf catalog.Sequence
	var d SeqData
	_, ownedBy, err := initParams(ctx, x, n.Options, n.ForIdentity, true, &sf, &d)
	if err != nil {
		return err
	}

	nsp, err := creationNamespace(ctx, x, rv)
	if err != nil {
		return err
	}
	existing, err := x.Tx.ClassByName(ctx, rv.Relname, nsp)
	if err != nil {
		return err
	}
	oldType, err := checkRelationName(ctx, x, rv.Relname, nsp, existing)
	if err != nil {
		return err
	}
	if err := checkCreationNamespace(x, nsp, rv.Relname); err != nil {
		return err
	}
	if err := moveArrayType(ctx, x, rv.Relname, nsp, oldType); err != nil {
		return err
	}
	// A sequence has no row type and no array type: it takes one OID.
	relid, err := x.Tx.NewOID(ctx)
	if err != nil {
		return err
	}
	cl := &catalog.Class{OID: relid, Name: rv.Relname, Namespace: nsp, Owner: x.Owner, Kind: 'S', Persistence: rv.Relpersistence,
		NAtts: int16(len(seqColumns)), FileNode: relid}
	if err := x.Tx.InsertClass(ctx, cl); err != nil {
		return err
	}
	for i, c := range seqColumns {
		t, err := x.Tx.Type(ctx, c.typ)
		if err != nil {
			return err
		}
		if t == nil {
			return pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", c.typ)
		}
		if err := x.Tx.InsertAttribute(ctx, &catalog.Attribute{RelID: relid, Name: c.name, TypeID: c.typ, Len: t.Len, Num: int16(i + 1), TypMod: -1,
			ByVal: t.ByVal, Align: t.Align, Storage: t.Storage, NotNull: true, IsLocal: true}); err != nil {
			return err
		}
	}
	for i, s := range systemColumns {
		if err := x.Tx.InsertAttribute(ctx, &catalog.Attribute{RelID: relid, Name: s.name, TypeID: s.typ, Len: s.len, Num: int16(-1 - i), TypMod: -1,
			ByVal: s.byVal, Align: s.align, Storage: 'p', NotNull: true, IsLocal: true}); err != nil {
			return err
		}
	}
	// The sequence depends on its schema; its columns depend on types that are pinned.
	rel := catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: relid}
	if err := x.Tx.RecordDependencies(ctx, rel, catalog.DepNormal, catalog.ObjectAddress{ClassID: namespaceRelationID, ObjectID: nsp}); err != nil {
		return err
	}
	if err := createPhys(ctx, x, relid); err != nil {
		return err
	}

	if err := WriteSequence(ctx, x.Conn, cl, d, true); err != nil {
		return err
	}
	if ownedBy != nil {
		if err := processOwnedBy(ctx, x, cl, ownedBy, n.ForIdentity); err != nil {
			return err
		}
	}
	sf.RelID = relid
	return x.Tx.InsertSequence(ctx, &sf)
}

// alterSequence is AlterSequence (sequence.c:449).
func alterSequence(ctx context.Context, x *Ctx, n *nodes.AlterSeqStmt) error {
	// The parser reads ALTER SEQUENCE ... SET LOGGED and SET UNLOGGED as an option; PostgreSQL's grammar makes them
	// the subcommands of an ALTER TABLE of the sequence.
	if n.Options != nil && len(n.Options.Items) == 1 {
		if def, ok := n.Options.Items[0].(*nodes.DefElem); ok && def.Defname == "logged" {
			sub := nodes.AT_SetUnLogged
			if def.Arg.(*nodes.Boolean).Boolval {
				sub = nodes.AT_SetLogged
			}
			return execAlterTable(ctx, x, &nodes.AlterTableStmt{Relation: n.Sequence, ObjType: int(nodes.OBJECT_SEQUENCE), Missing_ok: n.MissingOk,
				Cmds: &nodes.List{Items: []nodes.Node{&nodes.AlterTableCmd{Subtype: int(sub)}}}})
		}
	}
	// RangeVarGetRelidExtended with RangeVarCallbackOwnsRelation: the relation, which is no system
	// catalog; with IF EXISTS a missing one or a missing schema is a NOTICE.
	cl, err := indexRelation(ctx, x, n.Sequence)
	if err != nil {
		if pe, ok := err.(*pgerr.Error); ok && (pe.Code == pgerr.UndefinedTable || pe.Code == pgerr.UndefinedSchema) && n.MissingOk {
			x.notice(pgerr.SuccessfulCompletion, `relation "%s" does not exist, skipping`, n.Sequence.Relname)
			return nil
		}
		return err
	}
	if err := SequenceOpen(cl); err != nil {
		return err
	}
	old, err := x.Tx.Sequence(ctx, cl.OID)
	if err != nil {
		return err
	}
	if old == nil {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for sequence %d", cl.OID)
	}
	sf := *old
	d, err := ReadSequence(ctx, x.Conn, cl)
	if err != nil {
		return err
	}
	needRewrite, ownedBy, err := initParams(ctx, x, n.Options, n.ForIdentity, false, &sf, &d)
	if err != nil {
		return err
	}
	if needRewrite {
		if err := rewriteSequence(ctx, x, cl, d); err != nil {
			return err
		}
	}
	if x.SeqAltered != nil {
		x.SeqAltered(cl.OID, needRewrite)
	}
	if ownedBy != nil {
		if err := processOwnedBy(ctx, x, cl, ownedBy, n.ForIdentity); err != nil {
			return err
		}
	}
	return x.Tx.UpdateSequence(ctx, &sf)
}

// rewriteSequence is RelationSetNewRelfilenumber (relcache.c:3787) and fill_seq_with_data of the sequence
// cl: the data d goes to a new file, so that a rollback of the transaction brings the old data back. In
// pqlite the table stays, and the session of the writer restores its values (R37); the new relfilenumber is
// what tells the other sessions to drop the numbers they have cached.
func rewriteSequence(ctx context.Context, x *Ctx, cl *catalog.Class, d SeqData) error {
	node, err := x.Tx.NewOID(ctx)
	if err != nil {
		return err
	}
	moved := *cl
	moved.FileNode = node
	if err := x.Tx.UpdateClass(ctx, &moved); err != nil {
		return err
	}
	return WriteSequence(ctx, x.Conn, cl, d, false)
}

// resetSequence is ResetSequence (sequence.c:262), the RESTART IDENTITY of TRUNCATE: the sequence seq starts
// again at its start value, in a new file.
func resetSequence(ctx context.Context, x *Ctx, seq uint32) error {
	cl, err := x.Tx.Class(ctx, seq)
	if err != nil {
		return err
	}
	if cl == nil {
		return pgerr.New(pgerr.InternalError, "could not open relation with OID %d", seq)
	}
	if err := SequenceOpen(cl); err != nil {
		return err
	}
	sf, err := x.Tx.Sequence(ctx, seq)
	if err != nil {
		return err
	}
	if sf == nil {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for sequence %d", seq)
	}
	if err := rewriteSequence(ctx, x, cl, SeqData{Last: sf.Start}); err != nil {
		return err
	}
	if x.SeqAltered != nil {
		x.SeqAltered(seq, true)
	}
	return nil
}

// processOwnedBy is process_owned_by (sequence.c:1605): the sequence seq becomes a dependent of the column
// that the names ownedBy give, table and column, or of none if the one name is NONE. The dependency of
// the sequence of an identity column is internal, and any other is automatic.
func processOwnedBy(ctx context.Context, x *Ctx, seq *catalog.Class, ownedBy []string, forIdentity bool) error {
	deptype := catalog.DepAuto
	if forIdentity {
		deptype = catalog.DepInternal
	}
	var tableOID uint32
	var attnum int16
	if len(ownedBy) == 1 {
		if ownedBy[0] != "none" {
			pe := pgerr.New(pgerr.SyntaxError, "invalid OWNED BY option")
			pe.Hint = "Specify OWNED BY table.column or OWNED BY NONE."
			return pe
		}
	} else {
		rv, err := rangeVarFromNameList(ownedBy[:len(ownedBy)-1])
		if err != nil {
			return err
		}
		attr := ownedBy[len(ownedBy)-1]
		table, err := openRelation(ctx, x, rv)
		if err != nil {
			return err
		}
		switch table.Kind {
		case 'r', 'f', 'v', 'p':
		default:
			pe := pgerr.New(pgerr.WrongObjectType, `sequence cannot be owned by relation "%s"`, table.Name)
			pe.Detail = notSupportedDetail(table.Kind)
			return pe
		}
		if seq.Owner != table.Owner {
			return pgerr.New(pgerr.ObjectNotInPrerequisiteState, "sequence must have same owner as table it is linked to")
		}
		if seq.Namespace != table.Namespace {
			return pgerr.New(pgerr.ObjectNotInPrerequisiteState, "sequence must be in same schema as table it is linked to")
		}
		// get_attnum also finds a system column, which every relation but a view has.
		a, err := columnByName(ctx, x, table.OID, attr)
		if err != nil {
			return err
		}
		if a != nil && (a.Num > 0 || table.Kind != 'v') {
			attnum = a.Num
		}
		if attnum == 0 {
			return pgerr.New(pgerr.UndefinedColumn, `column "%s" of relation "%s" does not exist`, attr, table.Name)
		}
		tableOID = table.OID
	}

	// The user may not run OWNED BY on an identity sequence.
	if !forIdentity {
		owner, err := sequenceOwner(ctx, x, seq.OID, true)
		if err != nil {
			return err
		}
		if owner != 0 {
			tbl, err := x.Tx.Class(ctx, owner)
			if err != nil {
				return err
			}
			pe := pgerr.New(pgerr.FeatureNotSupported, "cannot change ownership of identity sequence")
			pe.Detail = `Sequence "` + seq.Name + `" is linked to table "` + tbl.Name + `".`
			return pe
		}
	}

	// deleteDependencyRecordsForClass (pg_depend.c:364), then the new dependency.
	if _, err := x.Tx.Exec(ctx, `DELETE FROM pg_depend WHERE classid = ? AND objid = ? AND refclassid = ? AND deptype = ?`,
		int64(relationRelationID), int64(seq.OID), int64(relationRelationID), string(rune(deptype))); err != nil {
		return err
	}
	if tableOID == 0 {
		return nil
	}
	return x.Tx.RecordDependencies(ctx, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: seq.OID}, deptype,
		catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: tableOID, SubID: int32(attnum)})
}

// notSupportedDetail is errdetail_relkind_not_supported (pg_class.c:24): the DETAIL of an operation on
// a relation of kind relkind that does not support it.
func notSupportedDetail(relkind byte) string {
	return "This operation is not supported for " + relkindNouns[relkind] + "."
}

// NotSupportedDetail is notSupportedDetail for the session.
func NotSupportedDetail(relkind byte) string { return notSupportedDetail(relkind) }
