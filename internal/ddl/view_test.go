package ddl

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// ruleOf is the ON SELECT rule of the view name in public.
func (e *env) ruleOf(name string) *catalog.Rewrite {
	e.t.Helper()
	rw, err := e.x.Tx.RewriteOf(context.Background(), e.class(name).OID)
	if err != nil || rw == nil {
		e.t.Fatalf("rule of %s: %v, %v", name, rw, err)
	}
	return rw
}

// wantViewDeps checks what the rule of a view depends on, as depList writes it.
func (e *env) wantViewDeps(view string, want ...string) {
	e.t.Helper()
	got := e.depList(catalog.ObjectAddress{ClassID: rewriteRelationID, ObjectID: e.ruleOf(view).OID})
	if !slices.Equal(got, want) {
		e.t.Errorf("dependencies of the rule of %s:\n got  %q\n want %q", view, got, want)
	}
}

// selectStar analyzes "SELECT * FROM name" and returns the query.
func (e *env) selectStar(name string) *analyze.Query {
	e.t.Helper()
	sql := "SELECT * FROM " + name
	q, err := e.analyzer().Statement(context.Background(), sql, parseOne(e.t, sql))
	if err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
	return q
}

func TestCreateViewCatalogRows(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_view_t (a integer, b text, c bigint)`)
	tag, err := e.exec(`CREATE VIEW ddl_view_v AS SELECT a, b FROM ddl_view_t WHERE a > 0`)
	if err != nil || tag != "CREATE VIEW" {
		t.Fatalf("CREATE VIEW: %q, %v", tag, err)
	}
	e.checkPhys()

	cl := e.class("ddl_view_v")
	if cl.Kind != 'v' || cl.NAtts != 2 || !cl.HasRules || cl.AM != 0 || cl.FileNode != 0 || cl.Persistence != 'p' || cl.Namespace != 2200 || cl.Owner != 10 || cl.Tablespace != 0 {
		t.Errorf("pg_class row %+v", *cl)
	}
	if n := e.scalar(`SELECT count(*) FROM sqlite_schema WHERE name = ?`, fmt.Sprintf("t%d", cl.OID)); n != "0" {
		t.Errorf("a view has no SQLite table, found %s", n)
	}

	// Two columns, and none of the system columns of a table.
	atts, err := e.x.Tx.Attributes(context.Background(), cl.OID)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range atts {
		got = append(got, fmt.Sprintf("%d %s %d notnull=%t coll=%d", a.Num, a.Name, a.TypeID, a.NotNull, a.Collation))
	}
	want := []string{fmt.Sprintf("1 a %d notnull=false coll=0", pgoid.INT4OID), fmt.Sprintf("2 b %d notnull=false coll=%d", pgoid.TEXTOID, defaultCollation)}
	if !slices.Equal(got, want) {
		t.Errorf("pg_attribute rows %q, want %q", got, want)
	}

	// The row type and the array type.
	row, err := e.x.Tx.Type(context.Background(), cl.Type)
	if err != nil || row == nil || row.Name != "ddl_view_v" || row.Typtype != 'c' || row.Relid != cl.OID || row.Array == 0 {
		t.Fatalf("row type %+v, %v", row, err)
	}
	arr, err := e.x.Tx.Type(context.Background(), row.Array)
	if err != nil || arr == nil || arr.Name != "_ddl_view_v" || arr.Elem != row.OID {
		t.Errorf("array type %+v, %v", arr, err)
	}

	// The rule: its OID comes after those of the relation and its types.
	rw := e.ruleOf("ddl_view_v")
	if rw.Name != "_RETURN" || rw.Type != '1' || rw.Enabled != 'O' || !rw.IsInstead || rw.Qual != "" || rw.Class != cl.OID {
		t.Errorf("pg_rewrite row %+v", *rw)
	}
	if !(cl.OID < row.Array && row.Array < row.OID && row.OID < rw.OID) {
		t.Errorf("OIDs: relation %d, array %d, row %d, rule %d; want them in that order", cl.OID, row.Array, row.OID, rw.OID)
	}
	n, err := analyze.UnmarshalNode(rw.Action)
	if err != nil {
		t.Fatal(err)
	}
	if q, ok := n.(*analyze.Query); !ok || len(q.RTable) != 1 || q.RTable[0].Kind != analyze.RTERelation || q.RTable[0].RelID != e.class("ddl_view_t").OID {
		t.Errorf("stored query %+v", n)
	}

	// The dependencies: the rule on the view, internal, and on the table and its columns that the
	// query uses; the view on its schema, its columns on their types, the types on the view.
	e.wantViewDeps("ddl_view_v", "i:ddl_view_v.0", "n:ddl_view_t.1", "n:ddl_view_t.2")
	if got := e.depList(catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: cl.OID}); !slices.Equal(got, []string{"n:2615/2200.0"}) {
		t.Errorf("dependencies of the view: %q", got)
	}
	// The types of the columns are pinned, so they have no rows.
	if got := e.depList(catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: cl.OID, SubID: 1}); len(got) != 0 {
		t.Errorf("dependencies of column a: %q", got)
	}
	if got := e.depList(catalog.ObjectAddress{ClassID: typeRelationID, ObjectID: row.OID}); !slices.Equal(got, []string{"i:ddl_view_v.0"}) {
		t.Errorf("dependencies of the row type: %q", got)
	}
	if got := e.depList(catalog.ObjectAddress{ClassID: typeRelationID, ObjectID: arr.OID}); !slices.Equal(got, []string{fmt.Sprintf("i:%d/%d.0", typeRelationID, row.OID)}) {
		t.Errorf("dependencies of the array type: %q", got)
	}
}

// TestViewWithWindow: the rule of a view with window functions keeps the window clause, the view depends
// on the columns that the window and its arguments use, and the view reads as a sub-select that has them.
func TestViewWithWindow(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_view_w (a integer, b text, c bigint)`)
	e.run(`CREATE VIEW ddl_view_wv AS SELECT a, rank() OVER w AS r, sum(c) OVER (PARTITION BY b ROWS 1 PRECEDING) AS s FROM ddl_view_w WINDOW w AS (ORDER BY a)`)
	n, err := analyze.UnmarshalNode(e.ruleOf("ddl_view_wv").Action)
	if err != nil {
		t.Fatal(err)
	}
	if q, ok := n.(*analyze.Query); !ok || !q.HasWindowFuncs || len(q.WindowClause) != 2 || q.WindowClause[0].Name != "w" || len(q.WindowClause[1].PartitionClause) != 1 {
		t.Errorf("stored query %+v", n)
	}
	e.wantViewDeps("ddl_view_wv", "i:ddl_view_wv.0", "n:ddl_view_w.1", "n:ddl_view_w.2", "n:ddl_view_w.3")
	if q := e.selectStar("ddl_view_wv"); len(q.RTable) != 1 || q.RTable[0].Subquery == nil || !q.RTable[0].Subquery.HasWindowFuncs {
		t.Errorf("SELECT * FROM the view: %+v", q.RTable)
	}
}

