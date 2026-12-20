package ddl

import (
	"context"
	"slices"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// The passes of ALTER TABLE (tablecmds.c:153): the subcommands of one statement run pass by pass, in
// the order they are written within a pass. The passes that no supported subcommand uses are left out.
const (
	atPassDrop           = iota // DROP COLUMN, DROP NOT NULL, DROP DEFAULT, DROP CONSTRAINT
	atPassAlterType             // ALTER COLUMN TYPE
	atPassAddCol                // ADD COLUMN
	atPassAddConstr             // ADD CONSTRAINT, which queues what it makes of the constraint
	atPassColAttrs              // SET NOT NULL, and the not-null constraints
	atPassAddIndexConstr        // the UNIQUE and PRIMARY KEY constraints
	atPassAddOtherConstr        // the CHECK and FOREIGN KEY constraints, SET DEFAULT
	atPassMisc                  // statistics, storage, options, owner, VALIDATE CONSTRAINT
	atNumPasses
)

// atKind is a set of the kinds of relation that a subcommand accepts: the ATT_* flags of
// ATSimplePermissions (tablecmds.c:6775).
type atKind uint8

const (
	atTable atKind = 1 << iota
	atView
	atIndex
	atSequence
	atPartIndex
	atPartTable
)

func (k atKind) allows(relkind byte) bool {
	switch relkind {
	case 'r':
		return k&atTable != 0
	case 'p':
		return k&atPartTable != 0
	case 'v':
		return k&atView != 0
	case 'i':
		return k&atIndex != 0
	case 'I':
		return k&atPartIndex != 0
	case 'S':
		return k&atSequence != 0
	}
	return false
}

// atInfo is what ATPrepCmd (tablecmds.c:4927) knows of a subcommand: how the error of a relation that does not
// accept it calls it, the kinds that do, and its pass.
type atInfo struct {
	action string
	kinds  atKind
	pass   int
}

var atInfos = map[nodes.AlterTableType]atInfo{
	nodes.AT_AddColumn:               {"ADD COLUMN", atTable | atPartTable, atPassAddCol},
	nodes.AT_ColumnDefault:           {"ALTER COLUMN ... SET DEFAULT", atTable | atPartTable | atView, atPassAddOtherConstr},
	nodes.AT_DropNotNull:             {"ALTER COLUMN ... DROP NOT NULL", atTable | atPartTable, atPassDrop},
	nodes.AT_SetNotNull:              {"ALTER COLUMN ... SET NOT NULL", atTable | atPartTable, atPassColAttrs},
	nodes.AT_SetStatistics:           {"ALTER COLUMN ... SET STATISTICS", atTable | atPartTable | atIndex | atPartIndex, atPassMisc},
	nodes.AT_SetOptions:              {"ALTER COLUMN ... SET", atTable | atPartTable, atPassMisc},
	nodes.AT_ResetOptions:            {"ALTER COLUMN ... RESET", atTable | atPartTable, atPassMisc},
	nodes.AT_SetStorage:              {"ALTER COLUMN ... SET STORAGE", atTable | atPartTable, atPassMisc},
	nodes.AT_DropColumn:              {"DROP COLUMN", atTable | atPartTable, atPassDrop},
	nodes.AT_SetRelOptions:           {"SET", atTable | atPartTable | atView | atIndex, atPassMisc},
	nodes.AT_ResetRelOptions:         {"RESET", atTable | atPartTable | atView | atIndex, atPassMisc},
	nodes.AT_AddConstraint:           {"ADD CONSTRAINT", atTable | atPartTable, atPassAddConstr},
	nodes.AT_DropConstraint:          {"DROP CONSTRAINT", atTable | atPartTable, atPassDrop},
	nodes.AT_ValidateConstraint:      {"VALIDATE CONSTRAINT", atTable | atPartTable, atPassMisc},
	nodes.AT_AlterColumnType:         {"ALTER COLUMN ... SET DATA TYPE", atTable | atPartTable, atPassAlterType},
	nodes.AT_AddIdentity:             {"ALTER COLUMN ... ADD IDENTITY", atTable | atPartTable | atView, atPassAddOtherConstr},
	nodes.AT_SetIdentity:             {"ALTER COLUMN ... SET", atTable | atPartTable | atView, atPassMisc},
	nodes.AT_DropIdentity:            {"ALTER COLUMN ... DROP IDENTITY", atTable | atPartTable | atView, atPassDrop},
	nodes.AT_SetLogged:               {"SET LOGGED", atTable | atSequence, atPassMisc},
	nodes.AT_SetUnLogged:             {"SET UNLOGGED", atTable | atSequence, atPassMisc},
	nodes.AT_EnableTrig:              {"ENABLE TRIGGER", atTable | atPartTable, atPassMisc},
	nodes.AT_EnableAlwaysTrig:        {"ENABLE ALWAYS TRIGGER", atTable | atPartTable, atPassMisc},
	nodes.AT_EnableReplicaTrig:       {"ENABLE REPLICA TRIGGER", atTable | atPartTable, atPassMisc},
	nodes.AT_DisableTrig:             {"DISABLE TRIGGER", atTable | atPartTable, atPassMisc},
	nodes.AT_EnableTrigAll:           {"ENABLE TRIGGER ALL", atTable | atPartTable, atPassMisc},
	nodes.AT_DisableTrigAll:          {"DISABLE TRIGGER ALL", atTable | atPartTable, atPassMisc},
	nodes.AT_EnableTrigUser:          {"ENABLE TRIGGER USER", atTable | atPartTable, atPassMisc},
	nodes.AT_DisableTrigUser:         {"DISABLE TRIGGER USER", atTable | atPartTable, atPassMisc},
	nodes.AT_AttachPartition:         {"ATTACH PARTITION", atPartTable | atPartIndex, atPassMisc},
	nodes.AT_DetachPartition:         {"DETACH PARTITION", atPartTable, atPassMisc},
	nodes.AT_DetachPartitionFinalize: {"DETACH PARTITION ... FINALIZE", atPartTable, atPassMisc},
}

// atOnTrees are the subcommands that pqlite runs on a partitioned table and on a partition: the others, which it does
// run on a table, are 0A000 there. Most change the catalog and no SQLite table, so a partition, which has none, takes them;
// ADD, DROP and ALTER COLUMN TYPE change the one SQLite table of the tree, once, on the root, and so do the constraint
// subcommands, which write it again (installDDL) after they have changed the rows of the catalog of the tables of the tree.
var atOnTrees = map[nodes.AlterTableType]bool{
	nodes.AT_AddColumn: true, nodes.AT_DropColumn: true, nodes.AT_AlterColumnType: true,
	nodes.AT_ColumnDefault: true, nodes.AT_SetStatistics: true, nodes.AT_SetOptions: true, nodes.AT_ResetOptions: true,
	nodes.AT_SetStorage: true, nodes.AT_SetRelOptions: true, nodes.AT_ResetRelOptions: true, nodes.AT_SetLogged: true,
	nodes.AT_SetUnLogged: true, nodes.AT_EnableTrig: true, nodes.AT_EnableAlwaysTrig: true, nodes.AT_EnableReplicaTrig: true,
	nodes.AT_DisableTrig: true, nodes.AT_EnableTrigAll: true, nodes.AT_DisableTrigAll: true, nodes.AT_EnableTrigUser: true,
	nodes.AT_DisableTrigUser: true, nodes.AT_AddConstraint: true, nodes.AT_DropConstraint: true, nodes.AT_ValidateConstraint: true,
	nodes.AT_SetNotNull: true, nodes.AT_DropNotNull: true, nodes.AT_AttachPartition: true, nodes.AT_DetachPartition: true,
	nodes.AT_DetachPartitionFinalize: true,
}

// atRecurses are the subcommands that ATPrepCmd gives to every partition below the relation, unless the statement says
// ONLY (ATSimpleRecursion, tablecmds.c:6852). The triggers' recursion is to the triggers that a partition inherits, and
// pqlite has none.
var atRecurses = map[nodes.AlterTableType]bool{nodes.AT_ColumnDefault: true, nodes.AT_SetStatistics: true, nodes.AT_SetStorage: true,
	nodes.AT_AlterColumnType: true}

// atCmd is a subcommand of ALTER TABLE as ATPrepCmd leaves it: with its pass, and for what
// transformAlterTableStmt (parse_utilcmd.c:3544) makes of an ADD COLUMN the column and its constraints,
// and of an ADD CONSTRAINT the constraint, which are subcommands of their own that come after the others.
type atCmd struct {
	cmd   *nodes.AlterTableCmd
	pass  int
	check *nodes.Constraint // a CHECK
	nn    *notNullCon       // a NOT NULL
	ixcon *nodes.Constraint // a UNIQUE or PRIMARY KEY
	fk    *nodes.Constraint // a FOREIGN KEY
	using analyze.Expr      // the USING expression of ALTER COLUMN TYPE, analyzed
	alter *typeChange       // what ALTER COLUMN TYPE has prepared
	// persist is the relpersistence that SET LOGGED or SET UNLOGGED gives the relation, 0 if it has it already.
	persist byte
	// relid is the partition that a subcommand which goes down the partitioned table is for, 0 for the relation itself.
	relid uint32
}

// warning sends a WARNING of the given SQLSTATE.
func (x *Ctx) warning(code string, hint, format string, args ...any) {
	if x.Notice != nil {
		e := pgerr.New(code, format, args...)
		e.Severity, e.Hint = "WARNING", hint
		x.Notice(e)
	}
}

// alterRelation is RangeVarGetRelidExtended (namespace.c:441) with RangeVarCallbackForAlterRelation
// (tablecmds.c:20336) as its callback, for the ALTER and RENAME statement stmt that names the relation rv: the
// relation, which is no system catalog and of the kind that stmt's object type says. A relation that
// does not exist is an error, or with missingOK a NOTICE and a nil relation. The owner check is not
// made: every role of pqlite owns everything.
func alterRelation(ctx context.Context, x *Ctx, rv *nodes.RangeVar, missingOK bool, stmt nodes.Node) (*catalog.Class, error) {
	cl, err := openRelation(ctx, x, rv)
	if err != nil {
		if pe, ok := err.(*pgerr.Error); ok && missingOK && (pe.Code == pgerr.UndefinedTable || pe.Code == pgerr.UndefinedSchema) {
			x.notice(pgerr.SuccessfulCompletion, `relation "%s" does not exist, skipping`, rv.Relname)
			return nil, nil
		}
		return nil, err
	}
	if isSystemClass(cl) {
		return nil, pgerr.New(pgerr.InsufficientPrivilege, `permission denied: "%s" is a system catalog`, rv.Relname)
	}
	var reltype nodes.ObjectType
	_, isRename := stmt.(*nodes.RenameStmt)
	_, isSchema := stmt.(*nodes.AlterObjectSchemaStmt)
	switch n := stmt.(type) {
	case *nodes.RenameStmt:
		reltype = n.RenameType
	case *nodes.AlterObjectSchemaStmt:
		reltype = n.ObjectType
	case *nodes.AlterTableStmt:
		reltype = nodes.ObjectType(n.ObjType)
	}
	switch {
	case reltype == nodes.OBJECT_SEQUENCE && cl.Kind != 'S':
		return nil, pgerr.New(pgerr.WrongObjectType, `"%s" is not a sequence`, rv.Relname)
	case reltype == nodes.OBJECT_VIEW && cl.Kind != 'v':
		return nil, pgerr.New(pgerr.WrongObjectType, `"%s" is not a view`, rv.Relname)
	case reltype == nodes.OBJECT_MATVIEW && cl.Kind != 'm':
		return nil, pgerr.New(pgerr.WrongObjectType, `"%s" is not a materialized view`, rv.Relname)
	case reltype == nodes.OBJECT_FOREIGN_TABLE && cl.Kind != 'f':
		return nil, pgerr.New(pgerr.WrongObjectType, `"%s" is not a foreign table`, rv.Relname)
	case reltype == nodes.OBJECT_INDEX && cl.Kind != 'i' && cl.Kind != 'I' && !isRename:
		return nil, pgerr.New(pgerr.WrongObjectType, `"%s" is not an index`, rv.Relname)
	// The callback of RENAME COLUMN and RENAME CONSTRAINT (RangeVarCallbackForRenameAttribute) accepts it.
	case cl.Kind == 'c' && reltype != nodes.OBJECT_COLUMN && reltype != nodes.OBJECT_TABCONSTRAINT:
		pe := pgerr.New(pgerr.WrongObjectType, `"%s" is a composite type`, rv.Relname)
		pe.Hint = "Use ALTER TYPE instead."
		return nil, pe
	case isSchema && (cl.Kind == 'i' || cl.Kind == 'I'):
		pe := pgerr.New(pgerr.WrongObjectType, `cannot change schema of index "%s"`, rv.Relname)
		pe.Hint = "Change the schema of the table instead."
		return nil, pe
	}
	// CheckAlterTableIsSafe (tablecmds.c:4471), which AlterTable calls.
	if _, ok := stmt.(*nodes.AlterTableStmt); ok && cl.Persistence == 't' && cl.Namespace != x.Path.Temp {
		return nil, pgerr.New(pgerr.FeatureNotSupported, "cannot alter temporary tables of other sessions")
	}
	return cl, nil
}

// execAlterTable is AlterTable (tablecmds.c:4465) with transformAlterTableStmt before it and ATController
// (:4720) in it: the subcommands are prepared, which checks that the relation accepts each, and then
// run pass by pass. A failure leaves the changes of the earlier subcommands for the transaction to roll
// back, where PostgreSQL's statement is atomic by its own subtransaction.
func execAlterTable(ctx context.Context, x *Ctx, n *nodes.AlterTableStmt) error {
	if nodes.ObjectType(n.ObjType) == nodes.OBJECT_TYPE {
		return notYet("ALTER TYPE ... ATTRIBUTE")
	}
	if err := preventDetachConcurrently(x, n); err != nil {
		return err
	}
	rel, err := alterRelation(ctx, x, n.Relation, n.Missing_ok, n)
	if err != nil || rel == nil {
		return err
	}
	var cmds []*atCmd
	if n.Cmds != nil {
		for _, it := range n.Cmds.Items {
			cmds = append(cmds, &atCmd{cmd: it.(*nodes.AlterTableCmd)})
		}
	}
	// transformAlterTableStmt (parse_utilcmd.c:3653) analyzes the USING expressions, before any subcommand is
	// prepared.
	for _, c := range cmds {
		if cd, ok := c.cmd.Def.(*nodes.ColumnDef); ok && nodes.AlterTableType(c.cmd.Subtype) == nodes.AT_AlterColumnType && cd.RawDefault != nil {
			if c.using, err = x.Analyzer().CookUsing(ctx, x.SQL, cd.RawDefault, rel); err != nil {
				return err
			}
		}
	}
	// ATPrepCmd for every subcommand: before any runs.
	// A subcommand that goes down a partitioned table is queued for each partition, which ATRewriteCatalogs runs table by
	// table within a pass, the table first.
	tables := []uint32{rel.OID}
	var below []*atCmd
	for i, c := range cmds {
		if err = atPrep(ctx, x, rel, c, cmds[:i], n.Relation.Inh); err != nil {
			return err
		}
		if t := nodes.AlterTableType(c.cmd.Subtype); rel.Kind == 'p' && n.Relation.Inh && atRecurses[t] {
			parts, err := levelOrder(ctx, x, rel.OID)
			if err != nil {
				return err
			}
			for _, p := range parts {
				below = append(below, &atCmd{cmd: c.cmd, pass: c.pass, relid: p, alter: c.alter})
				if !slices.Contains(tables, p) {
					tables = append(tables, p)
				}
			}
		}
	}
	cmds = append(cmds, below...)
	st := &alterState{rv: n.Relation}
	for pass := 0; pass < atNumPasses; pass++ {
		for _, table := range tables {
			// An ADD COLUMN queues the constraints of its column, which come in a later pass.
			for i := 0; i < len(cmds); i++ {
				if cmds[i].pass != pass || cmds[i].relid != table && (cmds[i].relid != 0 || table != rel.OID) {
					continue
				}
				if err := atExec(ctx, x, table, cmds[i], st); err != nil {
					return err
				}
				cmds = append(cmds, st.queue...)
				st.queue = nil
			}
		}
		switch pass {
		case atPassAddConstr:
			// ATPrepAddPrimaryKey (tablecmds.c:10135), after all the explicit constraints are transformed.
			for _, pk := range st.primaryKeys {
				queue, err := primaryKeyNotNulls(ctx, x, rel.OID, pk)
				if err != nil {
					return err
				}
				cmds = append(cmds, queue...)
			}
		case atPassAlterType:
			if err := finishAlterType(ctx, x, rel.OID, st); err != nil {
				return err
			}
		}
	}
	return ownSerialSequences(ctx, x, n.Relation, st.cols)
}

// levelOrder is the partitions below the partitioned table relid in the order of find_all_inheritors (pg_inherits.c:255):
// level by level, the partitions of a table in the order of their OIDs.
func levelOrder(ctx context.Context, x *Ctx, relid uint32) ([]uint32, error) {
	queue := []uint32{relid}
	for i := 0; i < len(queue); i++ {
		parts, err := x.Tx.PartitionsOf(ctx, queue[i])
		if err != nil {
			return nil, err
		}
		for _, p := range parts {
			queue = append(queue, p.OID)
		}
	}
	return queue[1:], nil
}

// alterState is what the subcommands of one ALTER TABLE hand on: the relation's name as the statement
// gave it, the serial columns that ADD COLUMN made, whose sequences the statement then owns to them, the
// subcommands that ADD COLUMN and ADD CONSTRAINT queue for a later pass, the PRIMARY KEY constraints that
// ADD CONSTRAINT queued, and the columns that ALTER COLUMN TYPE has changed with what it analyzes again.
type alterState struct {
	rv          *nodes.RangeVar
	cols        []*column
	queue       []*atCmd
	primaryKeys []*nodes.Constraint
	changes     []*typeChange
	recheck     []uint32 // the CHECK constraints that ALTER COLUMN TYPE analyzes again
	reindex     []uint32 // the indexes whose expressions or predicate it analyzes again
}

// addColumnCmd is ATParseTransformCmd (tablecmds.c:5745) and ATExecAddColumn for one ADD COLUMN: the column
// definition is transformed when its subcommand runs, so after the checks of the relation's kind, after
// the subcommands of the earlier passes, and not for a column that IF NOT EXISTS skips.
func addColumnCmd(ctx context.Context, x *Ctx, rel *catalog.Class, cmd *nodes.AlterTableCmd, st *alterState) error {
	cd := cmd.Def.(*nodes.ColumnDef)
	if rel.IsPartition {
		return pgerr.New(pgerr.WrongObjectType, "cannot add column to a partition")
	}
	if skip, err := checkColumnNameCollision(ctx, x, rel, cd.Colname, cmd.Missing_ok); err != nil || skip {
		return err
	}
	// transformColumnDefinition (parse_utilcmd.c:591): UNIQUE, PRIMARY KEY and REFERENCES make the
	// statement add indexes and foreign keys, which come with ADD CONSTRAINT.
	var checks []*nodes.Constraint
	var nns []*notNullCon
	var ixcons, fkcons []*nodes.Constraint
	col, err := transformColumn(ctx, x, rel.Name, rel.Namespace, rel.Persistence, cd, &checks, &nns, &ixcons, &fkcons)
	if err != nil {
		return err
	}
	if i := slices.IndexFunc(nns, func(nn *notNullCon) bool { return nn.noInherit }); i >= 0 && rel.Kind == 'p' {
		return noInheritNotNullOnPartitioned()
	}
	// The sequence of a serial column is made before the column is (the statements that come before the
	// subcommand, parse_utilcmd.c:508), and owned by it after the statement (those that come after).
	rv := *st.rv
	rv.Relpersistence = rel.Persistence
	if err := createSerialSequences(ctx, x, &rv, []*column{col}); err != nil {
		return err
	}
	st.cols = append(st.cols, col)
	// The constraints of the column follow it, each in the pass of its kind (ATParseTransformCmd,
	// tablecmds.c:5782).
	for _, nn := range nns {
		st.queue = append(st.queue, &atCmd{pass: atPassColAttrs, nn: nn})
	}
	for _, ik := range ixcons {
		st.queue = append(st.queue, &atCmd{pass: atPassAddIndexConstr, ixcon: ik})
	}
	for _, ck := range checks {
		st.queue = append(st.queue, &atCmd{pass: atPassAddOtherConstr, check: ck})
	}
	for _, fk := range fkcons {
		st.queue = append(st.queue, &atCmd{pass: atPassAddOtherConstr, fk: fk})
	}
	return addColumn(ctx, x, rel, col, st.rv.Inh)
}

// atPrep is ATPrepCmd (tablecmds.c:4927) and ATSimplePermissions (:6775): the pass of the subcommand c,
// which it sets, or the error of a relation of a kind that does not accept it. A subcommand that pqlite
// does not run is 0A000. ALTER COLUMN TYPE is prepared here as well, with the expression of its USING.
// earlier are the subcommands before c, which have been prepared.
func atPrep(ctx context.Context, x *Ctx, rel *catalog.Class, c *atCmd, earlier []*atCmd, inh bool) (err error) {
	cmd := c.cmd
	t := nodes.AlterTableType(cmd.Subtype)
	if t == nodes.AT_ChangeOwner {
		c.pass = atPassMisc
		return nil
	}
	tree := rel.Kind == 'p' || rel.IsPartition
	info, ok := atInfos[t]
	if !ok {
		if tree {
			return notYet("ALTER TABLE on partitioned tables")
		}
		return unsupported()
	}
	if !info.kinds.allows(rel.Kind) {
		pe := pgerr.New(pgerr.WrongObjectType, `ALTER action %s cannot be performed on relation "%s"`, info.action, rel.Name)
		pe.Detail = notSupportedDetail(rel.Kind)
		return pe
	}
	if t == nodes.AT_AttachPartition && rel.Kind == 'I' {
		// ATExecAttachPartitionIdx is ALTER INDEX; a bound makes it ALTER TABLE, which transformPartitionCmd refuses for an index.
		if cmd.Def.(*nodes.PartitionCmd).Bound == nil {
			return notYet("ALTER INDEX ... ATTACH PARTITION")
		}
		return pgerr.New(pgerr.InvalidObjectDefinition, `"%s" is not a partitioned table`, rel.Name)
	}
	if tree && !atOnTrees[t] {
		return notYet("ALTER TABLE on partitioned tables")
	}
	c.pass = info.pass
	switch t {
	case nodes.AT_ColumnDefault:
		if cmd.Def == nil {
			c.pass = atPassDrop
		}
	case nodes.AT_SetLogged, nodes.AT_SetUnLogged:
		if slices.ContainsFunc(earlier, func(e *atCmd) bool { return e.persist != 0 }) {
			return pgerr.New(pgerr.FeatureNotSupported, "cannot change persistence setting twice")
		}
		c.persist, err = prepChangePersistence(ctx, x, rel, t == nodes.AT_SetLogged)
	case nodes.AT_AlterColumnType:
		// ATParseTransformCmd (tablecmds.c:5141) comes before ATPrepAlterColumnType: the sequence of an identity
		// column changes its type with the column (parse_utilcmd.c:3669).
		if err = alterIdentityType(ctx, x, rel, cmd); err != nil {
			return err
		}
		c.alter, err = prepAlterColumnType(ctx, x, rel, cmd, c.using, inh)
	}
	return err
}

// atExec is ATExecCmd (tablecmds.c:5271): the subcommand c, on the relation relid as the earlier ones left it.
func atExec(ctx context.Context, x *Ctx, relid uint32, c *atCmd, st *alterState) error {
	rel, err := x.Tx.Class(ctx, relid)
	if err != nil {
		return err
	}
	if rel == nil {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", relid)
	}
	switch {
	case c.check != nil && isTree(rel):
		return addCheckTree(ctx, x, rel, c.check, st.rv.Inh)
	case c.check != nil:
		return addCheck(ctx, x, rel, c.check)
	case c.nn != nil && isTree(rel):
		return addNotNullTree(ctx, x, rel, c.nn.col, c.nn.name, c.nn.noInherit, c.nn.explicit, st.rv.Inh)
	case c.nn != nil && c.nn.explicit:
		return addNotNullConstraint(ctx, x, rel, c.nn)
	case c.nn != nil:
		return setNotNull(ctx, x, rel, c.nn.col, c.nn.name, c.nn.noInherit)
	case c.ixcon != nil:
		return addIndexConstraint(ctx, x, rel, c.ixcon, st.rv.Inh)
	case c.fk != nil:
		return addForeignKeyConstraint(ctx, x, rel, c.fk)
	case c.alter != nil:
		return alterColumnType(ctx, x, rel, c.alter, st)
	}
	cmd := c.cmd
	switch nodes.AlterTableType(cmd.Subtype) {
	case nodes.AT_SetLogged, nodes.AT_SetUnLogged:
		if c.persist == 0 {
			return nil
		}
		return setPersistence(ctx, x, rel, c.persist)
	case nodes.AT_AddColumn:
		return addColumnCmd(ctx, x, rel, cmd, st)
	case nodes.AT_AddConstraint:
		return addConstraintCmd(ctx, x, rel, cmd.Def.(*nodes.Constraint), st)
	case nodes.AT_DropConstraint:
		return dropConstraint(ctx, x, rel, cmd.Name, cmd.Missing_ok, nodes.DropBehavior(cmd.Behavior), st.rv.Inh)
	case nodes.AT_ValidateConstraint:
		return validateConstraint(ctx, x, rel, cmd.Name, st.rv.Inh)
	case nodes.AT_AttachPartition:
		return attachPartition(ctx, x, rel, cmd.Def.(*nodes.PartitionCmd))
	case nodes.AT_DetachPartition, nodes.AT_DetachPartitionFinalize:
		return detachPartition(ctx, x, rel, cmd.Def.(*nodes.PartitionCmd), nodes.AlterTableType(cmd.Subtype) == nodes.AT_DetachPartitionFinalize)
	case nodes.AT_DropColumn:
		return dropColumn(ctx, x, rel, cmd.Name, cmd.Missing_ok, nodes.DropBehavior(cmd.Behavior), st.rv.Inh)
	case nodes.AT_ColumnDefault:
		return setDefault(ctx, x, rel, cmd.Name, cmd.Def)
	case nodes.AT_AddIdentity:
		return addIdentity(ctx, x, rel, cmd, st)
	case nodes.AT_SetIdentity:
		return setIdentity(ctx, x, rel, cmd)
	case nodes.AT_DropIdentity:
		return dropIdentity(ctx, x, rel, cmd)
	case nodes.AT_DropNotNull:
		if isTree(rel) {
			return dropNotNullTree(ctx, x, rel, cmd.Name, st.rv.Inh)
		}
		return dropNotNull(ctx, x, rel, cmd.Name)
	case nodes.AT_SetNotNull:
		if isTree(rel) {
			return addNotNullTree(ctx, x, rel, cmd.Name, "", false, false, st.rv.Inh)
		}
		return setNotNull(ctx, x, rel, cmd.Name, "", false)
	case nodes.AT_SetStatistics:
		return setStatistics(ctx, x, rel, cmd)
	case nodes.AT_SetOptions, nodes.AT_ResetOptions:
		return setColumnOptions(ctx, x, rel, cmd.Name, cmd.Def, nodes.AlterTableType(cmd.Subtype) == nodes.AT_ResetOptions)
	case nodes.AT_SetStorage:
		return setStorage(ctx, x, rel, cmd.Name, cmd.Def)
	case nodes.AT_SetRelOptions, nodes.AT_ResetRelOptions:
		return setRelOptions(ctx, x, rel, cmd.Def, nodes.AlterTableType(cmd.Subtype) == nodes.AT_ResetRelOptions)
	case nodes.AT_ChangeOwner:
		oid, _, err := roleSpec(ctx, x, cmd.Newowner)
		if err != nil {
			return err
		}
		return changeOwner(ctx, x, rel.OID, oid, false)
	case nodes.AT_EnableTrig:
		return enableDisableTrigger(ctx, x, rel, cmd.Name, catalog.TriggerFiresOrigin, false)
	case nodes.AT_EnableAlwaysTrig:
		return enableDisableTrigger(ctx, x, rel, cmd.Name, catalog.TriggerFiresAlways, false)
	case nodes.AT_EnableReplicaTrig:
		return enableDisableTrigger(ctx, x, rel, cmd.Name, catalog.TriggerFiresReplica, false)
	case nodes.AT_DisableTrig:
		return enableDisableTrigger(ctx, x, rel, cmd.Name, catalog.TriggerDisabled, false)
	case nodes.AT_EnableTrigAll:
		return enableDisableTrigger(ctx, x, rel, "", catalog.TriggerFiresOrigin, false)
	case nodes.AT_DisableTrigAll:
		return enableDisableTrigger(ctx, x, rel, "", catalog.TriggerDisabled, false)
	case nodes.AT_EnableTrigUser:
		return enableDisableTrigger(ctx, x, rel, "", catalog.TriggerFiresOrigin, true)
	case nodes.AT_DisableTrigUser:
		return enableDisableTrigger(ctx, x, rel, "", catalog.TriggerDisabled, true)
	}
	return unsupported()
}

// columnByName is SearchSysCacheAttName: the column of the relation relid that is called name, which may
// be a system column, or nil. A dropped column has another name, so it is never found.
func columnByName(ctx context.Context, x *Ctx, relid uint32, name string) (*catalog.Attribute, error) {
	atts, err := x.Tx.Attributes(ctx, relid)
	if err != nil {
		return nil, err
	}
	for _, a := range atts {
		if a.Name == name && !a.IsDropped {
			return a, nil
		}
	}
	for i, s := range systemColumns {
		if s.name == name {
			return &catalog.Attribute{RelID: relid, Name: name, TypeID: s.typ, Len: s.len, Num: int16(-1 - i), TypMod: -1, ByVal: s.byVal,
				Align: s.align, Storage: 'p', NotNull: true, IsLocal: true}, nil
		}
	}
	return nil, nil
}

// userColumn is columnByName for a subcommand that names a column of the relation, with the errors
// that ATExecColumnDefault (tablecmds.c:8723) and its kin give: the column must exist and must not
// be a system column.
func userColumn(ctx context.Context, x *Ctx, rel *catalog.Class, name string) (*catalog.Attribute, error) {
	a, err := columnByName(ctx, x, rel.OID, name)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, pgerr.New(pgerr.UndefinedColumn, `column "%s" of relation "%s" does not exist`, name, rel.Name)
	}
	if a.Num <= 0 {
		return nil, pgerr.New(pgerr.FeatureNotSupported, `cannot alter system column "%s"`, name)
	}
	return a, nil
}

