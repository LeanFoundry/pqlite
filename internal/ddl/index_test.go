package ddl

import (
	"context"
	"database/sql/driver"
	"fmt"
	"io"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// The tests of CREATE INDEX run the cases of tests/golden/ddl/index.sql, whose expected output
// (index.out) was recorded from PostgreSQL 18.7.

// indexRow returns the pg_class and the pg_index row of the index name in public.
func (e *env) indexRow(name string) (*catalog.Class, *catalog.Index) {
	e.t.Helper()
	cl := e.class(name)
	ix, err := e.x.Tx.Index(context.Background(), cl.OID)
	if err != nil || ix == nil {
		e.t.Fatalf("pg_index row of %s: %v, %v", name, ix, err)
	}
	return cl, ix
}

// indexAtts is the pg_attribute rows of a relation as name:type, in the order of attnum.
func (e *env) indexAtts(oid uint32) string {
	e.t.Helper()
	attrs, err := e.x.Tx.Attributes(context.Background(), oid)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, a := range attrs {
		ty, err := e.x.Tx.Type(context.Background(), a.TypeID)
		if err != nil || ty == nil {
			e.t.Fatalf("type %d: %v, %v", a.TypeID, ty, err)
		}
		out = append(out, a.Name+":"+ty.Name)
	}
	return strings.Join(out, ",")
}

// relDeps is the pg_depend rows of the object that point to a relation, each as the type and the
// column ("a1"), sorted.
func (e *env) relDeps(obj catalog.ObjectAddress) string {
	e.t.Helper()
	deps, err := e.x.Tx.References(context.Background(), obj)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, d := range deps {
		if d.Ref.ClassID == relationRelationID {
			out = append(out, fmt.Sprintf("%c%d", d.Type, d.Ref.SubID))
		}
	}
	slices.Sort(out)
	return strings.Join(out, ",")
}

func relObj(oid uint32) catalog.ObjectAddress {
	return catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: oid}
}

// opclassOID is the OID of the operator class name of the access method am.
func (e *env) opclassOID(name string, am uint32) uint32 {
	e.t.Helper()
	var oid uint32
	fmt.Sscan(e.scalar(`SELECT oid FROM pg_opclass WHERE opcname = ? AND opcmethod = ?`, name, int64(am)), &oid)
	if oid == 0 {
		e.t.Fatalf("no operator class %s for access method %d", name, am)
	}
	return oid
}

// wantExec runs a statement that must fail and checks code, message and position: the character of sql
// where at starts, or none if at is empty.
func (e *env) wantExec(sql, code, msg, at string) *pgerr.Error {
	e.t.Helper()
	_, err := e.exec(sql)
	pe := wantErr(e.t, err, code, msg)
	pos := 0
	if at != "" {
		i := strings.Index(sql, at)
		if i < 0 {
			e.t.Fatalf("%s has no %q", sql, at)
		}
		pos = i + 1
	}
	if pe.Position != pos {
		e.t.Errorf("%s: position %d, want %d", sql, pe.Position, pos)
	}
	return pe
}

// queryRows is rows of a connection that is not the writer.
func queryRows(t *testing.T, c *sqlitex.Conn, sql string) [][]string {
	t.Helper()
	r, err := c.Query(context.Background(), sql)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	defer r.Close()
	var out [][]string
	dest := make([]driver.Value, len(r.Columns()))
	for {
		if err := r.Next(dest); err == io.EOF {
			return out
		} else if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		row := make([]string, len(dest))
		for i, v := range dest {
			row[i] = fmt.Sprint(v)
		}
		out = append(out, row)
	}
}