func TestCreateViewColumns(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_view_t (a integer, b text)`)
	// An unknown type becomes text; the aliases name the first columns; a table's collation is kept.
	e.run(`CREATE VIEW ddl_view_c (x, y) AS SELECT 1, 'two', 3 AS z, b FROM ddl_view_t`)
	got := e.rows(`SELECT a.attname, t.typname, a.attcollation FROM pg_attribute a JOIN pg_type t ON t.oid = a.atttypid WHERE a.attrelid = ? ORDER BY a.attnum`, int64(e.class("ddl_view_c").OID))
	want := [][]string{{"x", "int4", "0"}, {"y", "text", "100"}, {"z", "int4", "0"}, {"b", "text", "100"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("columns %v, want %v", got, want)
	}
	// A column of the target list that only an ORDER BY needs is no column of the view.
	e.run(`CREATE VIEW ddl_view_o AS SELECT a FROM ddl_view_t ORDER BY b`)
	if n := e.class("ddl_view_o").NAtts; n != 1 {
		t.Errorf("natts %d, want 1", n)
	}
	// A view in another schema, named by the search path at its creation.
	e.run(`CREATE SCHEMA ddl_view_s`)
	e.run(`CREATE VIEW ddl_view_s.v AS SELECT a FROM ddl_view_t`)
	if c := e.classIn(e.namespace("ddl_view_s").OID, "v"); c.Kind != 'v' {
		t.Errorf("relkind %c", c.Kind)
	}
}

func TestCreateViewErrors(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_view_t (a integer, b text)`)
	e.run(`CREATE VIEW ddl_view_v AS SELECT a FROM ddl_view_t`)
	e.settle()
	for _, c := range []struct{ sql, code, msg, at string }{
		{`CREATE VIEW ddl_view_v AS SELECT 1`, pgerr.DuplicateTable, `relation "ddl_view_v" already exists`, ""},
		{`CREATE VIEW ddl_view_x AS SELECT a, a FROM ddl_view_t`, pgerr.DuplicateColumn, `column "a" specified more than once`, ""},
		{`CREATE VIEW ddl_view_x (p, q, r) AS SELECT 1, 2`, pgerr.SyntaxError, `CREATE VIEW specifies more column names than columns`, ""},
		{`CREATE VIEW ddl_view_x AS SELECT nosuch FROM ddl_view_t`, pgerr.UndefinedColumn, `column "nosuch" does not exist`, "nosuch"},
		{`CREATE VIEW ddl_view_x AS SELECT * FROM ddl_view_nosuch`, pgerr.UndefinedTable, `relation "ddl_view_nosuch" does not exist`, "ddl_view_nosuch"},
		{`CREATE VIEW ddl_view_nosuch_s.x AS SELECT 1`, pgerr.InvalidSchemaName, `schema "ddl_view_nosuch_s" does not exist`, ""},
		{`CREATE VIEW ddl_view_x AS SELECT 1 AS a INTO ddl_view_y`, pgerr.FeatureNotSupported, `views must not contain SELECT INTO`, ""},
		{`CREATE UNLOGGED VIEW ddl_view_x AS SELECT 1`, pgerr.SyntaxError, `views cannot be unlogged because they do not have storage`, ""},
		{`CREATE VIEW ddl_view_x AS SELECT NULL::record`, pgerr.InvalidTableDefinition, `column "record" has pseudo-type record`, ""},
	} {
		e.wantFail(c.sql, c.code, c.msg, c.at)
		if n := e.scalar(`SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_view_x%'`); n != "0" {
			t.Errorf("%s left %s relations", c.sql, n)
		}
	}
}

