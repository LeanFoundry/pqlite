package plpgsql

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	omni "github.com/LeanFoundry/pqlite/third_party/omni/parser"
)

func mustParse(t *testing.T, src string) *BlockStmt {
	t.Helper()
	blk, err := Parse(src)
	if err != nil {
		t.Fatalf("Parse failed unexpectedly: %v\nsource:\n%s", err, src)
	}
	return blk
}

func TestLineNumberingMatchesPG18Scanner(t *testing.T) {
	// Verified directly against PostgreSQL 18.7 pl_scanner.c:572-603 and
	// src/test/regress/expected/plpgsql.out (e.g. lines 3098-3106, 3925-3939, 4672-4684):
	// plpgsql_scanner_init receives prosrc verbatim without stripping a leading '\n'.
	t.Run("leading_newline_as_in_dollar_quoted_body", func(t *testing.T) {
		// Mirrors plpgsql.out:3925-3939:
		//   AS $$
		//   begin
		//     raise 'check me'
		//        using errcode = '1234F', detail = 'some detail info';
		//   end;
		//   $$
		// Line 1 is empty (before first '\n'), line 2 is "begin", line 3 is "raise".
		src := "\nbegin\n  raise 'check me'\n     using errcode = '1234F', detail = 'some detail info';\nend;\n"
		blk := mustParse(t, src)
		if blk.Line != 2 {
			t.Fatalf("BEGIN line = %d, want 2", blk.Line)
		}
		if len(blk.Body) != 1 {
			t.Fatalf("len(Body) = %d, want 1", len(blk.Body))
		}
		rs, ok := blk.Body[0].(*RaiseStmt)
		if !ok {
			t.Fatalf("Body[0] = %T, want *RaiseStmt", blk.Body[0])
		}
		if rs.Line != 3 {
			t.Fatalf("RAISE line = %d, want 3", rs.Line)
		}
	})

	t.Run("do_block_with_declare_leading_newline", func(t *testing.T) {
		// Mirrors plpgsql.out:3098-3106:
		//   do $$
		//   declare x int;
		//   begin
		//     select v from generate_series(1,2) g(v) into x;
		//   end;
		//   $$;
		// Line 1: "", line 2: declare x int;, line 3: begin, line 4: select ...
		src := "\ndeclare x int;\nbegin\n  select v from generate_series(1,2) g(v) into x;\nend;\n"
		blk := mustParse(t, src)
		if len(blk.Decls) != 1 || blk.Decls[0].Line != 2 {
			t.Fatalf("decl line = %v, want 2", blk.Decls)
		}
		if blk.Line != 3 {
			t.Fatalf("BEGIN line = %d, want 3", blk.Line)
		}
		sqlStmt, ok := blk.Body[0].(*ExecSQLStmt)
		if !ok {
			t.Fatalf("Body[0] = %T, want *ExecSQLStmt", blk.Body[0])
		}
		if sqlStmt.Line != 4 {
			t.Fatalf("SELECT line = %d, want 4", sqlStmt.Line)
		}
		if !sqlStmt.Into || len(sqlStmt.Targets) != 1 || !slices.Equal(sqlStmt.Targets[0].Names, []string{"x"}) {
			t.Fatalf("unexpected INTO target: %+v", sqlStmt)
		}
	})

	t.Run("no_leading_newline", func(t *testing.T) {
		src := "BEGIN\n  RETURN 1;\nEND;"
		blk := mustParse(t, src)
		if blk.Line != 1 {
			t.Fatalf("BEGIN line = %d, want 1", blk.Line)
		}
		ret, ok := blk.Body[0].(*ReturnStmt)
		if !ok {
			t.Fatalf("Body[0] = %T, want *ReturnStmt", blk.Body[0])
		}
		if ret.Line != 2 {
			t.Fatalf("RETURN line = %d, want 2", ret.Line)
		}
	})

	t.Run("crlf_and_multiline_comments_and_strings", func(t *testing.T) {
		src := "BEGIN\r\n  /* line 2\r\n     line 3 */\r\n  RAISE NOTICE 'a\r\nb';\r\n  RETURN;\r\nEND;"
		blk := mustParse(t, src)
		if blk.Line != 1 {
			t.Fatalf("BEGIN line = %d, want 1", blk.Line)
		}
		if blk.Body[0].StmtLine() != 4 {
			t.Fatalf("RAISE line = %d, want 4", blk.Body[0].StmtLine())
		}
		if blk.Body[1].StmtLine() != 6 {
			t.Fatalf("RETURN line = %d, want 6", blk.Body[1].StmtLine())
		}
	})

	t.Run("lineof_edge_cases", func(t *testing.T) {
		if got := LineOf("abc", -1); got != 0 {
			t.Fatalf("LineOf(-1) = %d, want 0", got)
		}
		if got := LineOf("\nBEGIN", 0); got != 1 {
			t.Fatalf("LineOf(0) = %d, want 1", got)
		}
		if got := LineOf("\nBEGIN", 1); got != 2 {
			t.Fatalf("LineOf(1) = %d, want 2", got)
		}
		if got := LineOf("a\nb\nc", 1); got != 1 {
			t.Fatalf("LineOf(on newline) = %d, want 1", got)
		}
		if got := LineOf("a\nb\nc", 2); got != 2 {
			t.Fatalf("LineOf(after newline) = %d, want 2", got)
		}
	})
}

func TestUpdatedAtTrigger(t *testing.T) {
	for _, op := range []string{"=", ":="} {
		src := "\nBEGIN\n  NEW.updated_at " + op + " now();\n  RETURN NEW;\nEND;\n"
		blk := mustParse(t, src)
		if len(blk.Body) != 2 {
			t.Fatalf("op %s: len(Body) = %d, want 2", op, len(blk.Body))
		}
		asgn, ok := blk.Body[0].(*AssignStmt)
		if !ok {
			t.Fatalf("Body[0] = %T, want *AssignStmt", blk.Body[0])
		}
		if !slices.Equal(asgn.Target.Names, []string{"new", "updated_at"}) {
			t.Fatalf("target = %v, want [new updated_at]", asgn.Target.Names)
		}
		if asgn.Target.HasSubscript {
			t.Fatalf("unexpected subscript on NEW.updated_at")
		}
		if asgn.Expr.Raw != "now()" || asgn.Expr.SQL != "SELECT now()" {
			t.Fatalf("expr = %+v", asgn.Expr)
		}
		ret, ok := blk.Body[1].(*ReturnStmt)
		if !ok || ret.Expr == nil || ret.Expr.Raw != "NEW" || ret.Expr.SQL != "SELECT NEW" {
			t.Fatalf("Body[1] = %+v", blk.Body[1])
		}
	}
}

func TestDOEnumGuard(t *testing.T) {
	// Done-when 3 from wp6/plan.md (no trailing semicolon after END).
	src := " BEGIN CREATE TYPE mood AS ENUM ('a'); EXCEPTION WHEN duplicate_object THEN null; END "
	blk := mustParse(t, src)
	if len(blk.Body) != 1 {
		t.Fatalf("len(Body) = %d, want 1", len(blk.Body))
	}
	sqlStmt, ok := blk.Body[0].(*ExecSQLStmt)
	if !ok {
		t.Fatalf("Body[0] = %T, want *ExecSQLStmt", blk.Body[0])
	}
	if sqlStmt.SQL != "CREATE TYPE mood AS ENUM ('a')" || sqlStmt.FirstKeyword != "create" || sqlStmt.Into {
		t.Fatalf("unexpected ExecSQLStmt: %+v", sqlStmt)
	}
	if !blk.HasException || len(blk.Exceptions) != 1 {
		t.Fatalf("expected 1 exception handler, got %+v", blk.Exceptions)
	}
	h := blk.Exceptions[0]
	if len(h.Conditions) != 1 || h.Conditions[0].Name != "duplicate_object" || h.Conditions[0].IsSQLState {
		t.Fatalf("unexpected condition: %+v", h.Conditions)
	}
	if len(h.Body) != 1 || h.Body[0].StmtKind() != StmtNull {
		t.Fatalf("expected NullStmt in handler, got %+v", h.Body)
	}
}