// setDefault is ATExecColumnDefault (tablecmds.c:8723): the default of the column goes, and def, if
// there is one, becomes its default. It is cooked without the query string, as PostgreSQL does it.
func setDefault(ctx context.Context, x *Ctx, rel *catalog.Class, name string, def nodes.Node) error {
	a, err := userColumn(ctx, x, rel, name)
	if err != nil {
		return err
	}
	if a.Identity != 0 {
		pe := pgerr.New(pgerr.SyntaxError, `column "%s" of relation "%s" is an identity column`, name, rel.Name)
		if def == nil {
			pe.Hint = "Use ALTER TABLE ... ALTER COLUMN ... DROP IDENTITY instead."
		}
		return pe
	}
	if a.Generated != 0 {
		pe := pgerr.New(pgerr.SyntaxError, `column "%s" of relation "%s" is a generated column`, name, rel.Name)
		if def != nil {
			pe.Hint = "Use ALTER TABLE ... ALTER COLUMN ... SET EXPRESSION instead."
		} else {
			pe.Hint = "Use ALTER TABLE ... ALTER COLUMN ... DROP EXPRESSION instead."
		}
		return pe
	}
	// RemoveAttrDefault (heap.c:1019) with RESTRICT.
	if a.HasDef {
		ad, err := x.Tx.AttrDef(ctx, rel.OID, a.Num)
		if err != nil {
			return err
		}
		if ad == nil {
			return pgerr.New(pgerr.InternalError, `could not find attrdef tuple for attribute %d of relation %d`, a.Num, rel.OID)
		}
		if err := performMultipleDeletions(ctx, x, []catalog.ObjectAddress{{ClassID: attrDefRelationID, ObjectID: ad.OID}}, nodes.DROP_RESTRICT); err != nil {
			return err
		}
	}
	if def == nil {
		return nil
	}
	if a, err = userColumn(ctx, x, rel, name); err != nil {
		return err
	}
	return storeDefault(ctx, x, rel, a, def, "")
}

