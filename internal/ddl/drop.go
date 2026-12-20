package ddl

import (
	"context"
	"slices"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// dropMsg is an element of dropmsgstringarray (tablecmds.c:259): what DROP says about a kind of relation.
type dropMsg struct {
	kind                                  byte
	code                                  string // the SQLSTATE of a relation that does not exist
	nonexistent, skipping, notA, dropHint string
}

var dropMsgs = []dropMsg{
	{'r', pgerr.UndefinedTable, `table "%s" does not exist`, `table "%s" does not exist, skipping`, `"%s" is not a table`, "Use DROP TABLE to remove a table."},
	{'S', pgerr.UndefinedTable, `sequence "%s" does not exist`, `sequence "%s" does not exist, skipping`, `"%s" is not a sequence`, "Use DROP SEQUENCE to remove a sequence."},
	{'v', pgerr.UndefinedTable, `view "%s" does not exist`, `view "%s" does not exist, skipping`, `"%s" is not a view`, "Use DROP VIEW to remove a view."},
	{'m', pgerr.UndefinedTable, `materialized view "%s" does not exist`, `materialized view "%s" does not exist, skipping`, `"%s" is not a materialized view`, "Use DROP MATERIALIZED VIEW to remove a materialized view."},
	{'i', pgerr.UndefinedObject, `index "%s" does not exist`, `index "%s" does not exist, skipping`, `"%s" is not an index`, "Use DROP INDEX to remove an index."},
	{'c', pgerr.UndefinedObject, `type "%s" does not exist`, `type "%s" does not exist, skipping`, `"%s" is not a type`, "Use DROP TYPE to remove a type."},
	{'f', pgerr.UndefinedObject, `foreign table "%s" does not exist`, `foreign table "%s" does not exist, skipping`, `"%s" is not a foreign table`, "Use DROP FOREIGN TABLE to remove a foreign table."},
	{'p', pgerr.UndefinedTable, `table "%s" does not exist`, `table "%s" does not exist, skipping`, `"%s" is not a table`, "Use DROP TABLE to remove a table."},
	{'I', pgerr.UndefinedObject, `index "%s" does not exist`, `index "%s" does not exist, skipping`, `"%s" is not an index`, "Use DROP INDEX to remove an index."},
}

// dropMsgOf is the element of dropMsgs for a relkind, nil for a kind with none.
func dropMsgOf(kind byte) *dropMsg {
	for i := range dropMsgs {
		if dropMsgs[i].kind == kind {
			return &dropMsgs[i]
		}
	}
	return nil
}

// dropRelkind is the relkind that RemoveRelations (tablecmds.c:1560) expects for a kind of DROP.
func dropRelkind(t nodes.ObjectType) byte {
	switch t {
	case nodes.OBJECT_TABLE:
		return 'r'
	case nodes.OBJECT_INDEX:
		return 'i'
	case nodes.OBJECT_SEQUENCE:
		return 'S'
	case nodes.OBJECT_VIEW:
		return 'v'
	case nodes.OBJECT_MATVIEW:
		return 'm'
	case nodes.OBJECT_FOREIGN_TABLE:
		return 'f'
	}
	return 0
}

// execDrop is ExecDropStmt (utility.c:2011): the relations go through removeRelations, the other
// kinds of object through removeObjects.
func execDrop(ctx context.Context, x *Ctx, n *nodes.DropStmt) error {
	switch nodes.ObjectType(n.RemoveType) {
	case nodes.OBJECT_INDEX:
		if n.Concurrent {
			if err := preventInTransactionBlock(x, "DROP INDEX CONCURRENTLY"); err != nil {
				return err
			}
		}
		return removeRelations(ctx, x, n)
	case nodes.OBJECT_TABLE, nodes.OBJECT_SEQUENCE, nodes.OBJECT_VIEW, nodes.OBJECT_MATVIEW, nodes.OBJECT_FOREIGN_TABLE:
		return removeRelations(ctx, x, n)
	}
	return removeObjects(ctx, x, n)
}

// PreventInBlock is the check of preventInTransactionBlock for the statements that have one, for a caller that
// has to make it before Exec: PostgreSQL runs it before the statement does anything, so that the error is
// 25001 whatever else would fail first. VACUUM with an option that is wrong gives that option's error first
// in PostgreSQL (ExecVacuum), which this does not.
func PreventInBlock(n nodes.Node, inBlock bool) error { return PreventIn(n, inBlock, true) }

// PreventIn is PreventInBlock for a statement that may be run by a function (topLevel false), which
// PreventInTransactionBlock refuses as well.
func PreventIn(n nodes.Node, inBlock, topLevel bool) error {
	x := &Ctx{InBlock: inBlock, TopLevel: topLevel}
	switch n := n.(type) {
	case *nodes.VacuumStmt:
		if n.IsVacuumCmd {
			return preventInTransactionBlock(x, "VACUUM")
		}
	case *nodes.IndexStmt:
		if n.Concurrent {
			return preventInTransactionBlock(x, "CREATE INDEX CONCURRENTLY")
		}
	case *nodes.DropStmt:
		if nodes.ObjectType(n.RemoveType) == nodes.OBJECT_INDEX && n.Concurrent {
			return preventInTransactionBlock(x, "DROP INDEX CONCURRENTLY")
		}
	case *nodes.AlterTableStmt:
		return preventDetachConcurrently(x, n)
	case *nodes.DiscardStmt:
		if n.Target == nodes.DISCARD_ALL {
			return preventInTransactionBlock(x, "DISCARD ALL")
		}
	case *nodes.CreateTableSpaceStmt:
		return preventInTransactionBlock(x, "CREATE TABLESPACE")
	case *nodes.DropTableSpaceStmt:
		return preventInTransactionBlock(x, "DROP TABLESPACE")
	}
	return nil
}

// preventDetachConcurrently is the check of ProcessUtility for ALTER TABLE ... DETACH PARTITION ... CONCURRENTLY (utility.c:1288),
// which comes before the table is looked up.
func preventDetachConcurrently(x *Ctx, n *nodes.AlterTableStmt) error {
	if n.Cmds == nil {
		return nil
	}
	for _, it := range n.Cmds.Items {
		if c, ok := it.(*nodes.AlterTableCmd); ok && nodes.AlterTableType(c.Subtype) == nodes.AT_DetachPartition && c.Def.(*nodes.PartitionCmd).Concurrent {
			return preventInTransactionBlock(x, "ALTER TABLE ... DETACH CONCURRENTLY")
		}
	}
	return nil
}

// preventInTransactionBlock is PreventInTransactionBlock (xact.c:3667) for the cases that pqlite has:
// a transaction block, which includes a query string of several statements, and a statement that is
// not top level.
func preventInTransactionBlock(x *Ctx, stmtType string) error {
	if x.InBlock {
		return pgerr.New(pgerr.ActiveSqlTransaction, "%s cannot run inside a transaction block", stmtType)
	}
	if !x.TopLevel {
		return pgerr.New(pgerr.ActiveSqlTransaction, "%s cannot be executed from a function", stmtType)
	}
	return nil
}

// nameListToString is NameListToString (namespace.c:3597) for a list of names.
func nameListToString(names []string) string { return strings.Join(names, ".") }

// dropNames returns the names of an element of DropStmt.Objects: a list of names, or one name.
func dropNames(obj nodes.Node) []string {
	var items []nodes.Node
	switch o := obj.(type) {
	case *nodes.List:
		items = o.Items
	default:
		items = []nodes.Node{o}
	}
	names := make([]string, len(items))
	for i, it := range items {
		names[i] = it.(*nodes.String).Str
	}
	return names
}

// rangeVarFromNameList is makeRangeVarFromNameList (namespace.c:3557).
func rangeVarFromNameList(names []string) (*nodes.RangeVar, error) {
	switch len(names) {
	case 1:
		return &nodes.RangeVar{Relname: names[0]}, nil
	case 2:
		return &nodes.RangeVar{Schemaname: names[0], Relname: names[1]}, nil
	case 3:
		return &nodes.RangeVar{Catalogname: names[0], Schemaname: names[1], Relname: names[2]}, nil
	}
	return nil, pgerr.New(pgerr.SyntaxError, "improper relation name (too many dotted names): %s", nameListToString(names))
}

// removeRelations is RemoveRelations (tablecmds.c:1560): DROP TABLE, INDEX, SEQUENCE, VIEW,
// MATERIALIZED VIEW and FOREIGN TABLE. Every name is looked up first and the relations are
// deleted in one call, so that a name that fails leaves them all, and a relation that depends on
// another one of the list is not refused.
func removeRelations(ctx context.Context, x *Ctx, n *nodes.DropStmt) error {
	var names [][]string
	if n.Objects != nil {
		for _, obj := range n.Objects.Items {
			names = append(names, dropNames(obj))
		}
	}
	// DROP INDEX CONCURRENTLY changes nothing in pqlite, whose one writer takes no weaker lock, but
	// PostgreSQL refuses what it cannot do and so does pqlite.
	if n.Concurrent {
		if len(names) != 1 {
			return pgerr.New(pgerr.FeatureNotSupported, "DROP INDEX CONCURRENTLY does not support dropping multiple objects")
		}
		if nodes.DropBehavior(n.Behavior) == nodes.DROP_CASCADE {
			return pgerr.New(pgerr.FeatureNotSupported, "DROP INDEX CONCURRENTLY does not support CASCADE")
		}
	}
	relkind := dropRelkind(nodes.ObjectType(n.RemoveType))
	if relkind == 0 {
		return pgerr.New(pgerr.InternalError, "unrecognized drop object type: %d", n.RemoveType)
	}

	var objs []catalog.ObjectAddress
	for _, name := range names {
		rv, err := rangeVarFromNameList(name)
		if err != nil {
			return err
		}
		relid, err := dropRelationID(ctx, x, rv, relkind)
		if err != nil {
			return err
		}
		if relid == 0 {
			if err := dropErrorMsgNonExistent(ctx, x, rv, relkind, n.Missing_ok); err != nil {
				return err
			}
			continue
		}
		if n.Concurrent {
			// A temporary index is not dropped in the concurrent mode (tablecmds.c:1673), so it is no error.
			cl, err := x.Tx.Class(ctx, relid)
			if err != nil {
				return err
			}
			if cl != nil && cl.Kind == 'I' && cl.Persistence != 't' {
				return pgerr.New(pgerr.FeatureNotSupported, `cannot drop partitioned index "%s" concurrently`, rv.Relname)
			}
		}
		objs = append(objs, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: relid})
	}
	return performMultipleDeletions(ctx, x, objs, nodes.DropBehavior(n.Behavior))
}

