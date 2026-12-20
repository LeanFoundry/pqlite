package ddl

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// txEnums is the EnumSource of the test: the labels as the Tx of the environment reads them.
type txEnums struct{ e *env }

func (s txEnums) Enum(oid uint32) (*pgtypes.EnumSet, error) {
	return s.e.x.Tx.Snapshot.Enum(context.Background(), oid)
}

func (s txEnums) Codec(oid uint32) (pgtypes.Type, bool, error) {
	return s.e.x.Tx.Snapshot.Codec(context.Background(), oid)
}

func (s txEnums) TypeName(oid uint32) string {
	if t, err := s.e.x.Tx.Snapshot.Type(context.Background(), oid); err == nil && t != nil {
		return t.Name
	}
	return ""
}

// labels is the labels of the enum type name with their enumsortorder, in order.
func (e *env) labels(name string) string {
	e.t.Helper()
	return fmt.Sprint(e.rows(`SELECT enumlabel, enumsortorder FROM pg_enum WHERE enumtypid = (SELECT oid FROM pg_type WHERE typname = ?) ORDER BY enumsortorder`, name))
}

// enumSet is the labels of the enum type name as the Tx reads them.
func (e *env) enumSet(name string) *pgtypes.EnumSet {
	e.t.Helper()
	rows := e.rows(`SELECT oid FROM pg_type WHERE typname = ?`, name)
	oid, err := strconv.ParseUint(rows[0][0], 10, 32)
	if err != nil {
		e.t.Fatal(err)
	}
	set, err := e.x.Tx.Snapshot.Enum(context.Background(), uint32(oid))
	if err != nil || set == nil {
		e.t.Fatalf("enum %s: %v, %v", name, set, err)
	}
	return set
}

// TestEnumCreate: CREATE TYPE AS ENUM makes the type, its array type and one pg_enum row per label.
func TestEnumCreate(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TYPE ddl_mood AS ENUM ('sad', 'ok', 'happy')`)
	e.run(`CREATE TYPE ddl_none AS ENUM ()`)
	if got, want := e.labels("ddl_mood"), "[[sad 1] [ok 2] [happy 3]]"; got != want {
		t.Errorf("labels %s, want %s", got, want)
	}
	if got, want := fmt.Sprint(e.rows(`SELECT typname, typtype, typcategory, typlen FROM pg_type WHERE typname IN ('ddl_mood', '_ddl_mood') ORDER BY typname`)), "[[_ddl_mood b A -1] [ddl_mood e E 4]]"; got != want {
		t.Errorf("pg_type %s, want %s", got, want)
	}
	if got := e.labels("ddl_none"); got != "[]" {
		t.Errorf("labels of an empty enum %s, want []", got)
	}
	if set := e.enumSet("ddl_none"); len(set.Values) != 0 {
		t.Errorf("empty enum has values %v", set.Values)
	}
	e.fails(`CREATE TYPE ddl_mood AS ENUM ('a')`, "42710", `type "ddl_mood" already exists`)
	e.fails(`CREATE TYPE ddl_dup AS ENUM ('a', 'b', 'a')`, "23505", `duplicate key value violates unique constraint "pg_enum_typid_label_index"`)
}

// TestEnumAddValue: the sortorder of a new label is the end plus one, or between its neighbours, and a label that would
// need the others renumbered is refused.
func TestEnumAddValue(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TYPE ddl_e AS ENUM ('b', 'c')`)
	e.run(`ALTER TYPE ddl_e ADD VALUE 'd'`)
	e.run(`ALTER TYPE ddl_e ADD VALUE 'a' BEFORE 'b'`)
	e.run(`ALTER TYPE ddl_e ADD VALUE 'bc' AFTER 'b'`)
	if got, want := e.labels("ddl_e"), "[[a 0] [b 1] [bc 1.5] [c 2] [d 3]]"; got != want {
		t.Errorf("labels %s, want %s", got, want)
	}
	e.run(`ALTER TYPE ddl_e ADD VALUE IF NOT EXISTS 'a'`)
	if n := e.lastNotice(); n != `NOTICE: enum label "a" already exists, skipping` {
		t.Errorf("notice %q", n)
	}
	e.fails(`ALTER TYPE ddl_e ADD VALUE 'a'`, "42710", `enum label "a" already exists`)
	e.fails(`ALTER TYPE ddl_e ADD VALUE 'x' BEFORE 'nope'`, "22023", `"nope" is not an existing enum label`)
	e.fails(`ALTER TYPE ddl_e ADD VALUE 'x' AFTER 'nope'`, "22023", `"nope" is not an existing enum label`)
	long := strings.Repeat("x", 64)
	e.fails(`ALTER TYPE ddl_e ADD VALUE '`+long+`'`, "42602", `invalid enum label "`+long+`"`)
	// Halving the gap between 'b' and 'bc' ends at the float4 that has no value between them.
	var err error
	for i := 0; i < 40 && err == nil; i++ {
		_, err = e.exec(fmt.Sprintf(`ALTER TYPE ddl_e ADD VALUE 'm%d' BEFORE 'bc'`, i))
	}
	wantErr(t, err, "0A000", `cannot add enum label "m22" between "m21" and "bc": the labels would have to be renumbered`)
}

