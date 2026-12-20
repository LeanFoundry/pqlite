package rewrite_test

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// TestJSONTypeOIDs: to_json, json_build_object, json_build_array, json_agg and json_object_agg read the type of
// each argument from the call expression in PostgreSQL, so the SQLite text puts the type OID before each value (705 is the unknown type of a string literal).
// {t} stands for the SQLite name of the table json_t, whose columns are id (integer, OID 23), t (text, 25) and
// n (numeric, 1700).
func TestJSONTypeOIDs(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE json_t (id integer, t text, n numeric)`)
	repl := strings.NewReplacer("{t}", e.table("json_t"))
	for _, c := range []struct{ sql, want string }{
		{`SELECT to_json(t) FROM json_t`, `SELECT pgv(3176, 25, r1_1.c2) AS c1 FROM {t} AS r1_1`},
		{`SELECT json_build_object('k', id, 'n', n) FROM json_t`, `SELECT pgv(3200, 705, 'k', 23, r1_1.c1, 705, 'n', 1700, r1_1.c3) AS c1 FROM {t} AS r1_1`},
		{`SELECT json_build_array(id, t) FROM json_t`, `SELECT pgv(3198, 23, r1_1.c1, 25, r1_1.c2) AS c1 FROM {t} AS r1_1`},
		{`SELECT json_agg(t) FROM json_t`, `SELECT c1 FROM (SELECT pga(3175, 25, r1_1.c2) AS c1, count(*) AS cj FROM {t} AS r1_1)`},
		{`SELECT json_object_agg(id, n) FROM json_t`, `SELECT c1 FROM (SELECT pga(3197, 23, 1700, r1_1.c1, r1_1.c3) AS c1, count(*) AS cj FROM {t} AS r1_1)`},
	} {
		p, err := e.plan(c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		if got, want := p.Steps[0].(rewrite.ExecSQL).SQL, repl.Replace(c.want); got != want {
			t.Errorf("%s:\n got: %s\nwant: %s", c.sql, got, want)
		}
	}
	// VARIADIC would hide the types of the elements.
	if _, err := e.plan(`SELECT json_build_array(VARIADIC ARRAY[1, 2])`); err == nil {
		t.Error("json_build_array with VARIADIC was planned")
	} else if pe, ok := err.(*pgerr.Error); !ok || pe.Code != pgerr.FeatureNotSupported {
		t.Errorf("json_build_array with VARIADIC: %v", err)
	}
}