func TestHasuraTriggerBody(t *testing.T) {
	src := `
DECLARE
  _new record;
  _old record;
  data json;
  operation text;
  primary_key text;
BEGIN
  operation := TG_OP;
  IF (operation = 'UPDATE') THEN
    IF (OLD <> NEW) THEN
      _new := NEW;
      _old := OLD;
    END IF;
  ELSIF (operation = 'INSERT') THEN
    _new := NEW;
  ELSIF (operation = 'DELETE') THEN
    _old := OLD;
  END IF;
  BEGIN
    PERFORM "hdb_catalog"."insert_event_log"(
      CAST(TG_TABLE_SCHEMA AS text),
      CAST(TG_TABLE_NAME AS text),
      CAST('my_trigger' AS text),
      operation,
      row_to_json(_old),
      row_to_json(_new)
    );
  EXCEPTION WHEN undefined_function THEN
    NULL;
  END;
  RETURN NULL;
END;
`
	blk := mustParse(t, src)
	if len(blk.Decls) != 5 {
		t.Fatalf("len(Decls) = %d, want 5", len(blk.Decls))
	}
	if !blk.Decls[0].Type.IsRecord() || !blk.Decls[1].Type.IsRecord() {
		t.Fatalf("expected _new and _old to be record types: %+v, %+v", blk.Decls[0].Type, blk.Decls[1].Type)
	}
	if blk.Decls[2].Type.Name != "json" {
		t.Fatalf("data type = %q, want json", blk.Decls[2].Type.Name)
	}
	if len(blk.Body) != 4 {
		t.Fatalf("len(Body) = %d, want 4", len(blk.Body))
	}
	ifStmt, ok := blk.Body[1].(*IfStmt)
	if !ok || len(ifStmt.ElsIfs) != 2 {
		t.Fatalf("expected IfStmt with 2 ElsIfs, got %+v", blk.Body[1])
	}
	nested, ok := blk.Body[2].(*BlockStmt)
	if !ok || !nested.HasException || len(nested.Exceptions) != 1 {
		t.Fatalf("expected nested BlockStmt with EXCEPTION, got %+v", blk.Body[2])
	}
	if nested.Exceptions[0].Conditions[0].Name != "undefined_function" {
		t.Fatalf("condition = %q, want undefined_function", nested.Exceptions[0].Conditions[0].Name)
	}
	perf, ok := nested.Body[0].(*PerformStmt)
	if !ok || !strings.HasPrefix(perf.SQL, `SELECT "hdb_catalog"."insert_event_log"(`) {
		t.Fatalf("unexpected PerformStmt: %+v", nested.Body[0])
	}
	ret, ok := blk.Body[3].(*ReturnStmt)
	if !ok || ret.Expr == nil || ret.Expr.Raw != "NULL" {
		t.Fatalf("expected RETURN NULL, got %+v", blk.Body[3])
	}
}

func TestDeclarationsAllForms(t *testing.T) {
	src := `
<<top>>
DECLARE
  DECLARE
  a integer;
  b CONSTANT numeric(10, 2) := 12.34;
  c text COLLATE "C" NOT NULL DEFAULT 'hi';
  d varchar(50) = 'eq';
  e timestamp with time zone DEFAULT now();
  f int[] := ARRAY[1, 2];
  r record;
  t1 a%TYPE;
  t2 tbl.col%TYPE := 0;
  t3 public.tbl.col%TYPE[];
  t4 tbl.col%TYPE ARRAY[3];
  rt1 tbl%ROWTYPE;
  rt2 public.tbl%ROWTYPE;
  p1 ALIAS FOR $1;
  p2 ALIAS FOR a;
  p3 ALIAS FOR top.a;
  cur NO SCROLL CURSOR (x int) FOR SELECT x;
  cur2 CURSOR IS SELECT 1;
  message text := 'unreserved kw as var';
  "begin" int := 99;
BEGIN
  <<inner_blk>>
  DECLARE
    a text := 'shadowed in inner block';
  BEGIN
    message := a;
    "begin" := "begin" + 1;
  END inner_blk;
  RETURN;
END top;
`
	blk := mustParse(t, src)
	if blk.Label != "top" {
		t.Fatalf("Label = %q, want top", blk.Label)
	}
	if len(blk.Decls) != 20 {
		t.Fatalf("len(Decls) = %d, want 20", len(blk.Decls))
	}

	byName := map[string]*Decl{}
	for _, d := range blk.Decls {
		byName[d.Name] = d
	}

	if d := byName["b"]; !d.Constant || d.Type.Name != "numeric(10, 2)" || d.Default == nil || d.Default.SQL != "SELECT 12.34" {
		t.Fatalf("unexpected decl b: %+v", d)
	}
	if d := byName["c"]; !d.NotNull || !slices.Equal(d.Collate, []string{"C"}) || d.Default == nil || d.Default.Raw != "'hi'" {
		t.Fatalf("unexpected decl c: %+v", d)
	}
	if d := byName["r"]; !d.Type.IsRecord() {
		t.Fatalf("expected r to be record: %+v", d)
	}
	if d := byName["t1"]; d.Type.Kind != TypePercent || !slices.Equal(d.Type.Parts, []string{"a"}) || d.Type.IsArray {
		t.Fatalf("unexpected t1: %+v", d)
	}
	if d := byName["t2"]; d.Type.Kind != TypePercent || !slices.Equal(d.Type.Parts, []string{"tbl", "col"}) || d.Default == nil {
		t.Fatalf("unexpected t2: %+v", d)
	}
	if d := byName["t3"]; d.Type.Kind != TypePercent || !slices.Equal(d.Type.Parts, []string{"public", "tbl", "col"}) || !d.Type.IsArray {
		t.Fatalf("unexpected t3: %+v", d)
	}
	if d := byName["t4"]; d.Type.Kind != TypePercent || !d.Type.IsArray {
		t.Fatalf("unexpected t4: %+v", d)
	}
	if d := byName["rt1"]; d.Type.Kind != TypeRowType || !slices.Equal(d.Type.Parts, []string{"tbl"}) {
		t.Fatalf("unexpected rt1: %+v", d)
	}
	if d := byName["rt2"]; d.Type.Kind != TypeRowType || !slices.Equal(d.Type.Parts, []string{"public", "tbl"}) {
		t.Fatalf("unexpected rt2: %+v", d)
	}
	if d := byName["p1"]; d.Kind != DeclAlias || d.AliasParam != 1 || !slices.Equal(d.AliasFor, []string{"$1"}) {
		t.Fatalf("unexpected p1: %+v", d)
	}
	if d := byName["p2"]; d.Kind != DeclAlias || d.AliasParam != 0 || !slices.Equal(d.AliasFor, []string{"a"}) {
		t.Fatalf("unexpected p2: %+v", d)
	}
	if d := byName["p3"]; d.Kind != DeclAlias || !slices.Equal(d.AliasFor, []string{"top", "a"}) {
		t.Fatalf("unexpected p3: %+v", d)
	}
	if d := byName["cur"]; d.Kind != DeclCursor {
		t.Fatalf("unexpected cur: %+v", d)
	}
	if d := byName["cur2"]; d.Kind != DeclCursor {
		t.Fatalf("unexpected cur2: %+v", d)
	}
	if d := byName["begin"]; d.Kind != DeclVar || d.Type.Name != "int" {
		t.Fatalf("unexpected quoted var begin: %+v", d)
	}

	// Verify nested shadowed block and bare RETURN.
	inner, ok := blk.Body[0].(*BlockStmt)
	if !ok || inner.Label != "inner_blk" || len(inner.Decls) != 1 || inner.Decls[0].Name != "a" {
		t.Fatalf("unexpected inner block: %+v", blk.Body[0])
	}
	ret, ok := blk.Body[1].(*ReturnStmt)
	if !ok || ret.Expr != nil {
		t.Fatalf("expected bare RETURN, got %+v", blk.Body[1])
	}
}