func TestCreateIndexCatalogRows(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.run(`CREATE TABLE ddl_index_t (a integer, b text, c integer, d char(3))`)
	tbl := e.class("ddl_index_t")
	if tbl.HasIndex {
		t.Fatal("relhasindex before any index")
	}
	for _, sql := range []string{
		`CREATE INDEX ON ddl_index_t (a)`,
		`CREATE INDEX ON ddl_index_t (a)`,
		`CREATE UNIQUE INDEX ddl_index_u ON ddl_index_t (b, c)`,
		`CREATE INDEX ddl_index_e ON ddl_index_t (lower(b))`,
		`CREATE INDEX ON ddl_index_t ((a + c))`,
		`CREATE INDEX ddl_index_p ON ddl_index_t (c) WHERE c > 0`,
		`CREATE INDEX ddl_index_desc ON ddl_index_t (a DESC NULLS LAST, b)`,
		`CREATE INDEX ddl_index_h ON ddl_index_t USING hash (b)`,
		`CREATE INDEX ddl_index_i ON ddl_index_t (a) INCLUDE (b)`,
		`CREATE UNIQUE INDEX ddl_index_nnd ON ddl_index_t (c) NULLS NOT DISTINCT`,
		`CREATE INDEX ddl_index_bp ON ddl_index_t (d)`,
		`CREATE INDEX CONCURRENTLY ddl_index_cc ON ddl_index_t (c)`,
	} {
		tag, err := e.exec(sql)
		if err != nil || tag != "CREATE INDEX" {
			t.Fatalf("%s: %q, %v", sql, tag, err)
		}
		e.checkPhys()
	}
	if len(e.notices) != 0 {
		t.Errorf("notices %v, want none", e.notices)
	}
	if !e.class("ddl_index_t").HasIndex {
		t.Error("relhasindex is false after CREATE INDEX")
	}

	intOps, textOps, bpOps, hashText := e.opclassOID("int4_ops", btreeAM), e.opclassOID("text_ops", btreeAM), e.opclassOID("bpchar_ops", btreeAM), e.opclassOID("text_ops", hashAM)
	for _, w := range []struct {
		name, am                 string
		natts, nkey              int16
		unique, nnd, exprs, pred bool
		key, option              []int16
		coll                     []uint32
		class                    []uint32
		atts, deps               string
	}{
		{name: "ddl_index_bp", am: "btree", natts: 1, nkey: 1, key: []int16{4}, option: []int16{0}, coll: []uint32{100}, class: []uint32{bpOps}, atts: "d:bpchar", deps: "a4"},
		{name: "ddl_index_cc", am: "btree", natts: 1, nkey: 1, key: []int16{3}, option: []int16{0}, coll: []uint32{0}, class: []uint32{intOps}, atts: "c:int4", deps: "a3"},
		{name: "ddl_index_desc", am: "btree", natts: 2, nkey: 2, key: []int16{1, 2}, option: []int16{1, 0}, coll: []uint32{0, 100}, class: []uint32{intOps, textOps},
			atts: "a:int4,b:text", deps: "a1,a2"},
		{name: "ddl_index_e", am: "btree", natts: 1, nkey: 1, exprs: true, key: []int16{0}, option: []int16{0}, coll: []uint32{100}, class: []uint32{textOps},
			atts: "lower:text", deps: "a0,a2"},
		// A hash index stores the hash code: the column is an int4, as the name of the operator class's key type says.
		{name: "ddl_index_h", am: "hash", natts: 1, nkey: 1, key: []int16{2}, option: []int16{0}, coll: []uint32{100}, class: []uint32{hashText}, atts: "b:int4", deps: "a2"},
		{name: "ddl_index_i", am: "btree", natts: 2, nkey: 1, key: []int16{1, 2}, option: []int16{0}, coll: []uint32{0}, class: []uint32{intOps}, atts: "a:int4,b:text", deps: "a1,a2"},
		{name: "ddl_index_nnd", am: "btree", natts: 1, nkey: 1, unique: true, nnd: true, key: []int16{3}, option: []int16{0}, coll: []uint32{0}, class: []uint32{intOps},
			atts: "c:int4", deps: "a3"},
		{name: "ddl_index_p", am: "btree", natts: 1, nkey: 1, pred: true, key: []int16{3}, option: []int16{0}, coll: []uint32{0}, class: []uint32{intOps}, atts: "c:int4", deps: "a3,a3"},
		{name: "ddl_index_t_a_idx", am: "btree", natts: 1, nkey: 1, key: []int16{1}, option: []int16{0}, coll: []uint32{0}, class: []uint32{intOps}, atts: "a:int4", deps: "a1"},
		{name: "ddl_index_t_a_idx1", am: "btree", natts: 1, nkey: 1, key: []int16{1}, option: []int16{0}, coll: []uint32{0}, class: []uint32{intOps}, atts: "a:int4", deps: "a1"},
		{name: "ddl_index_t_expr_idx", am: "btree", natts: 1, nkey: 1, exprs: true, key: []int16{0}, option: []int16{0}, coll: []uint32{0}, class: []uint32{intOps},
			atts: "expr:int4", deps: "a0,a1,a3"},
		{name: "ddl_index_u", am: "btree", natts: 2, nkey: 2, unique: true, key: []int16{2, 3}, option: []int16{0, 0}, coll: []uint32{100, 0}, class: []uint32{textOps, intOps},
			atts: "b:text,c:int4", deps: "a2,a3"},
	} {
		cl, ix := e.indexRow(w.name)
		am := e.scalar(`SELECT amname FROM pg_am WHERE oid = ?`, int64(cl.AM))
		if cl.Kind != 'i' || am != w.am || cl.NAtts != w.natts || cl.Namespace != tbl.Namespace || cl.Owner != tbl.Owner || cl.Persistence != 'p' || cl.Type != 0 {
			t.Errorf("%s: pg_class %+v (am %s), want kind i, am %s, relnatts %d, the schema and owner of the table", w.name, *cl, am, w.am, w.natts)
		}
		want := catalog.Index{IndexRelID: cl.OID, RelID: tbl.OID, NAtts: w.natts, NKeyAtts: w.nkey, Unique: w.unique, NullsNotDistinct: w.nnd, Immediate: true,
			Valid: true, Ready: true, Live: true, Key: w.key, Option: w.option, Collation: w.coll, Class: w.class, Exprs: ix.Exprs, Pred: ix.Pred}
		if w.exprs != (ix.Exprs != "") || w.pred != (ix.Pred != "") {
			t.Errorf("%s: indexprs %q, indpred %q, want expressions %v, predicate %v", w.name, ix.Exprs, ix.Pred, w.exprs, w.pred)
		}
		// indkey covers the included columns too; indoption, indcollation and indclass the key columns only.
		if !reflect.DeepEqual(*ix, want) {
			t.Errorf("%s: pg_index\n got  %+v\n want %+v", w.name, *ix, want)
		}
		if got := e.indexAtts(cl.OID); got != w.atts {
			t.Errorf("%s: pg_attribute rows %s, want %s", w.name, got, w.atts)
		}
		if got := e.relDeps(relObj(cl.OID)); got != w.deps {
			t.Errorf("%s: pg_depend rows %s, want %s", w.name, got, w.deps)
		}
	}

	// The stored expression is an analyzed tree over the columns of the table, as the one of a CHECK.
	_, ix := e.indexRow("ddl_index_t_expr_idx")
	es, err := analyze.UnmarshalExprs(ix.Exprs)
	if err != nil || len(es) != 1 {
		t.Fatalf("indexprs %q: %v, %v", ix.Exprs, es, err)
	}
	if _, ok := es[0].(*analyze.OpExpr); !ok {
		t.Errorf("indexprs holds a %T, want the operator expression a + c", es[0])
	}
	_, ix = e.indexRow("ddl_index_p")
	if n, err := analyze.UnmarshalNode(ix.Pred); err != nil {
		t.Errorf("indpred %q: %v", ix.Pred, err)
	} else if _, ok := n.(*analyze.OpExpr); !ok {
		t.Errorf("indpred holds a %T, want the comparison c > 0", n)
	}

	// IF NOT EXISTS skips a name that is taken, with the NOTICE of PostgreSQL.
	before := e.scalar(`SELECT count(*) FROM pg_class WHERE relkind = 'i'`)
	if tag, err := e.exec(`CREATE INDEX IF NOT EXISTS ddl_index_u ON ddl_index_t (a)`); err != nil || tag != "CREATE INDEX" {
		t.Fatalf("IF NOT EXISTS: %q, %v", tag, err)
	}
	if len(e.notices) != 1 || e.notices[0].Code != "42P07" || e.notices[0].Message != `relation "ddl_index_u" already exists, skipping` {
		t.Errorf("notices %+v, want the one of index.out", e.notices)
	}
	if after := e.scalar(`SELECT count(*) FROM pg_class WHERE relkind = 'i'`); after != before {
		t.Errorf("IF NOT EXISTS made an index: %s then %s", before, after)
	}
	e.checkPhys()

	// An index goes into the schema of its table, whether the schema is in the path or not.
	e.run(`CREATE SCHEMA ddl_index_s CREATE TABLE t (a integer) CREATE INDEX ON t (a)`)
	e.run(`CREATE INDEX ddl_index_s_b ON ddl_index_s.t (a)`)
	nsp := e.namespace("ddl_index_s").OID
	if c, err := e.x.Tx.ClassByName(ctx, "t_a_idx", nsp); err != nil || c == nil || c.Kind != 'i' {
		t.Errorf("t_a_idx in ddl_index_s: %v, %v", c, err)
	}
	if c, err := e.x.Tx.ClassByName(ctx, "ddl_index_s_b", nsp); err != nil || c == nil || c.Kind != 'i' {
		t.Errorf("ddl_index_s_b in ddl_index_s: %v, %v", c, err)
	}
}

