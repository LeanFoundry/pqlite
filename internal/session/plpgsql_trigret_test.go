package session

import "testing"

// TestPLTriggerReturnExpression: a trigger function returns an alias of NEW, a record variable, a ROW expression or a
// scalar subquery of a row; each expected row is what PostgreSQL 18.7 writes (tests/golden/plpgsql/trigger_return).
func TestPLTriggerReturnExpression(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE trx_t (a int, b text);
		CREATE FUNCTION trx_alias() RETURNS trigger LANGUAGE plpgsql AS $$
		DECLARE ps alias for new;
		BEGIN ps.b := ps.b || '-alias'; RETURN ps; END $$;
		CREATE FUNCTION trx_row() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RETURN ROW(NEW.a + 100, NEW.b || '-row'); END $$;
		CREATE FUNCTION trx_rec() RETURNS trigger LANGUAGE plpgsql AS $$
		DECLARE r record;
		BEGIN r := OLD; r.a := -1; RETURN r; END $$;
		CREATE FUNCTION trx_unset() RETURNS trigger LANGUAGE plpgsql AS $$
		DECLARE r record;
		BEGIN RETURN r; END $$;
		CREATE FUNCTION trx_sub() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RETURN (SELECT ROW(t.a, t.b) FROM trx_t t WHERE a = NEW.a - 1); END $$;
		CREATE TRIGGER trx_alias BEFORE INSERT ON trx_t FOR EACH ROW EXECUTE FUNCTION trx_alias();
		CREATE TRIGGER trx_row BEFORE UPDATE ON trx_t FOR EACH ROW EXECUTE FUNCTION trx_row();`)
	mustRun(t, s, `INSERT INTO trx_t VALUES (1, 'x')`)
	mustRun(t, s, `UPDATE trx_t SET b = 'y'`)
	assertRows(t, rowsText(t, s, `SELECT * FROM trx_t`), [][]string{{"101", "y-row"}})
	// A record that holds a row, returned by a BEFORE DELETE trigger, lets the delete go on.
	mustRun(t, s, `CREATE TRIGGER trx_rec BEFORE DELETE ON trx_t FOR EACH ROW EXECUTE FUNCTION trx_rec()`)
	mustRun(t, s, `DELETE FROM trx_t`)
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM trx_t`), [][]string{{"0"}})
	// A record without a row is NULL: the row is skipped.
	mustRun(t, s, `CREATE TRIGGER trx_unset BEFORE INSERT ON trx_t FOR EACH ROW EXECUTE FUNCTION trx_unset()`)
	mustRun(t, s, `INSERT INTO trx_t VALUES (2, 'skipped')`)
	assertRows(t, rowsText(t, s, `SELECT count(*) FROM trx_t`), [][]string{{"0"}})
	mustRun(t, s, `DROP TRIGGER trx_unset ON trx_t`)
	mustRun(t, s, `INSERT INTO trx_t VALUES (8, 'eight')`)
	mustRun(t, s, `CREATE TRIGGER trx_zsub BEFORE INSERT ON trx_t FOR EACH ROW EXECUTE FUNCTION trx_sub()`)
	mustRun(t, s, `INSERT INTO trx_t VALUES (9, 'nine'), (20, 'none')`)
	assertRows(t, rowsText(t, s, `SELECT * FROM trx_t ORDER BY a`), [][]string{{"8", "eight-alias"}, {"8", "eight-alias"}})
}

// TestPLTriggerReturnErrors: what a trigger function may not return, with the messages of PostgreSQL 18.7.
func TestPLTriggerReturnErrors(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE trx_e (a int, b text); CREATE TABLE trx_s (a int)`)
	for _, tc := range []struct{ ret, code, msg, detail, where string }{
		{"1", "42804", "cannot return non-composite value from function returning composite type", "", "PL/pgSQL function trx_err() line 1 at RETURN"},
		{"NEW.b", "42804", "cannot return non-composite value from function returning composite type", "", "PL/pgSQL function trx_err() line 1 at RETURN"},
		{"ROW(NEW.a, NEW.b, 3)", "42804", "returned row structure does not match the structure of the triggering table", "Number of returned columns (3) does not match expected column count (2).", "PL/pgSQL function trx_err() during function exit"},
		{"ROW(NEW.a::bigint, NEW.b)", "42804", "returned row structure does not match the structure of the triggering table", `Returned type bigint does not match expected type integer in column "a" (position 1).`, "PL/pgSQL function trx_err() during function exit"},
		{"ROW(1, 2)", "42804", "returned row structure does not match the structure of the triggering table", `Returned type integer does not match expected type text in column "b" (position 2).`, "PL/pgSQL function trx_err() during function exit"},
	} {
		mustRun(t, s, "CREATE OR REPLACE FUNCTION trx_err() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN "+tc.ret+"; END $$")
		mustRun(t, s, `DROP TRIGGER IF EXISTS trx_err ON trx_e; CREATE TRIGGER trx_err BEFORE INSERT ON trx_e FOR EACH ROW EXECUTE FUNCTION trx_err()`)
		_, err := run(s, `INSERT INTO trx_e VALUES (1, 'x')`)
		pe := wantErr(t, err, tc.code, tc.msg)
		if pe.Detail != tc.detail || pe.Where != tc.where {
			t.Errorf("%s: DETAIL %q CONTEXT %q, want %q, %q", tc.ret, pe.Detail, pe.Where, tc.detail, tc.where)
		}
	}
	// A statement trigger ignores what the function returns, a row of another shape included.
	mustRun(t, s, `
		CREATE FUNCTION trx_stmt() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN ROW(1, 2, 3); END $$;
		CREATE TRIGGER trx_stmt BEFORE INSERT ON trx_s FOR EACH STATEMENT EXECUTE FUNCTION trx_stmt();
		INSERT INTO trx_s VALUES (1)`)
	assertRows(t, rowsText(t, s, `SELECT * FROM trx_s`), [][]string{{"1"}})
}

// TestPLTriggerReturnTypmods: a row of the table's own columns passes the structure check although its columns have
// type modifiers (convert_tuples_by_position compares them only for the table, and a ROW of its columns carries them).
func TestPLTriggerReturnTypmods(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE trv (a int, v varchar(10), n numeric(6,2));
		CREATE FUNCTION trv_row() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RETURN ROW(NEW.a, NEW.v, NEW.n); END $$;
		CREATE FUNCTION trv_paren() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RETURN (NEW); END $$;
		CREATE FUNCTION trv_rec() RETURNS trigger LANGUAGE plpgsql AS $$
		DECLARE r trv;
		BEGIN r := NEW; r.a := 40; RETURN r; END $$;
		CREATE FUNCTION trv_cast() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RETURN ROW(NEW.a, 'zz'::varchar(10), NEW.n); END $$;`)
	for _, fn := range []string{"trv_row", "trv_paren", "trv_rec", "trv_cast"} {
		mustRun(t, s, `CREATE TRIGGER `+fn+` BEFORE INSERT ON trv FOR EACH ROW EXECUTE FUNCTION `+fn+`()`)
		mustRun(t, s, `INSERT INTO trv VALUES (1, 'x', 1.5)`)
		mustRun(t, s, `DROP TRIGGER `+fn+` ON trv`)
	}
	assertRows(t, rowsText(t, s, `SELECT a, v, n FROM trv ORDER BY a, v`), [][]string{{"1", "x", "1.50"}, {"1", "x", "1.50"}, {"1", "zz", "1.50"}, {"40", "x", "1.50"}})
}