// TestEnumRename: RENAME VALUE changes the label alone, and RENAME TO changes the name of the type.
func TestEnumRename(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TYPE ddl_r AS ENUM ('a', 'b')`)
	e.run(`ALTER TYPE ddl_r RENAME VALUE 'a' TO 'z'`)
	if got, want := e.labels("ddl_r"), "[[z 1] [b 2]]"; got != want {
		t.Errorf("labels %s, want %s", got, want)
	}
	e.fails(`ALTER TYPE ddl_r RENAME VALUE 'nope' TO 'y'`, "22023", `"nope" is not an existing enum label`)
	e.fails(`ALTER TYPE ddl_r RENAME VALUE 'z' TO 'b'`, "42710", `enum label "b" already exists`)
	e.run(`ALTER TYPE ddl_r RENAME TO ddl_r2`)
	if got, want := e.labels("ddl_r2"), "[[z 1] [b 2]]"; got != want {
		t.Errorf("labels %s, want %s", got, want)
	}
	e.fails(`ALTER TYPE _ddl_r2 RENAME TO ddl_r3`, "0A000", `cannot alter array type ddl_r2[]`)
}

// TestEnumUnsafeValue: a value that ALTER TYPE ADD VALUE made in the transaction is unsafe to read, unless its type was
// made in the same transaction (check_safe_enum_use, enum.c:67).
func TestEnumUnsafeValue(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TYPE ddl_u AS ENUM ('a')`)
	e.run(`ALTER TYPE ddl_u ADD VALUE 'b'`)
	for _, v := range e.enumSet("ddl_u").Values {
		if v.Unsafe {
			t.Errorf("%s of a type made in this transaction is unsafe", v.Label)
		}
	}
	e.settle()
	e.run(`ALTER TYPE ddl_u ADD VALUE 'c'`)
	for _, v := range e.enumSet("ddl_u").Values {
		if want := v.Label == "c"; v.Unsafe != want {
			t.Errorf("%s: unsafe %v, want %v", v.Label, v.Unsafe, want)
		}
	}
	e.settle()
	for _, v := range e.enumSet("ddl_u").Values {
		if v.Unsafe {
			t.Errorf("%s is unsafe after the commit", v.Label)
		}
	}
}