// TestCreateIndexOtherMethods: gist, gin, brin and spgist indexes have catalog rows and no SQLite
// index; the key type of a hash index is int4; an index inside a transaction block is made.
func TestCreateIndexOtherMethods(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_ix_o (n integer, t text, arr integer[])`)
	for _, c := range []struct {
		sql, name string
		am        uint32
		atts      string
	}{
		{`CREATE INDEX ddl_ix_o_brin ON ddl_ix_o USING brin (n)`, "ddl_ix_o_brin", brinAM, "n:int4"},
		{`CREATE INDEX ddl_ix_o_spg ON ddl_ix_o USING spgist (t)`, "ddl_ix_o_spg", spgistAM, "t:text"},
		// The key type of the array operator class is the element type of the column.
		{`CREATE INDEX ddl_ix_o_gin ON ddl_ix_o USING gin (arr)`, "ddl_ix_o_gin", ginAM, "arr:int4"},
	} {
		e.run(c.sql)
		cl, ix := e.indexRow(c.name)
		if cl.AM != c.am || cl.Kind != 'i' || cl.NAtts != 1 || ix.NKeyAtts != 1 || !ix.Valid || !ix.Ready {
			t.Errorf("%s: pg_class %+v, pg_index %+v", c.sql, *cl, *ix)
		}
		if got := e.indexAtts(cl.OID); got != c.atts {
			t.Errorf("%s: pg_attribute rows %s, want %s", c.sql, got, c.atts)
		}
		if got := e.scalar(`SELECT count(*) FROM sqlite_schema WHERE name GLOB ?`, fmt.Sprintf("i%d*", cl.OID)); got != "0" {
			t.Errorf("%s: SQLite has %s indexes, want none", c.sql, got)
		}
	}
	// btree and hash cannot compare an array yet.
	e.settle()
	e.wantFail(`CREATE INDEX ON ddl_ix_o (arr)`, "0A000", `indexes on type integer[] are not supported in pqlite yet`, "")
	e.wantFail(`CREATE INDEX ON ddl_ix_o USING hash (arr)`, "0A000", `indexes on type integer[] are not supported in pqlite yet`, "")
	e.wantFail(`CREATE INDEX ON ddl_ix_o USING gist (n)`, "42704", `data type integer has no default operator class for access method "gist"`, "")
	e.checkPhys()
}

func TestIndexNames(t *testing.T) {
	e := newEnv(t)
	long := strings.Repeat("x", 40)
	e.run(`CREATE TABLE ddl_nm (a integer, b text, c integer)`)
	e.run(`CREATE TABLE ddl_nm_` + long + ` (` + strings.Repeat("c", 30) + ` integer, ` + strings.Repeat("d", 30) + ` integer)`)
	for _, c := range []struct{ sql, name string }{
		{`CREATE INDEX ON ddl_nm (a)`, `ddl_nm_a_idx`},
		{`CREATE INDEX ON ddl_nm (a)`, `ddl_nm_a_idx1`},
		{`CREATE INDEX ON ddl_nm (a)`, `ddl_nm_a_idx2`},
		{`CREATE INDEX ON ddl_nm (a, b, c)`, `ddl_nm_a_b_c_idx`},
		{`CREATE INDEX ON ddl_nm ((a + c))`, `ddl_nm_expr_idx`},
		{`CREATE INDEX ON ddl_nm (lower(b))`, `ddl_nm_lower_idx`},
		{`CREATE INDEX ON ddl_nm ((a + c), a, (a - c))`, `ddl_nm_expr_a_expr1_idx`},
		// An INCLUDE column is in the name, a predicate is not.
		{`CREATE INDEX ON ddl_nm (c) INCLUDE (a) WHERE a > 0`, `ddl_nm_c_a_idx`},
		// The longer of the two names gives way, a byte at a time, until the name has 63 bytes: 29 of each.
		{`CREATE INDEX ON ddl_nm_` + long + ` (` + strings.Repeat("c", 30) + `, ` + strings.Repeat("d", 30) + `)`, `ddl_nm_` + strings.Repeat("x", 22) + `_` + strings.Repeat("c", 29) + `_idx`},
		// A name that a table has is taken.
		{`CREATE INDEX ddl_nm_b_idx ON ddl_nm (b)`, `ddl_nm_b_idx`},
	} {
		e.run(c.sql)
		if got := e.class(c.name); got.Kind != 'i' || len(got.Name) > 63 {
			t.Errorf("%s: %+v", c.sql, *got)
		}
	}
	// The expression columns of one index are named in the order of PostgreSQL's ChooseIndexColumnNames.
	e.run(`CREATE INDEX ddl_nm_cols ON ddl_nm (lower(b), lower(b), (a + c), (a + c), a, a)`)
	if got, want := e.indexAtts(e.class("ddl_nm_cols").OID), "lower:text,lower1:text,expr:int4,expr1:int4,a:int4,a1:int4"; got != want {
		t.Errorf("column names %s, want %s", got, want)
	}

	// A constraint's index is <table>_<columns>_key and <table>_pkey; the first free number is added.
	e.run(`CREATE TABLE ddl_nk (a integer PRIMARY KEY, b integer UNIQUE, c integer, d integer, UNIQUE (c, d), UNIQUE (b))`)
	var names []string
	for _, ix := range []string{"ddl_nk_pkey", "ddl_nk_b_key", "ddl_nk_c_d_key"} {
		names = append(names, e.class(ix).Name)
	}
	if got := e.scalar(`SELECT count(*) FROM pg_index WHERE indrelid = ?`, int64(e.class("ddl_nk").OID)); got != "3" || len(names) != 3 {
		t.Errorf("UNIQUE (b) after b UNIQUE made %s indexes, want 3", got)
	}
	// A table, an index and a constraint of the schema all take a name.
	e.run(`CREATE TABLE ddl_nk_a_key (x integer)`)
	e.run(`CREATE TABLE ddl_nk2 (a integer, CONSTRAINT ddl_nk2_b_key CHECK (a > 0), b integer UNIQUE, UNIQUE (a))`)
	e.run(`CREATE TABLE ddl_nk3 (a integer UNIQUE, CONSTRAINT ddl_nk_a_key1 CHECK (a > 0))`)
	for _, name := range []string{"ddl_nk2_b_key1", "ddl_nk2_a_key"} {
		if cl := e.class(name); cl.Kind != 'i' {
			t.Errorf("%s is %c, want an index", name, cl.Kind)
		}
	}
	e.run(`CREATE TABLE ddl_nk4 (a integer UNIQUE, CONSTRAINT ddl_nk4_a_key1 CHECK (a > 0))`)
	if cl := e.class("ddl_nk4_a_key"); cl.Kind != 'i' {
		t.Errorf("ddl_nk4_a_key is %c, want an index", cl.Kind)
	}
	// A constraint name given is the name of the index and of the constraint.
	e.run(`CREATE TABLE ddl_nk5 (a integer CONSTRAINT ddl_nk5_u UNIQUE, b integer, CONSTRAINT ddl_nk5_pk PRIMARY KEY (b))`)
	for _, name := range []string{"ddl_nk5_u", "ddl_nk5_pk"} {
		cl := e.class(name)
		con := e.constraints(e.class("ddl_nk5").OID)[name]
		if cl.Kind != 'i' || con == nil || con.IndID != cl.OID {
			t.Errorf("%s: index %+v, constraint %+v", name, cl, con)
		}
	}
	// A UNIQUE that repeats the columns of an earlier one is dropped, and takes its name if it has none.
	e.run(`CREATE TABLE ddl_nk6 (a integer UNIQUE, CONSTRAINT ddl_nk6_x UNIQUE (a))`)
	if got := e.scalar(`SELECT group_concat(relname) FROM pg_class WHERE relkind = 'i' AND oid IN (SELECT indexrelid FROM pg_index WHERE indrelid = ?)`, int64(e.class("ddl_nk6").OID)); got != "ddl_nk6_x" {
		t.Errorf("indexes of ddl_nk6: %s, want ddl_nk6_x", got)
	}
	// A deferrable one is another.
	e.run(`CREATE TABLE ddl_nk7 (a integer UNIQUE, UNIQUE (a) DEFERRABLE, PRIMARY KEY (a))`)
	if got := e.scalar(`SELECT group_concat(relname) FROM (SELECT relname FROM pg_class WHERE relkind = 'i' AND oid IN (SELECT indexrelid FROM pg_index WHERE indrelid = ?) ORDER BY oid)`,
		int64(e.class("ddl_nk7").OID)); got != "ddl_nk7_pkey,ddl_nk7_a_key" {
		t.Errorf("indexes of ddl_nk7: %s, want ddl_nk7_pkey,ddl_nk7_a_key", got)
	}
}

func TestCreateIndexErrors(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_index_t (a integer, b text, c integer, d char(3))`)
	e.run(`CREATE UNIQUE INDEX ddl_index_u ON ddl_index_t (b, c)`)
	e.settle()
	// The cases of index.out, with the position each has there, then the cases that it does not run.
	for _, c := range []struct{ sql, code, msg, at string }{
		{`CREATE INDEX ON ddl_index_t (nosuch)`, "42703", `column "nosuch" does not exist`, ""},
		{`CREATE INDEX ON ddl_index_t ((nosuch + 1))`, "42703", `column "nosuch" does not exist`, "nosuch + 1"},
		{`CREATE INDEX ON ddl_index_nosuch (a)`, "42P01", `relation "ddl_index_nosuch" does not exist`, ""},
		{`CREATE INDEX ddl_index_u ON ddl_index_t (a)`, "42P07", `relation "ddl_index_u" already exists`, ""},
		{`CREATE INDEX ddl_index_t ON ddl_index_t (a)`, "42P07", `relation "ddl_index_t" already exists`, ""},
		{`CREATE INDEX ddl_index_x ON ddl_index_t ((a + random()::integer))`, "42P17", `functions in index expression must be marked IMMUTABLE`, ""},
		{`CREATE INDEX ddl_index_x ON ddl_index_t (a) WHERE random() > 0`, "42P17", `functions in index predicate must be marked IMMUTABLE`, ""},
		{`CREATE INDEX ddl_index_x ON ddl_index_t ((sum(a)))`, "42803", `aggregate functions are not allowed in index expressions`, "sum(a)"},
		{`CREATE INDEX ddl_index_x ON ddl_index_t ((a > (SELECT 1)))`, "0A000", `cannot use subquery in index expression`, "(SELECT"},
		{`CREATE INDEX ddl_index_x ON ddl_index_t (a) WHERE sum(a) > 0`, "42803", `aggregate functions are not allowed in index predicates`, "sum(a)"},
		{`CREATE INDEX ddl_index_x ON ddl_index_t USING ddl_index_nosuch (a)`, "42704", `access method "ddl_index_nosuch" does not exist`, ""},
		{`CREATE INDEX ddl_index_x ON ddl_index_t (a ddl_index_nosuch_ops)`, "42704", `operator class "ddl_index_nosuch_ops" does not exist for access method "btree"`, ""},
		{`CREATE INDEX ddl_index_x ON ddl_index_t (a text_ops)`, "42804", `operator class "text_ops" does not accept data type integer`, ""},
		{`CREATE INDEX ddl_index_x ON ddl_index_t USING hash (a, b)`, "0A000", `access method "hash" does not support multicolumn indexes`, ""},
		{`CREATE UNIQUE INDEX ddl_index_x ON ddl_index_t USING hash (a)`, "0A000", `access method "hash" does not support unique indexes`, ""},
		{`CREATE INDEX ddl_index_x ON ddl_index_t (a) INCLUDE (ddl_index_nosuch)`, "42703", `column "ddl_index_nosuch" does not exist`, ""},
		{`CREATE INDEX ddl_index_x ON ddl_index_t (ctid)`, "0A000", `index creation on system columns is not supported`, ""},
		{`CREATE INDEX ddl_index_x ON pg_class (relname)`, "42501", `permission denied: "pg_class" is a system catalog`, ""},
		{`CREATE INDEX ddl_index_x ON ddl_index_nosuch_s.t (a)`, "3F000", `schema "ddl_index_nosuch_s" does not exist`, ""},
		// What PostgreSQL gives for the clauses that index.sql does not run.
		{`CREATE INDEX ddl_index_x ON ddl_index_t (a) INCLUDE ((a + 1))`, "0A000", `expressions are not supported in included columns`, ""},
		{`CREATE INDEX ddl_index_x ON ddl_index_t (a COLLATE "C")`, "42804", `collations are not supported by type integer`, ""},
		{`CREATE INDEX ddl_index_x ON ddl_index_t (b COLLATE "ucs_basic")`, "0A000", `collation "ucs_basic" is not supported in pqlite yet`, ""},
		{`CREATE INDEX ddl_index_x ON ddl_index_t USING hash (a DESC)`, "0A000", `access method "hash" does not support ASC/DESC options`, ""},
		{`CREATE INDEX ddl_index_x ON ddl_index_t USING hash (a NULLS FIRST)`, "0A000", `access method "hash" does not support NULLS FIRST/LAST options`, ""},
		{`CREATE INDEX ddl_index_x ON ddl_index_t USING gist (a)`, "42704", `data type integer has no default operator class for access method "gist"`, ""},
		{`CREATE INDEX ddl_index_x ON ddl_index_t (a) WITH (fillfactor = 70)`, "0A000", `index storage parameters are not supported in pqlite yet`, ""},
		{`CREATE INDEX ddl_index_x ON ddl_index_t (a) TABLESPACE ddl_index_nosuch`, "42704", `tablespace "ddl_index_nosuch" does not exist`, ""},
		{`CREATE INDEX ddl_index_x ON ddl_index_t (` + strings.TrimSuffix(strings.Repeat("a, ", 33), ", ") + `)`, "54011", `cannot use more than 32 columns in an index`, ""},
		{`CREATE INDEX ddl_index_x ON ddl_index_t (a) WHERE a > (SELECT 1)`, "0A000", `cannot use subquery in index predicate`, "(SELECT"},
	} {
		e.wantFail(c.sql, c.code, c.msg, c.at)
	}
	if got := e.scalar(`SELECT count(*) FROM pg_class WHERE relname = 'ddl_index_x'`); got != "0" {
		t.Errorf("a failed CREATE INDEX left %s relations", got)
	}
	e.checkPhys()

	// A block: CREATE INDEX CONCURRENTLY is refused in it, and in a statement of a query string
	// with several; outside of one it is a normal build.
	e.x.InBlock = true
	e.wantExec(`CREATE INDEX CONCURRENTLY ddl_index_x ON ddl_index_t (a)`, "25001", `CREATE INDEX CONCURRENTLY cannot run inside a transaction block`, "")
	e.run(`CREATE INDEX ddl_index_tx ON ddl_index_t (b)`)
	e.x.InBlock = false
	e.x.TopLevel = false
	e.wantExec(`CREATE INDEX CONCURRENTLY ddl_index_x ON ddl_index_t (a)`, "25001", `CREATE INDEX CONCURRENTLY cannot be executed from a function`, "")
	e.x.TopLevel = true
	e.run(`CREATE INDEX CONCURRENTLY ddl_index_x ON ddl_index_t (a)`)
}

