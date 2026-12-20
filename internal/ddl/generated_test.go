package ddl

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
)

// attrDefDeps is the pg_depend rows of the pg_attrdef row of column num of the table as type and column
// ("i3", "n2"), sorted.
func (e *env) attrDefDeps(table string, num int16) string {
	e.t.Helper()
	ad, err := e.x.Tx.AttrDef(context.Background(), e.class(table).OID, num)
	if err != nil || ad == nil {
		e.t.Fatalf("pg_attrdef row of %s.%d: %v, %v", table, num, ad, err)
	}
	return e.relDeps(catalog.ObjectAddress{ClassID: attrDefRelationID, ObjectID: ad.OID})
}

// schemaText is the text of the SQLite table of the table.
func (e *env) schemaText(table string) string {
	e.t.Helper()
	return e.scalar(`SELECT sql FROM sqlite_schema WHERE name = ?`, e.phys(table))
}

// TestGeneratedCreate: CREATE TABLE with STORED generated columns (cookDefault, heap.c:3717; transformColumnDefinition,
// parse_utilcmd.c:880) and the shapes that tests/golden/ddl/generated.sql runs.
func TestGeneratedCreate(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_g1 (id int, data text, hash text GENERATED ALWAYS AS (md5(data)) STORED, low text GENERATED ALWAYS AS (lower(data)) STORED NOT NULL)`)
	e.run(`CREATE TABLE ddl_g2 (id int, j jsonb, k text GENERATED ALWAYS AS (CASE WHEN jsonb_typeof(j) = 'object' THEN j #>> '{a}' ELSE NULL END) STORED,
		n numeric GENERATED ALWAYS AS (id::numeric / 3) STORED)`)
	e.run(`CREATE TABLE ddl_g3 (id int, a int GENERATED ALWAYS AS (id) STORED CHECK (a > 0), PRIMARY KEY (id), UNIQUE (a))`)

	for _, c := range []struct{ sql, want string }{
		{`SELECT c.relname, a.attname, a.attgenerated, a.atthasdef, a.attnotnull FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid
			WHERE c.relname = 'ddl_g1' AND a.attnum > 0 ORDER BY a.attnum`, "[[ddl_g1 id  0 0] [ddl_g1 data  0 0] [ddl_g1 hash s 1 0] [ddl_g1 low s 1 1]]"},
		{`SELECT count(*) FROM pg_attrdef d JOIN pg_class c ON c.oid = d.adrelid WHERE c.relname IN ('ddl_g1', 'ddl_g2', 'ddl_g3')`, "[[5]]"},
		{`SELECT relname, conname, contype FROM pg_constraint JOIN pg_class ON pg_class.oid = conrelid WHERE relname = 'ddl_g3' ORDER BY 2`,
			"[[ddl_g3 ddl_g3_a_check c] [ddl_g3 ddl_g3_a_key u] [ddl_g3 ddl_g3_id_not_null n] [ddl_g3 ddl_g3_pkey p]]"},
	} {
		if got := fmt.Sprint(e.rows(c.sql)); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.sql, got, c.want)
		}
	}
	// The generation expression depends on its column internally, and on the columns it reads normally.
	for _, c := range []struct {
		table string
		num   int16
		want  string
	}{{"ddl_g1", 3, "i3,n2"}, {"ddl_g1", 4, "i4,n2"}, {"ddl_g3", 2, "i2,n1"}} {
		if got := e.attrDefDeps(c.table, c.num); got != c.want {
			t.Errorf("dependencies of the generation expression of %s.%d: %q, want %q", c.table, c.num, got, c.want)
		}
	}
	// SQLite computes the column.
	if got := e.schemaText("ddl_g1"); !strings.Contains(got, " GENERATED ALWAYS AS (") || !strings.Contains(got, ") STORED NOT NULL") {
		t.Errorf("SQLite table %s", got)
	}
	// The expression is coerced to the type of the column.
	e.run(`CREATE TABLE ddl_g4 (a int, b bigint GENERATED ALWAYS AS (a) STORED, c text GENERATED ALWAYS AS (a * 2) STORED)`)

	// The errors of the expression; each position is that of PostgreSQL's parser_errposition.
	e.settle()
	const gen = "CREATE TABLE ddl_ge (id int, a int, b int GENERATED ALWAYS AS (a * 2) STORED, "
	pe := e.wantFail(gen+`c int GENERATED ALWAYS AS (b + 1) STORED)`, "42P17", `cannot use generated column "b" in column generation expression`, "b + 1")
	if pe.Detail != "A generated column cannot reference another generated column." {
		t.Errorf("DETAIL %q", pe.Detail)
	}
	e.wantFail(`CREATE TABLE ddl_ge (id int, c int GENERATED ALWAYS AS (c + 1) STORED)`, "42P17", `cannot use generated column "c" in column generation expression`, "c + 1")
	pe = e.wantFail(`CREATE TABLE ddl_ge (id int, c int GENERATED ALWAYS AS (ddl_ge) STORED)`, "42P17", "cannot use whole-row variable in column generation expression", "ddl_ge)")
	if pe.Detail != "This would cause the generated column to depend on its own value." {
		t.Errorf("DETAIL %q", pe.Detail)
	}
	e.wantFail(`CREATE TABLE ddl_ge (id int, c int GENERATED ALWAYS AS (random()::int) STORED)`, "42P17", "generation expression is not immutable", "")
	e.wantFail(`CREATE TABLE ddl_ge (id int, c int GENERATED ALWAYS AS (now()) STORED)`, "42P17", "generation expression is not immutable", "")
	e.wantFail(`CREATE TABLE ddl_ge (id int, c timestamptz GENERATED ALWAYS AS (now()) STORED)`, "42P17", "generation expression is not immutable", "")
	e.wantFail(`CREATE TABLE ddl_ge (id int, c int GENERATED ALWAYS AS ((SELECT 1)) STORED)`, "0A000", "cannot use subquery in column generation expression", "(SELECT")
	e.wantFail(`CREATE TABLE ddl_ge (id int, c int GENERATED ALWAYS AS (sum(id)) STORED)`, "42803", "aggregate functions are not allowed in column generation expressions", "sum(id)")
	e.wantFail(`CREATE TABLE ddl_ge (id int, c int GENERATED ALWAYS AS (row_number() OVER ()) STORED)`, "42P20", "window functions are not allowed in column generation expressions", "row_number")
	e.wantFail(`CREATE TABLE ddl_ge (id int, c int GENERATED ALWAYS AS (generate_series(1, 2)) STORED)`, "0A000", "set-returning functions are not allowed in column generation expressions", "generate_series")
	e.wantFail(`CREATE TABLE ddl_ge (id int, c int GENERATED ALWAYS AS (xmin::text::int) STORED)`, "42P10", `cannot use system column "xmin" in column generation expression`, "xmin")
	pe = e.wantFail(`CREATE TABLE ddl_ge (id int, c int GENERATED ALWAYS AS ('x'::text) STORED)`, "42804", `column "c" is of type integer but default expression is of type text`, "")
	if pe.Hint != "You will need to rewrite or cast the expression." {
		t.Errorf("HINT %q", pe.Hint)
	}
	e.wantFail(`CREATE TABLE ddl_ge (id int, c int GENERATED ALWAYS AS (nosuch) STORED)`, "42703", `column "nosuch" does not exist`, "nosuch")

	// The clauses: the position is that of the constraint that makes the conflict.
	const dup = `CREATE TABLE ddl_ge (id int, c int `
	e.wantFail(dup+`GENERATED ALWAYS AS (id) STORED GENERATED ALWAYS AS (id) STORED)`, "42601", `multiple generation clauses specified for column "c" of table "ddl_ge"`, "GENERATED ALWAYS AS (id) STORED)")
	e.wantFail(dup+`DEFAULT 1 GENERATED ALWAYS AS (id) STORED)`, "42601", `both default and generation expression specified for column "c" of table "ddl_ge"`, "GENERATED")
	e.wantFail(dup+`GENERATED ALWAYS AS (id) STORED DEFAULT 1)`, "42601", `both default and generation expression specified for column "c" of table "ddl_ge"`, "DEFAULT")
	e.wantFail(dup+`GENERATED ALWAYS AS IDENTITY GENERATED ALWAYS AS (id) STORED)`, "42601", `both identity and generation expression specified for column "c" of table "ddl_ge"`, "GENERATED ALWAYS AS (id)")
	e.wantFail(dup+`GENERATED ALWAYS AS (id) STORED GENERATED ALWAYS AS IDENTITY)`, "42601", `both identity and generation expression specified for column "c" of table "ddl_ge"`, "GENERATED ALWAYS AS IDENTITY")
	e.wantFail(dup+`GENERATED ALWAYS AS (id) VIRTUAL)`, "0A000", "virtual generated columns are not supported in pqlite yet", "")
	e.wantFail(dup+`GENERATED ALWAYS AS (id))`, "0A000", "virtual generated columns are not supported in pqlite yet", "")
	e.checkPhys()
}

// TestGeneratedAlter: ALTER TABLE on generated columns (ATExecAddColumn, tablecmds.c:7100; ATExecColumnDefault,
// :8723; ATPrepAlterColumnType, :15040), and the shapes that tests/golden/ddl/generated.sql runs.
func TestGeneratedAlter(t *testing.T) {
	e := newEnv(t)
	// SQLite calls the functions of the generation expressions, which need the function context.
	e.x.Conn.Data = e.x.Fn
	defer func() { e.x.Conn.Data = nil }()
	e.run(`CREATE TABLE ddl_ga (a int, b int)`)
	e.insertRows("ddl_ga", "c1, c2", "(1, 10)", "(2, NULL)")
	e.run(`ALTER TABLE ddl_ga ADD COLUMN c int GENERATED ALWAYS AS (a * 2) STORED`)
	e.run(`ALTER TABLE ddl_ga ADD COLUMN d text GENERATED ALWAYS AS (coalesce(b, a)::text || 'x') STORED NOT NULL`)
	if got := fmt.Sprint(e.rows(`SELECT c1, c2, c3, c4 FROM ` + e.phys("ddl_ga") + ` ORDER BY c1`)); got != "[[1 10 2 10x] [2 <nil> 4 2x]]" {
		t.Errorf("backfilled rows %s", got)
	}
	// SQLite reads the rows through the new text of the table (U3).
	if got := e.rows(`PRAGMA integrity_check`); len(got) != 1 || got[0][0] != "ok" {
		t.Errorf("integrity_check %v", got)
	}
	if got := e.schemaText("ddl_ga"); !strings.Contains(got, "GENERATED ALWAYS AS") {
		t.Errorf("SQLite table %s", got)
	}
	// A later INSERT, and an UPDATE of a column that the expression reads, compute the value.
	e.insertRows("ddl_ga", "c1, c2", "(3, 30)")
	if _, err := e.x.Conn.Exec(context.Background(), `UPDATE `+e.phys("ddl_ga")+` SET c1 = 5 WHERE c1 = 1`); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(e.rows(`SELECT c1, c3, c4 FROM ` + e.phys("ddl_ga") + ` ORDER BY c1`)); got != "[[2 4 2x] [3 6 30x] [5 10 10x]]" {
		t.Errorf("rows after INSERT and UPDATE %s", got)
	}
	if got := fmt.Sprint(e.rows(`SELECT attname, attgenerated, atthasdef, attnotnull FROM pg_attribute WHERE attrelid = ? AND attnum > 2 ORDER BY attnum`, int64(e.class("ddl_ga").OID))); got != "[[c s 1 0] [d s 1 1]]" {
		t.Errorf("pg_attribute %s", got)
	}
	for _, c := range []struct {
		num  int16
		want string
	}{{3, "i3,n1"}, {4, "i4,n1,n2"}} {
		if got := e.attrDefDeps("ddl_ga", c.num); got != c.want {
			t.Errorf("dependencies of the generation expression of column %d: %q, want %q", c.num, got, c.want)
		}
	}
	// IF NOT EXISTS, the errors of the expression and the clauses.
	e.run(`ALTER TABLE ddl_ga ADD COLUMN IF NOT EXISTS c int GENERATED ALWAYS AS (a * 3) STORED`)
	if got := e.lastNotice(); got != `NOTICE: column "c" of relation "ddl_ga" already exists, skipping` {
		t.Errorf("notice %q", got)
	}
	e.fails(`ALTER TABLE ddl_ga ADD COLUMN e int GENERATED ALWAYS AS (c + 1) STORED`, "42P17", `cannot use generated column "c" in column generation expression`)
	e.fails(`ALTER TABLE ddl_ga ADD COLUMN e int GENERATED ALWAYS AS (e + 1) STORED`, "42P17", `cannot use generated column "e" in column generation expression`)
	e.fails(`ALTER TABLE ddl_ga ADD COLUMN e timestamptz GENERATED ALWAYS AS (now()) STORED`, "42P17", "generation expression is not immutable")
	e.fails(`ALTER TABLE ddl_ga ADD COLUMN e int GENERATED ALWAYS AS (a) STORED DEFAULT 1`, "42601", `both default and generation expression specified for column "e" of table "ddl_ga"`)
	e.fails(`ALTER TABLE ddl_ga ADD COLUMN e int GENERATED ALWAYS AS (a) VIRTUAL`, "0A000", "virtual generated columns are not supported in pqlite yet")

	// SET DEFAULT, DROP DEFAULT, ALTER TYPE, SET and DROP EXPRESSION.
	pe := e.fails(`ALTER TABLE ddl_ga ALTER COLUMN c SET DEFAULT 1`, "42601", `column "c" of relation "ddl_ga" is a generated column`)
	if pe.Hint != "Use ALTER TABLE ... ALTER COLUMN ... SET EXPRESSION instead." {
		t.Errorf("HINT %q", pe.Hint)
	}
	pe = e.fails(`ALTER TABLE ddl_ga ALTER COLUMN c DROP DEFAULT`, "42601", `column "c" of relation "ddl_ga" is a generated column`)
	if pe.Hint != "Use ALTER TABLE ... ALTER COLUMN ... DROP EXPRESSION instead." {
		t.Errorf("HINT %q", pe.Hint)
	}
	pe = e.fails(`ALTER TABLE ddl_ga ALTER COLUMN c TYPE bigint USING c::bigint`, "42611", "cannot specify USING when altering type of generated column")
	if pe.Detail != `Column "c" is a generated column.` {
		t.Errorf("DETAIL %q", pe.Detail)
	}
	e.fails(`ALTER TABLE ddl_ga ALTER COLUMN c TYPE bigint`, "0A000", "ALTER COLUMN TYPE of a generated column is not supported in pqlite yet")
	pe = e.fails(`ALTER TABLE ddl_ga ALTER COLUMN a TYPE bigint`, "0A000", "cannot alter type of a column used by a generated column")
	if pe.Detail != `Column "a" is used by generated column "c".` {
		t.Errorf("DETAIL %q", pe.Detail)
	}
	e.fails(`ALTER TABLE ddl_ga ALTER COLUMN c SET EXPRESSION AS (a)`, "0A000", "this form of the statement is not supported in pqlite yet")
	e.fails(`ALTER TABLE ddl_ga ALTER COLUMN c DROP EXPRESSION`, "0A000", "this form of the statement is not supported in pqlite yet")

	// DROP COLUMN: the generated column depends on the columns that it reads.
	e.settle()
	e.wantDrop(`ALTER TABLE ddl_ga DROP COLUMN a`, "2BP01", "cannot drop column a of table ddl_ga because other objects depend on it",
		"column c of table ddl_ga depends on column a of table ddl_ga\ncolumn d of table ddl_ga depends on column a of table ddl_ga", "Use DROP ... CASCADE to drop the dependent objects too.")
	e.end("ROLLBACK")
	e.begin()
	e.run(`ALTER TABLE ddl_ga DROP COLUMN c`)
	if got := e.attrDefCount("ddl_ga"); got != 1 {
		t.Errorf("%d pg_attrdef rows after the drop of a generated column, want 1", got)
	}
	e.run(`ALTER TABLE ddl_ga DROP COLUMN b CASCADE`)
	if got := fmt.Sprint(e.live("ddl_ga")); got != "[a]" {
		t.Errorf("columns after DROP COLUMN ... CASCADE: %s", got)
	}
	if got := e.attrDefCount("ddl_ga"); got != 0 {
		t.Errorf("%d pg_attrdef rows after CASCADE, want 0", got)
	}
}

// attrDefCount is the number of pg_attrdef rows of the table.
func (e *env) attrDefCount(table string) int {
	e.t.Helper()
	n, err := strconv.Atoi(e.scalar(`SELECT count(*) FROM pg_attrdef WHERE adrelid = ?`, int64(e.class(table).OID)))
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

// TestGeneratedForeignKey: a foreign key with a generated column takes no SET NULL, SET DEFAULT or ON UPDATE CASCADE
// action (ATAddForeignKeyConstraint, tablecmds.c:10880).
func TestGeneratedForeignKey(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_gfp (a int PRIMARY KEY, b int)`)
	const g = `, g int GENERATED ALWAYS AS (a + 1) STORED, FOREIGN KEY (%s) REFERENCES ddl_gfp (a) %s)`
	for _, c := range []struct{ col, actions, want string }{
		{"g", "ON DELETE SET NULL", "ON DELETE"},
		{"g", "ON UPDATE CASCADE", "ON UPDATE"},
		{"g", "ON UPDATE SET NULL", "ON UPDATE"},
	} {
		e.fails("CREATE TABLE ddl_gf (a int"+fmt.Sprintf(g, c.col, c.actions), "42601", "invalid "+c.want+" action for foreign key constraint containing generated column")
	}
	e.run("CREATE TABLE ddl_gf4 (a int" + fmt.Sprintf(g, "g", "ON DELETE CASCADE ON UPDATE RESTRICT"))
	e.run("CREATE TABLE ddl_gf6 (a int" + fmt.Sprintf(g, "a", "ON DELETE SET NULL ON UPDATE CASCADE"))
	e.run(`CREATE TABLE ddl_gf7 (a int, g int GENERATED ALWAYS AS (a + 1) STORED)`)
	e.fails(`ALTER TABLE ddl_gf7 ADD FOREIGN KEY (g) REFERENCES ddl_gfp (a) ON DELETE SET NULL`, "42601", "invalid ON DELETE action for foreign key constraint containing generated column")
	e.run(`ALTER TABLE ddl_gf7 ADD FOREIGN KEY (g) REFERENCES ddl_gfp (a) ON UPDATE NO ACTION ON DELETE CASCADE`)
}