// intValue is intVal for the number of SET STATISTICS.
func intValue(n nodes.Node) (int64, bool) {
	switch n := n.(type) {
	case *nodes.Integer:
		return n.Ival, true
	case *nodes.A_Const:
		return intValue(n.Val)
	}
	return 0, false
}

// maxStatisticsTarget is MAX_STATISTICS_TARGET (pg_statistic_ext.h).
const maxStatisticsTarget = 10000

// setStatistics is ATExecSetStatistics (tablecmds.c:9505) for a column of a table; -1 is the default
// target. The columns of an index are not supported yet.
func setStatistics(ctx context.Context, x *Ctx, rel *catalog.Class, cmd *nodes.AlterTableCmd) error {
	if rel.Kind != 'i' && rel.Kind != 'I' && cmd.Name == "" {
		return pgerr.New(pgerr.FeatureNotSupported, "cannot refer to non-index column by number")
	}
	target, ok := intValue(cmd.Def)
	if !ok {
		return pgerr.New(pgerr.InternalError, "unrecognized node type %T for the statistics target", cmd.Def)
	}
	switch {
	case target < -1:
		return pgerr.New(pgerr.InvalidParameterValue, "statistics target %d is too low", target)
	case target > maxStatisticsTarget:
		target = maxStatisticsTarget
		x.warning(pgerr.InvalidParameterValue, "", "lowering statistics target to %d", target)
	}
	if rel.Kind == 'i' || rel.Kind == 'I' {
		return notYetPlural("statistics targets of index columns")
	}
	a, err := userColumn(ctx, x, rel, cmd.Name)
	if err != nil {
		return err
	}
	var v *int32
	if target != -1 {
		t := int32(target)
		v = &t
	}
	return x.Tx.SetAttStatTarget(ctx, rel.OID, a.Num, v)
}

