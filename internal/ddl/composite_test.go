package ddl

import "testing"

// TestCompositeAlterFence: the ALTER TYPE attribute forms are refused, and a field of a type that has no codec is.
func TestCompositeAlterFence(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TYPE ddl_c AS (a int, b text)`)
	for _, sql := range []string{
		`ALTER TYPE ddl_c ADD ATTRIBUTE c int`,
		`ALTER TYPE ddl_c DROP ATTRIBUTE b`,
		`ALTER TYPE ddl_c ALTER ATTRIBUTE a TYPE bigint`,
	} {
		e.fails(sql, "0A000", "ALTER TYPE ... ATTRIBUTE is not supported in pqlite yet")
	}
	e.fails(`ALTER TYPE ddl_c RENAME ATTRIBUTE a TO z`, "0A000", "this form of the statement is not supported in pqlite yet")
	e.fails(`CREATE TYPE ddl_bad AS (a point)`, "0A000", "type point is not supported in pqlite yet")
}

// TestCompositeRollback: a CREATE TYPE and a DROP TYPE in a rolled-back transaction leave no pg_class row.
func TestCompositeRollback(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TYPE ddl_keep AS (a int)`)
	e.end("COMMIT")
	e.begin()
	e.run(`CREATE TYPE ddl_gone AS (a int, b ddl_keep)`)
	e.run(`DROP TYPE ddl_gone`)
	e.run(`DROP TYPE ddl_keep`)
	e.end("ROLLBACK")
	e.begin()
	if got := e.scalar(`SELECT count(*) FROM pg_class WHERE relname = 'ddl_gone'`); got != "0" {
		t.Errorf("pg_class rows of ddl_gone %s, want 0", got)
	}
	if got := e.scalar(`SELECT count(*) FROM pg_class WHERE relname = 'ddl_keep' AND relkind = 'c'`); got != "1" {
		t.Errorf("pg_class rows of ddl_keep %s, want 1", got)
	}
	if got := e.scalar(`SELECT count(*) FROM pg_type WHERE typname IN ('ddl_gone', '_ddl_gone')`); got != "0" {
		t.Errorf("pg_type rows of ddl_gone %s, want 0", got)
	}
}

// TestCompositeErrorPosition: DefineCompositeType has no parse state, so its errors for the name of the type and for
// the type of a field carry no position.
func TestCompositeErrorPosition(t *testing.T) {
	e := newEnv(t)
	for _, c := range []struct{ sql, code, msg string }{
		{`CREATE TYPE ddl_cep AS (x nosuchtype)`, "42704", `type "nosuchtype" does not exist`},
		{`CREATE TYPE ddl_cep AS (x int, y nosuch.t)`, "3F000", `schema "nosuch" does not exist`},
		{`CREATE TYPE nosuch.ddl_cep AS (x int)`, "3F000", `schema "nosuch" does not exist`},
	} {
		if pe := e.fails(c.sql, c.code, c.msg); pe.Position != 0 {
			t.Errorf("%s: position %d, want none", c.sql, pe.Position)
		}
	}
	e.setPath("ddl_cep_nosuch")
	_, err := e.exec(`CREATE TYPE ddl_cep AS (x int)`)
	if pe := wantErr(t, err, "3F000", "no schema has been selected to create in"); pe.Position != 0 {
		t.Errorf("no schema: position %d, want none", pe.Position)
	}
}
