package session

import (
	"strings"
	"testing"
)

// TestPLRaiseErrcodeMessage: RAISE USING ERRCODE without a message has the text of the ERRCODE option as its message, the
// condition name as written, and the code only when that is how it was written.
func TestPLRaiseErrcodeMessage(t *testing.T) {
	s := open(t, nil)
	for _, tc := range []struct{ sql, code, msg string }{
		{`DO $$ BEGIN RAISE USING ERRCODE = 'unique_violation'; END $$`, "23505", "unique_violation"},
		{`DO $$ BEGIN RAISE EXCEPTION USING ERRCODE = '22012'; END $$`, "22012", "22012"},
	} {
		_, err := run(s, tc.sql)
		wantErr(t, err, tc.code, tc.msg)
	}
}

// TestPLQualifiedRecordField: label.record.field names a field of a record variable of that block.
func TestPLQualifiedRecordField(t *testing.T) {
	s := open(t, nil)
	c := mustRun(t, s, `DO $$ <<blk>> DECLARE r record; BEGIN SELECT 5 AS f INTO r; RAISE NOTICE '%', blk.r.f; END $$`)
	if len(c.notices) != 1 || c.notices[0].Message != "5" {
		t.Errorf("notices %v", c.notices)
	}
}

// TestPLAssignmentContext: an error of the assignment cast has the assignment as its CONTEXT, and assigning to a CONSTANT
// points at the target.
func TestPLAssignmentContext(t *testing.T) {
	s := open(t, nil)
	_, err := run(s, `DO $$ DECLARE a varchar(3); BEGIN a := 'abcdef'; END $$`)
	pe := wantErr(t, err, "22001", "value too long for type character varying(3)")
	if want := "PL/pgSQL assignment \"a := 'abcdef'\"\nPL/pgSQL function inline_code_block line 1 at assignment"; pe.Where != want {
		t.Errorf("context %q, want %q", pe.Where, want)
	}
	const do = `DO $$ DECLARE c CONSTANT int := 1; BEGIN c := 2; END $$`
	_, err = run(s, do)
	pe = wantErr(t, err, "22005", `variable "c" is declared CONSTANT`)
	if want := strings.Index(do, "c := 2") + 1; pe.Position != want {
		t.Errorf("position %d, want %d", pe.Position, want)
	}
}