func TestCreateOrReplaceView(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_view_t (a integer, b text, c bigint)`)
	e.run(`CREATE TABLE ddl_view_u (a integer, b text)`)
	e.run(`CREATE VIEW ddl_view_v AS SELECT a, b FROM ddl_view_t WHERE a > 0`)
	oldRule := e.ruleOf("ddl_view_v").OID
	oldClass := e.class("ddl_view_v")

	// A column is added, and the rule's dependencies are those of the new query.
	e.run(`CREATE OR REPLACE VIEW ddl_view_v AS SELECT a, b, c FROM ddl_view_t`)
	cl := e.class("ddl_view_v")
	if cl.OID != oldClass.OID || cl.Type != oldClass.Type || cl.NAtts != 3 || !cl.HasRules {
		t.Errorf("replaced pg_class row %+v, was %+v", *cl, *oldClass)
	}
	if rw := e.ruleOf("ddl_view_v"); rw.OID != oldRule {
		t.Errorf("rule OID %d, was %d", rw.OID, oldRule)
	}
	if n := e.scalar(`SELECT count(*) FROM pg_rewrite WHERE ev_class = ?`, int64(cl.OID)); n != "1" {
		t.Errorf("%s rules", n)
	}
	e.wantViewDeps("ddl_view_v", "i:ddl_view_v.0", "n:ddl_view_t.1", "n:ddl_view_t.2", "n:ddl_view_t.3")
	e.checkPhys()

	// The query changes to another table: nothing of the old one is left.
	e.run(`CREATE OR REPLACE VIEW ddl_view_v AS SELECT a, b, 7::bigint AS c FROM ddl_view_u`)
	e.wantViewDeps("ddl_view_v", "i:ddl_view_v.0", "n:ddl_view_u.1", "n:ddl_view_u.2")
	if _, err := e.exec(`DROP TABLE ddl_view_t`); err != nil {
		t.Errorf("DROP TABLE of a table that the view no longer uses: %v", err)
	}

	// What checkViewColumns refuses.
	e.settle()
	for _, c := range []struct{ sql, code, msg, hint string }{
		{`CREATE OR REPLACE VIEW ddl_view_v AS SELECT a, b FROM ddl_view_u`, pgerr.InvalidTableDefinition, `cannot drop columns from view`, ""},
		{`CREATE OR REPLACE VIEW ddl_view_v AS SELECT a, b, 'x' AS c FROM ddl_view_u`, pgerr.InvalidTableDefinition, `cannot change data type of view column "c" from bigint to text`, ""},
		{`CREATE OR REPLACE VIEW ddl_view_v AS SELECT b AS a, a AS b, 7::bigint AS c FROM ddl_view_u`, pgerr.InvalidTableDefinition, `cannot change data type of view column "a" from integer to text`, ""},
		{`CREATE OR REPLACE VIEW ddl_view_v AS SELECT a AS z, b, 7::bigint AS c FROM ddl_view_u`, pgerr.InvalidTableDefinition, `cannot change name of view column "a" to "z"`,
			"Use ALTER VIEW ... RENAME COLUMN ... to change name of view column instead."},
		{`CREATE OR REPLACE VIEW ddl_view_v AS SELECT a, b, 7::bigint AS c, 1 AS a FROM ddl_view_u`, pgerr.DuplicateColumn, `column "a" of relation "ddl_view_v" already exists`, ""},
		{`CREATE OR REPLACE VIEW ddl_view_u AS SELECT 1`, pgerr.WrongObjectType, `"ddl_view_u" is not a view`, ""},
	} {
		before := e.ruleOf("ddl_view_v").Action
		_, err := e.exec(c.sql)
		pe := wantErr(t, err, c.code, c.msg)
		if pe.Hint != c.hint {
			t.Errorf("%s: hint %q, want %q", c.sql, pe.Hint, c.hint)
		}
		e.end("ROLLBACK")
		e.begin()
		if e.ruleOf("ddl_view_v").Action != before {
			t.Errorf("%s changed the rule", c.sql)
		}
	}
	// A type with a typmod, in the message.
	e.run(`CREATE VIEW ddl_view_m AS SELECT 'x'::varchar(5) AS n`)
	_, err := e.exec(`CREATE OR REPLACE VIEW ddl_view_m AS SELECT 'x'::varchar(6) AS n`)
	wantErr(t, err, pgerr.InvalidTableDefinition, `cannot change data type of view column "n" from character varying(5) to character varying(6)`)
}

// OR REPLACE checks the old columns before the types of the new ones, and a new column's name before its
// type, as checkViewColumns and ATExecAddColumn (tablecmds.c:7894, 7963) do.
func TestReplaceViewCheckOrder(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE VIEW ddl_view_ro AS SELECT 1 AS a`)
	e.settle()
	for _, c := range []struct{ sql, code, msg string }{
		{`CREATE OR REPLACE VIEW ddl_view_ro AS SELECT 'x'::text AS a, NULL::record AS r`, pgerr.InvalidTableDefinition, `cannot change data type of view column "a" from integer to text`},
		{`CREATE OR REPLACE VIEW ddl_view_ro AS SELECT 1 AS a, NULL::record AS a`, pgerr.DuplicateColumn, `column "a" of relation "ddl_view_ro" already exists`},
		{`CREATE OR REPLACE VIEW ddl_view_ro AS SELECT 1 AS a, NULL::record AS r`, pgerr.InvalidTableDefinition, `column "r" has pseudo-type record`},
	} {
		_, err := e.exec(c.sql)
		wantErr(t, err, c.code, c.msg)
		e.end("ROLLBACK")
		e.begin()
	}
}

