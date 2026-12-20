package ddl

import (
	"context"
	"fmt"
	"slices"
	"testing"

	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

func TestCreateSchema(t *testing.T) {
	e := newEnv(t)
	v0 := e.x.Tx.Version()
	tag, err := e.exec("CREATE SCHEMA ddl_s1")
	if err != nil || tag != "CREATE SCHEMA" {
		t.Fatalf("CREATE SCHEMA: %q, %v", tag, err)
	}
	ns := e.namespace("ddl_s1")
	if ns == nil || ns.Owner != 10 || ns.OID < 16384 {
		t.Fatalf("pg_namespace row %+v, want owner 10 and an OID from NewOID", ns)
	}

	// NamespaceCreate: a duplicate name.
	_, err = e.exec("CREATE SCHEMA ddl_s1")
	wantErr(t, err, "42P06", `schema "ddl_s1" already exists`)

	// IF NOT EXISTS: a NOTICE and the same tag.
	tag, err = e.exec("CREATE SCHEMA IF NOT EXISTS ddl_s1")
	if err != nil || tag != "CREATE SCHEMA" || len(e.notices) != 1 {
		t.Fatalf("IF NOT EXISTS: %q, %v, %d notices", tag, err, len(e.notices))
	}
	if n := e.notices[0]; n.Severity != "NOTICE" || n.Code != "42P06" || n.Message != `schema "ddl_s1" already exists, skipping` {
		t.Errorf("notice %+v", n)
	}

	// IsReservedName, checked before IF NOT EXISTS.
	for _, c := range [][2]string{{"CREATE SCHEMA pg_ddl", "pg_ddl"}, {"CREATE SCHEMA IF NOT EXISTS pg_catalog", "pg_catalog"}} {
		_, err = e.exec(c[0])
		pe := wantErr(t, err, "42939", `unacceptable schema name "`+c[1]+`"`)
		if pe.Detail != `The prefix "pg_" is reserved for system schemas.` {
			t.Errorf("%s: detail %q", c[0], pe.Detail)
		}
	}

	// AUTHORIZATION: the owner, and the name when none is given.
	if _, err = e.exec("CREATE SCHEMA AUTHORIZATION postgres"); err != nil {
		t.Fatal(err)
	}
	if ns := e.namespace("postgres"); ns == nil || ns.Owner != 10 {
		t.Errorf("schema named after the role: %+v", ns)
	}
	if _, err = e.exec("CREATE SCHEMA ddl_s2 AUTHORIZATION CURRENT_USER"); err != nil {
		t.Fatal(err)
	}
	if ns := e.namespace("ddl_s2"); ns == nil || ns.Owner != 10 {
		t.Errorf("owner by CURRENT_USER: %+v", ns)
	}
	_, err = e.exec("CREATE SCHEMA ddl_s3 AUTHORIZATION nosuch")
	wantErr(t, err, "42704", `role "nosuch" does not exist`)
	_, err = e.exec("CREATE SCHEMA ddl_s3 AUTHORIZATION public")
	wantErr(t, err, "42704", `role "public" does not exist`)
	if e.namespace("ddl_s3") != nil {
		t.Error("a schema was made for a role that does not exist")
	}

	// ALTER SCHEMA ... RENAME TO (RenameSchema).
	tag, err = e.exec("ALTER SCHEMA ddl_s1 RENAME TO ddl_s1b")
	if err != nil || tag != "ALTER SCHEMA" {
		t.Fatalf("RENAME: %q, %v", tag, err)
	}
	if e.namespace("ddl_s1") != nil || e.namespace("ddl_s1b") == nil || e.namespace("ddl_s1b").OID != ns.OID {
		t.Errorf("after RENAME: old %v, new %v", e.namespace("ddl_s1"), e.namespace("ddl_s1b"))
	}
	_, err = e.exec("ALTER SCHEMA nosuch RENAME TO ddl_s9")
	wantErr(t, err, "3F000", `schema "nosuch" does not exist`)
	_, err = e.exec("ALTER SCHEMA ddl_s1b RENAME TO ddl_s2")
	wantErr(t, err, "42P06", `schema "ddl_s2" already exists`)
	_, err = e.exec("ALTER SCHEMA ddl_s1b RENAME TO pg_ddl")
	wantErr(t, err, "42939", `unacceptable schema name "pg_ddl"`)

	// A view among the elements is created in the new schema.
	if _, err = e.exec("CREATE SCHEMA ddl_s4 CREATE VIEW v AS SELECT 1 AS a"); err != nil {
		t.Fatal(err)
	}
	if c := e.classIn(e.namespace("ddl_s4").OID, "v"); c.Kind != 'v' {
		t.Errorf("element view has relkind %c", c.Kind)
	}

	// ROLLBACK leaves no row and no catalog version.
	e.end("ROLLBACK")
	e.begin()
	if e.namespace("ddl_s1b") != nil || e.namespace("ddl_s2") != nil || e.namespace("postgres") != nil {
		t.Error("ROLLBACK left a schema")
	}
	if v := e.x.Tx.Version(); v != v0 {
		t.Errorf("catalog version after ROLLBACK %d, before the transaction %d", v, v0)
	}
}

// transformSchemaElements is transformCreateSchemaStmtElements (parse_utilcmd.c:4121): sequences, tables,
// views, indexes, triggers and grants, in that order, each named in the new schema.
func TestSchemaElements(t *testing.T) {
	n := parseOne(t, `CREATE SCHEMA ddl_el
		GRANT SELECT ON t TO PUBLIC
		CREATE INDEX i ON t (a)
		CREATE VIEW v AS SELECT 1
		CREATE TABLE t (a int)
		CREATE SEQUENCE s`).(*nodes.CreateSchemaStmt)
	list, err := transformSchemaElements(n.SchemaElts, "ddl_el")
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, el := range list {
		kinds = append(kinds, fmt.Sprintf("%T", el))
	}
	want := []string{"*ast.CreateSeqStmt", "*ast.CreateStmt", "*ast.ViewStmt", "*ast.IndexStmt", "*ast.GrantStmt"}
	if len(kinds) != len(want) {
		t.Fatalf("order %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("order %v, want %v", kinds, want)
		}
	}
	for _, el := range list[:4] {
		var name string
		switch el := el.(type) {
		case *nodes.CreateSeqStmt:
			name = el.Sequence.Schemaname
		case *nodes.CreateStmt:
			name = el.Relation.Schemaname
		case *nodes.ViewStmt:
			name = el.View.Schemaname
		case *nodes.IndexStmt:
			name = el.Relation.Schemaname
		}
		if name != "ddl_el" {
			t.Errorf("%T is in schema %q, want ddl_el", el, name)
		}
	}
	n = parseOne(t, "CREATE SCHEMA ddl_el CREATE TABLE other.t (a int)").(*nodes.CreateSchemaStmt)
	_, err = transformSchemaElements(n.SchemaElts, "ddl_el")
	wantErr(t, err, "42P15", "CREATE specifies a schema (other) different from the one being created (ddl_el)")
}

// The elements run with search_path set to the new schema followed by the old setting (schemacmds.c:166),
// as the schema that creates objects, and not at top level.
func TestSchemaElementPath(t *testing.T) {
	e := newEnv(t)
	if _, err := e.exec("CREATE SCHEMA ddl_p"); err != nil {
		t.Fatal(err)
	}
	oid := e.namespace("ddl_p").OID
	const catalogNS, publicNS = 11, 2200
	for _, c := range []struct {
		names []string
		want  []uint32
	}{
		{nil, []uint32{catalogNS, oid, publicNS}}, // "$user" is no schema
		{[]string{"pg_catalog", "public"}, []uint32{oid, catalogNS, publicNS}},
		{[]string{"public", "pg_catalog"}, []uint32{oid, publicNS, catalogNS}},
	} {
		e.setPath(c.names...)
		in, err := e.x.inSchema(context.Background(), "ddl_p")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(in.Path.Schemas, c.want) || in.Path.Creation != oid {
			t.Errorf("search_path %v: path %v, creation %d; want %v, %d", c.names, in.Path.Schemas, in.Path.Creation, c.want, oid)
		}
		if in.Path.Version != e.x.Tx.Version() {
			t.Errorf("path version %d, Tx version %d", in.Path.Version, e.x.Tx.Version())
		}
		if in.TopLevel || !e.x.TopLevel {
			t.Errorf("TopLevel is %v in the elements and %v in the statement; want false and true", in.TopLevel, e.x.TopLevel)
		}
		if e.x.Path.Creation == oid || e.x.Path.Pos(oid) >= 0 {
			t.Error("inSchema changed the path of the statement")
		}
	}
	// pg_temp first with no temporary schema: the new schema comes before it, so the flag that pg_temp
	// was listed first is not set (namespace.c recomputeNamespacePath).
	e.setPath("pg_temp", "public")
	in, err := e.x.inSchema(context.Background(), "ddl_p")
	if err != nil {
		t.Fatal(err)
	}
	want, err := e.x.Tx.ResolveSearchPath(context.Background(), []string{"ddl_p", "pg_temp", "public"}, "postgres", 0)
	if err != nil {
		t.Fatal(err)
	}
	if in.Path.TempMissing != want.TempMissing || in.Path.TempMissing || e.x.Path.TempMissing != true {
		t.Errorf("TempMissing %v in the elements (resolved %v), %v in the statement; want false, false, true", in.Path.TempMissing, want.TempMissing, e.x.Path.TempMissing)
	}
}
