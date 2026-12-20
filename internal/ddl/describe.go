package ddl

import (
	"context"
	"slices"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// The classid of the catalogs that object addresses name.
const (
	typeRelationID       = 1247
	procedureRelationID  = 1255
	relationRelationID   = 1259
	attrDefRelationID    = 2604
	constraintRelationID = 2606
	namespaceRelationID  = 2615
	opclassRelationID    = 2616
	operatorRelationID   = 2617
	rewriteRelationID    = 2618
	triggerRelationID    = 2620
	collationRelationID  = 3456
	extensionRelationID  = 3079
)

// Describe is getObjectDescription (objectaddress.c:2912) with missing_ok false, which is how
// pqlite's callers call it (pg_describe_object, objectaddress.c:4236, passes true), for the classes that WP2.7 creates: relations and their columns,
// schemas, constraints, defaults, types and rules. Names are qualified as PostgreSQL does, by what
// the search path path shows: a relation by RelationIsVisible (namespace.c:913), a type by
// format_type_be. An object that does not exist is XX000 with the text of PostgreSQL's elog, a class
// outside the list "unsupported object class". The text is empty for a type that does not exist:
// format_type_extended returns NULL for it, and so does PostgreSQL's function.
func Describe(ctx context.Context, cat *catalog.Snapshot, path *catalog.SearchPath, o catalog.ObjectAddress) (string, error) {
	switch o.ClassID {
	case relationRelationID:
		if o.SubID == 0 {
			return relationDescription(ctx, cat, path, o.ObjectID)
		}
		// A column, not the whole relation.
		attrs, err := cat.Attributes(ctx, o.ObjectID)
		if err != nil {
			return "", err
		}
		for _, a := range attrs {
			if int32(a.Num) == o.SubID {
				rel, err := relationDescription(ctx, cat, path, o.ObjectID)
				return "column " + a.Name + " of " + rel, err
			}
		}
		return "", pgerr.New(pgerr.InternalError, "cache lookup failed for attribute %d of relation %d", o.SubID, o.ObjectID)

	case typeRelationID:
		t, err := cat.Type(ctx, o.ObjectID)
		if t == nil || err != nil {
			return "", err
		}
		name, err := (&analyze.Analyzer{Cat: cat, Path: path}).FormatType(ctx, o.ObjectID)
		if err != nil {
			return "", err
		}
		return "type " + name, nil

	case constraintRelationID:
		c, err := cat.Constraint(ctx, o.ObjectID)
		if err != nil {
			return "", err
		}
		if c == nil {
			return "", pgerr.New(pgerr.InternalError, "cache lookup failed for constraint %d", o.ObjectID)
		}
		if c.RelID == 0 {
			return "constraint " + c.Name, nil
		}
		rel, err := relationDescription(ctx, cat, path, c.RelID)
		return "constraint " + c.Name + " on " + rel, err

	case attrDefRelationID:
		def, err := cat.AttrDefByOID(ctx, o.ObjectID)
		if err != nil {
			return "", err
		}
		if def == nil {
			return "", pgerr.New(pgerr.InternalError, "could not find tuple for attrdef %d", o.ObjectID)
		}
		col, err := Describe(ctx, cat, path, catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: def.RelID, SubID: int32(def.Num)})
		return "default value for " + col, err

	case rewriteRelationID:
		r, err := cat.RewriteByOID(ctx, o.ObjectID)
		if err != nil {
			return "", err
		}
		if r == nil {
			return "", pgerr.New(pgerr.InternalError, "could not find tuple for rule %d", o.ObjectID)
		}
		rel, err := relationDescription(ctx, cat, path, r.Class)
		return "rule " + r.Name + " on " + rel, err

	case triggerRelationID:
		tr, err := cat.TriggerByOID(ctx, o.ObjectID)
		if err != nil {
			return "", err
		}
		if tr == nil {
			return "", pgerr.New(pgerr.InternalError, "could not find tuple for trigger %d", o.ObjectID)
		}
		rel, err := relationDescription(ctx, cat, path, tr.RelID)
		return "trigger " + tr.Name + " on " + rel, err

	case namespaceRelationID:
		n, err := cat.Namespace(ctx, o.ObjectID)
		if err != nil {
			return "", err
		}
		if n == nil {
			return "", pgerr.New(pgerr.InternalError, "cache lookup failed for namespace %d", o.ObjectID)
		}
		return "schema " + n.Name, nil

	case procedureRelationID:
		p, err := cat.Proc(ctx, o.ObjectID)
		if err != nil {
			return "", err
		}
		if p == nil {
			return "", pgerr.New(pgerr.InternalError, "cache lookup failed for function %d", o.ObjectID)
		}
		sig, err := formatProcSignature(ctx, cat, path, p)
		if err != nil {
			return "", err
		}
		return "function " + sig, nil

	case extensionRelationID:
		name, found, err := cat.ExtensionName(ctx, o.ObjectID)
		if err != nil {
			return "", err
		}
		if !found {
			return "", pgerr.New(pgerr.InternalError, "cache lookup failed for extension %d", o.ObjectID)
		}
		return "extension " + name, nil
	}
	return "", pgerr.New(pgerr.InternalError, "unsupported object class: %d", o.ClassID)
}

