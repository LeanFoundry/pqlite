package session

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestPLErrorDetails: the cursor, CONTEXT and HINT of PL/pgSQL errors, as PostgreSQL 18 writes them.
func TestPLErrorDetails(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE FUNCTION plm_cast() RETURNS int LANGUAGE plpgsql AS $$ BEGIN RETURN 'abc'::text; END $$;
		CREATE FUNCTION plm_deep(n int) RETURNS int LANGUAGE plpgsql AS $$ BEGIN RETURN plm_deep(n + 1); END $$;
		CREATE TABLE plm_t (id int PRIMARY KEY, v int);
		CREATE FUNCTION plm_ins(x int) RETURNS int LANGUAGE plpgsql AS $$ BEGIN INSERT INTO plm_t VALUES (x + 100, 1); RETURN x; END $$;
	`)
	_, err := run(s, `DO $$ begin x y z; end $$`)
	if pe := wantErr(t, err, "42601", `syntax error at or near "x"`); pe.Position != 13 {
		t.Errorf("position %d, want 13", pe.Position)
	}
	_, err = run(s, `DO $$ declare a int := 1/0; begin null; end $$`)
	if pe := wantErr(t, err, "22012", "division by zero"); pe.Where != "PL/pgSQL expression \"1/0\"\nPL/pgSQL function inline_code_block line 1 during statement block local variable initialization" {
		t.Errorf("context %q", pe.Where)
	}
	_, err = run(s, `SELECT plm_cast()`)
	if pe := wantErr(t, err, "22P02", `invalid input syntax for type integer: "abc"`); pe.Where != "PL/pgSQL function plm_cast() while casting return value to function's return type" {
		t.Errorf("context %q", pe.Where)
	}
	_, err = run(s, `SELECT plm_deep(1)`)
	if pe := wantErr(t, err, "54001", "stack depth limit exceeded"); pe.Hint != pgerr.StackDepthHint {
		t.Errorf("hint %q", pe.Hint)
	}
	c := mustRun(t, s, `DO $$ DECLARE r record; BEGIN r := NULL; RAISE NOTICE 'ok'; END $$`)
	if len(c.notices) != 1 || c.notices[0].Message != "ok" {
		t.Errorf("notices %v", c.notices)
	}
	_, err = run(s, `INSERT INTO plm_t VALUES (1, 1) RETURNING plm_ins(v)`)
	if pe := errOf(t, err); pe.Code != "0A000" || !strings.HasPrefix(pe.Message, `PL/pgSQL function "plm_ins" cannot execute DML`) {
		t.Errorf("error %s %q", pe.Code, pe.Message)
	}
}

// A PL/pgSQL function may recurse deeper than 100 calls: PostgreSQL stops it by max_stack_depth, at about 800 calls
// of a function like this one, and answers 54001 only then.
func TestPLRecursionDepth(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE FUNCTION plm_rec(n int) RETURNS int LANGUAGE plpgsql AS $$ BEGIN IF n = 0 THEN RETURN 0; END IF; RETURN 1 + plm_rec(n - 1); END $$`)
	c := mustRun(t, s, `SELECT plm_rec(150)`)
	if got := c.sets[0].rows[0][0]; got != "150" {
		t.Errorf("plm_rec(150) = %q, want 150", got)
	}
	_, err := run(s, `SELECT plm_rec(100000)`)
	wantErr(t, err, "54001", "stack depth limit exceeded")
}