// TestCreateIndexOnEveryType: every type that SQLite compares as PostgreSQL does has an index with the
// operator class and collation that PostgreSQL gives it, and the SQLite index of a unique one refuses
// a second key that PostgreSQL counts as equal (a char(n) one with other trailing blanks, a float8 0 and -0).
func TestCreateIndexOnEveryType(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	for _, c := range []struct {
		typ, opclass string
		coll         uint32
		first, dup   driver.Value
	}{
		{"smallint", "int2_ops", 0, int64(1), int64(1)},
		{"integer", "int4_ops", 0, int64(1), int64(1)},
		{"bigint", "int8_ops", 0, int64(1), int64(1)},
		{"oid", "oid_ops", 0, int64(1), int64(1)},
		{"text", "text_ops", defaultCollation, "a", "a"},
		{"varchar(4)", "text_ops", defaultCollation, "a", "a"},
		{"char(4)", "bpchar_ops", defaultCollation, "ab", "ab  "},
		{`"char"`, "char_ops", 0, "a", "a"},
		{"real", "float4_ops", 0, 1.5, 1.5},
		{"float8", "float8_ops", 0, 0.0, math.Copysign(0, -1)},
		{"bytea", "bytea_ops", 0, []byte{1}, []byte{1}},
		{"boolean", "bool_ops", 0, int64(1), int64(1)},
	} {
		e.run(`CREATE TABLE ddl_cmp (a ` + c.typ + `)`)
		e.run(`CREATE INDEX ddl_cmp_i ON ddl_cmp (a)`)
		e.run(`CREATE UNIQUE INDEX ddl_cmp_p ON ddl_cmp (a) WHERE a IS NOT NULL`)
		e.run(`CREATE UNIQUE INDEX ddl_cmp_u ON ddl_cmp (a)`)
		for _, name := range []string{"ddl_cmp_i", "ddl_cmp_p", "ddl_cmp_u"} {
			_, ix := e.indexRow(name)
			if !slices.Equal(ix.Class, []uint32{e.opclassOID(c.opclass, btreeAM)}) || !slices.Equal(ix.Collation, []uint32{c.coll}) {
				t.Errorf("%s on %s: indclass %v, indcollation %v, want %s and %d", name, c.typ, ix.Class, ix.Collation, c.opclass, c.coll)
			}
		}
		ins := fmt.Sprintf(`INSERT INTO t%d (c1) VALUES (?)`, e.class("ddl_cmp").OID)
		if _, err := e.x.Conn.Exec(ctx, ins, c.first); err != nil {
			t.Errorf("%s: first key: %v", c.typ, err)
		}
		if _, err := e.x.Conn.Exec(ctx, ins, c.dup); !isCode(err, pgerr.UniqueViolation) {
			t.Errorf("%s: a second key that is equal: %v, want 23505", c.typ, err)
		}
		e.run(`DROP TABLE ddl_cmp`)
	}
}

