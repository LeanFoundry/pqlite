package ddl

import (
	"context"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// commentObject is CommentObject (comment.c:41) for the objects that pqlite has: a table, view, index,
// sequence, column or constraint of a table, or a schema. The owner check is not made: every role of
// pqlite owns everything.
func commentObject(ctx context.Context, x *Ctx, n *nodes.CommentStmt) error {
	obj, err := commentAddress(ctx, x, n)
	if err != nil {
		return err
	}
	return setComment(ctx, x, obj, n.Comment)
}

// setComment is CreateComments (comment.c:144): an empty comment is no comment. It replaces the comment of the exact
// objsubid, where DeleteComments, as a DROP calls it, removes those of the columns with a SubID of 0.
func setComment(ctx context.Context, x *Ctx, obj catalog.ObjectAddress, comment string) error {
	if _, err := x.Tx.Exec(ctx, `DELETE FROM pg_description WHERE objoid = ? AND classoid = ? AND objsubid = ?`,
		int64(obj.ObjectID), int64(obj.ClassID), int64(obj.SubID)); err != nil {
		return err
	}
	if comment == "" {
		return nil
	}
	_, err := x.Tx.Exec(ctx, `INSERT INTO pg_description (objoid, classoid, objsubid, description) VALUES (?, ?, ?, ?)`,
		int64(obj.ObjectID), int64(obj.ClassID), int64(obj.SubID), comment)
	return err
}

// commentAddress is get_object_address (objectaddress.c:1073) for the objects that a comment can be on.
// For a column, with SubID 0 for the others, the relation must be of a kind that has comments on columns.
func commentAddress(ctx context.Context, x *Ctx, n *nodes.CommentStmt) (catalog.ObjectAddress, error) {
	switch n.Objtype {
	case nodes.OBJECT_SCHEMA, nodes.OBJECT_TABLE, nodes.OBJECT_VIEW, nodes.OBJECT_INDEX, nodes.OBJECT_SEQUENCE, nodes.OBJECT_COLUMN, nodes.OBJECT_TABCONSTRAINT,
		nodes.OBJECT_DOMAIN, nodes.OBJECT_DOMCONSTRAINT:
	default:
		return catalog.ObjectAddress{}, unsupported()
	}
	switch n.Objtype {
	case nodes.OBJECT_DOMAIN:
		return domainAddress(ctx, x, n.Object.(*nodes.TypeName))
	case nodes.OBJECT_DOMCONSTRAINT:
		// get_object_address_domcon (objectaddress.c:1916).
		items := n.Object.(*nodes.List).Items
		dom, err := domainAddress(ctx, x, items[0].(*nodes.TypeName))
		if err != nil {
			return catalog.ObjectAddress{}, err
		}
		con, err := domainConstraint(ctx, x, dom.ObjectID, items[1].(*nodes.String).Str)
		if err != nil {
			return catalog.ObjectAddress{}, err
		}
		return catalog.ObjectAddress{ClassID: constraintRelationID, ObjectID: con.OID}, nil
	}
	names := dropNames(n.Object)
	switch n.Objtype {
	case nodes.OBJECT_SCHEMA:
		nsp, err := x.Tx.NamespaceByName(ctx, names[0])
		if err != nil {
			return catalog.ObjectAddress{}, err
		}
		if nsp == nil {
			return catalog.ObjectAddress{}, pgerr.New(pgerr.UndefinedSchema, `schema "%s" does not exist`, names[0])
		}
		return catalog.ObjectAddress{ClassID: namespaceRelationID, ObjectID: nsp.OID}, nil
	case nodes.OBJECT_TABLE, nodes.OBJECT_VIEW, nodes.OBJECT_INDEX, nodes.OBJECT_SEQUENCE:
		// get_relation_by_qualified_name (objectaddress.c:1479).
		rv, err := rangeVarFromNameList(names)
		if err != nil {
			return catalog.ObjectAddress{}, err
		}
		cl, err := openRelation(ctx, x, rv)
		if err != nil {
			return catalog.ObjectAddress{}, err
		}
		kind, noun := byte('r'), "a table"
		switch n.Objtype {
		case nodes.OBJECT_VIEW:
			kind, noun = 'v', "a view"
		case nodes.OBJECT_INDEX:
			kind, noun = 'i', "an index"
			if cl.Kind == 'I' {
				kind = 'I'
			}
		case nodes.OBJECT_SEQUENCE:
			kind, noun = 'S', "a sequence"
		}
		if cl.Kind != kind && (n.Objtype != nodes.OBJECT_TABLE || cl.Kind != 'p') {
			return catalog.ObjectAddress{}, pgerr.New(pgerr.WrongObjectType, `"%s" is not %s`, cl.Name, noun)
		}
		return catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: cl.OID}, nil
	case nodes.OBJECT_COLUMN:
		// get_object_address_attribute (objectaddress.c:1795).
		if len(names) < 2 {
			return catalog.ObjectAddress{}, pgerr.New(pgerr.SyntaxError, "column name must be qualified")
		}
		rv, err := rangeVarFromNameList(names[:len(names)-1])
		if err != nil {
			return catalog.ObjectAddress{}, err
		}
		cl, err := openRelation(ctx, x, rv)
		if err != nil {
			return catalog.ObjectAddress{}, err
		}
		col := names[len(names)-1]
		a, err := columnByName(ctx, x, cl.OID, col)
		if err != nil {
			return catalog.ObjectAddress{}, err
		}
		if a == nil {
			return catalog.ObjectAddress{}, pgerr.New(pgerr.UndefinedColumn, `column "%s" of relation "%s" does not exist`, col, nameListToString(names[:len(names)-1]))
		}
		switch cl.Kind {
		case 'r', 'v', 'm', 'c', 'f', 'p':
		default:
			pe := pgerr.New(pgerr.WrongObjectType, `cannot set comment on relation "%s"`, cl.Name)
			pe.Detail = notSupportedDetail(cl.Kind)
			return catalog.ObjectAddress{}, pe
		}
		return catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: cl.OID, SubID: int32(a.Num)}, nil
	case nodes.OBJECT_TABCONSTRAINT:
		// get_object_address_relobject (objectaddress.c:1650).
		if len(names) < 2 {
			return catalog.ObjectAddress{}, pgerr.New(pgerr.SyntaxError, "must specify relation and object name")
		}
		rv, err := rangeVarFromNameList(names[:len(names)-1])
		if err != nil {
			return catalog.ObjectAddress{}, err
		}
		cl, err := openRelation(ctx, x, rv)
		if err != nil {
			return catalog.ObjectAddress{}, err
		}
		con, err := x.Tx.ConstraintByName(ctx, cl.OID, names[len(names)-1])
		if err != nil {
			return catalog.ObjectAddress{}, err
		}
		if con == nil {
			return catalog.ObjectAddress{}, pgerr.New(pgerr.UndefinedObject, `constraint "%s" for table "%s" does not exist`, names[len(names)-1], cl.Name)
		}
		return catalog.ObjectAddress{ClassID: constraintRelationID, ObjectID: con.OID}, nil
	}
	return catalog.ObjectAddress{}, unsupported()
}