// TestPLAssignmentContextSimple: the CONTEXT line of the assignment comes from SPI, so an error of the assignment cast has it
// where the expression is folded at plan time or is not a simple expression, and has only the line of the statement where a
// simple expression reads a variable or a parameter, which PostgreSQL evaluates outside SPI.
func TestPLAssignmentContextSimple(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE FUNCTION fx_s713_elem(numeric) RETURNS numeric AS $$
		DECLARE
		  x numeric(4,2)[1];
		BEGIN
		  x[1] := $1;
		  RETURN x[1];
		END$$ LANGUAGE plpgsql`)
	_, err := run(s, `SELECT fx_s713_elem(121.00)`)
	pe := wantErr(t, err, "22003", "numeric field overflow")
	if want := "PL/pgSQL function fx_s713_elem(numeric) line 5 at assignment"; pe.Where != want {
		t.Errorf("parameter: context %q, want %q", pe.Where, want)
	}
	for _, tc := range []struct{ name, stmt, line string }{
		{"variable", `a := b`, ""},
		{"expression of a variable", `a := b || b`, ""},
		{"folded", `a := 'abc' || 'def'`, `PL/pgSQL assignment "a := 'abc' || 'def'"` + "\n"},
		{"sub-select", `a := (SELECT b)`, `PL/pgSQL assignment "a := (SELECT b)"` + "\n"},
	} {
		_, err := run(s, `DO $$ DECLARE a varchar(3); b text := 'abcdef'; BEGIN `+tc.stmt+`; END $$`)
		pe := wantErr(t, err, "22001", "value too long for type character varying(3)")
		if want := tc.line + "PL/pgSQL function inline_code_block line 1 at assignment"; pe.Where != want {
			t.Errorf("%s: context %q, want %q", tc.name, pe.Where, want)
		}
	}
}

// TestPLAssignmentContextMutable: a simple expression with a STABLE or VOLATILE function is not folded at plan time, so an
// error of its assignment cast has only the line of the statement.
func TestPLAssignmentContextMutable(t *testing.T) {
	s := open(t, nil)
	for _, stmt := range []string{`a := to_char(now(), 'YYYY')`, `a := md5(random()::text)`} {
		_, err := run(s, `DO $$ DECLARE a varchar(3); BEGIN `+stmt+`; END $$`)
		pe := wantErr(t, err, "22001", "value too long for type character varying(3)")
		if want := "PL/pgSQL function inline_code_block line 1 at assignment"; pe.Where != want {
			t.Errorf("%s: context %q, want %q", stmt, pe.Where, want)
		}
	}
}

// TestPLSimpleExpressionContext: an error that a simple expression raises when it runs has only the line of the statement,
// as PostgreSQL evaluates it outside SPI; a folded or a non-simple expression has the line of the expression as well.
func TestPLSimpleExpressionContext(t *testing.T) {
	s := open(t, nil)
	for _, tc := range []struct{ name, body, want string }{
		{"assignment", `a := 1/b`, "PL/pgSQL function inline_code_block line 1 at assignment"},
		{"IF", `IF 1/b > 0 THEN a := 1; END IF`, "PL/pgSQL function inline_code_block line 1 at IF"},
		{"sub-select", `a := (SELECT 1/b)`, "PL/pgSQL assignment \"a := (SELECT 1/b)\"\nPL/pgSQL function inline_code_block line 1 at assignment"},
		{"IF sub-select", `IF (SELECT 1/b) > 0 THEN a := 1; END IF`, "PL/pgSQL expression \"(SELECT 1/b) > 0\"\nPL/pgSQL function inline_code_block line 1 at IF"},
		{"folded", `a := 1/0`, "PL/pgSQL assignment \"a := 1/0\"\nPL/pgSQL function inline_code_block line 1 at assignment"},
	} {
		_, err := run(s, `DO $$ DECLARE a int; b int := 0; BEGIN `+tc.body+`; END $$`)
		pe := wantErr(t, err, "22012", "division by zero")
		if pe.Where != tc.want {
			t.Errorf("%s: context %q, want %q", tc.name, pe.Where, tc.want)
		}
	}
}

// TestPLDeclareSetof: a declaration of the type "setof int" is 42601 invalid type name.
func TestPLDeclareSetof(t *testing.T) {
	s := open(t, nil)
	_, err := run(s, `DO $$ DECLARE x setof int; BEGIN RAISE NOTICE 'ok'; END $$`)
	wantErr(t, err, "42601", `invalid type name "setof int"`)
}

// TestPLFunctionUtility: a statement that PostgreSQL refuses in a function is 25001 "cannot be executed from a function".
func TestPLFunctionUtility(t *testing.T) {
	s := open(t, nil)
	_, err := run(s, `DO $$ BEGIN VACUUM; END $$`)
	wantErr(t, err, "25001", "VACUUM cannot be executed from a function")
	_, err = run(s, `DO $$ BEGIN DISCARD ALL; END $$`)
	wantErr(t, err, "25001", "DISCARD ALL cannot be executed from a function")
	// A block that the client opened is a transaction block for the function as well.
	mustRun(t, s, `BEGIN`)
	_, err = run(s, `DO $$ BEGIN VACUUM; END $$`)
	wantErr(t, err, "25001", "VACUUM cannot run inside a transaction block")
}

// TestPLVariableConflict: #variable_conflict use_column and use_variable choose between a column and a variable of the same
// name, where the default is 42702.
func TestPLVariableConflict(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE vc_t (a int, b text);
		INSERT INTO vc_t VALUES (1, 'x'), (2, 'y');
		CREATE FUNCTION vc_col(a int) RETURNS text LANGUAGE plpgsql AS $$
		#variable_conflict use_column
		DECLARE r text;
		BEGIN SELECT b INTO r FROM vc_t WHERE a = vc_col.a; RETURN r; END $$;
		CREATE FUNCTION vc_var(a int) RETURNS text LANGUAGE plpgsql AS $$
		#variable_conflict use_variable
		DECLARE r text;
		BEGIN SELECT b INTO r FROM vc_t t WHERE t.a = a; RETURN r; END $$;
		CREATE FUNCTION vc_err(a int) RETURNS text LANGUAGE plpgsql AS $$
		DECLARE r text;
		BEGIN SELECT b INTO r FROM vc_t WHERE a = vc_err.a; RETURN r; END $$;
	`)
	assertRows(t, rowsText(t, s, `SELECT vc_col(1)`), [][]string{{"x"}})
	assertRows(t, rowsText(t, s, `SELECT vc_var(2)`), [][]string{{"y"}})
	_, err := run(s, `SELECT vc_err(1)`)
	wantErr(t, err, "42702", `column reference "a" is ambiguous`)
}