// setStorage is ATExecSetStorage (tablecmds.c:9829) with GetAttributeStorage (:22848).
func setStorage(ctx context.Context, x *Ctx, rel *catalog.Class, name string, def nodes.Node) error {
	a, err := userColumn(ctx, x, rel, name)
	if err != nil {
		return err
	}
	mode := def.(*nodes.String).Str
	typ, err := x.Tx.Type(ctx, a.TypeID)
	if err != nil {
		return err
	}
	if typ == nil {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", a.TypeID)
	}
	var storage byte
	switch strings.ToLower(mode) {
	case "plain":
		storage = 'p'
	case "external":
		storage = 'e'
	case "extended":
		storage = 'x'
	case "main":
		storage = 'm'
	case "default":
		storage = typ.Storage
	default:
		return pgerr.New(pgerr.InvalidParameterValue, `invalid storage type "%s"`, mode)
	}
	// A type that is not TOAST-aware, which TypeIsToastable tests by its storage, has no other.
	if storage != 'p' && typ.Storage == 'p' {
		name, err := x.Analyzer().FormatType(ctx, a.TypeID)
		if err != nil {
			return err
		}
		return pgerr.New(pgerr.FeatureNotSupported, "column data type %s can only have storage PLAIN", name)
	}
	upd := *a
	upd.Storage = storage
	return x.Tx.UpdateAttribute(ctx, &upd)
}

