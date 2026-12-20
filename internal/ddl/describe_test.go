package ddl

import (
	"context"
	"fmt"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
)

// d is the rows that TestDescribe makes, through the writers of the Tx.
type d struct {
	t *testing.T
	e *env
}

func (d d) oid() uint32 {
	d.t.Helper()
	oid, err := d.e.x.Tx.NewOID(context.Background())
	if err != nil {
		d.t.Fatal(err)
	}
	return oid
}

func (d d) must(err error) {
	d.t.Helper()
	if err != nil {
		d.t.Fatal(err)
	}
}

func (d d) schema(name string) uint32 {
	d.t.Helper()
	oid, err := d.e.x.Tx.InsertNamespace(context.Background(), name, 10)
	d.must(err)
	return oid
}

// class makes a pg_class row of the kind in the schema, with the column a.
func (d d) class(nsp uint32, kind byte, name string) uint32 {
	d.t.Helper()
	ctx := context.Background()
	oid := d.oid()
	d.must(d.e.x.Tx.InsertClass(ctx, &catalog.Class{OID: oid, Name: name, Namespace: nsp, Owner: 10, Kind: kind, Persistence: 'p', NAtts: 1}))
	d.must(d.e.x.Tx.InsertAttribute(ctx, &catalog.Attribute{RelID: oid, Name: "a", TypeID: 23, Len: 4, Num: 1, TypMod: -1, ByVal: true, Align: 'i', Storage: 'p', IsLocal: true}))
	return oid
}

func (d d) typ(nsp uint32, name string) uint32 {
	d.t.Helper()
	oid := d.oid()
	d.must(d.e.x.Tx.InsertType(context.Background(), &catalog.Type{OID: oid, Name: name, Namespace: nsp, Owner: 10, Len: -1,
		Typtype: 'c', Category: 'C', IsDefined: true, Delim: ',', Align: 'd', Storage: 'x'}))
	return oid
}