// TestCreateIndexOnRows: CREATE INDEX over rows that are there calls pgi and pgv in SQLite, which find
// their function context where Exec puts it, with nothing set by the caller.
func TestCreateIndexOnRows(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.run(`CREATE TABLE ddl_ixr (a integer, b text)`)
	e.run(`CREATE TABLE ddl_ixd (b text)`)
	for _, ins := range []string{`INSERT INTO t%d VALUES (1, 'X'), (2, 'y')`, `INSERT INTO t%d (c1) VALUES ('X'), ('x')`} {
		name := "ddl_ixr"
		if strings.Contains(ins, "(c1)") {
			name = "ddl_ixd"
		}
		if _, err := e.x.Conn.Exec(ctx, fmt.Sprintf(ins, e.class(name).OID)); err != nil {
			t.Fatal(err)
		}
	}
	for _, sql := range []string{
		`CREATE INDEX ddl_ixr_e ON ddl_ixr (lower(b))`,
		`CREATE INDEX ddl_ixr_w ON ddl_ixr (a) WHERE lower(b) = 'x'`,
		`CREATE UNIQUE INDEX ddl_ixr_u ON ddl_ixr (lower(b))`,
	} {
		e.run(sql)
	}
	if e.x.Conn.Data != nil {
		t.Errorf("Conn.Data is %v after Exec, want what it was before", e.x.Conn.Data)
	}
	// Rows that repeat a key: the error is PostgreSQL's, with the key as pg_get_indexdef_columns prints it.
	e.settle()
	pe := e.wantFail(`CREATE UNIQUE INDEX ddl_ixd_u ON ddl_ixd (lower(b))`, "23505", `could not create unique index "ddl_ixd_u"`, "")
	if pe.Detail != "Key (lower(b))=(x) is duplicated." {
		t.Errorf("detail %q, want Key (lower(b))=(x) is duplicated.", pe.Detail)
	}
}