// setColumnOptions is ATExecSetOptions (tablecmds.c:9650): the options of a column.
func setColumnOptions(ctx context.Context, x *Ctx, rel *catalog.Class, name string, def nodes.Node, isReset bool) error {
	a, err := userColumn(ctx, x, rel, name)
	if err != nil {
		return err
	}
	old, err := x.Tx.AttOptions(ctx, rel.OID, a.Num)
	if err != nil {
		return err
	}
	opts, err := transformRelOptions(old, def.(*nodes.List), isReset, false, attributeRelOpts)
	if err != nil {
		return err
	}
	return x.Tx.SetAttOptions(ctx, rel.OID, a.Num, opts)
}

// setRelOptions is ATExecSetRelOptions (tablecmds.c:17368) for a table, a partitioned table or an index of the btree access
// method. The options of a view are not supported yet.
func setRelOptions(ctx context.Context, x *Ctx, rel *catalog.Class, def nodes.Node, isReset bool) error {
	table := heapRelOpts
	switch rel.Kind {
	case 'p':
		table = nil
	case 'v':
		return notYetPlural("view options")
	case 'i', 'I':
		if rel.AM != btreeAM {
			return unsupported()
		}
		table = btreeRelOpts
	}
	opts, err := transformRelOptions(rel.Options, def.(*nodes.List), isReset, false, table)
	if err != nil {
		return err
	}
	if rel.Kind == 'p' {
		if err := noPartitionedOptions(opts); err != nil {
			return err
		}
	}
	upd := *rel
	upd.Options = opts
	return x.Tx.UpdateClass(ctx, &upd)
}