// TestDescribe is getObjectDescription (objectaddress.c:2912): one row per object kind, with the
// text of PostgreSQL's format strings.
func TestDescribe(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	d := d{t, e}
	cat := e.x.Tx.Snapshot
	pub := uint32(2200)
	other := d.schema("ddl_d")
	odd := d.schema("Odd-Schema")

	describe := func(path *catalog.SearchPath, o catalog.ObjectAddress) (string, error) {
		return Describe(ctx, cat, path, o)
	}
	check := func(what string, o catalog.ObjectAddress, want string) {
		t.Helper()
		got, err := describe(e.x.Path, o)
		if err != nil || got != want {
			t.Errorf("%s: Describe = %q, %v; want %q", what, got, err, want)
		}
	}
	rel := func(oid uint32) catalog.ObjectAddress {
		return catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: oid}
	}

	// getRelationDescription: one text per relkind.
	for _, c := range []struct {
		kind byte
		want string
	}{
		{'r', "table"}, {'p', "table"}, {'i', "index"}, {'I', "index"}, {'S', "sequence"}, {'t', "toast table"},
		{'v', "view"}, {'m', "materialized view"}, {'c', "composite type"}, {'f', "foreign table"}, {'x', "relation"},
	} {
		name := fmt.Sprintf("dd_k%d", c.kind)
		check("relkind "+string(c.kind), rel(d.class(pub, c.kind, name)), c.want+" "+name)
	}

	// A schema that is not on the search path qualifies the name; quote_qualified_identifier quotes
	// both parts.
	check("not on the path", rel(d.class(other, 'r', "t_q")), "table ddl_d.t_q")
	check("quoted", rel(d.class(odd, 'v', "Mixed Case")), `view "Odd-Schema"."Mixed Case"`)

	// pg_catalog is on the path whatever the setting says.
	check("pg_catalog", rel(1259), "table pg_class")

	// RelationIsVisible: a relation of the same name earlier on the path hides it.
	shadow := d.class(pub, 'r', "pg_class")
	e.setPath("public", "pg_catalog")
	check("hidden", rel(1259), "table pg_catalog.pg_class")
	check("hiding", rel(shadow), "table pg_class")
	e.setPath("$user", "public")
	check("shadow with the default path", rel(shadow), "table public.pg_class")

	// A column: "column c of table t", the table described as above.
	tbl := d.class(pub, 'r', "dd_t")
	qtbl := d.class(other, 'r', "dd_q")
	check("column", catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: tbl, SubID: 1}, "column a of table dd_t")
	check("column, qualified", catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: qtbl, SubID: 1}, "column a of table ddl_d.dd_q")

	// A schema is named as the catalog has it, not quoted.
	check("schema", catalog.ObjectAddress{ClassID: namespaceRelationID, ObjectID: other}, "schema ddl_d")
	check("schema, odd name", catalog.ObjectAddress{ClassID: namespaceRelationID, ObjectID: odd}, "schema Odd-Schema")
	check("pg_catalog schema", catalog.ObjectAddress{ClassID: namespaceRelationID, ObjectID: 11}, "schema pg_catalog")

	// A constraint of a table, qualified or not; one of a domain has no "on".
	con := func(name string, relid, typid uint32) catalog.ObjectAddress {
		oid := d.oid()
		d.must(e.x.Tx.InsertConstraint(ctx, &catalog.Constraint{OID: oid, Name: name, Namespace: pub, Type: 'c', Enforced: true, Validated: true,
			RelID: relid, TypID: typid, IsLocal: true}))
		return catalog.ObjectAddress{ClassID: constraintRelationID, ObjectID: oid}
	}
	check("constraint", con("dd_t_a_check", tbl, 0), "constraint dd_t_a_check on table dd_t")
	check("constraint, qualified", con("dd_q_a_check", qtbl, 0), "constraint dd_q_a_check on table ddl_d.dd_q")
	check("constraint of a domain", con("dd_dom_check", 0, 1043), "constraint dd_dom_check")

	// A default value is described as its column.
	def := d.oid()
	d.must(e.x.Tx.InsertAttrDef(ctx, &catalog.AttrDef{OID: def, RelID: tbl, Num: 1, Bin: "{CONST}"}))
	check("default", catalog.ObjectAddress{ClassID: attrDefRelationID, ObjectID: def}, "default value for column a of table dd_t")
	qdef := d.oid()
	d.must(e.x.Tx.InsertAttrDef(ctx, &catalog.AttrDef{OID: qdef, RelID: qtbl, Num: 1, Bin: "{CONST}"}))
	check("default, qualified", catalog.ObjectAddress{ClassID: attrDefRelationID, ObjectID: qdef}, "default value for column a of table ddl_d.dd_q")

	// A type goes through format_type_be, as regtype output does.
	ty := func(oid uint32) catalog.ObjectAddress {
		return catalog.ObjectAddress{ClassID: typeRelationID, ObjectID: oid}
	}
	check("int4", ty(23), "type integer")
	check("array of int4", ty(1007), "type integer[]")
	check("system type, not special", ty(25), "type text")
	check("user type", ty(d.typ(pub, "dd_ty")), "type dd_ty")
	check("user type, qualified", ty(d.typ(other, "dd_ty2")), "type ddl_d.dd_ty2")
	check("user type, quoted", ty(d.typ(odd, "Dd Ty")), `type "Odd-Schema"."Dd Ty"`)
	// A type that does not exist is NULL for the format_type_extended flag, which no error follows.
	check("no such type", ty(4000000), "")

	// A rule is "rule r on <relation>"; the name is not quoted.
	view := d.class(pub, 'v', "dd_view")
	rule := d.oid()
	d.must(e.x.Tx.InsertRewrite(ctx, &catalog.Rewrite{OID: rule, Name: "_RETURN", Class: view, Type: '1', Enabled: 'O', IsInstead: true, Qual: "<>", Action: "<>"}))
	check("rule", catalog.ObjectAddress{ClassID: rewriteRelationID, ObjectID: rule}, "rule _RETURN on view dd_view")
	qview := d.class(other, 'v', "dd_qview")
	qrule := d.oid()
	d.must(e.x.Tx.InsertRewrite(ctx, &catalog.Rewrite{OID: qrule, Name: "dd rule", Class: qview, Type: '1', Enabled: 'O', IsInstead: true, Qual: "<>", Action: "<>"}))
	check("rule, qualified", catalog.ObjectAddress{ClassID: rewriteRelationID, ObjectID: qrule}, "rule dd rule on view ddl_d.dd_qview")

	// What does not exist is XX000 with the text of PostgreSQL's elog.
	const missing = 4000001
	for _, c := range []struct {
		what string
		o    catalog.ObjectAddress
		msg  string
	}{
		{"relation", rel(missing), "cache lookup failed for relation 4000001"},
		{"column of no relation", catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: missing, SubID: 1}, "cache lookup failed for attribute 1 of relation 4000001"},
		{"no such column", catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: tbl, SubID: 9}, fmt.Sprintf("cache lookup failed for attribute 9 of relation %d", tbl)},
		{"schema", catalog.ObjectAddress{ClassID: namespaceRelationID, ObjectID: missing}, "cache lookup failed for namespace 4000001"},
		{"constraint", catalog.ObjectAddress{ClassID: constraintRelationID, ObjectID: missing}, "cache lookup failed for constraint 4000001"},
		{"default", catalog.ObjectAddress{ClassID: attrDefRelationID, ObjectID: missing}, "could not find tuple for attrdef 4000001"},
		{"rule", catalog.ObjectAddress{ClassID: rewriteRelationID, ObjectID: missing}, "could not find tuple for rule 4000001"},
		{"unknown class", catalog.ObjectAddress{ClassID: 4242, ObjectID: 1}, "unsupported object class: 4242"},
	} {
		got, err := describe(e.x.Path, c.o)
		if got != "" {
			t.Errorf("%s: Describe = %q, want no text", c.what, got)
		}
		wantErr(t, err, "XX000", c.msg)
	}

	// A constraint whose table is gone fails on the table, as PG's getRelationDescription does.
	orphan := con("dd_orphan", missing, 0)
	_, err := describe(e.x.Path, orphan)
	wantErr(t, err, "XX000", "cache lookup failed for relation 4000001")
}