// TestEnumAlterColumnType: a CHECK that compares the column with a value of its enum type cannot stay when the column
// becomes another enum type, whose operators do not take the old type: it is analyzed again and fails, as in PostgreSQL.
func TestEnumAlterColumnType(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TYPE ddl_am AS ENUM ('sad', 'ok')`)
	e.run(`CREATE TYPE ddl_ac AS ENUM ('sad', 'ok')`)
	e.run(`CREATE TABLE ddl_at (m ddl_am CHECK (m <> 'ok'))`)
	e.run(`CREATE TABLE ddl_ai (m ddl_am)`)
	e.run(`CREATE INDEX ddl_ai_x ON ddl_ai (m) WHERE m <> 'ok'`)
	e.fails(`ALTER TABLE ddl_at ALTER COLUMN m TYPE ddl_ac USING m::text::ddl_ac`, "42883", `operator does not exist: ddl_ac <> ddl_am`)
	e.fails(`ALTER TABLE ddl_ai ALTER COLUMN m TYPE ddl_ac USING m::text::ddl_ac`, "42883", `operator does not exist: ddl_ac <> ddl_am`)
}

// TestEnumUniqueExpressionIndex: a unique index over an expression with an enum constant is made, and the key of its
// violation prints the constant with its type.
func TestEnumUniqueExpressionIndex(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TYPE ddl_xm AS ENUM ('sad', 'ok')`)
	e.run(`CREATE TABLE ddl_xt (id int, m ddl_xm)`)
	e.run(`CREATE UNIQUE INDEX ddl_xi ON ddl_xt ((m = 'ok'), id)`)
	e.run(`CREATE TABLE ddl_xu (id int, m ddl_xm)`)
	e.insertRows("ddl_xu", "c1, c2", "(1, 2.0)", "(1, 2.0)") // ok is the second label
	e.settle()
	pe := e.fails(`CREATE UNIQUE INDEX ddl_xj ON ddl_xu ((m = 'ok'), id)`, "23505", `could not create unique index "ddl_xj"`)
	if want := `Key ((m = 'ok'::ddl_xm), id)=(t, 1) is duplicated.`; pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
}

// TestEnumForeignKey: a foreign key joins columns of one enum type; two enum types are incompatible, as the one
// can_coerce_type call of ATAddForeignKeyConstraint (tablecmds.c:11055) says for both columns at once.
func TestEnumForeignKey(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TYPE ddl_fm AS ENUM ('sad', 'ok')`)
	e.run(`CREATE TYPE ddl_fc AS ENUM ('red', 'green')`)
	e.run(`CREATE TABLE ddl_fa (m ddl_fm PRIMARY KEY)`)
	e.run(`CREATE TABLE ddl_fok (m ddl_fm REFERENCES ddl_fa)`)
	pe := e.fails(`CREATE TABLE ddl_ff (c ddl_fc REFERENCES ddl_fa(m))`, "42804", `foreign key constraint "ddl_ff_c_fkey" cannot be implemented`)
	if want := `Key columns "c" of the referencing table and "m" of the referenced table are of incompatible types: ddl_fc and ddl_fm.`; pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
}

// TestCreateNameWithDatabase: a name that is qualified with the current database is the name of a schema and an object
// (DeconstructQualifiedName, namespace.c:3340), also for CREATE TYPE ... AS ENUM and CREATE FUNCTION; another database
// is refused, and so are more than three parts.
func TestCreateNameWithDatabase(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TYPE postgres.public.ddl_dbe AS ENUM ('x')`)
	e.run(`CREATE FUNCTION postgres.public.ddl_dbf() RETURNS int AS 'ddlfunc', 'f1' LANGUAGE C`)
	if n := e.scalar(`SELECT count(*) FROM pg_type WHERE typname = 'ddl_dbe' AND typnamespace = 2200`); n != "1" {
		t.Errorf("%s enum types in public", n)
	}
	if n := e.scalar(`SELECT count(*) FROM pg_proc WHERE proname = 'ddl_dbf' AND pronamespace = 2200`); n != "1" {
		t.Errorf("%s functions in public", n)
	}
	e.fails(`CREATE TYPE other.public.ddl_dbe2 AS ENUM ('x')`, "0A000", "cross-database references are not implemented: other.public.ddl_dbe2")
	e.fails(`CREATE TYPE postgres.public.x.ddl_dbe2 AS ENUM ('x')`, "42601", "improper qualified name (too many dotted names): postgres.public.x.ddl_dbe2")
}
