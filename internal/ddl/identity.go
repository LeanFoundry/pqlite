package ddl

import (
	"context"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// identityColumn is the column name of rel, which must exist.
func identityColumn(ctx context.Context, x *Ctx, rel *catalog.Class, name string) (*catalog.Attribute, error) {
	a, err := columnByName(ctx, x, rel.OID, name)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, pgerr.New(pgerr.UndefinedColumn, `column "%s" of relation "%s" does not exist`, name, rel.Name)
	}
	return a, nil
}

// identityRangeVar is the name of the sequence seq as the ALTER SEQUENCE that transformAlterTableStmt
// (parse_utilcmd.c:3773) builds for it gives it.
func identityRangeVar(ctx context.Context, x *Ctx, seq uint32) (*nodes.RangeVar, error) {
	cl, err := x.Tx.Class(ctx, seq)
	if err != nil {
		return nil, err
	}
	if cl == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", seq)
	}
	nsp, err := x.Tx.Namespace(ctx, cl.Namespace)
	if err != nil {
		return nil, err
	}
	if nsp == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for namespace %d", cl.Namespace)
	}
	return &nodes.RangeVar{Schemaname: nsp.Name, Relname: cl.Name, Loc: nodes.NoLoc()}, nil
}

// alterIdentitySequence is the ALTER SEQUENCE ... for_identity that transformAlterTableStmt adds for the
// identity column a of rel, with the options opts; a column that is no identity column has none. A column that
// ADD COLUMN made in the same statement has no sequence of its own yet, which getIdentitySequence (parse_utilcmd.c:3766)
// allows with missingOK, and then there is nothing to alter.
func alterIdentitySequence(ctx context.Context, x *Ctx, rel *catalog.Class, a *catalog.Attribute, opts []nodes.Node, missingOK bool) error {
	if a.Num <= 0 || a.Identity == 0 || len(opts) == 0 {
		return nil
	}
	seq, err := x.Tx.IdentitySequence(ctx, rel.OID, a.Num)
	if err != nil {
		return err
	}
	if seq == 0 {
		if missingOK {
			return nil
		}
		return pgerr.New(pgerr.InternalError, "no owned sequence found")
	}
	rv, err := identityRangeVar(ctx, x, seq)
	if err != nil {
		return err
	}
	return alterSequence(ctx, x, &nodes.AlterSeqStmt{Sequence: rv, Options: &nodes.List{Items: opts}, ForIdentity: true, Loc: nodes.NoLoc()})
}

// alterIdentityType is the part of transformAlterTableStmt (parse_utilcmd.c:3669) for ALTER COLUMN TYPE of an
// identity column: its sequence gets the new type.
func alterIdentityType(ctx context.Context, x *Ctx, rel *catalog.Class, cmd *nodes.AlterTableCmd) error {
	a, err := columnByName(ctx, x, rel.OID, cmd.Name)
	if err != nil || a == nil || a.Num <= 0 || a.Identity == 0 {
		return err
	}
	oid, _, err := x.Analyzer().TypenameType(ctx, x.SQL, cmd.Def.(*nodes.ColumnDef).TypeName)
	if err != nil {
		return err
	}
	as := &nodes.DefElem{Defname: "as", Arg: &nodes.TypeName{TypeOid: nodes.Oid(oid), Typemod: -1, Loc: nodes.NoLoc()}, Loc: nodes.NoLoc()}
	return alterIdentitySequence(ctx, x, rel, a, []nodes.Node{as}, false)
}

// addIdentity is the transformation of AT_AddIdentity (parse_utilcmd.c:3707) and ATExecAddIdentity
// (tablecmds.c:8844): the sequence is made for the column, with its type, and owned by it at once; then
// the column, which must be NOT NULL and have no default, becomes an identity column.
func addIdentity(ctx context.Context, x *Ctx, rel *catalog.Class, cmd *nodes.AlterTableCmd, st *alterState) error {
	def := cmd.Def.(*nodes.Constraint)
	a, err := identityColumn(ctx, x, rel, cmd.Name)
	if err != nil {
		return err
	}
	seq, err := transformIdentity(ctx, x, rel.Name, cmd.Name, rel.Namespace, a.TypeID, def.Options, rel.Persistence)
	if err != nil {
		return err
	}
	rv := *st.rv
	rv.Relpersistence = rel.Persistence
	cols := []*column{{name: cmd.Name, serial: seq}}
	if err := createSerialSequences(ctx, x, &rv, cols); err != nil {
		return err
	}
	if err := ownSerialSequences(ctx, x, &rv, cols); err != nil {
		return err
	}
	switch {
	case a.Num <= 0:
		return pgerr.New(pgerr.FeatureNotSupported, `cannot alter system column "%s"`, cmd.Name)
	case !a.NotNull:
		return pgerr.New(pgerr.ObjectNotInPrerequisiteState, `column "%s" of relation "%s" must be declared NOT NULL before identity can be added`, cmd.Name, rel.Name)
	case a.Identity != 0:
		return pgerr.New(pgerr.ObjectNotInPrerequisiteState, `column "%s" of relation "%s" is already an identity column`, cmd.Name, rel.Name)
	case a.HasDef:
		return pgerr.New(pgerr.ObjectNotInPrerequisiteState, `column "%s" of relation "%s" already has a default value`, cmd.Name, rel.Name)
	}
	upd := *a
	upd.Identity = def.GeneratedWhen
	return x.Tx.UpdateAttribute(ctx, &upd)
}

