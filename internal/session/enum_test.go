package session

import (
	"context"
	"strconv"
	"strings"
	"testing"
)

// TestEnumRenameValue: RENAME VALUE changes what a stored value prints and what a literal means, at once, for a plan
// that was made before it, and no row is rewritten.
func TestEnumRenameValue(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TYPE enum_a AS ENUM ('x', 'y', 'z')")
	mustRun(t, s, "CREATE TABLE enum_t (id int PRIMARY KEY, v enum_a)")
	mustRun(t, s, "INSERT INTO enum_t VALUES (1, 'y'), (2, 'x')")
	const q = "SELECT id, v FROM enum_t WHERE v = 'y'"
	if got := strings.Join(rowsOf(t, s, q), ";"); got != "1|y" {
		t.Fatalf("before: %s", got)
	}
	mustRun(t, s, "ALTER TYPE enum_a RENAME VALUE 'y' TO 'why'")
	if got := strings.Join(rowsOf(t, s, "SELECT id, v FROM enum_t WHERE v = 'why'"), ";"); got != "1|why" {
		t.Errorf("after: %s", got)
	}
	_, err := run(s, q)
	wantErr(t, err, "22P02", `invalid input value for enum enum_a: "y"`)
}

// TestEnumUnsafeUse: a value added in a transaction cannot be used in it, and can once it is committed; a type made in
// the transaction has no such limit.
func TestEnumUnsafeUse(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TYPE enum_u AS ENUM ('a')")
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "SELECT 'a'::enum_u") // the labels are read before the value is added
	mustRun(t, s, "ALTER TYPE enum_u ADD VALUE 'b'")
	_, err := run(s, "SELECT 'b'::enum_u")
	pe := wantErr(t, err, "55P04", `unsafe use of new value "b" of enum type enum_u`)
	if pe.Hint != "New enum values must be committed before they can be used." {
		t.Errorf("hint %q", pe.Hint)
	}
	mustRun(t, s, "ROLLBACK")
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "CREATE TYPE enum_v AS ENUM ('a')")
	mustRun(t, s, "ALTER TYPE enum_v ADD VALUE 'b'")
	if got := rowsOf(t, s, "SELECT 'b'::enum_v"); len(got) != 1 || got[0] != "b" {
		t.Errorf("new type: %v", got)
	}
	mustRun(t, s, "COMMIT")
	mustRun(t, s, "ALTER TYPE enum_u ADD VALUE 'b'")
	if got := rowsOf(t, s, "SELECT 'b'::enum_u"); len(got) != 1 || got[0] != "b" {
		t.Errorf("after the commit: %v", got)
	}
}

// TestEnumBind: a parameter of an enum type is read from its text and sent as its label.
func TestEnumBind(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TYPE enum_b AS ENUM ('p', 'q')")
	oid, err := strconv.ParseUint(rowsOf(t, s, "SELECT oid FROM pg_type WHERE typname = 'enum_b'")[0], 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	mustParse(t, s, "e", "SELECT $1", uint32(oid))
	ctx := context.Background()
	if err := s.Bind(ctx, "", "e", nil, [][]byte{[]byte("q")}, nil); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if rows, _ := rowsAndTag(t, mustExec(t, s, "")); len(rows) != 1 || rows[0] != "q" {
		t.Errorf("rows %q", rows)
	}
	err = s.Bind(ctx, "", "e", nil, [][]byte{[]byte("nope")}, nil)
	wantErr(t, err, "22P02", `invalid input value for enum enum_b: "nope"`)
}

// TestEnumUniqueExpression: the key of a violation of a unique index over an expression prints the enum constant.
func TestEnumUniqueExpression(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TYPE enum_x AS ENUM ('no', 'yes')")
	mustRun(t, s, "CREATE TABLE enum_xt (id int, m enum_x)")
	mustRun(t, s, "CREATE UNIQUE INDEX enum_xi ON enum_xt ((m = 'yes'), id)")
	mustRun(t, s, "INSERT INTO enum_xt VALUES (1, 'yes')")
	_, err := run(s, "INSERT INTO enum_xt VALUES (1, 'yes')")
	pe := wantErr(t, err, "23505", `duplicate key value violates unique constraint "enum_xi"`)
	if want := `Key ((m = 'yes'::enum_x), id)=(t, 1) already exists.`; pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
}

// TestEnumArrayCompare: arrays of an enum type compare, order, group and de-duplicate as arrays of int do, by the
// order of the labels.
func TestEnumArrayCompare(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TYPE enum_c AS ENUM ('a', 'b', 'c')")
	mustRun(t, s, "CREATE TABLE enum_ct (id int PRIMARY KEY, v enum_c[])")
	mustRun(t, s, "INSERT INTO enum_ct VALUES (1, '{c}'), (2, '{a,b}'), (3, '{a}'), (4, '{a,b}'), (5, NULL)")
	for q, want := range map[string]string{
		"SELECT '{b}'::enum_c[] = '{b}'::enum_c[], '{b}'::enum_c[] <> '{b}'::enum_c[], '{a}'::enum_c[] < '{b}'::enum_c[]": "t|f|t",
		"SELECT '{b}'::enum_c[] IN ('{a}', '{b}')":              "t",
		"SELECT id FROM enum_ct WHERE v = '{a,b}' ORDER BY id":  "2;4",
		"SELECT id FROM enum_ct ORDER BY v, id":                 "3;2;4;1;5",
		"SELECT id FROM enum_ct ORDER BY v DESC, id":            "5;1;2;4;3",
		"SELECT v, count(*) FROM enum_ct GROUP BY v ORDER BY v": "{a}|1;{a,b}|2;{c}|1;<null>|1",
		"SELECT DISTINCT v FROM enum_ct ORDER BY v":             "{a};{a,b};{c};<null>",
	} {
		if got := strings.Join(rowsOf(t, s, q), ";"); got != want {
			t.Errorf("%s:\n got  %s\n want %s", q, got, want)
		}
	}
}

// TestEnumBindMany: several parameters of enum types, an array of one and a reg* name are read in one Bind.
func TestEnumBindMany(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TYPE enum_m AS ENUM ('p', 'q')")
	oid := func(name string) uint32 {
		n, err := strconv.ParseUint(rowsOf(t, s, "SELECT oid FROM pg_type WHERE typname = '"+name+"'")[0], 10, 32)
		if err != nil {
			t.Fatal(err)
		}
		return uint32(n)
	}
	mustParse(t, s, "m", "SELECT $1, $2, $3, $4::text", oid("enum_m"), oid("enum_m"), oid("_enum_m"), 2205)
	err := s.Bind(context.Background(), "", "m", nil, [][]byte{[]byte("q"), []byte("p"), []byte("{p,q}"), []byte("pg_class")}, nil)
	if err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if rows, _ := rowsAndTag(t, mustExec(t, s, "")); len(rows) != 1 || rows[0] != "q|p|{p,q}|pg_class" {
		t.Errorf("rows %q", rows)
	}
}
