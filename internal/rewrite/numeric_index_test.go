package rewrite_test

import (
	"context"
	"database/sql/driver"
	"strconv"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// TestNumericIndexUsed: SQLite serves the comparisons of an indexed numeric column from the index of its sort key
// (Done-when 2 of keys.md): an equality, a range, a join, DISTINCT and the equality of a primary key all read
// USING INDEX i<oid> and none scans the indexed table.
func TestNumericIndexUsed(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE nx_a (id integer, n numeric, m numeric(10,2))`)
	e.ddl(`CREATE INDEX nx_a_n ON nx_a (n)`)
	e.ddl(`CREATE TABLE nx_b (id integer, n numeric)`)
	e.ddl(`CREATE INDEX nx_b_n ON nx_b (n)`)
	e.ddl(`CREATE TABLE nx_p (n numeric PRIMARY KEY, v text)`)
	e.ddl(`CREATE TABLE nx_u (id integer, n numeric)`)
	e.ddl(`CREATE UNIQUE INDEX nx_u_n ON nx_u (n DESC) WHERE id > 0`)
	e.a.ParamTypes = []uint32{pgoid.NUMERICOID}
	idx := func(name string) string {
		cl, err := e.x.Tx.ClassByName(context.Background(), name, 2200)
		if err != nil || cl == nil {
			t.Fatalf("index %s: %v", name, err)
		}
		return "i" + strconv.FormatUint(uint64(cl.OID), 10)
	}
	for _, c := range []struct {
		sql, index string
		noscan     string // the alias, in the emitted SQL, of a table that the plan must not scan
	}{
		{`SELECT * FROM nx_a WHERE n = $1`, "nx_a_n", "r1_1"},
		{`SELECT * FROM nx_a WHERE n = 1.50`, "nx_a_n", "r1_1"},
		{`SELECT * FROM nx_a WHERE n > $1`, "nx_a_n", "r1_1"},
		{`SELECT * FROM nx_a WHERE n BETWEEN 1 AND 2`, "nx_a_n", "r1_1"},
		{`SELECT * FROM nx_a x JOIN nx_b y ON x.n = y.n WHERE x.id = 1`, "nx_b_n", "r1_2"},
		{`SELECT * FROM nx_p WHERE n = $1`, "nx_p_pkey", "r1_1"},
		{`SELECT v FROM nx_p WHERE n IN (1, 2.0, 3.00)`, "nx_p_pkey", "r1_1"},
		{`SELECT * FROM nx_u WHERE n = $1 AND id > 0`, "nx_u_n", "r1_1"},
		{`SELECT DISTINCT n FROM nx_a`, "nx_a_n", "r1_1"},
	} {
		pl, err := e.plan(c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		if len(pl.Steps) != 1 {
			t.Errorf("%s: %d steps, want 1", c.sql, len(pl.Steps))
			continue
		}
		step := pl.Steps[0].(rewrite.ExecSQL)
		text := step.SQL
		args := make([]driver.Value, len(step.Args))
		for i := range args {
			args[i] = "1.50"
		}
		r, err := e.x.Conn.Query(context.Background(), `EXPLAIN QUERY PLAN `+text, args...)
		if err != nil {
			t.Errorf("%s: EXPLAIN %s: %v", c.sql, text, err)
			continue
		}
		var plan []string
		for {
			dest := make([]driver.Value, 4) // id, parent, notused, detail
			if err := r.Next(dest); err != nil {
				break
			}
			plan = append(plan, dest[3].(string))
		}
		r.Close()
		got := strings.Join(plan, "; ")
		if !strings.Contains(got, "INDEX "+idx(c.index)) || strings.Contains(got+";", "SCAN "+c.noscan+";") {
			t.Errorf("%s\n sql  %s\n plan %s\n want INDEX %s and no plain SCAN %s", c.sql, text, got, idx(c.index), c.noscan)
		}
	}
}