// dropRelationID is RangeVarGetRelidExtended (namespace.c:441) with RVR_MISSING_OK and
// RangeVarCallbackForDropRelation (tablecmds.c:1724) as its callback: the OID of the relation that
// rv names, of any kind, on the search path or in its schema, or 0 if there is none or its schema
// does not exist. The relation must be of the expected kind and must not be a system catalog. The
// owner check of the callback is not made: every role of pqlite owns everything.
func dropRelationID(ctx context.Context, x *Ctx, rv *nodes.RangeVar, expected byte) (uint32, error) {
	if rv.Catalogname != "" && rv.Catalogname != x.Analyzer().Database {
		return 0, pgerr.New(pgerr.FeatureNotSupported, `cross-database references are not implemented: "%s.%s.%s"`, rv.Catalogname, rv.Schemaname, rv.Relname)
	}
	if rv.Schemaname != "" {
		nsp, err := x.Tx.ExplicitNamespaceID(ctx, x.Path, rv.Schemaname)
		if err != nil || nsp == 0 {
			return 0, err
		}
	}
	relid, err := x.Tx.RelationID(ctx, x.Path, rv.Schemaname, rv.Relname)
	if err != nil || relid == 0 {
		return 0, err
	}
	cl, err := x.Tx.Class(ctx, relid)
	if err != nil || cl == nil {
		return 0, err
	}
	// A partitioned table is a table for DROP TABLE, and a partitioned index an index.
	actual := cl.Kind
	switch actual {
	case 'p':
		actual = 'r'
	case 'I':
		actual = 'i'
	}
	if actual != expected {
		return 0, dropErrorMsgWrongType(rv.Relname, cl.Kind, expected)
	}
	// IsSystemClass (catalog.c:86): a catalog relation, whose OID is below FirstUnpinnedObjectId (what
	// IsPinned tests for a relation), or a relation of the toast schema.
	if catalog.IsPinned(relationRelationID, cl.OID) || cl.Namespace == pgToastNSP {
		return 0, pgerr.New(pgerr.InsufficientPrivilege, `permission denied: "%s" is a system catalog`, rv.Relname)
	}
	return relid, nil
}

