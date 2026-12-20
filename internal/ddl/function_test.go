package ddl

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func init() {
	for _, sym := range []string{"sym", "f1", "f2"} {
		pgfunc.RegisterC("ddlfunc", sym, func(*pgfunc.Ctx, []pgtypes.Datum) (pgtypes.Datum, error) { return int64(1), nil })
	}
}

func TestCreateFunctionC(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	proc := func(name string) *catalog.Proc {
		t.Helper()
		ps, err := e.x.Tx.ProcsByName(ctx, name)
		if err != nil || len(ps) != 1 {
			t.Fatalf("pg_proc rows of %s: %d, %v; want 1", name, len(ps), err)
		}
		return ps[0]
	}

	tag, err := e.exec(`CREATE FUNCTION c_f1(int, text) RETURNS bool AS '/some/dir/ddlfunc.so', 'sym' LANGUAGE C STRICT STABLE PARALLEL SAFE`)
	if err != nil || tag != "CREATE FUNCTION" {
		t.Fatalf("CREATE FUNCTION: %q, %v", tag, err)
	}
	p := proc("c_f1")
	pub := e.namespace("public")
	if p.OID < 16384 || p.Namespace != pub.OID || p.Owner != 10 || p.Lang != 13 || p.Kind != 'f' || p.Src != "sym" ||
		p.Probin != "/some/dir/ddlfunc.so" || !p.Strict || p.RetSet || p.Volatile != 's' || p.Parallel != 's' ||
		p.NArgs != 2 || !slices.Equal(p.ArgTypes, []uint32{23, 25}) || p.RetType != 16 || p.ArgNames != nil || p.AllArgTypes != nil {
		t.Errorf("pg_proc row %+v", p)
	}
	deps, err := e.x.Tx.References(ctx, catalog.ObjectAddress{ClassID: 1255, ObjectID: p.OID})
	if err != nil || len(deps) != 1 || deps[0].Ref.ClassID != 2615 || deps[0].Ref.ObjectID != pub.OID || deps[0].Type != catalog.DepNormal {
		t.Errorf("pg_depend rows of the function: %v, %v; want one on the schema public (the types are pinned)", deps, err)
	}

	// One string in AS names the file; the symbol is the name of the function. Defaults of the options.
	if _, err := e.exec(`CREATE FUNCTION f2(a int, int) RETURNS int AS 'ddlfunc' LANGUAGE C`); err != nil {
		t.Fatal(err)
	}
	p = proc("f2")
	if p.Src != "f2" || p.Probin != "ddlfunc" || p.Strict || p.Volatile != 'v' || p.Parallel != 'u' || !slices.Equal(p.ArgNames, []string{"a", ""}) {
		t.Errorf("pg_proc row %+v", p)
	}

	// No arguments, and the schema as written.
	e.exec("CREATE SCHEMA c_s")
	if _, err := e.exec(`CREATE FUNCTION c_s.c_f0() RETURNS int AS 'ddlfunc', 'f1' LANGUAGE C IMMUTABLE PARALLEL RESTRICTED`); err != nil {
		t.Fatal(err)
	}
	if p = proc("c_f0"); p.Namespace != e.namespace("c_s").OID || p.NArgs != 0 || len(p.ArgTypes) != 0 || p.Volatile != 'i' || p.Parallel != 'r' {
		t.Errorf("pg_proc row %+v", p)
	}

	// Another argument list is another function; the same one is a duplicate unless OR REPLACE is given.
	if _, err := e.exec(`CREATE FUNCTION c_f1(int) RETURNS bool AS 'ddlfunc', 'sym' LANGUAGE C`); err != nil {
		t.Fatal(err)
	}
	_, err = e.exec(`CREATE FUNCTION c_f1(int, text) RETURNS bool AS 'ddlfunc', 'sym' LANGUAGE C`)
	wantErr(t, err, "42723", `function "c_f1" already exists with same argument types`)
	var oldOID uint32
	if ps, _ := e.x.Tx.ProcsByName(ctx, "c_f1"); len(ps) == 2 {
		for _, cp := range ps {
			if len(cp.ArgTypes) == 1 {
				oldOID = cp.OID
			}
		}
	}
	if oldOID == 0 {
		t.Fatalf("did not find 1-arg c_f1")
	}
	if _, err := e.exec(`CREATE OR REPLACE FUNCTION c_f1(int) RETURNS bool AS 'ddlfunc', 'f1' LANGUAGE C`); err != nil {
		t.Errorf("CREATE OR REPLACE of an existing function: %v", err)
	}
	if ps, _ := e.x.Tx.ProcsByName(ctx, "c_f1"); len(ps) == 2 {
		for _, cp := range ps {
			if len(cp.ArgTypes) == 1 && (cp.OID != oldOID || cp.Src != "f1") {
				t.Errorf("CREATE OR REPLACE changed OID (%d vs %d) or did not update src (%q)", cp.OID, oldOID, cp.Src)
			}
		}
	}
	if _, err := e.exec(`CREATE OR REPLACE FUNCTION c_new() RETURNS int AS 'ddlfunc', 'sym' LANGUAGE C`); err != nil {
		t.Errorf("CREATE OR REPLACE of a new function: %v", err)
	}

	// The validator: a library nobody registered, a symbol the library lacks.
	_, err = e.exec(`CREATE FUNCTION c_f3(int) RETURNS int AS 'nosuchfile' LANGUAGE C`)
	wantErr(t, err, "58P01", `could not access file "nosuchfile": No such file or directory`)
	_, err = e.exec(`CREATE FUNCTION c_f3(int) RETURNS int AS '/x/ddlfunc.so', 'nosuchsymbol' LANGUAGE C`)
	wantErr(t, err, "42883", `could not find function "nosuchsymbol" in file "/x/ddlfunc.so"`)
	if ps, _ := e.x.Tx.ProcsByName(ctx, "c_f3"); len(ps) != 0 {
		t.Errorf("a failed CREATE FUNCTION left %d rows", len(ps))
	}

	for _, c := range []struct{ sql, code, msg string }{
		{`CREATE FUNCTION c_f4() RETURNS int AS 'select 1' LANGUAGE internal`, "0A000", `CREATE FUNCTION in language "internal" is not supported in pqlite yet`},
		{`CREATE FUNCTION c_f4() RETURNS int AS 'ddlfunc'`, "42P13", "no language specified"},
		{`CREATE FUNCTION c_f4() RETURNS int LANGUAGE C`, "42P13", "no function body specified"},
		{`CREATE FUNCTION c_f4() AS 'ddlfunc' LANGUAGE C`, "42P13", "function result type must be specified"},
		{`CREATE FUNCTION c_f4() RETURNS SETOF int AS 'ddlfunc' LANGUAGE C`, "42883", `could not find function "c_f4" in file "ddlfunc"`},
		{`CREATE FUNCTION c_f4(OUT int) AS 'ddlfunc' LANGUAGE C`, "42883", `could not find function "c_f4" in file "ddlfunc"`},
		{`CREATE FUNCTION c_f4(OUT a int) RETURNS text AS 'ddlfunc' LANGUAGE C`, "42P13", "function result type must be integer because of OUT parameters"},
		{`CREATE FUNCTION c_f4(a int, a int) RETURNS int AS 'ddlfunc' LANGUAGE C`, "42P13", `parameter name "a" used more than once`},
		{`CREATE FUNCTION c_f4() RETURNS int ROWS 5 AS 'ddlfunc' LANGUAGE C`, "22023", "ROWS is not applicable when function does not return a set"},
		{`CREATE FUNCTION c_f4(int DEFAULT 1) RETURNS int AS 'ddlfunc' LANGUAGE C`, "0A000", "function arguments with defaults are not supported in pqlite yet"},
		{`CREATE FUNCTION c_f4() RETURNS int AS 'ddlfunc' LANGUAGE C LEAKPROOF`, "0A000", "the leakproof option of CREATE FUNCTION is not supported in pqlite yet"},
		{`CREATE FUNCTION c_f4() RETURNS int AS 'ddlfunc' LANGUAGE C PARALLEL MAYBE`, "42601", `parameter "parallel" must be SAFE, RESTRICTED, or UNSAFE`},
		{`CREATE PROCEDURE c_p4() AS 'ddlfunc' LANGUAGE C`, "0A000", "CREATE PROCEDURE is not supported in pqlite yet"},
		{`CREATE FUNCTION c_f4() RETURNS int RETURN 1`, "0A000", "a SQL function body is not supported in pqlite yet"},
		{`CREATE FUNCTION c_f4() RETURNS int BEGIN ATOMIC SELECT 1; END`, "0A000", "a SQL function body is not supported in pqlite yet"},
		{`CREATE FUNCTION c_f4() RETURNS int AS 'ddlfunc' LANGUAGE C STRICT STRICT`, "42601", "conflicting or redundant options"},
		{`CREATE FUNCTION c_f4(nosuchtype) RETURNS int AS 'ddlfunc' LANGUAGE C`, "42704", `type "nosuchtype" does not exist`},
		{`CREATE FUNCTION nosuchschema.c_f4() RETURNS int AS 'ddlfunc' LANGUAGE C`, "3F000", `schema "nosuchschema" does not exist`},
	} {
		_, err = e.exec(c.sql)
		wantErr(t, err, c.code, c.msg)
	}

	// The signature checks of ProcedureCreate, and the link symbol "-".
	_, err = e.exec(`CREATE FUNCTION c_f5(int) RETURNS anyelement AS 'ddlfunc', 'sym' LANGUAGE C`)
	pe := wantErr(t, err, "42P13", "cannot determine result data type")
	if want := "A result of type anyelement requires at least one input of type anyelement, anyarray, anynonarray, anyenum, anyrange, or anymultirange."; pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
	_, err = e.exec(`CREATE FUNCTION c_f5(anyelement) RETURNS anyrange AS 'ddlfunc', 'sym' LANGUAGE C`)
	pe = wantErr(t, err, "42P13", "cannot determine result data type")
	if want := "A result of type anyrange requires at least one input of type anyrange or anymultirange."; pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
	_, err = e.exec(`CREATE FUNCTION c_f5(anyelement) RETURNS anycompatible AS 'ddlfunc', 'sym' LANGUAGE C`)
	wantErr(t, err, "42P13", "cannot determine result data type")
	_, err = e.exec(`CREATE FUNCTION c_f5(int) RETURNS internal AS 'ddlfunc', 'sym' LANGUAGE C`)
	pe = wantErr(t, err, "42P13", `unsafe use of pseudo-type "internal"`)
	if want := "A result of type internal requires at least one input of type internal."; pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
	for _, sql := range []string{
		`CREATE FUNCTION c_f6(anyarray) RETURNS anyelement AS 'ddlfunc', 'sym' LANGUAGE C`,
		`CREATE FUNCTION c_f7(internal) RETURNS internal AS 'ddlfunc', 'sym' LANGUAGE C`,
	} {
		if _, err := e.exec(sql); err != nil {
			t.Errorf("%s: %v", sql, err)
		}
	}
	if _, err := e.exec(`CREATE FUNCTION f1(text) RETURNS int AS 'ddlfunc', '-' LANGUAGE C`); err != nil {
		t.Fatal(err)
	}
	if p = proc("f1"); p.Src != "f1" {
		t.Errorf("prosrc of the symbol '-' is %q, want the name of the function", p.Src)
	}
}