func TestDropTableWithView(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_view_t (a integer, b text)`)
	e.run(`CREATE VIEW ddl_view_v AS SELECT a FROM ddl_view_t`)
	e.run(`CREATE VIEW ddl_view_w AS SELECT a FROM ddl_view_v`)
	tab, v, w := e.ids(2200, "ddl_view_t"), e.ids(2200, "ddl_view_v"), e.ids(2200, "ddl_view_w")
	rules := e.rows(`SELECT oid FROM pg_rewrite WHERE ev_class IN (?, ?)`, int64(v.rel), int64(w.rel))
	if len(rules) != 2 {
		t.Fatalf("rules %v", rules)
	}

	e.wantDrop(`DROP TABLE ddl_view_t`, pgerr.DependentObjectsStillExist, `cannot drop table ddl_view_t because other objects depend on it`,
		"view ddl_view_v depends on table ddl_view_t\nview ddl_view_w depends on view ddl_view_v", cascadeHint)
	e.wantDrop(`DROP VIEW ddl_view_v`, pgerr.DependentObjectsStillExist, `cannot drop view ddl_view_v because other objects depend on it`,
		"view ddl_view_w depends on view ddl_view_v", cascadeHint)
	e.wantDrop(`DROP TABLE ddl_view_v`, pgerr.WrongObjectType, `"ddl_view_v" is not a table`, "", "Use DROP VIEW to remove a view.")
	e.wantDrop(`DROP VIEW ddl_view_t`, pgerr.WrongObjectType, `"ddl_view_t" is not a view`, "", "Use DROP TABLE to remove a table.")

	if _, err := e.exec(`DROP TABLE ddl_view_t CASCADE`); err != nil {
		t.Fatal(err)
	}
	e.wantNotices(`DROP TABLE ddl_view_t CASCADE`, "drop cascades to 2 other objects|drop cascades to view ddl_view_v\ndrop cascades to view ddl_view_w")
	e.wantCleanedUp("DROP TABLE CASCADE", tab, v, w)
	for _, r := range rules {
		if n := e.scalar(`SELECT count(*) FROM pg_rewrite WHERE oid = ?`, r[0]); n != "0" {
			t.Errorf("rule %s is still there", r[0])
		}
		if n := e.scalar(`SELECT count(*) FROM pg_depend WHERE classid = 2618 AND objid = ?`, r[0]); n != "0" {
			t.Errorf("dependencies of rule %s are still there", r[0])
		}
	}
}

func TestDropViewTakesItsRule(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE VIEW ddl_view_v AS SELECT 1 AS a`)
	v := e.ids(2200, "ddl_view_v")
	if tag, err := e.exec(`DROP VIEW ddl_view_v`); err != nil || tag != "DROP VIEW" {
		t.Fatalf("DROP VIEW: %q, %v", tag, err)
	}
	e.wantCleanedUp("DROP VIEW", v)
	if n := e.scalar(`SELECT count(*) FROM pg_rewrite WHERE ev_class = ?`, int64(v.rel)); n != "0" {
		t.Errorf("%s rules left", n)
	}
	if n := e.scalar(`SELECT count(*) FROM pg_depend WHERE classid = 2618`); n != "0" {
		t.Errorf("%s rule dependencies left", n)
	}
}