// dropErrorMsgWrongType is DropErrorMsgWrongType (tablecmds.c:1533): the error for a relation of
// the wrong kind, with a hint for the kind that was found if there is one for it.
func dropErrorMsgWrongType(relname string, wrongkind, rightkind byte) error {
	pe := pgerr.New(pgerr.WrongObjectType, dropMsgOf(rightkind).notA, relname)
	if w := dropMsgOf(wrongkind); w != nil {
		pe.Hint = w.dropHint
	}
	return pe
}

// dropErrorMsgNonExistent is DropErrorMsgNonExistent (tablecmds.c:1485): the error, or with IF EXISTS
// the NOTICE, for a relation that is not there. A schema that is not there is the better reason.
func dropErrorMsgNonExistent(ctx context.Context, x *Ctx, rv *nodes.RangeVar, rightkind byte, missingOK bool) error {
	if rv.Schemaname != "" {
		nsp, err := x.Tx.ExplicitNamespaceID(ctx, x.Path, rv.Schemaname)
		if err != nil {
			return err
		}
		if nsp == 0 {
			if !missingOK {
				return pgerr.New(pgerr.UndefinedSchema, `schema "%s" does not exist`, rv.Schemaname)
			}
			x.notice(pgerr.SuccessfulCompletion, `schema "%s" does not exist, skipping`, rv.Schemaname)
			return nil
		}
	}
	m := dropMsgOf(rightkind)
	if !missingOK {
		return pgerr.New(m.code, m.nonexistent, rv.Relname)
	}
	x.notice(pgerr.SuccessfulCompletion, m.skipping, rv.Relname)
	return nil
}