func TestEmbeddedSQLAndIntoStripping(t *testing.T) {
	src := `
DECLARE
  n int;
  v1 int;
  v2 text;
  r record;
BEGIN
  SELECT count(*) INTO n FROM t;
  SELECT a, b INTO STRICT v1, v2 FROM t WHERE id = $1;
  SELECT v FROM t INTO v1;
  SELECT INTO v1 a FROM t;
  SELECT 1;
  INSERT INTO t (a, b) VALUES (1, 'x') RETURNING id INTO v1;
  INSERT INTO t (a) VALUES (1) ON CONFLICT (id) DO UPDATE SET a = EXCLUDED.a RETURNING id INTO STRICT v1;
  UPDATE t SET a = 2 WHERE id = v1 RETURNING a, b INTO r.a, r.b;
  DELETE FROM t WHERE id = v1 RETURNING * INTO r;
  WITH c AS (INSERT INTO t (a) VALUES (1) RETURNING id)
    SELECT id INTO v1 FROM c;
  INSERT INTO log SELECT NEW.*;
  CREATE TEMP TABLE tmp (id int);
  ALTER TABLE tmp ADD COLUMN name text;
  TRUNCATE tmp;
  DROP TABLE tmp;
  SET LOCAL search_path TO public;
  RESET search_path;
END;
`
	blk := mustParse(t, src)
	if len(blk.Body) != 17 {
		t.Fatalf("len(Body) = %d, want 17", len(blk.Body))
	}

	check := func(idx int, wantKW string, wantInto, wantStrict bool, wantTargets [][]string, wantNoIntoInSQL bool) {
		t.Helper()
		st, ok := blk.Body[idx].(*ExecSQLStmt)
		if !ok {
			t.Fatalf("Body[%d] = %T, want *ExecSQLStmt", idx, blk.Body[idx])
		}
		if st.FirstKeyword != wantKW {
			t.Fatalf("Body[%d] FirstKeyword = %q, want %q", idx, st.FirstKeyword, wantKW)
		}
		if st.Into != wantInto || st.Strict != wantStrict {
			t.Fatalf("Body[%d] Into=%v Strict=%v, want Into=%v Strict=%v (SQL=%q)", idx, st.Into, st.Strict, wantInto, wantStrict, st.SQL)
		}
		if len(st.Targets) != len(wantTargets) {
			t.Fatalf("Body[%d] len(Targets)=%d, want %d", idx, len(st.Targets), len(wantTargets))
		}
		for i, wt := range wantTargets {
			if !slices.Equal(st.Targets[i].Names, wt) {
				t.Fatalf("Body[%d] Target[%d]=%v, want %v", idx, i, st.Targets[i].Names, wt)
			}
		}
		// Every redacted SQL statement must parse cleanly with omni.ParseServer.
		if _, err := omni.ParseServer(st.SQL); err != nil {
			t.Fatalf("Body[%d] redacted SQL failed omni.ParseServer: %v\nSQL: %q", idx, err, st.SQL)
		}
		if wantNoIntoInSQL && strings.Contains(strings.ToUpper(st.SQL), " INTO ") {
			t.Fatalf("Body[%d] INTO was not stripped from SQL: %q", idx, st.SQL)
		}
	}

	check(0, "select", true, false, [][]string{{"n"}}, true)
	check(1, "select", true, true, [][]string{{"v1"}, {"v2"}}, true)
	check(2, "select", true, false, [][]string{{"v1"}}, true)
	check(3, "select", true, false, [][]string{{"v1"}}, true)
	check(4, "select", false, false, nil, false)
	check(5, "insert", true, false, [][]string{{"v1"}}, false) // still has "INSERT INTO"
	check(6, "insert", true, true, [][]string{{"v1"}}, false)
	check(7, "update", true, false, [][]string{{"r", "a"}, {"r", "b"}}, true)
	check(8, "delete", true, false, [][]string{{"r"}}, true)
	check(9, "with", true, false, [][]string{{"v1"}}, false) // still has CTE's "INSERT INTO"
	check(10, "insert", false, false, nil, false)
	check(11, "create", false, false, nil, false)
	check(12, "alter", false, false, nil, false)
	check(13, "truncate", false, false, nil, false)
	check(14, "drop", false, false, nil, false)
	check(15, "set", false, false, nil, false)
	check(16, "reset", false, false, nil, false)
}

func TestRaiseAllForms(t *testing.T) {
	src := `
BEGIN
  RAISE DEBUG 'dbg';
  RAISE LOG 'log %', 1;
  RAISE INFO 'info %, 100%%, %', 'a', 2 + 3;
  RAISE NOTICE 'notice' USING DETAIL = 'd', HINT := 'h';
  RAISE WARNING unique_violation;
  RAISE EXCEPTION SQLSTATE '22012' USING MESSAGE = 'div0', ERRCODE = '22012';
  RAISE 'default level %', x;
  RAISE USING MESSAGE = 'msg', DETAIL = 'det', HINT = 'hnt', ERRCODE = 'P0001',
              COLUMN = 'col', CONSTRAINT = 'con', DATATYPE = 'dt', TABLE = 'tbl', SCHEMA = 'sch';
  RAISE unique_violation USING MESSAGE = 'dup';
  RAISE SQLSTATE '23505';
EXCEPTION
  WHEN unique_violation OR foreign_key_violation THEN
    RAISE;
  WHEN SQLSTATE '22012' THEN
    NULL;
  WHEN others THEN
    RAISE NOTICE '%: %', SQLSTATE, SQLERRM;
END;
`
	blk := mustParse(t, src)
	if len(blk.Body) != 10 {
		t.Fatalf("len(Body) = %d, want 10", len(blk.Body))
	}

	r0 := blk.Body[0].(*RaiseStmt)
	if r0.Level != RaiseDebug || !r0.HasMessage || r0.Message != "dbg" || len(r0.Params) != 0 {
		t.Fatalf("r0 = %+v", r0)
	}
	r2 := blk.Body[2].(*RaiseStmt)
	if r2.Level != RaiseInfo || len(r2.Params) != 2 || r2.Params[1].SQL != "SELECT 2 + 3" {
		t.Fatalf("r2 = %+v", r2)
	}
	r3 := blk.Body[3].(*RaiseStmt)
	if r3.Level != RaiseNotice || len(r3.Options) != 2 || r3.Options[0].Kind != RaiseOptDetail || r3.Options[1].Kind != RaiseOptHint {
		t.Fatalf("r3 = %+v", r3)
	}
	r4 := blk.Body[4].(*RaiseStmt)
	if r4.Level != RaiseWarning || r4.CondName != "unique_violation" || r4.IsSQLState {
		t.Fatalf("r4 = %+v", r4)
	}
	r5 := blk.Body[5].(*RaiseStmt)
	if r5.Level != RaiseException || r5.CondName != "22012" || !r5.IsSQLState || len(r5.Options) != 2 {
		t.Fatalf("r5 = %+v", r5)
	}
	r6 := blk.Body[6].(*RaiseStmt)
	if r6.Level != RaiseException || !r6.HasMessage || len(r6.Params) != 1 {
		t.Fatalf("r6 = %+v", r6)
	}
	r7 := blk.Body[7].(*RaiseStmt)
	if r7.Level != RaiseException || r7.HasMessage || len(r7.Options) != 9 {
		t.Fatalf("r7 = %+v", r7)
	}

	if len(blk.Exceptions) != 3 {
		t.Fatalf("len(Exceptions) = %d, want 3", len(blk.Exceptions))
	}
	if len(blk.Exceptions[0].Conditions) != 2 ||
		blk.Exceptions[0].Conditions[0].Name != "unique_violation" ||
		blk.Exceptions[0].Conditions[1].Name != "foreign_key_violation" {
		t.Fatalf("exc[0] conds = %+v", blk.Exceptions[0].Conditions)
	}
	reraise := blk.Exceptions[0].Body[0].(*RaiseStmt)
	if !reraise.Reraise {
		t.Fatalf("expected Reraise=true, got %+v", reraise)
	}
	if !blk.Exceptions[1].Conditions[0].IsSQLState || blk.Exceptions[1].Conditions[0].Name != "22012" {
		t.Fatalf("exc[1] conds = %+v", blk.Exceptions[1].Conditions)
	}
	if blk.Exceptions[2].Conditions[0].Name != "others" {
		t.Fatalf("exc[2] conds = %+v", blk.Exceptions[2].Conditions)
	}
}