// R47: the column names of a view are those of pg_attribute, not those that the stored query holds.
func TestViewColumnNamesFromCatalog(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_view_t (a integer, b text)`)
	e.run(`CREATE VIEW ddl_view_v AS SELECT a, b FROM ddl_view_t`)
	e.run(`CREATE VIEW ddl_view_w (p, q) AS SELECT a, b FROM ddl_view_v`)
	// ALTER VIEW ... RENAME COLUMN is not there yet: the catalog row is renamed directly.
	cl := e.class("ddl_view_v")
	atts, err := e.x.Tx.Attributes(context.Background(), cl.OID)
	if err != nil {
		t.Fatal(err)
	}
	renamed := *atts[0]
	renamed.Name = "renamed"
	if err := e.x.Tx.UpdateAttribute(context.Background(), &renamed); err != nil {
		t.Fatal(err)
	}

	q := e.selectStar("ddl_view_v")
	if got := q.TargetList[0].ResName; got != "renamed" {
		t.Errorf("column name %q, want renamed", got)
	}
	// The origin of a column is the view, as it is before the rewriter expands it.
	if te := q.TargetList[0]; te.ResOrigTbl != cl.OID || te.ResOrigCol != 1 {
		t.Errorf("origin %d.%d, want %d.1", te.ResOrigTbl, te.ResOrigCol, cl.OID)
	}
	if rte := q.RTable[0]; rte.Kind != analyze.RTESubquery || !slices.Equal(rte.Eref.ColNames, []string{"renamed", "b"}) {
		t.Errorf("entry %+v, eref %+v", *rte, rte.Eref)
	}
	// A view inside the stored query of another gets the names too.
	q = e.selectStar("ddl_view_w")
	inner := q.RTable[0].Subquery.RTable[0]
	if inner.Kind != analyze.RTESubquery || !slices.Equal(inner.Eref.ColNames, []string{"renamed", "b"}) {
		t.Errorf("view in a view: entry %+v, eref %+v", *inner, inner.Eref)
	}
}

// R47: a query that a view gives is the caller's to change.
func TestDecodedViewQueryNotShared(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_view_t (a integer, b text)`)
	e.run(`CREATE VIEW ddl_view_v AS SELECT a, b FROM ddl_view_t WHERE a > 0`)
	first := e.selectStar("ddl_view_v")
	sub := first.RTable[0].Subquery
	sub.TargetList[0].ResName = "changed"
	sub.JoinTree.Quals = nil
	sub.RTable[0].Eref.ColNames[0] = "changed"
	sub.RTable = nil

	second := e.selectStar("ddl_view_v")
	sub = second.RTable[0].Subquery
	if sub.TargetList[0].ResName != "a" || sub.JoinTree.Quals == nil || len(sub.RTable) != 1 || sub.RTable[0].Eref.ColNames[0] != "a" {
		t.Errorf("a second use sees the changes of the first: %+v", *sub)
	}
	// What is stored has the locations of the CREATE VIEW text, which are no use in another query.
	analyze.Walk(sub.JoinTree.Quals, func(n analyze.Expr) bool {
		if v, ok := n.(*analyze.Var); ok && v.Loc != -1 {
			t.Errorf("Var location %d, want -1", v.Loc)
		}
		return true
	})
}