// TestIndexPhysDDL: the SQLite index of an index relation is a plain index of the key columns, except
// for an expression, a predicate and NULLS NOT DISTINCT.
func TestIndexPhysDDL(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.run(`CREATE TABLE ddl_pi (a integer, b text, c char(3), d integer)`)
	tbl := e.class("ddl_pi").OID
	for _, c := range []struct {
		sql, name string
		want      []string // %[1]d is the OID of the table, %[2]d the one of the index
	}{
		{`CREATE INDEX ddl_pi_1 ON ddl_pi (a, b DESC)`, "ddl_pi_1", []string{`CREATE INDEX i%[2]d ON t%[1]d (c1, c2 DESC)`}},
		{`CREATE UNIQUE INDEX ddl_pi_2 ON ddl_pi (a) INCLUDE (b)`, "ddl_pi_2", []string{`CREATE UNIQUE INDEX i%[2]d ON t%[1]d (c1)`}},
		{`CREATE INDEX ddl_pi_3 ON ddl_pi (a NULLS FIRST)`, "ddl_pi_3", []string{`CREATE INDEX i%[2]d ON t%[1]d (c1)`}},
		{`CREATE INDEX ddl_pi_4 ON ddl_pi (c)`, "ddl_pi_4", []string{`CREATE INDEX i%[2]d ON t%[1]d (c3)`}},
		{`CREATE INDEX ddl_pi_5 ON ddl_pi (a) WHERE d > 0`, "ddl_pi_5", []string{`CREATE INDEX i%[2]d ON t%[1]d (c1) WHERE (c4 > 0)`}},
		{`CREATE UNIQUE INDEX ddl_pi_6 ON ddl_pi (a, c) NULLS NOT DISTINCT`, "ddl_pi_6",
			[]string{`CREATE UNIQUE INDEX i%[2]d ON t%[1]d (c1, c3)`, `CREATE UNIQUE INDEX i%[2]dn ON t%[1]d (c1 IS NULL, ifnull(c1, 0), c3 IS NULL, ifnull(c3, 0) COLLATE RTRIM)`}},
	} {
		e.run(c.sql)
		cl := e.class(c.name)
		got, err := PhysIndexDDL(ctx, e.x.Tx.Snapshot, cl.OID)
		if err != nil {
			t.Fatal(err)
		}
		var want []string
		for _, w := range c.want {
			want = append(want, fmt.Sprintf(w, tbl, cl.OID))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s\n got  %q\n want %q", c.sql, got, want)
		}
	}
	// An expression is the SQLite text of the expression, with a callback for a function; a text
	// expression of char(n) compares with RTRIM.
	e.run(`CREATE INDEX ddl_pi_8 ON ddl_pi (lower(b), (d + 1), ((c || 'x')::char(5)))`)
	cl := e.class("ddl_pi_8")
	got, err := PhysIndexDDL(ctx, e.x.Tx.Snapshot, cl.OID)
	if err != nil || len(got) != 1 || !strings.Contains(got[0], "pgi(") || !strings.Contains(got[0], "c4 + 1") || !strings.Contains(got[0], "COLLATE RTRIM") {
		t.Errorf("expression index: %q, %v", got, err)
	}
	// A missing relation is an error.
	if got, err := PhysIndexDDL(ctx, e.x.Tx.Snapshot, 0); err == nil {
		t.Errorf("PhysIndexDDL of a missing relation: %q, no error", got)
	}
}