func TestIfElsifElseifAndAssignments(t *testing.T) {
	src := `
DECLARE
  v int := 0;
  arr int[];
  perform int;
  return int;
BEGIN
  IF v < 0 THEN
    v := -1;
  ELSIF v = 0 THEN
    v = 1;
  ELSEIF v = 1 THEN
    v := 2;
  ELSE
    v := 3;
  END IF;
  arr[1] := 5;
  r.arr[i][j] = 10;
  NEW.begin := now();
  NEW.strict := true;
  perform := 42;
  return := perform + 1;
  IF OLD IS NOT DISTINCT FROM NEW THEN
    NULL;
  END IF;
  RETURN return;
END;
`
	blk := mustParse(t, src)
	if len(blk.Body) != 9 {
		t.Fatalf("len(Body) = %d, want 9", len(blk.Body))
	}
	ifStmt := blk.Body[0].(*IfStmt)
	if len(ifStmt.ElsIfs) != 2 || len(ifStmt.Else) != 1 {
		t.Fatalf("unexpected IfStmt: %+v", ifStmt)
	}
	arrAsgn := blk.Body[1].(*AssignStmt)
	if !arrAsgn.Target.HasSubscript || !slices.Equal(arrAsgn.Target.Names, []string{"arr"}) {
		t.Fatalf("unexpected arrAsgn: %+v", arrAsgn)
	}
	recArrAsgn := blk.Body[2].(*AssignStmt)
	if !recArrAsgn.Target.HasSubscript || !slices.Equal(recArrAsgn.Target.Names, []string{"r", "arr"}) || len(recArrAsgn.Target.Subscripts) != 2 {
		t.Fatalf("unexpected recArrAsgn: %+v", recArrAsgn)
	}
	resField := blk.Body[3].(*AssignStmt)
	if !slices.Equal(resField.Target.Names, []string{"new", "begin"}) {
		t.Fatalf("unexpected NEW.begin assign: %+v", resField)
	}
	unresVar := blk.Body[5].(*AssignStmt)
	if !slices.Equal(unresVar.Target.Names, []string{"perform"}) {
		t.Fatalf("unexpected perform assign: %+v", unresVar)
	}
}

func TestCompilerOptions(t *testing.T) {
	src := `
#variable_conflict use_column
#print_strict_params on
#option dump
BEGIN
  NULL;
END;
`
	blk := mustParse(t, src)
	if len(blk.Options) != 3 {
		t.Fatalf("len(Options) = %d, want 3", len(blk.Options))
	}
	if blk.Options[0].Name != "variable_conflict" || blk.Options[0].Value != "use_column" {
		t.Fatalf("opt[0] = %+v", blk.Options[0])
	}
	if blk.Options[1].Name != "print_strict_params" || blk.Options[1].Value != "on" {
		t.Fatalf("opt[1] = %+v", blk.Options[1])
	}
	if blk.Options[2].Name != "option" || blk.Options[2].Value != "dump" {
		t.Fatalf("opt[2] = %+v", blk.Options[2])
	}
}

// TestForExecute: FOR ... IN EXECUTE reads the query string, the USING values and the body, with the line of FOR.
func TestForExecute(t *testing.T) {
	blk := mustParse(t, "BEGIN\n<<l>> FOR r, s IN EXECUTE 'SELECT $1, $2' || x USING a + 1, b LOOP\n  NULL;\nEND LOOP l;\nRETURN 1;\nEND;")
	f, ok := blk.Body[0].(*ForDynStmt)
	if !ok {
		t.Fatalf("Body[0] = %T, want *ForDynStmt", blk.Body[0])
	}
	if f.StmtKind() != StmtFor || f.Label != "l" || f.Line != 2 || len(f.Targets) != 2 || len(f.Body) != 1 {
		t.Errorf("got %+v", f)
	}
	if f.Query.Raw != "'SELECT $1, $2' || x" {
		t.Errorf("query %q", f.Query.Raw)
	}
	if len(f.Params) != 2 || f.Params[0].Raw != "a + 1" || f.Params[1].Raw != "b" {
		t.Errorf("params %+v", f.Params)
	}
	f = mustParse(t, "BEGIN FOR r IN EXECUTE 'SELECT 1' LOOP NULL; END LOOP; END;").Body[0].(*ForDynStmt)
	if f.Params != nil || f.Line != 1 {
		t.Errorf("got %+v", f)
	}
	for _, src := range []string{
		"BEGIN FOR r IN EXECUTE 'SELECT 1' USING LOOP NULL; END LOOP; END;",
		"BEGIN FOR r IN EXECUTE 'SELECT 1' USING 1, LOOP NULL; END LOOP; END;",
		"BEGIN FOR r IN EXECUTE LOOP NULL; END LOOP; END;",
	} {
		if _, err := Parse(src); err == nil {
			t.Errorf("%s: no error", src)
		}
	}
}

