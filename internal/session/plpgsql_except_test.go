package session

import (
	"strings"
	"testing"
)

// TestPLExceptionSavepoints: the subtransaction of an EXCEPTION block sits among the savepoints of the client: the
// block undoes only its own work, a ROLLBACK TO of the client undoes a block that has finished, and the client cannot
// name the frame of the block.
func TestPLExceptionSavepoints(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE ples_t (id int PRIMARY KEY, note text);
		CREATE FUNCTION ples_ins(k int) RETURNS text LANGUAGE plpgsql AS $$
		BEGIN
			BEGIN
				INSERT INTO ples_t VALUES (k, 'in block');
				INSERT INTO ples_t VALUES (k, 'dup');
			EXCEPTION WHEN unique_violation THEN
				RETURN SQLSTATE || ':' || SQLERRM;
			END;
			RETURN 'none';
		END $$;
		BEGIN;
		INSERT INTO ples_t VALUES (1, 'before');
		SAVEPOINT a;
		INSERT INTO ples_t VALUES (2, 'after a');
	`)
	got := rowsText(t, s, `SELECT ples_ins(3)`)
	if len(got) != 1 || !strings.HasPrefix(got[0][0], "23505:duplicate key value violates unique constraint") {
		t.Fatalf("ples_ins(3) = %v", got)
	}
	assertRows(t, rowsText(t, s, `SELECT id FROM ples_t ORDER BY id`), [][]string{{"1"}, {"2"}})
	mustRun(t, s, `SAVEPOINT b; INSERT INTO ples_t VALUES (4, 'after b')`)
	if got := rowsText(t, s, `SELECT ples_ins(5)`); len(got) != 1 {
		t.Fatalf("ples_ins(5) = %v", got)
	}
	_, err := run(s, `ROLLBACK TO SAVEPOINT ""`)
	if err == nil {
		t.Fatal("ROLLBACK TO SAVEPOINT \"\" succeeded")
	}
	mustRun(t, s, `ROLLBACK TO SAVEPOINT a`)
	mustRun(t, s, `COMMIT`)
	assertRows(t, rowsText(t, s, `SELECT id FROM ples_t ORDER BY id`), [][]string{{"1"}})
}

// TestPLRaise: the levels, the format string and the options of RAISE, and the errors that it gives.
func TestPLRaise(t *testing.T) {
	s := open(t, nil)
	c := mustRun(t, s, `DO $$ BEGIN
		RAISE NOTICE 'n % %% % %', 1, NULL, true;
		RAISE WARNING USING MESSAGE = 'w', DETAIL = 'd', HINT = 'h', TABLE = 't';
		RAISE DEBUG 'hidden';
	END $$`)
	if len(c.notices) != 2 {
		t.Fatalf("%d notices, want 2: %v", len(c.notices), c.notices)
	}
	if n := c.notices[0]; n.Severity != "NOTICE" || n.Code != "00000" || n.Message != "n 1 % <NULL> t" {
		t.Errorf("notice %+v", n)
	}
	if n := c.notices[1]; n.Severity != "WARNING" || n.Code != "01000" || n.Message != "w" || n.Detail != "d" || n.Hint != "h" || n.Table != "t" {
		t.Errorf("warning %+v", n)
	}
	for _, tc := range []struct{ sql, code, msg string }{
		{`DO $$ BEGIN RAISE EXCEPTION 'x' USING ERRCODE = 'unique_violation'; END $$`, "23505", "x"},
		{`DO $$ BEGIN RAISE EXCEPTION USING ERRCODE = '22012'; END $$`, "22012", "22012"},
		{`DO $$ BEGIN RAISE division_by_zero; END $$`, "22012", "division_by_zero"},
		{`DO $$ BEGIN RAISE; END $$`, "0Z002", "RAISE without parameters cannot be used outside an exception handler"},
		{`DO $$ BEGIN RAISE 'a' USING MESSAGE = 'b'; END $$`, "42601", "RAISE option already specified: MESSAGE"},
		{`DO $$ BEGIN RAISE 'a' USING DETAIL = NULL; END $$`, "22004", "RAISE statement option cannot be null"},
		{`DO $$ BEGIN RAISE 'a' USING ERRCODE = 'nosuch'; END $$`, "42704", `unrecognized exception condition "nosuch"`},
		{`DO $$ BEGIN RAISE nosuch; END $$`, "42704", `unrecognized exception condition "nosuch"`},
	} {
		_, err := run(s, tc.sql)
		wantErr(t, err, tc.code, tc.msg)
	}
	// OTHERS catches every error but a cancel.
	mustRun(t, s, `CREATE FUNCTION plr_f(c text) RETURNS text LANGUAGE plpgsql AS $$
		BEGIN
			BEGIN
				RAISE EXCEPTION 'e' USING ERRCODE = c;
			EXCEPTION WHEN OTHERS THEN
				RETURN 'others ' || SQLSTATE;
			END;
		END $$`)
	assertRows(t, rowsText(t, s, `SELECT plr_f('22012')`), [][]string{{"others 22012"}})
	_, err := run(s, `SELECT plr_f('57014')`)
	wantErr(t, err, "57014", "e")
}
