package ddl

import (
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func (e *env) deparser() *Deparser { return &Deparser{Cat: e.x.Tx.Snapshot, Path: e.x.Path} }

// attrByName is the column of the table that has the name.
func (e *env) attrByName(rel uint32, name string) *catalog.Attribute {
	e.t.Helper()
	attrs, err := e.x.Tx.Attributes(ctxb, rel)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, a := range attrs {
		if a.Name == name {
			return a
		}
	}
	e.t.Fatalf("no column %s", name)
	return nil
}

// TestDeparseAgainstPostgres: pg_get_constraintdef, pg_get_indexdef and pg_get_expr of the constraints, indexes and
// defaults of deparse_pg_test.go, whose expected text PostgreSQL 18.7 wrote, in the plain and the pretty form.
func TestDeparseAgainstPostgres(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE k (a int, b int, c text, d numeric(8,3), e timestamptz, f timestamp, g date, h bool, i varchar(10), j int[], k float8, l char(3), m bytea, n time)`)
	k := e.class("k")
	for _, c := range deparseChecks {
		e.run(`ALTER TABLE k ADD CONSTRAINT ` + c.name + ` CHECK (` + c.expr + `)`)
		con := e.constraints(k.OID)[c.name]
		for i, want := range []string{c.plain, c.pretty} {
			got, found, err := e.deparser().ConstraintDef(ctxb, con.OID, PrettyFlags(i == 1))
			if err != nil || !found || got != want {
				t.Errorf("%s pretty=%v: got %q, %v, %v; want %q", c.name, i == 1, got, found, err, want)
			}
		}
	}
	for _, x := range deparseIndexes {
		e.run(x.create)
		oid := e.class(x.name).OID
		for i, want := range []string{x.plain, x.pretty} {
			got, found, err := e.deparser().IndexDef(ctxb, oid, 0, PrettyFlags(i == 1))
			if err != nil || !found || got != want {
				t.Errorf("%s pretty=%v: got %q, %v, %v; want %q", x.name, i == 1, got, found, err, want)
			}
		}
	}
	cols := make([]string, len(deparseDefaults))
	for i, d := range deparseDefaults {
		cols[i] = d.column
	}
	e.run(`CREATE TABLE kd (` + strings.Join(cols, ", ") + `)`)
	kd := e.class("kd")
	defs, err := e.x.Tx.AttrDefs(ctxb, kd.OID)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range deparseDefaults {
		num := e.attrByName(kd.OID, d.name).Num
		i := slices.IndexFunc(defs, func(x *catalog.AttrDef) bool { return x.Num == num })
		if i < 0 {
			t.Errorf("%s: no default stored", d.name)
			continue
		}
		for j, want := range []string{d.plain, d.pretty} {
			got, found, err := e.deparser().GetExpr(ctxb, defs[i].Bin, kd.OID, PrettyFlags(j == 1))
			if err != nil || !found || got != want {
				t.Errorf("default of %s pretty=%v: got %q, %v, %v; want %q", d.name, j == 1, got, found, err, want)
			}
		}
	}
}

// TestDeparseGolden is the constraint and index part of tests/golden/catalog/catalog_deparse, without the MATCH FULL
// key: constraint types, actions, DEFERRABLE and NOT VALID, and the schema of a table that the search path may or may
// not show. The expected text is that of PostgreSQL 18.7.
func TestDeparseGolden(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE dp_p (id int PRIMARY KEY, code text UNIQUE, a int, b int, CONSTRAINT dp_p_ab UNIQUE (a, b))`)
	e.run(`CREATE TABLE dp_c (id bigserial PRIMARY KEY, pid int NOT NULL REFERENCES dp_p ON DELETE CASCADE, pa int, pb int,
		qty numeric(10,2) DEFAULT 0 CHECK (qty >= 0), name varchar(40) DEFAULT 'x'::text, created timestamptz DEFAULT now(),
		flag boolean DEFAULT true NOT NULL, kind text CHECK (kind IN ('a', 'b')), lo int, hi int,
		CONSTRAINT dp_c_range CHECK (lo < hi AND lo > -1),
		CONSTRAINT dp_c_ab FOREIGN KEY (pa, pb) REFERENCES dp_p (a, b) ON UPDATE SET NULL DEFERRABLE INITIALLY DEFERRED)`)
	e.run(`ALTER TABLE dp_c ADD CONSTRAINT dp_c_nv CHECK (hi < 1000) NOT VALID`)
	e.run(`CREATE INDEX dp_c_name ON dp_c (name)`)
	e.run(`CREATE UNIQUE INDEX dp_c_lower ON dp_c (lower(name), pid DESC NULLS LAST)`)
	e.run(`CREATE INDEX dp_c_part ON dp_c (created) WHERE flag`)
	e.run(`CREATE INDEX dp_c_incl ON dp_c (pid) INCLUDE (qty)`)
	e.run(`CREATE INDEX dp_c_pat ON dp_c (kind text_pattern_ops)`)
	e.run(`CREATE INDEX dp_c_coll ON dp_c (name COLLATE "C" ASC NULLS FIRST)`)
	for _, c := range []struct{ table, name, plain, pretty string }{
		{"dp_c", "dp_c_ab", `FOREIGN KEY (pa, pb) REFERENCES dp_p(a, b) ON UPDATE SET NULL DEFERRABLE INITIALLY DEFERRED`, ``},
		{"dp_c", "dp_c_flag_not_null", `NOT NULL flag`, ``},
		{"dp_c", "dp_c_kind_check", `CHECK ((kind = ANY (ARRAY['a'::text, 'b'::text])))`, `CHECK (kind = ANY (ARRAY['a'::text, 'b'::text]))`},
		{"dp_c", "dp_c_nv", `CHECK ((hi < 1000)) NOT VALID`, `CHECK (hi < 1000) NOT VALID`},
		{"dp_c", "dp_c_pid_fkey", `FOREIGN KEY (pid) REFERENCES dp_p(id) ON DELETE CASCADE`, ``},
		{"dp_c", "dp_c_pkey", `PRIMARY KEY (id)`, ``},
		{"dp_c", "dp_c_qty_check", `CHECK ((qty >= (0)::numeric))`, `CHECK (qty >= 0::numeric)`},
		{"dp_c", "dp_c_range", `CHECK (((lo < hi) AND (lo > '-1'::integer)))`, `CHECK (lo < hi AND lo > '-1'::integer)`},
		{"dp_p", "dp_p_ab", `UNIQUE (a, b)`, ``},
		{"dp_p", "dp_p_code_key", `UNIQUE (code)`, ``},
		{"dp_p", "dp_p_id_not_null", `NOT NULL id`, ``},
	} {
		con := e.constraints(e.class(c.table).OID)[c.name]
		if con == nil {
			t.Errorf("no constraint %s", c.name)
			continue
		}
		for i, want := range []string{c.plain, c.pretty} {
			if want == "" {
				want = c.plain
			}
			if got, found, err := e.deparser().ConstraintDef(ctxb, con.OID, PrettyFlags(i == 1)); err != nil || !found || got != want {
				t.Errorf("%s pretty=%v: got %q, %v, %v; want %q", c.name, i == 1, got, found, err, want)
			}
		}
	}
	for name, want := range map[string]string{
		"dp_c_coll":  `CREATE INDEX dp_c_coll ON public.dp_c USING btree (name COLLATE "C" NULLS FIRST)`,
		"dp_c_incl":  `CREATE INDEX dp_c_incl ON public.dp_c USING btree (pid) INCLUDE (qty)`,
		"dp_c_lower": `CREATE UNIQUE INDEX dp_c_lower ON public.dp_c USING btree (lower((name)::text), pid DESC NULLS LAST)`,
		"dp_c_name":  `CREATE INDEX dp_c_name ON public.dp_c USING btree (name)`,
		"dp_c_part":  `CREATE INDEX dp_c_part ON public.dp_c USING btree (created) WHERE flag`,
		"dp_c_pat":   `CREATE INDEX dp_c_pat ON public.dp_c USING btree (kind text_pattern_ops)`,
		"dp_c_pkey":  `CREATE UNIQUE INDEX dp_c_pkey ON public.dp_c USING btree (id)`,
	} {
		if got, found, err := e.deparser().IndexDef(ctxb, e.class(name).OID, 0, PrettyFlags(false)); err != nil || !found || got != want {
			t.Errorf("%s: got %q, %v, %v; want %q", name, got, found, err, want)
		}
	}
	// pg_get_indexdef(oid, column, pretty): the whole definition for 0, then a column, and nothing beyond the last.
	lower := e.class("dp_c_lower").OID
	for i, want := range map[int]string{
		0: `CREATE UNIQUE INDEX dp_c_lower ON dp_c USING btree (lower(name::text), pid DESC NULLS LAST)`,
		1: `lower(name::text)`, 2: `pid`, 3: ``,
	} {
		if got, found, err := e.deparser().IndexDef(ctxb, lower, i, PrettyFlags(true)); err != nil || !found || got != want {
			t.Errorf("column %d: got %q, %v, %v; want %q", i, got, found, err, want)
		}
	}
	// The expressions of the stored trees.
	_, ix := e.indexRow("dp_c_lower")
	_, part := e.indexRow("dp_c_part")
	dpc := e.class("dp_c").OID
	for _, c := range []struct{ tree, want string }{{ix.Exprs, `lower((name)::text)`}, {part.Pred, `flag`}} {
		if got, found, err := e.deparser().GetExpr(ctxb, c.tree, dpc, PrettyFlags(false)); err != nil || !found || got != c.want {
			t.Errorf("tree %q: got %q, %v, %v; want %q", c.tree, got, found, err, c.want)
		}
	}
	// A missing constraint, index or relation is NULL, not an error.
	if _, found, err := e.deparser().ConstraintDef(ctxb, 0, PrettyFlags(false)); found || err != nil {
		t.Errorf("constraint 0: %v, %v", found, err)
	}
	if _, found, err := e.deparser().IndexDef(ctxb, 0, 0, PrettyFlags(false)); found || err != nil {
		t.Errorf("index 0: %v, %v", found, err)
	}

	e.run(`CREATE SCHEMA "Dp"`)
	e.run(`CREATE TABLE "Dp"."T" ("Id" int PRIMARY KEY, "Ref" int REFERENCES "Dp"."T" ("Id"), "select" int CHECK ("select" <> 0))`)
	e.run(`CREATE INDEX "T Idx" ON "Dp"."T" ("Ref", "select")`)
	nsp := e.namespace("Dp").OID
	fk := e.constraints(e.classIn(nsp, "T").OID)["T_Ref_fkey"]
	idx := e.classIn(nsp, "T Idx").OID
	for _, c := range []struct {
		path   []string
		wantFK string
	}{
		{nil, `FOREIGN KEY ("Ref") REFERENCES "Dp"."T"("Id")`},
		{[]string{"Dp", "public"}, `FOREIGN KEY ("Ref") REFERENCES "T"("Id")`},
	} {
		e.setPath(c.path...)
		if got, _, err := e.deparser().ConstraintDef(ctxb, fk.OID, PrettyFlags(false)); err != nil || got != c.wantFK {
			t.Errorf("path %v: got %q, %v; want %q", c.path, got, err, c.wantFK)
		}
		// The plain index definition names the table with its schema whatever the path.
		const wantIdx = `CREATE INDEX "T Idx" ON "Dp"."T" USING btree ("Ref", "select")`
		if got, _, err := e.deparser().IndexDef(ctxb, idx, 0, PrettyFlags(false)); err != nil || got != wantIdx {
			t.Errorf("path %v: got %q, %v; want %q", c.path, got, err, wantIdx)
		}
	}
}

