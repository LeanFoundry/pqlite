package rewrite_test

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// TestSQLJSONEmit: the SQL/JSON constructors come out as helper -67 (the kind, ABSENT ON NULL, UNIQUE KEYS, is jsonb,
// then the type OID before each value), IS JSON as helper -68, the aggregate constructors as the aggregate with the
// type of each argument first, and the RETURNING coercion around them with the value of the constructor in place of
// the placeholder. JSON() without unique keys and JSON_SERIALIZE are their argument.
func TestSQLJSONEmit(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE json_t (id integer, t text)`)
	repl := strings.NewReplacer("{t}", e.table("json_t"))
	for _, c := range []struct{ sql, want string }{
		{`SELECT JSON_OBJECT('k': id, 'n': t) FROM json_t`,
			`SELECT pgi(-67, 1, 0, 0, 0, 705, 'k', 23, r1_1.c1, 705, 'n', 25, r1_1.c2) AS c1 FROM {t} AS r1_1`},
		{`SELECT JSON_OBJECT('k': id ABSENT ON NULL WITH UNIQUE KEYS RETURNING jsonb) FROM json_t`,
			`SELECT pgi(-67, 1, 1, 1, 1, 705, 'k', 23, r1_1.c1) AS c1 FROM {t} AS r1_1`},
		{`SELECT JSON_ARRAY(id, t) FROM json_t`, `SELECT pgi(-67, 2, 1, 0, 0, 23, r1_1.c1, 25, r1_1.c2) AS c1 FROM {t} AS r1_1`},
		{`SELECT JSON_SCALAR(id) FROM json_t`, `SELECT pgi(-67, 6, 0, 0, 0, 23, r1_1.c1) AS c1 FROM {t} AS r1_1`},
		{`SELECT JSON(t WITH UNIQUE KEYS) FROM json_t`, `SELECT pgi(-67, 5, 0, 1, 0, 25, r1_1.c2) AS c1 FROM {t} AS r1_1`},
		{`SELECT JSON(t) FROM json_t`, `SELECT pgi(-10, 25, 114, r1_1.c2) AS c1 FROM {t} AS r1_1`},
		{`SELECT t IS JSON OBJECT WITH UNIQUE KEYS FROM json_t`, `SELECT pgi(-68, 1, 1, 25, r1_1.c2) AS c1 FROM {t} AS r1_1`},
		{`SELECT JSON_OBJECT('k': id RETURNING text) FROM json_t`, `SELECT pgi(-10, 114, 25, pgi(-67, 1, 0, 0, 0, 705, 'k', 23, r1_1.c1)) AS c1 FROM {t} AS r1_1`},
		{`SELECT JSON_ARRAYAGG(id) FROM json_t`, `SELECT c1 FROM (SELECT pga(6276, 23, r1_1.c1) AS c1, count(*) AS cj FROM {t} AS r1_1)`},
		{`SELECT JSON_OBJECTAGG(t: id RETURNING jsonb) FROM json_t`, `SELECT c1 FROM (SELECT pga(3270, 25, 23, r1_1.c2, r1_1.c1) AS c1, count(*) AS cj FROM {t} AS r1_1)`},
		{`SELECT JSON_SERIALIZE(t) FROM json_t`, `SELECT pgi(-10, 114, 25, pgi(-10, 25, 114, r1_1.c2)) AS c1 FROM {t} AS r1_1`},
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
}

// TestSQLJSONQueryEmit: JSON_EXISTS, JSON_QUERY and JSON_VALUE come out as helper -69 with the operation, wrapper, OMIT
// QUOTES, coercion, RETURNING type and typmod, column name, document, path, the ON ERROR and ON EMPTY behaviors as
// type, flags and value, and the PASSING variables as name, type and value. A behavior that is not a constant is
// read from the status that helper -70 gives, so that it is evaluated only when it is used.
func TestSQLJSONQueryEmit(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE jq_t (id integer, js jsonb, t text)`)
	repl := strings.NewReplacer("{t}", e.table("jq_t"))
	for _, c := range []struct{ sql, want string }{
		{`SELECT JSON_EXISTS(js, '$.a') FROM jq_t`, `SELECT pgi(-69, 0, 0, 0, 0, 16, -1, NULL, r1_1.c2, '$."a"', 4, 0, 0, -1, 0, NULL) AS c1 FROM {t} AS r1_1`},
		{`SELECT JSON_EXISTS(js, '$.a ? (@ == $x)' PASSING id AS x, t AS y ERROR ON ERROR) FROM jq_t`, `SELECT pgi(-69, 0, 0, 0, 0, 16, -1, NULL, r1_1.c2, '$."a"?(@ == $"x")', 1, 0, NULL, -1, 0, NULL, 'x', 23, r1_1.c1, 'y', 25, r1_1.c3) AS c1 FROM {t} AS r1_1`},
		{`SELECT JSON_VALUE(js, '$.a') FROM jq_t`, `SELECT pgi(-69, 2, 0, 1, 0, 25, -1, NULL, r1_1.c2, '$."a"', 0, 2, NULL, 0, 2, NULL) AS c1 FROM {t} AS r1_1`},
		{`SELECT JSON_VALUE(js, '$.a' RETURNING numeric(4,1) DEFAULT 1 ON EMPTY ERROR ON ERROR) FROM jq_t`, `SELECT pgi(-69, 2, 0, 1, 1, 1700, 262149, NULL, r1_1.c2, '$."a"', 1, 0, NULL, 8, 0, '1.0') AS c1 FROM {t} AS r1_1`},
		{`SELECT JSON_QUERY(js, '$[*]' WITH CONDITIONAL WRAPPER) FROM jq_t`, `SELECT pgi(-69, 1, 2, 0, 0, 3802, -1, NULL, r1_1.c2, '$[*]', 0, 2, NULL, 0, 2, NULL) AS c1 FROM {t} AS r1_1`},
		{`SELECT JSON_QUERY(js, '$.a' RETURNING text OMIT QUOTES EMPTY ARRAY ON EMPTY EMPTY OBJECT ON ERROR) FROM jq_t`, `SELECT pgi(-69, 1, 0, 1, 2, 25, -1, NULL, r1_1.c2, '$."a"', 7, 2, '{}', 6, 2, '[]') AS c1 FROM {t} AS r1_1`},
		{`SELECT JSON_VALUE(js, '$.a' RETURNING int DEFAULT floor(random() * 10)::int ON ERROR) FROM jq_t`, `SELECT COALESCE(pgv(-69, 2, 0, 1, 1, 23, -1, NULL, r1_1.c2, '$."a"', 8, 1, NULL, 0, 0, NULL), CASE pgv(-70) WHEN 1 THEN pgi(317, pgi(2309, pgi(216, pgv(1598), 1e+01))) END) AS c1 FROM {t} AS r1_1`},
		{`SELECT JSON_QUERY(js, '$.a' RETURNING text DEFAULT jsonb_build_object('a', random()) ON EMPTY DEFAULT jsonb_build_array(random()) ON ERROR) FROM jq_t`, `SELECT COALESCE(pgv(-69, 1, 0, 0, 2, 25, -1, NULL, r1_1.c2, '$."a"', 8, 3, NULL, 8, 3, NULL), CASE pgv(-70) WHEN 1 THEN pgv(-71, 1, 8, 1, 25, -1, 0, pgv(3271, 701, pgv(1598))) WHEN 2 THEN pgv(-71, 2, 8, 1, 25, -1, 0, pgv(3273, 705, 'a', 701, pgv(1598))) END) AS c1 FROM {t} AS r1_1`},
		{`SELECT JSON_VALUE(js, '$.a' RETURNING int DEFAULT floor(random() * 10)::int ON EMPTY ERROR ON ERROR) FROM jq_t`, `SELECT COALESCE(pgv(-69, 2, 0, 1, 1, 23, -1, NULL, r1_1.c2, '$."a"', 1, 0, NULL, 8, 1, NULL), CASE pgv(-70) WHEN 2 THEN pgi(317, pgi(2309, pgi(216, pgv(1598), 1e+01))) END) AS c1 FROM {t} AS r1_1`},
		{`SELECT JSON_EXISTS(js, t::jsonpath) FROM jq_t`, `SELECT pgv(-69, 0, 0, 0, 0, 16, -1, NULL, r1_1.c2, pgi(-10, 25, 4072, r1_1.c3), 4, 0, 0, -1, 0, NULL) AS c1 FROM {t} AS r1_1`},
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
}
