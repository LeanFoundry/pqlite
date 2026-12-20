package ddl

import (
	"fmt"
	"strings"
	"testing"
)

// TestComment: COMMENT ON writes, replaces and removes the pg_description row of a table, view, index,
// sequence, column, constraint or schema, and an object that is dropped takes its comments along.
func TestComment(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE SCHEMA ddl_cm_s`)
	e.run(`CREATE TABLE ddl_cm (a int PRIMARY KEY, b text CHECK (b <> ''))`)
	e.run(`CREATE VIEW ddl_cm_v AS SELECT a FROM ddl_cm`)
	e.run(`CREATE SEQUENCE ddl_cm_q`)
	cl := e.class("ddl_cm")
	desc := func(class, obj int64, sub int) string {
		r := e.rows(`SELECT description FROM pg_description WHERE classoid = ? AND objoid = ? AND objsubid = ?`, class, obj, int64(sub))
		if len(r) == 0 {
			return "<none>"
		}
		if len(r) != 1 {
			t.Fatalf("%d comments on %d/%d/%d", len(r), class, obj, sub)
		}
		return r[0][0]
	}
	rel := func(name string) int64 { return int64(e.class(name).OID) }
	con := func(name string) int64 { return int64(e.constraints(cl.OID)[name].OID) }

	for _, sql := range []string{
		`COMMENT ON TABLE ddl_cm IS 't'`, `COMMENT ON VIEW ddl_cm_v IS 'v'`, `COMMENT ON INDEX ddl_cm_pkey IS 'i'`,
		`COMMENT ON SEQUENCE ddl_cm_q IS 'q'`, `COMMENT ON COLUMN ddl_cm.b IS 'b'`, `COMMENT ON COLUMN ddl_cm_v.a IS 'va'`,
		`COMMENT ON CONSTRAINT ddl_cm_b_check ON ddl_cm IS 'k'`, `COMMENT ON CONSTRAINT ddl_cm_pkey ON ddl_cm IS 'pk'`,
		`COMMENT ON SCHEMA ddl_cm_s IS 's'`,
	} {
		if tag, err := e.exec(sql); err != nil || tag != "COMMENT" {
			t.Fatalf("%s: %q, %v", sql, tag, err)
		}
	}
	e.checkPhys()
	for name, c := range map[string][2]string{
		"table": {desc(1259, rel("ddl_cm"), 0), "t"}, "view": {desc(1259, rel("ddl_cm_v"), 0), "v"},
		"index": {desc(1259, rel("ddl_cm_pkey"), 0), "i"}, "sequence": {desc(1259, rel("ddl_cm_q"), 0), "q"},
		"column": {desc(1259, rel("ddl_cm"), 2), "b"}, "view column": {desc(1259, rel("ddl_cm_v"), 1), "va"},
		"check": {desc(2606, con("ddl_cm_b_check"), 0), "k"}, "primary key": {desc(2606, con("ddl_cm_pkey"), 0), "pk"},
		"schema": {desc(2615, int64(e.namespace("ddl_cm_s").OID), 0), "s"},
	} {
		if c[0] != c[1] {
			t.Errorf("%s: comment %q, want %q", name, c[0], c[1])
		}
	}

	// A new comment replaces the old; an empty one or NULL removes it; the others are as they were.
	e.run(`COMMENT ON TABLE ddl_cm IS 'again'`)
	if got := desc(1259, rel("ddl_cm"), 0); got != "again" {
		t.Errorf("replaced: %q", got)
	}
	if n := e.scalar(`SELECT count(*) FROM pg_description WHERE classoid = 1259 AND objoid = ? AND objsubid = 0`, rel("ddl_cm")); n != "1" {
		t.Errorf("%s rows for the table", n)
	}
	e.run(`COMMENT ON TABLE ddl_cm IS ''`)
	e.run(`COMMENT ON COLUMN ddl_cm.b IS NULL`)
	if got := desc(1259, rel("ddl_cm"), 0) + desc(1259, rel("ddl_cm"), 2); got != "<none><none>" {
		t.Errorf("removed: %q", got)
	}
	e.run(`COMMENT ON TABLE ddl_cm IS ''`) // none to remove
	if got := desc(1259, rel("ddl_cm_v"), 0); got != "v" {
		t.Errorf("comment of the view %q", got)
	}

	// The comment of a column stays with it through a rename, and goes with a dropped column and a dropped table.
	e.run(`COMMENT ON COLUMN ddl_cm.b IS 'b2'`)
	e.run(`ALTER TABLE ddl_cm RENAME COLUMN b TO bb`)
	if got := desc(1259, rel("ddl_cm"), 2); got != "b2" {
		t.Errorf("comment after the rename %q", got)
	}
	e.run(`ALTER TABLE ddl_cm DROP COLUMN bb`)
	if got := desc(1259, rel("ddl_cm"), 2); got != "<none>" {
		t.Errorf("comment of a dropped column %q", got)
	}
	e.run(`COMMENT ON COLUMN ddl_cm.a IS 'a'`)
	e.run(`COMMENT ON TABLE ddl_cm IS 't'`)
	pk := con("ddl_cm_pkey")
	e.run(`DROP VIEW ddl_cm_v`)
	e.run(`DROP TABLE ddl_cm`)
	if n := e.scalar(`SELECT count(*) FROM pg_description WHERE (classoid = 1259 AND objoid = ?) OR (classoid = 2606 AND objoid = ?)`, int64(cl.OID), pk); n != "0" {
		t.Errorf("%s comments of a dropped table", n)
	}
	if got := desc(1259, rel("ddl_cm_q"), 0); got != "q" {
		t.Errorf("the comment of another relation: %q", got)
	}

	// Errors.
	e.run(`CREATE TABLE ddl_cm (a int PRIMARY KEY, b text)`)
	e.run(`CREATE VIEW ddl_cm_v AS SELECT a FROM ddl_cm`)
	e.fails(`COMMENT ON TABLE ddl_cm_nosuch IS 'x'`, "42P01", `relation "ddl_cm_nosuch" does not exist`)
	e.fails(`COMMENT ON TABLE ddl_cm_v IS 'x'`, "42809", `"ddl_cm_v" is not a table`)
	e.fails(`COMMENT ON VIEW ddl_cm IS 'x'`, "42809", `"ddl_cm" is not a view`)
	e.fails(`COMMENT ON INDEX ddl_cm IS 'x'`, "42809", `"ddl_cm" is not an index`)
	e.fails(`COMMENT ON SEQUENCE ddl_cm IS 'x'`, "42809", `"ddl_cm" is not a sequence`)
	e.fails(`COMMENT ON SCHEMA ddl_cm_nosuch IS 'x'`, "3F000", `schema "ddl_cm_nosuch" does not exist`)
	e.fails(`COMMENT ON COLUMN ddl_cm.nosuch IS 'x'`, "42703", `column "nosuch" of relation "ddl_cm" does not exist`)
	e.fails(`COMMENT ON COLUMN ddl_cm_nosuch.a IS 'x'`, "42P01", `relation "ddl_cm_nosuch" does not exist`)
	e.fails(`COMMENT ON CONSTRAINT nosuch ON ddl_cm IS 'x'`, "42704", `constraint "nosuch" for table "ddl_cm" does not exist`)
	pe := e.fails(`COMMENT ON COLUMN ddl_cm_pkey.a IS 'x'`, "42809", `cannot set comment on relation "ddl_cm_pkey"`)
	if !strings.HasPrefix(pe.Detail, "This operation is not supported for indexes") {
		t.Errorf("detail %q", pe.Detail)
	}
	e.fails(`COMMENT ON FUNCTION abs(int) IS 'x'`, "0A000", "this form of the statement is not supported in pqlite yet")
}

// TestCommentKeepsColumnComments: a comment on a relation replaces only the comment of the relation
// (CreateComments, comment.c:144, matches the objsubid), where a DROP removes those of its columns too.
func TestCommentKeepsColumnComments(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_ck (a int, b int)`)
	e.run(`CREATE VIEW ddl_ck_v AS SELECT a FROM ddl_ck`)
	cmts := func(name string) string {
		return fmt.Sprint(e.rows(`SELECT objsubid, description FROM pg_description WHERE classoid = 1259 AND objoid = ? ORDER BY objsubid`, int64(e.class(name).OID)))
	}
	e.run(`COMMENT ON COLUMN ddl_ck.a IS 'col'`)
	e.run(`COMMENT ON TABLE ddl_ck IS 'tab'`)
	if got := cmts("ddl_ck"); got != "[[0 tab] [1 col]]" {
		t.Errorf("comments %s", got)
	}
	e.run(`COMMENT ON TABLE ddl_ck IS 'tab2'`)
	e.run(`COMMENT ON COLUMN ddl_ck.b IS 'colb'`)
	e.run(`COMMENT ON TABLE ddl_ck IS ''`)
	if got := cmts("ddl_ck"); got != "[[1 col] [2 colb]]" {
		t.Errorf("comments after removing the table's %s", got)
	}
	e.run(`COMMENT ON COLUMN ddl_ck_v.a IS 'vcol'`)
	e.run(`COMMENT ON VIEW ddl_ck_v IS 'view'`)
	if got := cmts("ddl_ck_v"); got != "[[0 view] [1 vcol]]" {
		t.Errorf("comments of the view %s", got)
	}
}