// setIdentity is the transformation of AT_SetIdentity (parse_utilcmd.c:3733), which sends the sequence options to
// ALTER SEQUENCE, and ATExecSetIdentity (tablecmds.c:8975), which sets GENERATED ALWAYS or BY DEFAULT.
func setIdentity(ctx context.Context, x *Ctx, rel *catalog.Class, cmd *nodes.AlterTableCmd) error {
	var seqOpts []nodes.Node
	var generated []*nodes.DefElem
	for _, it := range cmd.Def.(*nodes.List).Items {
		if d := it.(*nodes.DefElem); d.Defname == "generated" {
			generated = append(generated, d)
		} else {
			seqOpts = append(seqOpts, it)
		}
	}
	a, err := identityColumn(ctx, x, rel, cmd.Name)
	if err != nil {
		return err
	}
	if err := alterIdentitySequence(ctx, x, rel, a, seqOpts, true); err != nil {
		return err
	}
	if len(generated) > 1 {
		return pgerr.New(pgerr.SyntaxError, "conflicting or redundant options")
	}
	switch {
	case a.Num <= 0:
		return pgerr.New(pgerr.FeatureNotSupported, `cannot alter system column "%s"`, cmd.Name)
	case a.Identity == 0:
		return pgerr.New(pgerr.ObjectNotInPrerequisiteState, `column "%s" of relation "%s" is not an identity column`, cmd.Name, rel.Name)
	case len(generated) == 0:
		return nil
	}
	when, _ := intValue(generated[0].Arg)
	upd := *a
	upd.Identity = byte(when)
	return x.Tx.UpdateAttribute(ctx, &upd)
}

// dropIdentity is ATExecDropIdentity (tablecmds.c:9092): the column is no identity column any more, and its
// sequence, which is released by deleting its internal dependency, is dropped.
func dropIdentity(ctx context.Context, x *Ctx, rel *catalog.Class, cmd *nodes.AlterTableCmd) error {
	a, err := identityColumn(ctx, x, rel, cmd.Name)
	if err != nil {
		return err
	}
	if a.Num <= 0 {
		return pgerr.New(pgerr.FeatureNotSupported, `cannot alter system column "%s"`, cmd.Name)
	}
	if a.Identity == 0 {
		if !cmd.Missing_ok {
			return pgerr.New(pgerr.ObjectNotInPrerequisiteState, `column "%s" of relation "%s" is not an identity column`, cmd.Name, rel.Name)
		}
		x.notice(pgerr.SuccessfulCompletion, `column "%s" of relation "%s" is not an identity column, skipping`, cmd.Name, rel.Name)
		return nil
	}
	seq, err := x.Tx.IdentitySequence(ctx, rel.OID, a.Num)
	if err != nil {
		return err
	}
	if seq == 0 {
		return pgerr.New(pgerr.InternalError, "no owned sequence found")
	}
	upd := *a
	upd.Identity = 0
	if err := x.Tx.UpdateAttribute(ctx, &upd); err != nil {
		return err
	}
	// deleteDependencyRecordsForClass (pg_depend.c:364), then the sequence goes with RESTRICT.
	if _, err := x.Tx.Exec(ctx, `DELETE FROM pg_depend WHERE classid = ? AND objid = ? AND refclassid = ? AND deptype = ?`,
		int64(relationRelationID), int64(seq), int64(relationRelationID), string(rune(catalog.DepInternal))); err != nil {
		return err
	}
	return performMultipleDeletions(ctx, x, []catalog.ObjectAddress{{ClassID: relationRelationID, ObjectID: seq}}, nodes.DROP_RESTRICT)
}