// TestCursorStatements: cursor declarations and OPEN, FETCH, MOVE, CLOSE and FOR over a cursor.
func TestCursorStatements(t *testing.T) {
	blk := mustParse(t, `DECLARE
  c1 NO SCROLL CURSOR (a int, b varchar(10), c numeric(4, 1)) IS SELECT a, b FROM t WHERE a > b;
  c2 CURSOR FOR SELECT 1;
BEGIN
  OPEN c1(1, 'x' || 'y', 2.5);
  OPEN c1(b := 1, a => 2);
  OPEN c2;
  OPEN u SCROLL FOR SELECT 1;
  OPEN u NO SCROLL FOR EXECUTE 'SELECT ' || n USING 1, 2;
  FETCH c1 INTO r;
  FETCH PRIOR FROM c1 INTO x, y;
  FETCH ABSOLUTE 2 + n IN c1 INTO r;
  FETCH LAST FROM c1 INTO r;
  MOVE FORWARD 3 FROM c1;
  MOVE ALL IN c1;
  MOVE BACKWARD ALL FROM c1;
  MOVE 2 FROM c1;
  MOVE c1;
  CLOSE c1;
  FOR r IN c1(1, 2, 3) LOOP NULL; END LOOP;
  FOR r IN c2 LOOP NULL; END LOOP;
END;`)
	if len(blk.Decls) != 2 {
		t.Fatalf("decls %+v", blk.Decls)
	}
	d := blk.Decls[0]
	if d.Kind != DeclCursor || d.Scroll != ScrollNo || len(d.CursorArgs) != 3 || d.CursorArgs[1].Type.Name != "varchar(10)" ||
		d.CursorArgs[2].Type.Name != "numeric(4, 1)" || d.CursorQuery.Raw != "SELECT a, b FROM t WHERE a > b" {
		t.Errorf("decl %+v", d)
	}
	if d := blk.Decls[1]; d.Scroll != ScrollDefault || d.CursorArgs != nil || d.CursorQuery.Raw != "SELECT 1" {
		t.Errorf("decl %+v", d)
	}
	st := blk.Body
	if o := st[0].(*OpenStmt); !o.Bound || len(o.Call.Values) != 3 || o.Call.Values[1].Expr.Raw != "'x' || 'y'" {
		t.Errorf("open %+v", o)
	}
	if o := st[1].(*OpenStmt); o.Call.Values[0].Name != "b" || o.Call.Values[1].Name != "a" {
		t.Errorf("open %+v", o)
	}
	if o := st[2].(*OpenStmt); !o.Bound || o.Call != nil {
		t.Errorf("open %+v", o)
	}
	if o := st[3].(*OpenStmt); o.Bound || o.Scroll != ScrollYes || o.Query == nil || o.Query.Raw != "SELECT 1" {
		t.Errorf("open %+v", o)
	}
	if o := st[4].(*OpenStmt); o.Scroll != ScrollNo || o.Dyn == nil || o.Dyn.Raw != "'SELECT ' || n" || len(o.Params) != 2 {
		t.Errorf("open %+v", o)
	}
	for i, want := range []struct {
		move  bool
		dir   FetchDir
		count int64
		expr  string
		into  int
	}{
		{false, FetchForward, 1, "", 1}, {false, FetchBackward, 1, "", 2}, {false, FetchAbsolute, 0, "2 + n", 1},
		{false, FetchAbsolute, -1, "", 1}, {true, FetchForward, 0, "3", 0}, {true, FetchForward, FetchAll, "", 0},
		{true, FetchBackward, FetchAll, "", 0}, {true, FetchForward, 0, "2", 0}, {true, FetchForward, 1, "", 0},
	} {
		f := st[5+i].(*FetchStmt)
		got := ""
		if f.Expr != nil {
			got = f.Expr.Raw
		}
		if f.Move != want.move || f.Dir != want.dir || (want.expr == "" && f.Count != want.count) || got != want.expr || len(f.Targets) != want.into || f.Cursor.Name != "c1" {
			t.Errorf("statement %d: %+v", i, f)
		}
	}
	if c := st[14].(*CloseStmt); c.Cursor.Name != "c1" {
		t.Errorf("close %+v", c)
	}
	if f := st[15].(*ForCursorStmt); f.Cursor.Name != "c1" || len(f.Call.Values) != 3 || len(f.Body) != 1 {
		t.Errorf("for %+v", f)
	}
	if f := st[16].(*ForCursorStmt); f.Call != nil || f.Cursor.Name != "c2" {
		t.Errorf("for %+v", f)
	}
	// A call that .. follows is a loop over a range.
	for _, src := range []string{"BEGIN FOR i IN f(1) .. f(2) LOOP NULL; END LOOP; END;"} {
		if _, ok := mustParse(t, src).Body[0].(*ForCursorStmt); ok {
			t.Errorf("%s: a cursor loop", src)
		}
	}
	for src, msg := range map[string]string{
		"BEGIN FETCH ALL FROM c INTO r; END;":       "FETCH statement cannot return multiple rows",
		"BEGIN FETCH FORWARD 2 FROM c INTO r; END;": "FETCH statement cannot return multiple rows",
		"BEGIN FETCH 2 FROM c INTO r; END;":         "FETCH statement cannot return multiple rows",
		"BEGIN FETCH NEXT c INTO r; END;":           `expected FROM or IN at or near "c"`,
		"BEGIN OPEN c u; END;":                      `syntax error, expected "FOR" at or near "u"`,
		"BEGIN FETCH c; END;":                       `syntax error at or near ";"`,
		"BEGIN CLOSE c r; END;":                     `syntax error at or near "r"`,
	} {
		if _, err := Parse(src); err == nil || err.Error() != msg {
			t.Errorf("%s: %v, want %q", src, err, msg)
		}
	}
}

func TestUnsupportedStatements(t *testing.T) {
	cases := []struct {
		name      string
		stmt      string
		wantKind  StmtKind
		wantName  string
		wantLine  int // line inside "BEGIN\n<stmt>\nRETURN 1;\nEND;"
		wantLabel string
	}{
		{
			name:     "FOREACH",
			stmt:     "FOREACH elem SLICE 1 IN ARRAY arr LOOP\n  NULL;\nEND LOOP;",
			wantKind: StmtForEach,
			wantName: "FOREACH",
			wantLine: 2,
		},
		{
			name:     "RETURN NEXT",
			stmt:     "RETURN NEXT r;",
			wantKind: StmtReturnNext,
			wantName: "RETURN NEXT",
			wantLine: 2,
		},
		{
			name:     "GET DIAGNOSTICS",
			stmt:     "GET DIAGNOSTICS n = ROW_COUNT;",
			wantKind: StmtGetDiag,
			wantName: "GET DIAGNOSTICS",
			wantLine: 2,
		},
		{
			name:     "GET STACKED DIAGNOSTICS",
			stmt:     "GET STACKED DIAGNOSTICS msg = MESSAGE_TEXT, st = RETURNED_SQLSTATE;",
			wantKind: StmtGetDiag,
			wantName: "GET DIAGNOSTICS",
			wantLine: 2,
		},
		{
			name:     "ASSERT",
			stmt:     "ASSERT x > 0, 'x must be positive';",
			wantKind: StmtAssert,
			wantName: "ASSERT",
			wantLine: 2,
		},
		{
			name:     "CALL",
			stmt:     "CALL my_proc(1, 'a');",
			wantKind: StmtCall,
			wantName: "CALL",
			wantLine: 2,
		},
		{
			name:     "DO",
			stmt:     "DO $$ BEGIN NULL; END; $$;",
			wantKind: StmtDo,
			wantName: "DO",
			wantLine: 2,
		},
		{
			name:     "COMMIT",
			stmt:     "COMMIT AND CHAIN;",
			wantKind: StmtCommit,
			wantName: "COMMIT",
			wantLine: 2,
		},
		{
			name:     "ROLLBACK",
			stmt:     "ROLLBACK;",
			wantKind: StmtRollback,
			wantName: "ROLLBACK",
			wantLine: 2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := "BEGIN\n" + tc.stmt + "\nRETURN 1;\nEND;"
			blk := mustParse(t, src)
			if len(blk.Body) != 2 {
				t.Fatalf("len(Body) = %d, want 2 (unsupported + trailing RETURN 1)", len(blk.Body))
			}
			u, ok := blk.Body[0].(*UnsupportedStmt)
			if !ok {
				t.Fatalf("Body[0] = %T, want *UnsupportedStmt", blk.Body[0])
			}
			if u.Kind != tc.wantKind {
				t.Errorf("Kind = %v, want %v", u.Kind, tc.wantKind)
			}
			if u.Name != tc.wantName {
				t.Errorf("Name = %q, want %q", u.Name, tc.wantName)
			}
			if u.Line != tc.wantLine {
				t.Errorf("Line = %d, want %d", u.Line, tc.wantLine)
			}
			if u.Label != tc.wantLabel {
				t.Errorf("Label = %q, want %q", u.Label, tc.wantLabel)
			}
			// Verify subsequent statement was parsed intact.
			ret, ok := blk.Body[1].(*ReturnStmt)
			if !ok || ret.Expr == nil || ret.Expr.Raw != "1" {
				t.Fatalf("trailing statement corrupted: %+v", blk.Body[1])
			}
		})
	}
}

// TestReturnQuery: RETURN QUERY of a function that returns a set is a statement with its query, RETURN QUERY EXECUTE is
// not supported yet, and the statement is an error in a function that does not return a set.
func TestReturnQuery(t *testing.T) {
	blk, err := ParseWithOptions("BEGIN\nRETURN QUERY SELECT * FROM t WHERE id = x;\nEND;", Options{RetSet: true})
	if err != nil {
		t.Fatal(err)
	}
	rq, ok := blk.Body[0].(*ReturnQueryStmt)
	if !ok || rq.Query.SQL != "SELECT * FROM t WHERE id = x" || rq.Line != 2 {
		t.Fatalf("Body[0] = %+v", blk.Body[0])
	}
	blk, err = ParseWithOptions("BEGIN\nRETURN QUERY EXECUTE 'SELECT 1';\nEND;", Options{RetSet: true})
	if err != nil {
		t.Fatal(err)
	}
	if u, ok := blk.Body[0].(*UnsupportedStmt); !ok || u.Kind != StmtReturnQuery {
		t.Fatalf("Body[0] = %+v", blk.Body[0])
	}
	if _, err = Parse("BEGIN\nRETURN QUERY SELECT 1;\nEND;"); err == nil || !strings.Contains(err.Error(), "cannot use RETURN QUERY in a non-SETOF function") {
		t.Fatalf("err = %v", err)
	}
}