func TestDecodedViewQueryUnknownNode(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE VIEW ddl_view_v AS SELECT 1 AS a`)
	rw := *e.ruleOf("ddl_view_v")
	rw.Action = strings.Replace(rw.Action, "{QUERY", "{NOSUCHNODE", 1)
	if err := e.x.Tx.DeleteRewrite(context.Background(), rw.OID); err != nil {
		t.Fatal(err)
	}
	if err := e.x.Tx.InsertRewrite(context.Background(), &rw); err != nil {
		t.Fatal(err)
	}
	sql := "SELECT * FROM ddl_view_v"
	_, err := e.analyzer().Statement(context.Background(), sql, parseOne(t, sql))
	pe, ok := err.(*pgerr.Error)
	if !ok || pe.Code != pgerr.InternalError || !strings.Contains(pe.Message, `invalid stored query of view "ddl_view_v"`) {
		t.Errorf("error %v, want XX000 invalid stored query", err)
	}
}

// CREATE OR REPLACE VIEW can make a view that reads itself, directly or through another view. The
// view is refused when it is used, and DROP names the other view as a dependent.
func TestViewCycle(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE VIEW rc1 AS SELECT 1 AS a`)
	e.run(`CREATE VIEW rc2 AS SELECT a FROM rc1`)
	e.run(`CREATE OR REPLACE VIEW rc1 AS SELECT a FROM rc2`)
	e.run(`CREATE VIEW sv AS SELECT 1 AS a`)
	e.run(`CREATE OR REPLACE VIEW sv AS SELECT a FROM sv`)
	e.settle()

	for _, c := range []struct{ sql, view string }{
		{`SELECT * FROM rc1`, "rc1"},
		{`SELECT * FROM rc2`, "rc2"},
		{`SELECT * FROM sv`, "sv"},
	} {
		_, err := e.analyzer().Statement(context.Background(), c.sql, parseOne(t, c.sql))
		wantErr(t, err, pgerr.InvalidObjectDefinition, fmt.Sprintf(`infinite recursion detected in rules for relation "%s"`, c.view))
	}

	e.wantDrop(`DROP VIEW rc1`, pgerr.DependentObjectsStillExist, `cannot drop view rc1 because other objects depend on it`,
		"view rc2 depends on view rc1", cascadeHint)
	e.run(`DROP VIEW rc1 CASCADE`)
	for _, name := range []string{"rc1", "rc2"} {
		if n := e.scalar(`SELECT count(*) FROM pg_class WHERE relname = ?`, name); n != "0" {
			t.Errorf("%s is left after DROP VIEW rc1 CASCADE", name)
		}
	}
	e.run(`DROP VIEW sv`)
}