// TestCommentPartitionedAndComposite: COMMENT ON TABLE takes a partitioned table (get_relation_by_qualified_name), and
// COMMENT ON COLUMN a column of a partitioned table or a composite type (CommentObject, comment.c:80).
func TestCommentPartitionedAndComposite(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_cp (a int) PARTITION BY LIST (a)`)
	e.run(`CREATE TYPE ddl_cp_ct AS (x int)`)
	e.run(`COMMENT ON TABLE ddl_cp IS 't'`)
	e.run(`COMMENT ON COLUMN ddl_cp.a IS 'a'`)
	e.run(`COMMENT ON COLUMN ddl_cp_ct.x IS 'x'`)
	for _, c := range []struct{ rel, sub, want string }{{"ddl_cp", "0", "t"}, {"ddl_cp", "1", "a"}, {"ddl_cp_ct", "1", "x"}} {
		if got := e.scalar(`SELECT description FROM pg_description WHERE classoid = 1259 AND objoid = ? AND objsubid = ?`, int64(e.class(c.rel).OID), c.sub); got != c.want {
			t.Errorf("comment of %s/%s %q, want %q", c.rel, c.sub, got, c.want)
		}
	}
	e.fails(`COMMENT ON VIEW ddl_cp IS 'x'`, "42809", `"ddl_cp" is not a view`)
	ct, p := int64(e.class("ddl_cp_ct").OID), int64(e.class("ddl_cp").OID)
	e.run(`DROP TYPE ddl_cp_ct`)
	e.run(`DROP TABLE ddl_cp`)
	if n := e.scalar(`SELECT count(*) FROM pg_description WHERE classoid = 1259 AND objoid IN (?, ?)`, ct, p); n != "0" {
		t.Errorf("%s comments of the dropped relations", n)
	}
}