// TestDropFunctionPath: DROP FUNCTION name without an argument list collects the functions of every schema
// of the search_path, so overloads in two schemas make the name not unique; one with the same argument
// types as an earlier schema's is hidden by it.
func TestDropFunctionPath(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE SCHEMA ddl_dfp_a`)
	e.run(`CREATE SCHEMA ddl_dfp_b`)
	e.run(`CREATE FUNCTION ddl_dfp_a.f(int) RETURNS int AS 'ddlfunc', 'f1' LANGUAGE C`)
	e.run(`CREATE FUNCTION ddl_dfp_b.f(text) RETURNS int AS 'ddlfunc', 'f1' LANGUAGE C`)
	e.run(`CREATE FUNCTION ddl_dfp_b.g(int) RETURNS int AS 'ddlfunc', 'f1' LANGUAGE C`)
	e.run(`CREATE FUNCTION ddl_dfp_a.g(int) RETURNS int AS 'ddlfunc', 'f1' LANGUAGE C`)
	e.setPath("ddl_dfp_a", "ddl_dfp_b")
	_, err := e.exec(`DROP FUNCTION f`)
	pe := wantErr(t, err, "42725", `function name "f" is not unique`)
	if pe.Hint != "Specify the argument list to select the function unambiguously." {
		t.Errorf("HINT %q", pe.Hint)
	}
	if n := e.scalar(`SELECT count(*) FROM pg_proc WHERE proname = 'f'`); n != "2" {
		t.Errorf("%s functions f after the failed DROP, want 2", n)
	}
	// The g of the second schema has the argument types of the first's: only the first is a candidate.
	e.run(`DROP FUNCTION g`)
	if n := e.scalar(`SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = pronamespace WHERE proname = 'g' AND nspname = 'ddl_dfp_a'`); n != "0" {
		t.Errorf("the g of the first schema remains")
	}
	if n := e.scalar(`SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = pronamespace WHERE proname = 'g' AND nspname = 'ddl_dfp_b'`); n != "1" {
		t.Errorf("the g of the second schema went")
	}
}

// TestDropFunctionSkipping: the NOTICE of DROP FUNCTION IF EXISTS has the name and the argument types as
// written, with the parentheses also when there is no argument list.
func TestDropFunctionSkipping(t *testing.T) {
	e := newEnv(t)
	for sql, want := range map[string]string{
		`DROP FUNCTION IF EXISTS ddl_dfs_nosuch`:              `function ddl_dfs_nosuch() does not exist, skipping`,
		`DROP FUNCTION IF EXISTS ddl_dfs_nosuch()`:            `function ddl_dfs_nosuch() does not exist, skipping`,
		`DROP FUNCTION IF EXISTS ddl_dfs_nosuch(int)`:         `function ddl_dfs_nosuch(pg_catalog.int4) does not exist, skipping`,
		`DROP FUNCTION IF EXISTS ddl_dfs_nosuch(int, text[])`: `function ddl_dfs_nosuch(pg_catalog.int4,text[]) does not exist, skipping`,
		`DROP FUNCTION IF EXISTS public.ddl_dfs_nosuch(text)`: `function public.ddl_dfs_nosuch(text) does not exist, skipping`,
	} {
		if _, err := e.exec(sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		e.wantNotices(sql, want)
	}
}

// TestCreateFunctionLanguageName: the name of the language is looked up as written, so a string constant
// is not downcased, and the error of two AS items names the language of the function.
func TestCreateFunctionLanguageName(t *testing.T) {
	e := newEnv(t)
	e.fails(`CREATE FUNCTION ddl_cl() RETURNS int LANGUAGE 'SQL' AS 'select 1'`, "42704", `language "SQL" does not exist`)
	for _, sql := range []string{`LANGUAGE SQL`, `LANGUAGE sql`, `LANGUAGE 'sql'`, `LANGUAGE "sql"`} {
		e.run(`CREATE OR REPLACE FUNCTION ddl_cl() RETURNS int ` + sql + ` AS 'select 1'`)
	}
	e.fails(`CREATE FUNCTION ddl_cl2() RETURNS int LANGUAGE plpgsql AS 'begin return 1; end', 'x'`, "42P13", `only one AS item needed for language "plpgsql"`)
	e.fails(`CREATE FUNCTION ddl_cl2() RETURNS int LANGUAGE sql AS 'select 1', 'x'`, "42P13", `only one AS item needed for language "sql"`)
}

// TestCreateFunctionDuplicateParam: a duplicate parameter name is reported at the second parameter.
func TestCreateFunctionDuplicateParam(t *testing.T) {
	e := newEnv(t)
	sql := `CREATE FUNCTION ddl_cp(a int, a int) RETURNS int LANGUAGE sql AS 'select 1'`
	if pe := e.fails(sql, "42P13", `parameter name "a" used more than once`); pe.Position != strings.LastIndex(sql, "a int")+1 {
		t.Errorf("position %d, want %d", pe.Position, strings.LastIndex(sql, "a int")+1)
	}
}