func TestSyntaxErrors(t *testing.T) {
	cases := []struct {
		name        string
		src         string
		wantCode    string
		wantContain string
	}{
		{
			name:        "RAISE too few parameters",
			src:         "BEGIN RAISE NOTICE '% %', 1; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: "too few parameters specified for RAISE",
		},
		{
			name:        "RAISE too many parameters",
			src:         "BEGIN RAISE NOTICE '%', 1, 2; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: "too many parameters specified for RAISE",
		},
		{
			name:        "RAISE escaped percent not placeholder",
			src:         "BEGIN RAISE NOTICE '100%%', 1; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: "too many parameters specified for RAISE",
		},
		{
			name:        "RAISE level without body",
			src:         "BEGIN RAISE NOTICE; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: `syntax error at or near ";"`,
		},
		{
			name:        "RAISE unknown USING option",
			src:         "BEGIN RAISE EXCEPTION 'x' USING bogus = '1'; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: `unrecognized RAISE statement option at or near "bogus"`,
		},
		{
			name:        "RAISE USING missing equals",
			src:         "BEGIN RAISE EXCEPTION 'x' USING DETAIL 'd'; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: `syntax error, expected "="`,
		},
		{
			name:        "RAISE invalid SQLSTATE length",
			src:         "BEGIN RAISE SQLSTATE '123'; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: "invalid SQLSTATE code",
		},
		{
			name:        "RAISE invalid SQLSTATE lowercase",
			src:         "BEGIN RAISE SQLSTATE '2201a'; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: "invalid SQLSTATE code",
		},
		{
			name:        "EXCEPTION invalid SQLSTATE",
			src:         "BEGIN NULL; EXCEPTION WHEN SQLSTATE 'bad' THEN NULL; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: "invalid SQLSTATE code",
		},
		{
			name:        "EXCEPTION without WHEN",
			src:         "BEGIN NULL; EXCEPTION END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: `syntax error at or near "END"`,
		},
		{
			name:        "unclosed IF",
			src:         "BEGIN IF true THEN NULL; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: `syntax error at or near ";"`,
		},
		{
			name:        "unclosed BEGIN",
			src:         "BEGIN NULL;",
			wantCode:    pgerr.SyntaxError,
			wantContain: "syntax error at end of input",
		},
		{
			name:        "nested block missing semicolon before reserved keyword",
			src:         "BEGIN BEGIN NULL; END IF true THEN NULL; END IF; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: `syntax error at or near "IF"`,
		},
		{
			name:        "nested block missing semicolon before unreserved keyword parses as end label",
			src:         "BEGIN BEGIN NULL; END RETURN; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: `end label "return" specified for unlabeled block`,
		},
		{
			name:        "stray semicolon",
			src:         "BEGIN ; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: `syntax error at or near ";"`,
		},
		{
			name:        "mismatched END label",
			src:         "<<foo>> BEGIN NULL; END bar;",
			wantCode:    pgerr.SyntaxError,
			wantContain: `end label "bar" differs from block's label "foo"`,
		},
		{
			name:        "END label on unlabeled block",
			src:         "BEGIN NULL; END foo;",
			wantCode:    pgerr.SyntaxError,
			wantContain: `end label "foo" specified for unlabeled block`,
		},
		{
			name:        "block label after DECLARE",
			src:         "DECLARE <<foo>> BEGIN NULL; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: "block label must be placed before DECLARE, not after",
		},
		{
			name:        "duplicate declaration in same block",
			src:         "DECLARE x int; x text; BEGIN NULL; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: `duplicate declaration at or near "x"`,
		},
		{
			name:        "NOT NULL without default",
			src:         "DECLARE x int NOT NULL; BEGIN NULL; END;",
			wantCode:    pgerr.NullValueNotAllowed,
			wantContain: `variable "x" must have a default value, since it's declared NOT NULL`,
		},
		{
			name:        "multiple INTO in SQL statement",
			src:         "BEGIN SELECT a INTO x INTO y FROM t; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: "INTO specified more than once",
		},
		{
			name:        "missing expression in assign",
			src:         "BEGIN x := ; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: "missing expression",
		},
		{
			name:        "missing THEN in IF",
			src:         "BEGIN IF x > 0; END IF; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: `missing "THEN" at end of SQL expression`,
		},
		{
			name:        "mismatched parens in expr",
			src:         "BEGIN x := (1 + 2; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: "mismatched parentheses",
		},
		{
			name:        "extra closing paren in expr",
			src:         "BEGIN x := 1 + 2); END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: "mismatched parentheses",
		},
		{
			name:        "invalid SQL inside IF condition",
			src:         "BEGIN IF 1 + THEN NULL; END IF; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: "syntax error",
		},
		{
			name:        "invalid embedded SQL statement",
			src:         "BEGIN SELECT * FROM; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: "syntax error",
		},
		{
			name:        "trailing garbage after END",
			src:         "BEGIN NULL; END; extra",
			wantCode:    pgerr.SyntaxError,
			wantContain: `syntax error at or near "extra"`,
		},
		{
			name:        "unterminated string literal",
			src:         "BEGIN x := 'unterminated; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: "unterminated quoted string",
		},
		{
			name:        "unterminated block comment",
			src:         "BEGIN /* unterminated END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: "unterminated /* comment",
		},
		{
			name:        "unclosed LOOP",
			src:         "BEGIN LOOP NULL; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: `syntax error at or near ";"`,
		},
		{
			name:        "unclosed CASE",
			src:         "BEGIN CASE WHEN true THEN NULL; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: `syntax error at or near ";"`,
		},
		{
			name:        "CASE with no WHEN",
			src:         "BEGIN CASE END CASE; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: `missing "WHEN"`,
		},
		{
			name:        "empty PERFORM",
			src:         "BEGIN PERFORM; END;",
			wantCode:    pgerr.SyntaxError,
			wantContain: "missing SQL statement",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.src)
			if err == nil {
				t.Fatalf("Parse succeeded unexpectedly for %q", tc.src)
			}
			var pe *pgerr.Error
			if !errors.As(err, &pe) {
				t.Fatalf("error = %T (%v), want *pgerr.Error", err, err)
			}
			if pe.Code != tc.wantCode {
				t.Errorf("SQLSTATE = %q, want %q (msg: %s)", pe.Code, tc.wantCode, pe.Message)
			}
			if !strings.Contains(pe.Message, tc.wantContain) {
				t.Errorf("Message = %q, want substring %q", pe.Message, tc.wantContain)
			}
		})
	}
}

func TestCreateRoutineInsideExecSQL(t *testing.T) {
	// Verifies pl_gram.y:3101-3131: semicolons inside CREATE FUNCTION ... BEGIN ATOMIC ... END;
	// do not split the embedded SQL statement.
	src := `
BEGIN
  CREATE OR REPLACE FUNCTION inner_f() RETURNS int LANGUAGE sql BEGIN ATOMIC RETURN 1; END;
  RETURN;
END;
`
	blk := mustParse(t, src)
	if len(blk.Body) != 2 {
		t.Fatalf("len(Body) = %d, want 2", len(blk.Body))
	}
	st, ok := blk.Body[0].(*ExecSQLStmt)
	if !ok {
		t.Fatalf("Body[0] = %T, want *ExecSQLStmt", blk.Body[0])
	}
	if !strings.Contains(st.SQL, "BEGIN ATOMIC RETURN 1; END") {
		t.Fatalf("SQL truncated: %q", st.SQL)
	}
}

func TestEdgeCases(t *testing.T) {
	t.Run("empty_and_extra_declare_with_multiword_types", func(t *testing.T) {
		src := `
DECLARE
DECLARE
  a double precision := 1.5;
  b character varying(20) := 'hi';
  c timestamp(6) with time zone;
  d numeric(10, 2)[];
  e pg_catalog.int4 DEFAULT 7;
BEGIN
  RETURN;
END;
`
		blk := mustParse(t, src)
		if len(blk.Decls) != 5 {
			t.Fatalf("len(Decls) = %d, want 5", len(blk.Decls))
		}
		wantTypes := []string{
			"double precision",
			"character varying(20)",
			"timestamp(6) with time zone",
			"numeric(10, 2)[]",
			"pg_catalog.int4",
		}
		for i, wt := range wantTypes {
			if blk.Decls[i].Type.Name != wt {
				t.Errorf("Decls[%d].Type.Name = %q, want %q", i, blk.Decls[i].Type.Name, wt)
			}
		}
	})

	t.Run("multiline_into_preserves_newlines_and_length", func(t *testing.T) {
		src := "BEGIN\n  SELECT a, b\n    INTO STRICT\n      v_a,\n      v_b\n    FROM t\n    WHERE id = 1;\nEND;\n"
		blk := mustParse(t, src)
		st := blk.Body[0].(*ExecSQLStmt)
		if !st.Into || !st.Strict || len(st.Targets) != 2 {
			t.Fatalf("got Into=%v Strict=%v Targets=%v", st.Into, st.Strict, st.Targets)
		}
		if strings.Count(st.SQL, "\n") != 5 {
			t.Errorf("newline count in redacted SQL = %d, want 5 (SQL=%q)", strings.Count(st.SQL, "\n"), st.SQL)
		}
		fromInSrc := strings.Index(src, "FROM t") - st.Offset
		fromInSQL := strings.Index(st.SQL, "FROM t")
		if fromInSQL != fromInSrc {
			t.Errorf("FROM offset in redacted SQL = %d, want %d (aligned with source)", fromInSQL, fromInSrc)
		}
	})

	t.Run("select_without_into_recorded_for_executor_check", func(t *testing.T) {
		blk := mustParse(t, "BEGIN\n  SELECT 1;\nEND;")
		st, ok := blk.Body[0].(*ExecSQLStmt)
		if !ok {
			t.Fatalf("Body[0] = %T, want *ExecSQLStmt", blk.Body[0])
		}
		if st.FirstKeyword != "select" || st.Into {
			t.Errorf("got FirstKeyword=%q Into=%v, want select / false", st.FirstKeyword, st.Into)
		}
	})

	t.Run("ParseWithOptions_CheckSQLSyntax_false", func(t *testing.T) {
		src := "BEGIN\n  SELECT * FROM;\nEND;"
		if _, err := Parse(src); err == nil {
			t.Fatalf("Parse(default) should reject invalid SQL")
		}
		blk, err := ParseWithOptions(src, Options{CheckSQLSyntax: false})
		if err != nil {
			t.Fatalf("ParseWithOptions(CheckSQLSyntax:false) failed: %v", err)
		}
		if len(blk.Body) != 1 {
			t.Fatalf("len(Body) = %d, want 1", len(blk.Body))
		}
	})

	t.Run("empty_and_whitespace_only_bodies_rejected", func(t *testing.T) {
		for _, src := range []string{"", "   \n\t  ", "-- just a comment\n/* block */\n"} {
			_, err := Parse(src)
			if err == nil {
				t.Fatalf("Parse(%q) succeeded, want 42601", src)
			}
			var pe *pgerr.Error
			if !errors.As(err, &pe) || pe.Code != pgerr.SyntaxError {
				t.Errorf("Parse(%q) err = %v, want *pgerr.Error 42601", src, err)
			}
		}
	})

	t.Run("tg_argv_in_expressions_and_dml", func(t *testing.T) {
		src := `
DECLARE
    arg0 text;
BEGIN
    arg0 := TG_ARGV[0];
    IF TG_ARGV[0] = 'audit' THEN
        INSERT INTO audit_log(tag, arg) VALUES (TG_ARGV[0], TG_ARGV[1]);
    END IF;
    RETURN NEW;
END;
`
		blk := mustParse(t, src)
		if len(blk.Body) != 3 {
			t.Fatalf("len(Body) = %d, want 3", len(blk.Body))
		}
		assign, ok := blk.Body[0].(*AssignStmt)
		if !ok || assign.Expr.SQL != "SELECT TG_ARGV[0]" {
			t.Errorf("Body[0] = %#v, want AssignStmt with SELECT TG_ARGV[0]", blk.Body[0])
		}
		ifStmt, ok := blk.Body[1].(*IfStmt)
		if !ok || ifStmt.Cond.SQL != "SELECT TG_ARGV[0] = 'audit'" {
			t.Errorf("Body[1] = %#v, want IfStmt with TG_ARGV[0] condition", blk.Body[1])
		}
		ins, ok := ifStmt.Then[0].(*ExecSQLStmt)
		if !ok || ins.SQL != "INSERT INTO audit_log(tag, arg) VALUES (TG_ARGV[0], TG_ARGV[1])" {
			t.Errorf("Then[0] = %#v, want INSERT with TG_ARGV[0], TG_ARGV[1]", ifStmt.Then[0])
		}
	})

	t.Run("basic_out_exact_into_redaction_spacing", func(t *testing.T) {
		// pl_ambig from basic.out:147-160: "INTO out_v" (10 chars) + surrounding spaces = 12 spaces.
		ambigSrc := `
DECLARE
    out_v text;
BEGIN
    SELECT val INTO out_v FROM pl_t WHERE id = 1;
    RETURN out_v;
END;
`
		blk := mustParse(t, ambigSrc)
		st := blk.Body[0].(*ExecSQLStmt)
		wantAmbig := "SELECT val            FROM pl_t WHERE id = 1"
		if st.SQL != wantAmbig {
			t.Errorf("pl_ambig SQL =\n  %q\nwant\n  %q", st.SQL, wantAmbig)
		}
		if st.Line != 5 {
			t.Errorf("pl_ambig Line = %d, want 5", st.Line)
		}

		// pl_missing_tbl from basic.out:163-175: "INTO n" (6 chars) + surrounding spaces = 8 spaces.
		missingSrc := `
DECLARE
    n int;
BEGIN
    SELECT count(*) INTO n FROM no_such_pl_table;
    RETURN n;
END;
`
		blk2 := mustParse(t, missingSrc)
		st2 := blk2.Body[0].(*ExecSQLStmt)
		wantMissing := "SELECT count(*)        FROM no_such_pl_table"
		if st2.SQL != wantMissing {
			t.Errorf("pl_missing_tbl SQL =\n  %q\nwant\n  %q", st2.SQL, wantMissing)
		}
		if st2.Line != 5 {
			t.Errorf("pl_missing_tbl Line = %d, want 5", st2.Line)
		}
	})

	t.Run("F5_alias_param_zero_comp_option_and_brackets", func(t *testing.T) {
		cases := []struct {
			name        string
			src         string
			wantContain string
		}{
			{
				name:        "ALIAS FOR $0 rejected",
				src:         "DECLARE x ALIAS FOR $0; BEGIN NULL; END;",
				wantContain: `syntax error at or near "$0"`,
			},
			{
				name:        "#print_strict_params at EOF",
				src:         "#print_strict_params",
				wantContain: "syntax error at end of input",
			},
			{
				name:        "#print_strict_params non-identifier",
				src:         "#print_strict_params 123\nBEGIN NULL; END;",
				wantContain: `syntax error at or near "123"`,
			},
			{
				name:        "mismatched paren inside subscript bracket",
				src:         "BEGIN a[(1]] := 2; END;",
				wantContain: `mismatched parentheses at or near "]"`,
			},
			{
				name:        "mismatched closing paren in subscript bracket",
				src:         "BEGIN a[1)] := 2; END;",
				wantContain: `mismatched parentheses at or near ")"`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := Parse(tc.src)
				if err == nil {
					t.Fatalf("Parse succeeded unexpectedly for %q", tc.src)
				}
				var pe *pgerr.Error
				if !errors.As(err, &pe) {
					t.Fatalf("error = %T (%v), want *pgerr.Error", err, err)
				}
				if pe.Code != pgerr.SyntaxError {
					t.Errorf("Code = %q, want %q (msg: %s)", pe.Code, pgerr.SyntaxError, pe.Message)
				}
				if !strings.Contains(pe.Message, tc.wantContain) {
					t.Errorf("Message = %q, want substring %q", pe.Message, tc.wantContain)
				}
				if pe.Position <= 0 {
					t.Errorf("Position = %d, want > 0", pe.Position)
				}
			})
		}
	})
}