func TestViewUnsupportedForms(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_view_t (a integer)`)
	for _, c := range []struct{ sql, msg string }{
		{`CREATE VIEW ddl_view_x AS SELECT a FROM ddl_view_t WITH CHECK OPTION`, `WITH CHECK OPTION is not supported in pqlite yet`},
		{`CREATE VIEW ddl_view_x AS SELECT a FROM ddl_view_t WITH LOCAL CHECK OPTION`, `WITH CHECK OPTION is not supported in pqlite yet`},
		{`CREATE VIEW ddl_view_x WITH (security_barrier) AS SELECT a FROM ddl_view_t`, `view options are not supported in pqlite yet`},
		// The check option comes before the column names and persistence of the view, as in DefineView.
		{`CREATE VIEW ddl_view_x (p, q) AS SELECT 1 WITH CHECK OPTION`, `WITH CHECK OPTION is not supported in pqlite yet`},
		{`CREATE VIEW ddl_view_x (p, q) WITH (check_option = local) AS SELECT 1`, `WITH CHECK OPTION is not supported in pqlite yet`},
		{`CREATE UNLOGGED VIEW ddl_view_x AS SELECT 1 WITH CHECK OPTION`, `WITH CHECK OPTION is not supported in pqlite yet`},
		{`CREATE RECURSIVE VIEW ddl_view_x (n) AS SELECT 1 UNION ALL SELECT n + 1 FROM ddl_view_x WHERE n < 3`, `WITH in a view is not supported in pqlite yet`},
	} {
		_, err := e.exec(c.sql)
		wantErr(t, err, pgerr.FeatureNotSupported, c.msg)
		if n := e.scalar(`SELECT count(*) FROM pg_class WHERE relname = 'ddl_view_x'`); n != "0" {
			t.Errorf("%s left a relation", c.sql)
		}
	}
}

// The statements that CREATE VIEW needs are among those Handles takes.
func TestViewHandles(t *testing.T) {
	if !Handles(parseOne(t, `CREATE VIEW ddl_view_v AS SELECT 1`)) || !Handles(parseOne(t, `CREATE OR REPLACE VIEW ddl_view_v AS SELECT 1`)) {
		t.Error("Handles refuses CREATE VIEW")
	}
	if Handles(parseOne(t, `CREATE MATERIALIZED VIEW ddl_view_v AS SELECT 1`)) {
		t.Error("Handles takes CREATE MATERIALIZED VIEW")
	}
}