// removeObjects is RemoveObjects (dropcmds.c:53), for schemas, types and domains: every object is looked up first and
// they are deleted in one call. get_object_address (objectaddress.c:923) gives a schema or a type by name,
// and does_not_exist_skipping (dropcmds.c:243) the notice for one that is not there. The ownership
// check is not made: every role of pqlite owns everything.
func removeObjects(ctx context.Context, x *Ctx, n *nodes.DropStmt) error {
	t := nodes.ObjectType(n.RemoveType)
	if t != nodes.OBJECT_SCHEMA && t != nodes.OBJECT_TYPE && t != nodes.OBJECT_DOMAIN && t != nodes.OBJECT_TRIGGER && t != nodes.OBJECT_FUNCTION {
		return unsupported()
	}
	var objs []catalog.ObjectAddress
	if n.Objects != nil {
		for _, obj := range n.Objects.Items {
			switch t {
			case nodes.OBJECT_TYPE, nodes.OBJECT_DOMAIN:
				addr, err := dropType(ctx, x, obj, n.Missing_ok, t == nodes.OBJECT_DOMAIN)
				if err != nil {
					return err
				}
				if addr != nil {
					objs = append(objs, *addr)
				}
				continue
			case nodes.OBJECT_FUNCTION:
				addr, err := dropFunction(ctx, x, obj, n.Missing_ok)
				if err != nil {
					return err
				}
				if addr != nil {
					objs = append(objs, *addr)
				}
				continue
			}
			if t == nodes.OBJECT_TRIGGER {
				addr, err := dropTrigger(ctx, x, obj, n.Missing_ok)
				if err != nil {
					return err
				}
				if addr != nil {
					objs = append(objs, *addr)
				}
				continue
			}
			name := dropNames(obj)[0]
			nsp, err := x.Tx.NamespaceByName(ctx, name)
			if err != nil {
				return err
			}
			if nsp == nil {
				if !n.Missing_ok {
					return pgerr.New(pgerr.UndefinedSchema, `schema "%s" does not exist`, name)
				}
				x.notice(pgerr.SuccessfulCompletion, `schema "%s" does not exist, skipping`, name)
				continue
			}
			objs = append(objs, catalog.ObjectAddress{ClassID: namespaceRelationID, ObjectID: nsp.OID})
		}
	}
	return performMultipleDeletions(ctx, x, objs, nodes.DropBehavior(n.Behavior))
}