// ownedSequences are the sequences that depend on a column of the table relid by an auto or internal
// dependency (getOwnedSequences, pg_depend.c:1076; AlterSeqNamespaces, tablecmds.c:19990).
func ownedSequences(ctx context.Context, x *Ctx, relid uint32) ([]uint32, error) {
	deps, err := x.Tx.Dependents(ctx, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: relid})
	if err != nil {
		return nil, err
	}
	var seqs []uint32
	for _, d := range deps {
		if d.Obj.ClassID != relationRelationID || d.Ref.SubID == 0 || (d.Type != catalog.DepAuto && d.Type != catalog.DepInternal) {
			continue
		}
		cl, err := x.Tx.Class(ctx, d.Obj.ObjectID)
		if err != nil {
			return nil, err
		}
		if cl != nil && cl.Kind == 'S' && !slices.Contains(seqs, cl.OID) {
			seqs = append(seqs, cl.OID)
		}
	}
	return seqs, nil
}

// sequenceOwner is sequenceIsOwned (pg_depend.c:1032): the table that owns the sequence seq, by an automatic or
// internal dependency, or by an internal one only (the identity column's) if internalOnly; or 0.
func sequenceOwner(ctx context.Context, x *Ctx, seq uint32, internalOnly bool) (uint32, error) {
	deps, err := x.Tx.References(ctx, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: seq})
	if err != nil {
		return 0, err
	}
	for _, d := range deps {
		if d.Ref.ClassID == relationRelationID && d.Ref.SubID != 0 && (d.Type == catalog.DepInternal || d.Type == catalog.DepAuto && !internalOnly) {
			return d.Ref.ObjectID, nil
		}
	}
	return 0, nil
}