// TestPLRecordAssignRow: a record variable takes a row value, ROW(...), NEW or a composite variable, and has its fields;
// a scalar is still 42804.
func TestPLRecordAssignRow(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE ra_t (a int, b text);
		CREATE FUNCTION ra_trg() RETURNS trigger LANGUAGE plpgsql AS $$
		DECLARE r record;
		BEGIN r := NEW; r.a := r.a + 1; RAISE NOTICE 'r=%', r; RETURN NEW; END $$;
		CREATE TRIGGER ra_b BEFORE INSERT ON ra_t FOR EACH ROW EXECUTE FUNCTION ra_trg();
		CREATE TYPE ra_c AS (x int, y text);
	`)
	c := mustRun(t, s, `DO $$ DECLARE r record; BEGIN r := ROW(1,2); RAISE NOTICE '%', r; END $$`)
	if len(c.notices) != 1 || c.notices[0].Message != "(1,2)" {
		t.Errorf("notices %v", c.notices)
	}
	c = mustRun(t, s, `INSERT INTO ra_t VALUES (1, 'x')`)
	if len(c.notices) != 1 || c.notices[0].Message != "r=(2,x)" {
		t.Errorf("notices %v", c.notices)
	}
	assertRows(t, rowsText(t, s, `SELECT a, b FROM ra_t`), [][]string{{"1", "x"}})
	c = mustRun(t, s, `DO $$ DECLARE v ra_c := ROW(7, 'q'); r record; BEGIN r := v; RAISE NOTICE '% %', r.x, r.y; END $$`)
	if len(c.notices) != 1 || c.notices[0].Message != "7 q" {
		t.Errorf("notices %v", c.notices)
	}
	_, err := run(s, `DO $$ DECLARE r record; BEGIN r := 1; END $$`)
	wantErr(t, err, "42804", "cannot assign non-composite value to a record variable")
}

// TestPLExecuteScript: EXECUTE of a string of several statements runs them all, and INTO takes the row of the last.
func TestPLExecuteScript(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE es_t (a int)`)
	mustRun(t, s, `DO $$ BEGIN EXECUTE 'CREATE TABLE es_m1(a int); CREATE TABLE es_m2(a int)'; END $$`)
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM es_m1, es_m2`), [][]string{{"0"}})
	mustRun(t, s, `DO $$ BEGIN EXECUTE 'INSERT INTO es_t VALUES (1); INSERT INTO es_t VALUES ($1)' USING 2; END $$`)
	assertRows(t, rowsText(t, s, `SELECT a FROM es_t ORDER BY a`), [][]string{{"1"}, {"2"}})
	c := mustRun(t, s, `DO $$ DECLARE n int; BEGIN EXECUTE 'SELECT 1; SELECT $1 + 1' INTO n USING 5; RAISE NOTICE 'n=%', n; END $$`)
	if len(c.notices) != 1 || c.notices[0].Message != "n=6" {
		t.Errorf("notices %v", c.notices)
	}
	_, err := run(s, `DO $$ BEGIN EXECUTE 'SELECT 1; SELECT nosuch'; END $$`)
	wantErr(t, err, "42703", `column "nosuch" does not exist`)
}

// TestPLUtilityRows: SHOW and EXPLAIN return their row to EXECUTE ... INTO, a SHOW that nothing takes is 42601, a
// statement TABLE is a syntax error, and COPY to or from the client is refused as PostgreSQL does.
func TestPLUtilityRows(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE ur_t (a int)`)
	c := mustRun(t, s, `DO $$ DECLARE x text; BEGIN EXECUTE 'SHOW work_mem' INTO x; RAISE NOTICE 'x=%', x; END $$`)
	if want := "x=" + show(t, s, "work_mem"); len(c.notices) != 1 || c.notices[0].Message != want {
		t.Errorf("notices %v, want %s", c.notices, want)
	}
	for _, tc := range []struct{ sql, code, msg string }{
		{`DO $$ BEGIN SHOW work_mem; END $$`, "42601", "query has no destination for result data"},
		{`DO $$ BEGIN TABLE ur_t; END $$`, "42601", `syntax error at or near "TABLE"`},
		{`DO $$ BEGIN COPY ur_t FROM STDIN; END $$`, "0A000", "cannot COPY to/from client in PL/pgSQL"},
		{`DO $$ BEGIN EXECUTE 'COPY ur_t TO STDOUT'; END $$`, "0A000", "cannot COPY to/from client in PL/pgSQL"},
	} {
		_, err := run(s, tc.sql)
		wantErr(t, err, tc.code, tc.msg)
	}
}