// dropType is get_object_address_type (objectaddress.c:1608) for an element of DROP TYPE or, with domain, DROP DOMAIN, which
// takes only a domain, with the notice of does_not_exist_skipping (dropcmds.c:243) for a type that is not there, or nil.
func dropType(ctx context.Context, x *Ctx, obj nodes.Node, missingOK, domain bool) (*catalog.ObjectAddress, error) {
	if _, ok := obj.(*nodes.TypeName); ok {
		// A name with modifiers or bounds: pqlite has no type to drop for it.
		return nil, unsupported()
	}
	names := dropNames(obj)
	if missingOK && len(names) >= 2 {
		// schema_does_not_exist_skipping (dropcmds.c:331)
		schema := names[len(names)-2]
		nsp, err := x.Tx.ExplicitNamespaceID(ctx, x.Path, schema)
		if err != nil {
			return nil, err
		}
		if nsp == 0 {
			x.notice(pgerr.SuccessfulCompletion, `schema "%s" does not exist, skipping`, schema)
			return nil, nil
		}
	}
	oid, err := lookupTypeNames(ctx, x, names, missingOK)
	if err != nil {
		return nil, err
	}
	if oid == 0 {
		x.notice(pgerr.SuccessfulCompletion, `type "%s" does not exist, skipping`, nameListToString(names))
		return nil, nil
	}
	if domain {
		if err := checkIsDomain(ctx, x, oid, names); err != nil {
			return nil, err
		}
	}
	return &catalog.ObjectAddress{ClassID: typeRelationID, ObjectID: oid}, nil
}

// dropFunction is LookupFuncWithArgs (parse_func.c) for DROP FUNCTION, returning the
// ObjectAddress of the resolved function or nil when missing_ok emits a NOTICE.
func dropFunction(ctx context.Context, x *Ctx, obj nodes.Node, missingOK bool) (*catalog.ObjectAddress, error) {
	owa, ok := obj.(*nodes.ObjectWithArgs)
	if !ok {
		return nil, unsupported()
	}
	names := dropNames(owa.Objname)
	var schema, funcName string
	switch len(names) {
	case 1:
		funcName = names[0]
	case 2:
		schema, funcName = names[0], names[1]
	default:
		return nil, pgerr.New(pgerr.FeatureNotSupported, "cross-database references are not implemented: %s", nameListToString(names))
	}
	var nsp uint32
	if schema != "" {
		var err error
		nsp, err = x.Tx.ExplicitNamespaceID(ctx, x.Path, schema)
		if err != nil {
			return nil, err
		}
		if nsp == 0 {
			if !missingOK {
				return nil, pgerr.New(pgerr.UndefinedSchema, `schema "%s" does not exist`, schema)
			}
			x.notice(pgerr.SuccessfulCompletion, `schema "%s" does not exist, skipping`, schema)
			return nil, nil
		}
	}

	procs, err := x.Tx.ProcsByName(ctx, funcName)
	if err != nil {
		return nil, err
	}

	if owa.ArgsUnspecified {
		var matches []*catalog.Proc
		if schema != "" {
			for _, p := range procs {
				if p.Namespace == nsp && p.Kind == 'f' {
					matches = append(matches, p)
				}
			}
		} else {
			// Every schema of the path, as FuncnameGetCandidates: a function with the argument types of one in
			// an earlier schema is hidden by it.
			for _, s := range x.Path.Schemas {
				earlier := len(matches)
				for _, p := range procs {
					if p.Namespace == s && p.Kind == 'f' && !slices.ContainsFunc(matches[:earlier], func(m *catalog.Proc) bool { return slices.Equal(m.ArgTypes, p.ArgTypes) }) {
						matches = append(matches, p)
					}
				}
			}
		}
		switch len(matches) {
		case 0:
			if !missingOK {
				return nil, pgerr.New(pgerr.UndefinedFunction, `could not find a function named "%s"`, nameListToString(names))
			}
			if err := dropFunctionSkipping(ctx, x, names, owa); err != nil {
				return nil, err
			}
			return nil, nil
		case 1:
			return &catalog.ObjectAddress{ClassID: procedureRelationID, ObjectID: matches[0].OID}, nil
		default:
			pe := pgerr.New(pgerr.AmbiguousFunction, `function name "%s" is not unique`, nameListToString(names))
			pe.Hint = "Specify the argument list to select the function unambiguously."
			return nil, pe
		}
	}

	var argTypes []uint32
	if owa.Objargs != nil {
		for _, item := range owa.Objargs.Items {
			tn, ok := item.(*nodes.TypeName)
			if !ok {
				return nil, unsupported()
			}
			typ, _, err := x.Analyzer().TypenameType(ctx, x.SQL, tn)
			if err != nil {
				if missingOK {
					if pe, isPg := err.(*pgerr.Error); isPg && (pe.Code == pgerr.UndefinedObject || pe.Code == pgerr.UndefinedSchema) {
						x.notice(pgerr.SuccessfulCompletion, "%s, skipping", pe.Message)
						return nil, nil
					}
				}
				return nil, err
			}
			argTypes = append(argTypes, typ)
		}
	}

	var found *catalog.Proc
	if schema != "" {
		for _, p := range procs {
			if p.Namespace == nsp && p.Kind == 'f' && slices.Equal(p.ArgTypes, argTypes) {
				found = p
				break
			}
		}
	} else {
		for _, s := range x.Path.Schemas {
			for _, p := range procs {
				if p.Namespace == s && p.Kind == 'f' && slices.Equal(p.ArgTypes, argTypes) {
					found = p
					break
				}
			}
			if found != nil {
				break
			}
		}
	}
	if found == nil {
		if missingOK {
			if err := dropFunctionSkipping(ctx, x, names, owa); err != nil {
				return nil, err
			}
			return nil, nil
		}
		sig, err := formatDropFuncSig(ctx, x, names, argTypes)
		if err != nil {
			return nil, err
		}
		return nil, pgerr.New(pgerr.UndefinedFunction, "function %s does not exist", sig)
	}
	return &catalog.ObjectAddress{ClassID: procedureRelationID, ObjectID: found.OID}, nil
}

