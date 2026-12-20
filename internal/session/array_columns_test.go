package session

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestArrayColumnsCopy: COPY FROM and COPY TO of array columns in text format, where a field is the array literal
// and a bad literal is 22P02 with the COPY CONTEXT and loads nothing.
func TestArrayColumnsCopy(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE arr_cp (id int, a int[], t text[])")
	mustFrom(t, s, "COPY arr_cp FROM STDIN", "COPY 4",
		"1\t{1,2,3}\t{a,\"b c\",NULL}\n2\t{}\t{\"x\\\\\\\\y\"}\n3\t\\N\t\\N\n4\t[0:1]={5,6}\t{{a,b},{c,d}}\n")
	if got := copyOut(t, s, "COPY arr_cp TO STDOUT", "COPY 4"); got !=
		"1\t{1,2,3}\t{a,\"b c\",NULL}\n2\t{}\t{\"x\\\\\\\\y\"}\n3\t\\N\t\\N\n4\t[0:1]={5,6}\t{{a,b},{c,d}}\n" {
		t.Errorf("COPY TO: %q", got)
	}
	if got := rowsOf(t, s, "SELECT id, a[1], t[1] FROM arr_cp WHERE id IN (1, 2) ORDER BY id"); strings.Join(got, "\n") != "1|1|a\n2|<null>|x\\y" {
		t.Errorf("after COPY FROM: %q", got)
	}
	_, err := runFrom(s, "COPY arr_cp FROM STDIN", "5\t{1,2}\t{a}\n6\t{1,x}\t{a}\n")
	wantWhere(t, err, pgerr.InvalidTextRepresentation, `invalid input syntax for type integer: "x"`, `COPY arr_cp, line 2, column a: "{1,x}"`)
	if got := cell(t, s, "SELECT count(*) FROM arr_cp"); got != "4" {
		t.Errorf("rows after the failed COPY: %s, want 4", got)
	}
}

// TestArrayColumnsRefused: what PostgreSQL does with an array column and pqlite does not do yet is 0A000 with
// a message that names it.
func TestArrayColumnsRefused(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE arr_r (id int, a int[], tags text[])")
	mustRun(t, s, "INSERT INTO arr_r VALUES (1, '{1,2}', '{x}')")
	for _, c := range [][2]string{
		{"UPDATE arr_r SET a[1] = 5", "an indirection in a target column is not supported in pqlite yet"},
		{"INSERT INTO arr_r (id, a[1]) VALUES (2, 5)", "an indirection in a target column is not supported in pqlite yet"},
		{"CREATE INDEX ON arr_r (tags)", "indexes on type text[] are not supported in pqlite yet"},
		{"CREATE TABLE arr_pk (a int[] PRIMARY KEY)", "indexes on type integer[] are not supported in pqlite yet"},
		{"CREATE TABLE arr_u (a int[] UNIQUE)", "indexes on type integer[] are not supported in pqlite yet"},
		{"CREATE TABLE arr_u (a int[], UNIQUE (a))", "indexes on type integer[] are not supported in pqlite yet"},
		{"UPDATE arr_r SET a[1:2] = '{7,8}'", "an indirection in a target column is not supported in pqlite yet"},
		{"CREATE TABLE arr_g (id int, p point[])", "type _point is not supported in pqlite yet"},
		{"CREATE TABLE arr_g (id int, r int4range[])", "type _int4range is not supported in pqlite yet"},
		{"CREATE TABLE arr_g (id int, r pg_class[])", "type _pg_class is not supported in pqlite yet"}} {
		_, err := run(s, c[0])
		if err == nil {
			t.Errorf("%s: no error, want %q", c[0], c[1])
			continue
		}
		if pe := errOf(t, err); pe.Code != pgerr.FeatureNotSupported || pe.Message != c[1] {
			t.Errorf("%s: %s %q, want 0A000 %q", c[0], pe.Code, pe.Message, c[1])
		}
	}
	if got := rowsOf(t, s, "SELECT a FROM arr_r"); strings.Join(got, "") != "{1,2}" {
		t.Errorf("after the refusals: %q", got)
	}
	// A GIN index, like every index that is not btree or hash, is a catalog row alone.
	mustRun(t, s, "CREATE INDEX arr_r_gin ON arr_r USING gin (tags)")
	mustRun(t, s, "INSERT INTO arr_r VALUES (3, '{3}', '{y,z}')")
	if got := rowsOf(t, s, "SELECT id FROM arr_r WHERE tags @> '{z}'"); strings.Join(got, "") != "3" {
		t.Errorf("with a GIN index: %q", got)
	}
}

// TestArrayColumnsAlter: ALTER COLUMN TYPE between array types converts the stored arrays, a conversion that needs
// USING is 42804, and ADD COLUMN fills the rows with the default.
func TestArrayColumnsAlter(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE arr_a (id int, a int[])")
	mustRun(t, s, "INSERT INTO arr_a VALUES (1, '{1,NULL,3}'), (2, NULL), (3, '{}')")
	mustRun(t, s, "ALTER TABLE arr_a ADD COLUMN d text[] DEFAULT '{x,y}'")
	mustRun(t, s, "ALTER TABLE arr_a ALTER COLUMN a TYPE text[]")
	if got := rowsOf(t, s, "SELECT id, a, d, pg_typeof(a) FROM arr_a ORDER BY id"); strings.Join(got, "\n") !=
		"1|{1,NULL,3}|{x,y}|text[]\n2|<null>|{x,y}|text[]\n3|{}|{x,y}|text[]" {
		t.Errorf("after ALTER: %q", got)
	}
	_, err := run(s, "ALTER TABLE arr_a ALTER COLUMN a TYPE int[]")
	wantErr(t, err, pgerr.DatatypeMismatch, `column "a" cannot be cast automatically to type integer[]`)
	mustRun(t, s, "ALTER TABLE arr_a ALTER COLUMN a TYPE int[] USING a::int[]")
	mustRun(t, s, "ALTER TABLE arr_a ALTER COLUMN a TYPE numeric(5,1)[] USING a::numeric[]")
	if got := rowsOf(t, s, "SELECT a FROM arr_a WHERE id = 1"); strings.Join(got, "") != "{1.0,NULL,3.0}" {
		t.Errorf("after the second ALTER: %q", got)
	}
}