// TestDeparseSQLSyntax: the calls that the grammar turns into a function that the SQL standard writes in its own
// syntax, as get_func_sql_syntax prints them. The analyzer does not build every one of them yet, so the trees are
// built here.
func TestDeparseSQLSyntax(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_ds (c text, m bytea, e timestamptz, n time)`)
	rel := e.class("ddl_ds").OID
	attrs, err := e.x.Tx.Attributes(ctxb, rel)
	if err != nil {
		t.Fatal(err)
	}
	col := func(name string) analyze.Expr {
		a := e.attrByName(rel, name)
		return &analyze.Var{RT: 1, Att: a.Num, Type: a.TypeID, TypMod: -1, Coll: a.Collation}
	}
	text := func(s string) analyze.Expr { return &analyze.Const{Type: pgoid.TEXTOID, TypMod: -1, Coll: 100, Val: s} }
	num := func(n int64) analyze.Expr { return &analyze.Const{Type: pgoid.INT4OID, TypMod: -1, Val: n} }
	call := func(id int32, args ...analyze.Expr) analyze.Expr {
		return &analyze.FuncExpr{FuncID: uint32(id), Format: analyze.CoerceSQLSyntax, Args: args}
	}
	c, m, ts, n := col("c"), col("m"), col("e"), col("n")
	for _, tc := range []struct {
		e    analyze.Expr
		want string
	}{
		{call(pgoid.F_BTRIM_TEXT, c), `TRIM(BOTH FROM c)`},
		{call(pgoid.F_BTRIM_BYTEA_BYTEA, m, m), `TRIM(BOTH m FROM m)`},
		{call(pgoid.F_LTRIM_TEXT_TEXT, c, text("x")), `TRIM(LEADING 'x'::text FROM c)`},
		{call(pgoid.F_RTRIM_TEXT, c), `TRIM(TRAILING FROM c)`},
		{call(pgoid.F_SUBSTRING_TEXT_INT4_INT4, c, num(2), num(3)), `SUBSTRING(c FROM 2 FOR 3)`},
		{call(pgoid.F_SUBSTRING_TEXT_INT4, c, num(2)), `SUBSTRING(c FROM 2)`},
		{call(pgoid.F_SUBSTRING_TEXT_TEXT_TEXT, c, text("a"), text("#")), `SUBSTRING(c SIMILAR 'a'::text ESCAPE '#'::text)`},
		{call(pgoid.F_POSITION_TEXT_TEXT, c, text("a")), `POSITION(('a'::text) IN (c))`},
		{call(pgoid.F_OVERLAY_TEXT_TEXT_INT4_INT4, c, text("x"), num(2), num(1)), `OVERLAY(c PLACING 'x'::text FROM 2 FOR 1)`},
		{call(pgoid.F_OVERLAY_BYTEA_BYTEA_INT4, m, m, num(1)), `OVERLAY(m PLACING m FROM 1)`},
		{call(pgoid.F_EXTRACT_TEXT_TIMESTAMPTZ, text("year"), ts), `EXTRACT(year FROM e)`},
		{call(pgoid.F_TIMEZONE_TEXT_TIMESTAMPTZ, text("UTC"), ts), `(e AT TIME ZONE 'UTC'::text)`},
		{call(pgoid.F_TIMEZONE_TIMESTAMPTZ, ts), `(e AT LOCAL)`},
		{call(pgoid.F_OVERLAPS_TIME_TIME_TIME_TIME, n, n, n, n), `((n, n) OVERLAPS (n, n))`},
		{call(pgoid.F_IS_NORMALIZED, c), `(c IS NORMALIZED)`},
		{call(pgoid.F_IS_NORMALIZED, c, text("NFD")), `(c IS NFD NORMALIZED)`},
		{call(pgoid.F_NORMALIZE, c), `NORMALIZE(c)`},
		{call(pgoid.F_NORMALIZE, c, text("NFC")), `NORMALIZE(c, NFC)`},
		{call(pgoid.F_PG_COLLATION_FOR, c), `COLLATION FOR (c)`},
		{call(pgoid.F_SYSTEM_USER), `SYSTEM_USER`},
	} {
		for _, pretty := range []bool{false, true} {
			got, err := e.deparser().DeparseExpr(ctxb, tc.e, attrs, PrettyFlags(pretty))
			if err != nil || got != tc.want {
				t.Errorf("%s pretty=%v: got %q, %v", tc.want, pretty, got, err)
			}
		}
	}
}

// TestDeparseRefusesWhatItCannotPrint: a node that a default, CHECK constraint or index cannot hold is an internal
// error, never a guess at its text; the whole-row and outer references, which it cannot print yet, are 0A000.
func TestDeparseRefusesWhatItCannotPrint(t *testing.T) {
	e := newEnv(t)
	for _, tc := range []struct {
		e    analyze.Expr
		code string
	}{
		{&analyze.Param{ID: 1, Type: pgoid.INT4OID, TypMod: -1}, pgerr.InternalError},
		{&analyze.SetToDefault{Type: pgoid.INT4OID, TypMod: -1}, pgerr.InternalError},
		{&analyze.Aggref{}, pgerr.InternalError},
		{&analyze.Var{RT: 1, Att: 0, Type: pgoid.INT4OID}, pgerr.FeatureNotSupported},
		{&analyze.Var{RT: 1, Att: 1, LevelsUp: 1, Type: pgoid.INT4OID}, pgerr.FeatureNotSupported},
	} {
		_, err := e.deparser().DeparseExpr(ctxb, tc.e, nil, PrettyFlags(false))
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != tc.code {
			t.Errorf("%T: error %v, want code %s", tc.e, err, tc.code)
		}
	}
}

// TestGetExprErrors: pg_get_expr of a query, of variables without a relation, and of a relation that does not exist.
func TestGetExprErrors(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_ge (a int, b int CHECK (b > 0))`)
	rel := e.class("ddl_ge").OID
	con := e.constraints(rel)["ddl_ge_b_check"]
	for _, tc := range []struct {
		text  string
		relid uint32
		msg   string
	}{
		{`{QUERY :commandType 1}`, rel, "input is a query, not an expression"},
		{con.Bin, 0, "expression contains variables"},
	} {
		_, found, err := e.deparser().GetExpr(ctxb, tc.text, tc.relid, PrettyFlags(false))
		if pe, ok := err.(*pgerr.Error); found || !ok || pe.Code != pgerr.InvalidParameterValue || pe.Message != tc.msg {
			t.Errorf("%q: %v, %v; want %q", tc.text, found, err, tc.msg)
		}
	}
	if s, found, err := e.deparser().GetExpr(ctxb, con.Bin, 123456, PrettyFlags(false)); found || err != nil {
		t.Errorf("missing relation: %q, %v, %v", s, found, err)
	}
	if s, found, err := e.deparser().GetExpr(ctxb, con.Bin, rel, PrettyFlags(false)); !found || err != nil || s != "(b > 0)" {
		t.Errorf("got %q, %v, %v", s, found, err)
	}
}