// TestGeneratedTableoid: tableoid is the one system column that PostgreSQL lets a generation expression use, and pqlite does not.
func TestGeneratedTableoid(t *testing.T) {
	e := newEnv(t)
	e.fails(`CREATE TABLE ddl_gto (a int, t oid GENERATED ALWAYS AS (tableoid) STORED)`, "0A000", "tableoid in a column generation expression is not supported in pqlite yet")
	e.run(`CREATE TABLE ddl_gto (a int)`)
	e.fails(`ALTER TABLE ddl_gto ADD COLUMN t oid GENERATED ALWAYS AS (tableoid) STORED`, "0A000", "tableoid in a column generation expression is not supported in pqlite yet")
	e.fails(`CREATE TABLE ddl_gto2 (a int, t int GENERATED ALWAYS AS (ctid::text::int) STORED)`, "42P10", `cannot use system column "ctid" in column generation expression`)
}

// TestGeneratedInlined: a stable SQL function that inlines to an immutable expression, as textanycat of "text || int",
// is allowed in a generation expression (contain_mutable_functions_after_planning), and one that does not is not.
func TestGeneratedInlined(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	defer func() { e.x.Conn.Data = nil }()
	e.run(`CREATE TABLE ddl_gin (a int, b text, g text GENERATED ALWAYS AS (b || a) STORED, h text GENERATED ALWAYS AS (a || b) STORED)`)
	e.insertRows("ddl_gin", "c1, c2", "(1, 'x')")
	if got := fmt.Sprint(e.rows(`SELECT c3, c4 FROM ` + e.phys("ddl_gin"))); got != "[[x1 1x]]" {
		t.Fatalf("got %s, want [[x1 1x]]", got)
	}
	const mutable = "generation expression is not immutable"
	e.fails(`CREATE TABLE ddl_gin2 (a int, b timestamptz, g text GENERATED ALWAYS AS (b::text) STORED)`, "42P17", mutable)
	e.fails(`CREATE TABLE ddl_gin2 (a int, g text GENERATED ALWAYS AS (a::text || now()) STORED)`, "42P17", mutable)
	e.fails(`CREATE TABLE ddl_gin2 (a int, g text GENERATED ALWAYS AS (a::text || random()) STORED)`, "42P17", mutable)
}

// pinCalls makes pgg of each call of pgi that is not inside a literal or a quoted name.
func TestPinCalls(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"pgi(5, c1)", "pgg(5, c1)"},
		{"pgi(5, pgi(6, c1, 'pgi(x'))", "pgg(5, pgg(6, c1, 'pgi(x'))"},
		{`pgi(5, 'it''s pgi(1)', "pgi(" )`, `pgg(5, 'it''s pgi(1)', "pgi(" )`},
		{"xpgi(1) + pgi_(1) + c1", "xpgi(1) + pgi_(1) + c1"},
		{"'unterminated pgi(", "'unterminated pgi("},
	} {
		if got := pinCalls(c.in); got != c.want {
			t.Errorf("pinCalls(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