// dropFunctionSkipping is does_not_exist_skipping (dropcmds.c) for a function: the name and the argument
// types as written, which are the names of the types, qualified as the parser makes them (pg_catalog.int4).
func dropFunctionSkipping(ctx context.Context, x *Ctx, names []string, owa *nodes.ObjectWithArgs) error {
	var args []string
	if owa.Objargs != nil {
		for _, item := range owa.Objargs.Items {
			tn, ok := item.(*nodes.TypeName)
			if !ok {
				return unsupported()
			}
			var s string
			if tn.Names != nil && len(tn.Names.Items) > 0 {
				var parts []string
				for _, n := range tn.Names.Items {
					parts = append(parts, n.(*nodes.String).Str)
				}
				s = nameListToString(parts)
			} else {
				var err error
				if s, err = x.Analyzer().FormatType(ctx, uint32(tn.TypeOid)); err != nil {
					return err
				}
			}
			if tn.PctType {
				s += "%TYPE"
			}
			if tn.ArrayBounds != nil && len(tn.ArrayBounds.Items) > 0 {
				s += "[]"
			}
			args = append(args, s)
		}
	}
	x.notice(pgerr.SuccessfulCompletion, "function %s(%s) does not exist, skipping", nameListToString(names), strings.Join(args, ","))
	return nil
}

// formatDropFuncSig formats "name(type1, type2)" for DROP FUNCTION error/notice messages,
// matching PostgreSQL's format_procedure_with_args (func_signature_string in parse_func.c).
func formatDropFuncSig(ctx context.Context, x *Ctx, names []string, argTypes []uint32) (string, error) {
	a := x.Analyzer()
	var b strings.Builder
	b.WriteString(nameListToString(names))
	b.WriteByte('(')
	for i, tid := range argTypes {
		if i > 0 {
			b.WriteString(", ")
		}
		tn, err := a.FormatType(ctx, tid)
		if err != nil {
			return "", err
		}
		b.WriteString(tn)
	}
	b.WriteByte(')')
	return b.String(), nil
}