// TestIndexCallbacksOnEveryConnection is V1: an index of the SQLite table calls pgi, which is
// registered deterministic, so an expression index and a partial index whose predicate calls a function
// work on the writer and on a reader alike, and integrity_check evaluates them.
func TestIndexCallbacksOnEveryConnection(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.run(`CREATE TABLE ddl_v1 (a integer, b text)`)
	tbl := fmt.Sprintf("t%d", e.class("ddl_v1").OID)
	e.x.Conn.Data = e.x.Fn
	const lower = 870 // F_LOWER
	for _, sql := range []string{
		fmt.Sprintf(`CREATE INDEX i_v1_e ON %s (pgi(%d, c2))`, tbl, lower),
		fmt.Sprintf(`CREATE UNIQUE INDEX i_v1_p ON %s (c1) WHERE pgi(%d, c2) = 'x'`, tbl, lower),
		fmt.Sprintf(`INSERT INTO %s VALUES (1, 'X'), (2, 'x'), (3, 'y'), (4, 'Y')`, tbl),
	} {
		if _, err := e.x.Conn.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	e.end("COMMIT")
	r, err := e.db.OpenReader()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	r.Data = &pgfunc.Ctx{Env: pgtypes.DefaultEnv()}
	for _, c := range []struct {
		name string
		run  func(sql string) [][]string
	}{
		{"writer", func(sql string) [][]string { return e.rows(sql) }},
		{"reader", func(sql string) [][]string { return queryRows(t, r, sql) }},
	} {
		if got := c.run(`PRAGMA integrity_check`); len(got) != 1 || got[0][0] != "ok" {
			t.Errorf("%s: integrity_check %v", c.name, got)
		}
		if got := c.run(fmt.Sprintf(`SELECT count(*) FROM %s INDEXED BY i_v1_e WHERE pgi(%d, c2) = 'x'`, tbl, lower)); got[0][0] != "2" {
			t.Errorf("%s: expression index finds %s rows, want 2", c.name, got[0][0])
		}
		if got := c.run(fmt.Sprintf(`SELECT c1 FROM %s INDEXED BY i_v1_p WHERE pgi(%d, c2) = 'x' ORDER BY c1`, tbl, lower)); len(got) != 2 || got[0][0] != "1" || got[1][0] != "2" {
			t.Errorf("%s: partial index finds %v, want 1 and 2", c.name, got)
		}
	}
	// The writer enforces a unique partial index through the callback too.
	e.begin()
	if _, err := e.x.Conn.Exec(ctx, fmt.Sprintf(`INSERT INTO %s VALUES (1, 'x')`, tbl)); err == nil {
		t.Error("a duplicate of the partial unique index was accepted")
	}
	if _, err := e.x.Conn.Exec(ctx, fmt.Sprintf(`INSERT INTO %s VALUES (3, 'z')`, tbl)); err != nil {
		t.Errorf("a row outside the partial index: %v", err)
	}
}

// TestIndexInlinedMutability: CheckMutability and CheckPredicate plan the expression first, which inlines a
// stable SQL function such as textanycat (b || a with a an integer) into an immutable one, so the index is
// accepted and SQLite gets the planned text.
func TestIndexInlinedMutability(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.run(`CREATE TABLE ddl_im (a integer, b text)`)
	e.insertRows("ddl_im", "c1, c2", "(1, 'x')")
	e.run(`CREATE INDEX ddl_im_e ON ddl_im ((b || a))`)
	e.run(`CREATE INDEX ddl_im_p ON ddl_im (a) WHERE (b || 1) = 'x1'`)
	for _, name := range []string{"ddl_im_e", "ddl_im_p"} {
		got, err := PhysIndexDDL(ctx, e.x.Tx.Snapshot, e.class(name).OID)
		if err != nil || len(got) != 1 || !strings.Contains(got[0], "||") {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	e.settle()
	e.fails(`CREATE INDEX ddl_im_v ON ddl_im ((b || random()::text))`, "42P17", `functions in index expression must be marked IMMUTABLE`)
}