// changeOwner is ATExecChangeOwner (tablecmds.c:16795): the owner of the relation, of its row type and
// array type, and for a table of its indexes and of the sequences that its columns own. The role must
// exist, and no role lacks any right; pg_shdepend is not kept.
func changeOwner(ctx context.Context, x *Ctx, relid, newOwner uint32, recursing bool) error {
	cl, err := x.Tx.Class(ctx, relid)
	if err != nil {
		return err
	}
	if cl == nil {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", relid)
	}
	switch cl.Kind {
	case 'r', 'p', 'v':
	case 'I':
		if !recursing {
			pe := pgerr.New(pgerr.WrongObjectType, `cannot change owner of index "%s"`, cl.Name)
			pe.Hint = "Change the ownership of the index's table instead."
			return pe
		}
	case 'i':
		if !recursing {
			if cl.Owner != newOwner {
				x.warning(pgerr.WrongObjectType, "Change the ownership of the index's table instead.", `cannot change owner of index "%s"`, cl.Name)
			}
			newOwner = cl.Owner
		}
	case 'S':
		if !recursing && cl.Owner != newOwner {
			table, err := sequenceOwner(ctx, x, cl.OID, false)
			if err != nil {
				return err
			}
			if table != 0 {
				tbl, err := x.Tx.Class(ctx, table)
				if err != nil {
					return err
				}
				pe := pgerr.New(pgerr.FeatureNotSupported, `cannot change owner of sequence "%s"`, cl.Name)
				pe.Detail = `Sequence "` + cl.Name + `" is linked to table "` + tbl.Name + `".`
				return pe
			}
		}
	default:
		pe := pgerr.New(pgerr.WrongObjectType, `cannot change owner of relation "%s"`, cl.Name)
		pe.Detail = notSupportedDetail(cl.Kind)
		return pe
	}
	if cl.Owner == newOwner {
		return nil
	}
	upd := *cl
	upd.Owner = newOwner
	if err := x.Tx.UpdateClass(ctx, &upd); err != nil {
		return err
	}
	if cl.Type != 0 {
		// AlterTypeOwnerInternal (typecmds.c:3880): the row type and its array type.
		row, err := x.Tx.Type(ctx, cl.Type)
		if err != nil {
			return err
		}
		if row == nil {
			return pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", cl.Type)
		}
		for _, oid := range []uint32{cl.Type, row.Array} {
			if oid == 0 {
				continue
			}
			t, err := x.Tx.Type(ctx, oid)
			if err != nil {
				return err
			}
			if t == nil {
				return pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", oid)
			}
			moved := *t
			moved.Owner = newOwner
			if err := x.Tx.UpdateType(ctx, &moved); err != nil {
				return err
			}
		}
	}
	if cl.Kind != 'r' && cl.Kind != 'p' {
		return nil
	}
	idxs, err := x.Tx.IndexesOf(ctx, cl.OID)
	if err != nil {
		return err
	}
	for _, ix := range idxs {
		if err := changeOwner(ctx, x, ix.IndexRelID, newOwner, true); err != nil {
			return err
		}
	}
	seqs, err := ownedSequences(ctx, x, cl.OID)
	if err != nil {
		return err
	}
	for _, s := range seqs {
		if err := changeOwner(ctx, x, s, newOwner, true); err != nil {
			return err
		}
	}
	return nil
}