// TestPLVariablesInCTAS: a CREATE TABLE AS of a function sees its variables, and EXECUTE ... USING gives it $1.
func TestPLVariablesInCTAS(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE vt_t (id int, b text);
		INSERT INTO vt_t VALUES (1, 'x'), (2, 'y');
		CREATE FUNCTION vt_f(p_id int) RETURNS int LANGUAGE plpgsql AS $$
		DECLARE n int;
		BEGIN
		  CREATE TEMP TABLE vt_tmp AS SELECT * FROM vt_t WHERE id = p_id;
		  SELECT count(*) INTO n FROM vt_tmp;
		  DROP TABLE vt_tmp;
		  RETURN n;
		END $$;
	`)
	assertRows(t, rowsText(t, s, `SELECT vt_f(1)`), [][]string{{"1"}})
	mustRun(t, s, `DO $$ BEGIN EXECUTE 'CREATE TEMP TABLE vt_tmp2 AS SELECT $1::int AS a' USING 5; END $$`)
	assertRows(t, rowsText(t, s, `SELECT a FROM vt_tmp2`), [][]string{{"5"}})
}

// TestPLPrintStrictParams: with #print_strict_params on, or plpgsql.print_strict_params when the function is compiled,
// the TOO_MANY_ROWS and NO_DATA_FOUND errors of STRICT have the DETAIL "parameters: ..." with the variables that the query
// reads, in the order that they were declared, or $n of USING for EXECUTE.
func TestPLPrintStrictParams(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE ps_t (a int, b text);
		INSERT INTO ps_t VALUES (1,'x'),(1,'y'),(2,'it''s');
		CREATE FUNCTION ps_1(p int, q text, unused int) RETURNS text LANGUAGE plpgsql AS $$
		#print_strict_params on
		DECLARE r text; z text := NULL; w int := 1;
		BEGIN SELECT b INTO STRICT r FROM ps_t WHERE a = q::int AND b <> coalesce(z, 'k') AND a = p; RETURN r; END $$;
		CREATE FUNCTION ps_2(p int) RETURNS text LANGUAGE plpgsql AS $$
		#print_strict_params on
		DECLARE r text;
		BEGIN SELECT b INTO STRICT r FROM ps_t WHERE a > 100; RETURN r; END $$;
		CREATE FUNCTION ps_3(p int, q text) RETURNS text LANGUAGE plpgsql AS $$
		#print_strict_params on
		DECLARE r text;
		BEGIN EXECUTE 'SELECT b FROM ps_t WHERE a = $1 AND b <> $2' INTO STRICT r USING p, q; RETURN r; END $$;
		CREATE FUNCTION ps_4(p int) RETURNS text LANGUAGE plpgsql AS $$
		#print_strict_params on
		DECLARE r text;
		BEGIN UPDATE ps_t SET b = b WHERE a = p RETURNING b INTO r; RETURN r; END $$;
		CREATE FUNCTION ps_5(p int) RETURNS text LANGUAGE plpgsql AS $$
		#print_strict_params off
		DECLARE r text;
		BEGIN SELECT b INTO STRICT r FROM ps_t WHERE a = p; RETURN r; END $$;
		CREATE FUNCTION ps_8(p int) RETURNS text LANGUAGE plpgsql AS $$
		#print_strict_params on
		DECLARE r record;
		BEGIN SELECT 5 AS f, 'a''b' AS g INTO r; SELECT b INTO STRICT r FROM ps_t WHERE a = r.f OR b = r.g OR a = p; RETURN r; END $$;
		SET plpgsql.print_strict_params = on;
		CREATE FUNCTION ps_6(p int) RETURNS text LANGUAGE plpgsql AS $$
		DECLARE r text;
		BEGIN SELECT b INTO STRICT r FROM ps_t WHERE a = p; RETURN r; END $$;
		CREATE FUNCTION ps_7(p int) RETURNS text LANGUAGE plpgsql AS $$
		#print_strict_params off
		DECLARE r text;
		BEGIN SELECT b INTO STRICT r FROM ps_t WHERE a = p; RETURN r; END $$;
	`)
	for _, tc := range []struct{ sql, code, msg, detail string }{
		{`SELECT ps_1(1, '1', 0)`, "P0003", "query returned more than one row", "parameters: p = '1', q = '1', z = NULL"},
		{`SELECT ps_1(5, '5', 0)`, "P0002", "query returned no rows", "parameters: p = '5', q = '5', z = NULL"},
		{`SELECT ps_2(1)`, "P0002", "query returned no rows", ""},
		{`SELECT ps_3(1, NULL)`, "P0002", "query returned no rows", "parameters: $1 = '1', $2 = NULL"},
		{`SELECT ps_3(1, 'it''s')`, "P0003", "query returned more than one row", "parameters: $1 = '1', $2 = 'it''s'"},
		{`SELECT ps_4(1)`, "P0003", "query returned more than one row", "parameters: p = '1'"},
		{`SELECT ps_5(1)`, "P0003", "query returned more than one row", ""},
		{`SELECT ps_6(1)`, "P0003", "query returned more than one row", "parameters: p = '1'"},
		{`SELECT ps_7(1)`, "P0003", "query returned more than one row", ""},
		{`SELECT ps_8(1)`, "P0003", "query returned more than one row", "parameters: p = '1', f = '5', g = 'a''b'"},
	} {
		_, err := run(s, tc.sql)
		if pe := wantErr(t, err, tc.code, tc.msg); pe.Detail != tc.detail {
			t.Errorf("%s: detail %q, want %q", tc.sql, pe.Detail, tc.detail)
		}
	}
}