func TestRaiseParameterErrorPosition(t *testing.T) {
	// Exact bodies of pl_raise_few and pl_raise_many from raise.sql/raise.out.
	cases := []struct {
		name        string
		src         string
		wantContain string
		wantLine    int
	}{
		{
			name: "pl_raise_few",
			src: `
BEGIN
    RAISE NOTICE 'two: % %', 1;
END;
`,
			wantContain: "too few parameters specified for RAISE",
			wantLine:    3,
		},
		{
			name: "pl_raise_many",
			src: `
BEGIN
    RAISE NOTICE 'one: %', 1, 2;
END;
`,
			wantContain: "too many parameters specified for RAISE",
			wantLine:    3,
		},
		{
			name: "utf8_before_raise_few",
			src: `
-- café 日本語 🚀
BEGIN
    RAISE NOTICE 'café: % %', 1;
END;
`,
			wantContain: "too few parameters specified for RAISE",
			wantLine:    4,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.src)
			if err == nil {
				t.Fatalf("Parse succeeded, want RAISE parameter error")
			}
			var pe *pgerr.Error
			if !errors.As(err, &pe) {
				t.Fatalf("error = %T (%v), want *pgerr.Error", err, err)
			}
			if pe.Code != pgerr.SyntaxError {
				t.Errorf("Code = %q, want %q", pe.Code, pgerr.SyntaxError)
			}
			if pe.Message != tc.wantContain {
				t.Errorf("Message = %q, want %q", pe.Message, tc.wantContain)
			}
			if pe.Position <= 0 {
				t.Fatalf("Position = %d, want > 0", pe.Position)
			}
			if got := LineOfCharPos(tc.src, pe.Position); got != tc.wantLine {
				t.Errorf("LineOfCharPos(src, %d) = %d, want %d", pe.Position, got, tc.wantLine)
			}
		})
	}
}