// relationDescription is getRelationDescription (objectaddress.c:4103): the kind of relation and its
// name, qualified with its schema unless the relation is visible on the search path.
func relationDescription(ctx context.Context, cat *catalog.Snapshot, path *catalog.SearchPath, relid uint32) (string, error) {
	c, err := cat.Class(ctx, relid)
	if err != nil {
		return "", err
	}
	if c == nil {
		return "", pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", relid)
	}
	// RelationIsVisible: the first relation of that name on the path is this one.
	first, err := cat.RelationID(ctx, path, "", c.Name)
	if err != nil {
		return "", err
	}
	name := analyze.QuoteIdentifier(c.Name)
	if first != relid {
		// get_namespace_name is NULL for a schema that is gone, and the name stays unqualified.
		n, err := cat.Namespace(ctx, c.Namespace)
		if err != nil {
			return "", err
		}
		if n != nil {
			name = analyze.QuoteIdentifier(n.Name) + "." + name
		}
	}
	kind := "relation"
	switch c.Kind {
	case 'r', 'p':
		kind = "table"
	case 'i', 'I':
		kind = "index"
	case 'S':
		kind = "sequence"
	case 't':
		kind = "toast table"
	case 'v':
		kind = "view"
	case 'm':
		kind = "materialized view"
	case 'c':
		kind = "composite type"
	case 'f':
		kind = "foreign table"
	}
	return kind + " " + name, nil
}

// formatProcSignature formats a pg_proc row as PostgreSQL's format_procedure does:
// schema-qualified when not visible on path, with comma-separated formatted argument types
// and no space after commas (e.g. "add2(integer,integer)").
func formatProcSignature(ctx context.Context, cat *catalog.Snapshot, path *catalog.SearchPath, p *catalog.Proc) (string, error) {
	cands, err := cat.FuncCandidates(ctx, path, "", p.Name)
	if err != nil {
		return "", err
	}
	name := analyze.QuoteIdentifier(p.Name)
	if !slices.ContainsFunc(catalog.DistinctProcs(cands), func(c *catalog.Proc) bool { return c.OID == p.OID }) {
		ns, err := cat.Namespace(ctx, p.Namespace)
		if err != nil {
			return "", err
		}
		if ns != nil {
			name = analyze.QuoteIdentifier(ns.Name) + "." + name
		}
	}
	a := &analyze.Analyzer{Cat: cat, Path: path}
	var b strings.Builder
	b.WriteString(name)
	b.WriteByte('(')
	for i, tid := range p.ArgTypes {
		if i > 0 {
			b.WriteByte(',')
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