// TestPLUtilityErrorQuery: an error of a statement of a function that has a position, from CREATE TABLE AS or any other
// statement that is not a query, has the statement as its QUERY and the position in it, and only the function line as
// CONTEXT; the position was that of the statement in the whole DO text.
func TestPLUtilityErrorQuery(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE uq_t (id int)`)
	for _, tc := range []struct{ sql, code, msg, query string }{
		{`DO $$ BEGIN CREATE TEMP TABLE uq_x AS SELECT nosuch FROM uq_t; END $$`, "42703", `column "nosuch" does not exist`, "CREATE TEMP TABLE uq_x AS SELECT nosuch FROM uq_t"},
		{`DO $$ BEGIN CREATE TABLE uq_y (a nosuchtype); END $$`, "42704", `type "nosuchtype" does not exist`, "CREATE TABLE uq_y (a nosuchtype)"},
	} {
		_, err := run(s, tc.sql)
		pe := wantErr(t, err, tc.code, tc.msg)
		if pe.InternalQuery != tc.query || pe.InternalPosition != strings.Index(tc.query, "nosuch")+1 || pe.Position != 0 {
			t.Errorf("%s: query %q at %d, position %d", tc.sql, pe.InternalQuery, pe.InternalPosition, pe.Position)
		}
		if want := "PL/pgSQL function inline_code_block line 1 at SQL statement"; pe.Where != want {
			t.Errorf("%s: context %q, want %q", tc.sql, pe.Where, want)
		}
	}
}

// TestPLCTASRecordVariable: a CREATE TABLE AS column that is a record variable has the pseudo-type record, 42P16.
func TestPLCTASRecordVariable(t *testing.T) {
	s := open(t, nil)
	_, err := run(s, `DO $$ DECLARE r record; BEGIN SELECT 7 AS q INTO r; CREATE TEMP TABLE rv_t AS SELECT r.q AS v, r AS w; END $$`)
	wantErr(t, err, "42P16", `column "w" has pseudo-type record`)
}