func TestLineOfCharPos(t *testing.T) {
	if got := LineOfCharPos("abc", 0); got != 0 {
		t.Errorf("LineOfCharPos(pos=0) = %d, want 0", got)
	}
	if got := LineOfCharPos("abc", -5); got != 0 {
		t.Errorf("LineOfCharPos(pos=-5) = %d, want 0", got)
	}

	// Multi-byte UTF-8: 2-byte 'é', 3-byte '日', 4-byte '🚀'.
	src := "café\n日本語\n🚀!\nEND"
	sc := newScanner(src)
	for off := range src {
		charPos := sc.charPos(off)
		wantLine := LineOf(src, off)
		if got := LineOfCharPos(src, charPos); got != wantLine {
			t.Errorf("offset %d (charPos %d): LineOfCharPos = %d, want %d", off, charPos, got, wantLine)
		}
	}
	// EOF position matches LineOf(src, len(src)).
	eofCharPos := sc.charPos(len(src))
	if got, want := LineOfCharPos(src, eofCharPos), LineOf(src, len(src)); got != want {
		t.Errorf("EOF (charPos %d): LineOfCharPos = %d, want %d", eofCharPos, got, want)
	}
}

func TestNestingDepthLimit(t *testing.T) {
	const deep = maxNestingDepth + 5

	build := func(open, mid, close string) string {
		var b strings.Builder
		b.WriteString("BEGIN\n")
		for i := 0; i < deep; i++ {
			b.WriteString(open)
		}
		b.WriteString(mid)
		for i := 0; i < deep; i++ {
			b.WriteString(close)
		}
		b.WriteString("END;\n")
		return b.String()
	}

	cases := []struct {
		name string
		src  string
	}{
		{"nested_BEGIN", build("BEGIN ", "NULL; ", "END; ")},
		{"nested_IF", build("IF true THEN ", "NULL; ", "END IF; ")},
		{"nested_LOOP", build("LOOP ", "NULL; ", "END LOOP; ")},
		{"nested_CASE", build("CASE WHEN true THEN ", "NULL; ", "END CASE; ")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.src)
			if err == nil {
				t.Fatalf("Parse succeeded for depth %d, want 54001", deep)
			}
			var pe *pgerr.Error
			if !errors.As(err, &pe) {
				t.Fatalf("error = %T (%v), want *pgerr.Error", err, err)
			}
			if pe.Code != pgerr.StatementTooComplex {
				t.Errorf("Code = %q, want %q (msg: %s)", pe.Code, pgerr.StatementTooComplex, pe.Message)
			}
			if pe.Message != "stack depth limit exceeded" {
				t.Errorf("Message = %q, want %q", pe.Message, "stack depth limit exceeded")
			}
			if pe.Position <= 0 {
				t.Errorf("Position = %d, want > 0", pe.Position)
			}
		})
	}
}

func TestServerModeRejectsPsqlMetacommands(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{"inside_block", "BEGIN\n\\echo hello\nNULL;\nEND;"},
		{"before_block", "\\echo hello\nBEGIN\nNULL;\nEND;"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.src)
			if err == nil {
				t.Fatalf("Parse(%q) succeeded, want 42601", tc.src)
			}
			var pe *pgerr.Error
			if !errors.As(err, &pe) {
				t.Fatalf("error = %T (%v), want *pgerr.Error", err, err)
			}
			if pe.Code != pgerr.SyntaxError {
				t.Errorf("Code = %q, want %q (msg: %s)", pe.Code, pgerr.SyntaxError, pe.Message)
			}
		})
	}
}

// TestDynExecute: EXECUTE takes the query string up to INTO or USING, and the two clauses come in either order, once each
// (stmt_dynexecute, pl_gram.y:2034).
func TestDynExecute(t *testing.T) {
	for _, tc := range []struct {
		src            string
		query          string
		strict         bool
		targets, using int
	}{
		{"EXECUTE 'SELECT 1';", "'SELECT 1'", false, 0, 0},
		{"EXECUTE format('SELECT %I', c) INTO STRICT a, b USING 1, x + 2;", "format('SELECT %I', c)", true, 2, 2},
		{"EXECUTE q USING 1 INTO r;", "q", false, 1, 1},
	} {
		blk := mustParse(t, "BEGIN\n"+tc.src+"\nEND;")
		d, ok := blk.Body[0].(*DynExecStmt)
		if !ok {
			t.Fatalf("%s: got %T, want *DynExecStmt", tc.src, blk.Body[0])
		}
		if d.Query.Raw != tc.query || d.Strict != tc.strict || len(d.Targets) != tc.targets || len(d.Params) != tc.using || d.Into != (tc.targets > 0) || d.Line != 2 {
			t.Errorf("%s: got query %q strict %v into %v targets %d params %d line %d", tc.src, d.Query.Raw, d.Strict, d.Into, len(d.Targets), len(d.Params), d.Line)
		}
	}
	for _, src := range []string{
		"BEGIN EXECUTE 'x' INTO a INTO b; END;",
		"BEGIN EXECUTE 'x' USING 1 USING 2; END;",
		"BEGIN EXECUTE INTO a; END;",
		"BEGIN EXECUTE 'x' USING; END;",
	} {
		if _, err := Parse(src); err == nil {
			t.Errorf("%s: no error", src)
		}
	}
}
