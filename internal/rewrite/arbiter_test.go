package rewrite_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// TestArbiter: the ON CONFLICT clauses of the SQLite INSERT, one for each index that infer_arbiter_indexes
// (plancat.c:713) names: the key and predicate text is the index's own, so that SQLite matches the clause with the
// index (F19), and a NULLS NOT DISTINCT index has a second clause for its i<oid>n companion. DO UPDATE reads the
// existing row as r1_1 and has the check of D5 in its WHERE; the INSERT of a SELECT or a multi-row VALUES has a
// WHERE before the clause, which SQLite needs to parse it.
func TestArbiter(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE oc_t (a integer PRIMARY KEY, b text, c integer, UNIQUE (b, c), CHECK (c > 0))`)
	e.ddl(`CREATE TABLE oc_e (a integer, b text)`)
	e.ddl(`CREATE UNIQUE INDEX oc_e_lower ON oc_e (lower(b))`)
	e.ddl(`CREATE TABLE oc_p (a integer, b text)`)
	e.ddl(`CREATE UNIQUE INDEX oc_p_a ON oc_p (a) WHERE b IS NOT NULL`)
	e.ddl(`CREATE TABLE oc_n (a integer, b integer)`)
	e.ddl(`CREATE UNIQUE INDEX oc_n_a ON oc_n (a) NULLS NOT DISTINCT`)
	e.ddl(`CREATE TABLE oc_d (a integer, b integer, UNIQUE (a) DEFERRABLE)`)
	e.ddl(`CREATE TABLE oc_f (a integer PRIMARY KEY, p integer REFERENCES oc_f (a))`)
	e.ddl(`CREATE TABLE oc_u (a numeric PRIMARY KEY, b numeric(10,2), c integer, UNIQUE NULLS NOT DISTINCT (b, c))`)
	e.ddl(`CREATE UNIQUE INDEX oc_u_p ON oc_u (b) WHERE a > 0`)
	repl := strings.NewReplacer("{u}", e.table("oc_u"), "{t}", e.table("oc_t"), "{e}", e.table("oc_e"), "{p}", e.table("oc_p"), "{n}", e.table("oc_n"))

	const check = `CASE WHEN pgv(-44, r1_1.rowid) THEN 0 WHEN (%s) THEN pgv(-45, r1_1.rowid) ELSE 0 END`
	upd := func(where string) string { return strings.Replace(check, "%s", where, 1) }
	const multi = `SELECT r1_2.c1, r1_2.c2, r1_2.c3 FROM (SELECT column1 AS c1, column2 AS c2, column3 AS c3 FROM (VALUES (1, 'x', 2), (2, 'y', 3))) AS r1_2 WHERE 1`
	for _, c := range []struct{ sql, want string }{
		{`INSERT INTO oc_t VALUES (1, 'x', 2) ON CONFLICT (a) DO NOTHING`,
			`INSERT INTO {t} (c1, c2, c3) VALUES (1, 'x', 2) ON CONFLICT (c1) DO NOTHING`},
		// The key columns are the index's, in its order, whatever order the clause names them in.
		{`INSERT INTO oc_t VALUES (1, 'x', 2) ON CONFLICT (c, b) DO NOTHING`,
			`INSERT INTO {t} (c1, c2, c3) VALUES (1, 'x', 2) ON CONFLICT (c2, c3) DO NOTHING`},
		{`INSERT INTO oc_t VALUES (1, 'x', 2) ON CONFLICT DO NOTHING`,
			`INSERT INTO {t} (c1, c2, c3) VALUES (1, 'x', 2) ON CONFLICT DO NOTHING`},
		{`INSERT INTO oc_t VALUES (1, 'x', 2) ON CONFLICT ON CONSTRAINT oc_t_b_c_key DO NOTHING`,
			`INSERT INTO {t} (c1, c2, c3) VALUES (1, 'x', 2) ON CONFLICT (c2, c3) DO NOTHING`},
		{`INSERT INTO oc_t VALUES (1, 'x', 2), (2, 'y', 3) ON CONFLICT (a) DO NOTHING`,
			`INSERT INTO {t} (c1, c2, c3) ` + multi + ` ON CONFLICT (c1) DO NOTHING`},
		{`INSERT INTO oc_t SELECT a, b, c FROM oc_t ON CONFLICT (a) DO NOTHING`,
			`INSERT INTO {t} (c1, c2, c3) SELECT r1_2.c1, r1_2.c2, r1_2.c3 FROM (SELECT r2_1.c1 AS c1, r2_1.c2 AS c2, r2_1.c3 AS c3 FROM {t} AS r2_1) AS r1_2 WHERE 1 ON CONFLICT (c1) DO NOTHING`},
		{`INSERT INTO oc_t VALUES (1, 'x', 2) ON CONFLICT (a) DO UPDATE SET b = excluded.b WHERE oc_t.c IS NOT NULL`,
			`INSERT INTO {t} AS r1_1 (c1, c2, c3) VALUES (1, 'x', 2) ON CONFLICT (c1) DO UPDATE SET c2 = excluded.c2 WHERE ` + upd("(r1_1.c3 IS NOT NULL)")},
		{`INSERT INTO oc_t AS x VALUES (1, 'x', 2) ON CONFLICT (a) DO UPDATE SET b = x.b`,
			`INSERT INTO {t} AS r1_1 (c1, c2, c3) VALUES (1, 'x', 2) ON CONFLICT (c1) DO UPDATE SET c2 = r1_1.c2 WHERE ` + upd("1")},
		{`INSERT INTO oc_t VALUES (1, 'x', 2) ON CONFLICT (a) DO UPDATE SET b = excluded.b RETURNING a`,
			`INSERT INTO {t} AS r1_1 (c1, c2, c3) VALUES (1, 'x', 2) ON CONFLICT (c1) DO UPDATE SET c2 = excluded.c2 WHERE ` + upd("1") + ` RETURNING {t}.c1`},
		{`INSERT INTO oc_t VALUES (1, 'x', 2), (2, 'y', 3) ON CONFLICT (a) DO UPDATE SET b = excluded.b`,
			`INSERT INTO {t} AS r1_1 (c1, c2, c3) ` + multi + ` ON CONFLICT (c1) DO UPDATE SET c2 = excluded.c2 WHERE ` + upd("1")},
		// An expression index, matched by the expression.
		{`INSERT INTO oc_e VALUES (1, 'x') ON CONFLICT (lower(b)) DO NOTHING`,
			`INSERT INTO {e} (c1, c2) VALUES (1, 'x') ON CONFLICT (pgi(870, c2)) DO NOTHING`},
		// A partial index, matched when the clause's WHERE implies its predicate; the clause has the index's text.
		{`INSERT INTO oc_p VALUES (1, 'x') ON CONFLICT (a) WHERE b IS NOT NULL DO NOTHING`,
			`INSERT INTO {p} (c1, c2) VALUES (1, 'x') ON CONFLICT (c1) WHERE (c2 IS NOT NULL) DO NOTHING`},
		{`INSERT INTO oc_p VALUES (1, 'x') ON CONFLICT (a) WHERE b IS NOT NULL AND a IS NOT NULL DO NOTHING`,
			`INSERT INTO {p} (c1, c2) VALUES (1, 'x') ON CONFLICT (c1) WHERE (c2 IS NOT NULL) DO NOTHING`},
		{`INSERT INTO oc_p VALUES (1, 'x') ON CONFLICT (a) DO NOTHING`, "ERROR 42P10"},
		{`INSERT INTO oc_p VALUES (1, 'x') ON CONFLICT (a) WHERE a IS NOT NULL DO NOTHING`, "ERROR 42P10"},
		// A NULLS NOT DISTINCT index has the second SQLite index, over (key IS NULL, ifnull(key, 0)).
		{`INSERT INTO oc_n VALUES (1, 2) ON CONFLICT (a) DO NOTHING`,
			`INSERT INTO {n} (c1, c2) VALUES (1, 2) ON CONFLICT (c1) DO NOTHING ON CONFLICT (c1 IS NULL, ifnull(c1, 0)) DO NOTHING`},
		// A numeric key is indexed by its sort key (KD7), so the clause has the index's own terms: the key of the
		// column, for a NULLS NOT DISTINCT index its companion, and for an index that a foreign key can reference the plain
		// columns of i<oid>f (KD8); a partial index has its predicate and no i<oid>f.
		{`INSERT INTO oc_u VALUES (1, 2, 3) ON CONFLICT (a) DO NOTHING`,
			`INSERT INTO {u} (c1, c2, c3) VALUES ('1', '2.00', 3) ON CONFLICT (pgi(-20, c1)) DO NOTHING ON CONFLICT (c1) DO NOTHING`},
		{`INSERT INTO oc_u VALUES (1, 2, 3) ON CONFLICT ON CONSTRAINT oc_u_pkey DO NOTHING`,
			`INSERT INTO {u} (c1, c2, c3) VALUES ('1', '2.00', 3) ON CONFLICT (pgi(-20, c1)) DO NOTHING ON CONFLICT (c1) DO NOTHING`},
		{`INSERT INTO oc_u VALUES (1, 2, 3) ON CONFLICT (b, c) DO NOTHING`,
			`INSERT INTO {u} (c1, c2, c3) VALUES ('1', '2.00', 3) ON CONFLICT (pgi(-20, c2), c3) DO NOTHING ON CONFLICT (c2 IS NULL, ifnull(pgi(-20, c2), 0), c3 IS NULL, ifnull(c3, 0)) DO NOTHING ON CONFLICT (c2, c3) DO NOTHING`},
		{`INSERT INTO oc_u VALUES (1, 2, 3) ON CONFLICT (b) WHERE a > 0 DO UPDATE SET c = excluded.c`,
			`INSERT INTO {u} AS r1_1 (c1, c2, c3) VALUES ('1', '2.00', 3) ON CONFLICT (pgi(-20, c2)) WHERE (pgi(-20, c1) > pgi(-20, pgi(1740, 0))) DO UPDATE SET c3 = excluded.c3 WHERE ` + upd("1")},
		// No arbiter, or one PostgreSQL's executor refuses.
		{`INSERT INTO oc_t VALUES (1, 'x', 2) ON CONFLICT (b) DO NOTHING`, "ERROR 42P10"},
		{`INSERT INTO oc_t VALUES (1, 'x', 2) ON CONFLICT (a, b) DO NOTHING`, "ERROR 42P10"},
		{`INSERT INTO oc_t VALUES (1, 'x', 2) ON CONFLICT ON CONSTRAINT oc_t_c_check DO NOTHING`, "ERROR 42809"},
		// A foreign key has no index.
		{`INSERT INTO oc_f VALUES (1, NULL) ON CONFLICT ON CONSTRAINT oc_f_p_fkey DO NOTHING`, "ERROR 42809"},
		{`INSERT INTO oc_d VALUES (1, 2) ON CONFLICT (a) DO NOTHING`, "ERROR 0A000"},
		{`INSERT INTO oc_d VALUES (1, 2) ON CONFLICT DO NOTHING`, "ERROR 0A000"},
		// A sub-select of the SET list over the target would see the rows that the statement has changed.
		{`INSERT INTO oc_t VALUES (1, 'x', 2) ON CONFLICT (a) DO UPDATE SET c = (SELECT max(c) FROM oc_t)`, "ERROR 0A000"},
	} {
		p, err := e.plan(c.sql)
		want := repl.Replace(c.want)
		if strings.HasPrefix(want, "ERROR ") {
			if err == nil || !strings.HasPrefix(want, "ERROR "+sqlstate(err)) {
				t.Errorf("%s: error %v, want %s", c.sql, err, want)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		last, ok := p.Steps[len(p.Steps)-1].(rewrite.ExecSQL)
		if !ok || !last.Counts {
			t.Errorf("%s: last step %+v, want an ExecSQL with Counts", c.sql, p.Steps[len(p.Steps)-1])
			continue
		}
		// DO UPDATE starts the check of D5 first; DO NOTHING is the one statement.
		steps := 1
		if strings.Contains(c.sql, "DO UPDATE") {
			steps = 2
		}
		if len(p.Steps) != steps || last.SQL != want {
			t.Errorf("%s: %d steps\n got: %s\nwant: %s", c.sql, len(p.Steps), last.SQL, want)
		}
	}
}

// TestArbiterReplay: the Replay of an INSERT with ON CONFLICT applies one row with the same clauses, and says which
// unique indexes the diagnosis of a failing row leaves out (R9): the arbiters, or all of them for DO NOTHING
// without a target. Its Apply returns the rowid that it wrote. For DO UPDATE the -45 of its WHERE also takes the old values of
// the columns that a foreign key uses, and Updated makes the row that DO UPDATE would make from the existing row ?1.
func TestArbiterReplay(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE oc_r (a integer PRIMARY KEY, b text, UNIQUE (b))`)
	e.ddl(`CREATE TABLE oc_k (a integer PRIMARY KEY, b integer REFERENCES oc_k (a), c integer)`)
	e.ddl(`CREATE TABLE oc_v (a integer PRIMARY KEY, b integer, c integer)`)
	e.ddl(`ALTER TABLE oc_v ADD CONSTRAINT oc_v_ck CHECK (b > 0) NOT VALID`)
	table := e.table("oc_r")
	ktable := e.table("oc_k")
	vtable := e.table("oc_v")
	oid := func(name string) uint32 {
		cl, err := e.x.Tx.ClassByName(context.Background(), name, 2200)
		if err != nil || cl == nil {
			t.Fatalf("index %s: %v", name, err)
		}
		return cl.OID
	}
	pkey, bkey, kkey := oid("oc_r_pkey"), oid("oc_r_b_key"), oid("oc_k_pkey")
	const check = ` WHERE CASE WHEN pgv(-44, r1_1.rowid) THEN 0 WHEN (1) THEN pgv(-45, r1_1.rowid%s) ELSE 0 END RETURNING rowid`
	for _, c := range []struct {
		sql, apply string
		arbiters   []uint32
		upsert     bool
		updated    string
		old        []int16
	}{
		{`INSERT INTO oc_r VALUES (1, 'x') ON CONFLICT (a) DO NOTHING`,
			`INSERT INTO ` + table + ` (c1, c2) SELECT c1, c2 FROM temp.pqlite_x WHERE 1 ON CONFLICT (c1) DO NOTHING RETURNING rowid`, []uint32{pkey}, false, "", nil},
		{`INSERT INTO oc_r VALUES (1, 'x') ON CONFLICT DO NOTHING`,
			`INSERT INTO ` + table + ` (c1, c2) SELECT c1, c2 FROM temp.pqlite_x WHERE 1 ON CONFLICT DO NOTHING RETURNING rowid`, []uint32{pkey, bkey}, false, "", nil},
		{`INSERT INTO oc_r VALUES (1, 'x') ON CONFLICT (b) DO UPDATE SET a = excluded.a`,
			`INSERT INTO ` + table + ` AS r1_1 (c1, c2) SELECT c1, c2 FROM temp.pqlite_x WHERE 1 ON CONFLICT (c2) DO UPDATE SET c1 = excluded.c1` + strings.Replace(check, "%s", "", 1),
			[]uint32{bkey}, true,
			`INSERT OR REPLACE INTO temp.pqlite_x (rowid, c1, c2) SELECT 1, excluded.c1, r1_1.c2 FROM temp.pqlite_x AS excluded CROSS JOIN ` + table + ` AS r1_1 ON r1_1.rowid = ?1`, nil},
		// The columns that a foreign key references or uses are kept, in attnum order.
		{`INSERT INTO oc_k VALUES (1, 2, 3) ON CONFLICT (a) DO UPDATE SET c = excluded.c + oc_k.c`,
			`INSERT INTO ` + ktable + ` AS r1_1 (c1, c2, c3) SELECT c1, c2, c3 FROM temp.pqlite_x WHERE 1 ON CONFLICT (c1) DO UPDATE SET c3 = pgi(-1, excluded.c3 + r1_1.c3)` +
				strings.Replace(check, "%s", ", r1_1.c1, r1_1.c2", 1),
			[]uint32{kkey}, true,
			`INSERT OR REPLACE INTO temp.pqlite_x (rowid, c1, c2, c3) SELECT 1, r1_1.c1, r1_1.c2, pgi(-1, excluded.c3 + r1_1.c3) FROM temp.pqlite_x AS excluded CROSS JOIN ` + ktable + ` AS r1_1 ON r1_1.rowid = ?1`,
			[]int16{1, 2}},
		// R10: a NOT VALID CHECK is checked for the row that DO UPDATE changes, so the column that it reads is assigned too.
		{`INSERT INTO oc_v VALUES (1, 2, 3) ON CONFLICT (a) DO UPDATE SET c = excluded.c`,
			`INSERT INTO ` + vtable + ` AS r1_1 (c1, c2, c3) SELECT c1, c2, c3 FROM temp.pqlite_x WHERE 1 ON CONFLICT (c1) DO UPDATE SET c3 = excluded.c3, c2 = r1_1.c2` +
				strings.Replace(check, "%s", "", 1),
			[]uint32{oid("oc_v_pkey")}, true,
			`INSERT OR REPLACE INTO temp.pqlite_x (rowid, c1, c2, c3) SELECT 1, r1_1.c1, r1_1.c2, excluded.c3 FROM temp.pqlite_x AS excluded CROSS JOIN ` + vtable + ` AS r1_1 ON r1_1.rowid = ?1`, nil},
	} {
		p, err := e.plan(c.sql)
		if err != nil || p.Replay == nil {
			t.Errorf("%s: %v, replay %+v", c.sql, err, p)
			continue
		}
		r := p.Replay
		slices.Sort(r.Arbiters)
		if r.Apply != c.apply || !slices.Equal(r.Arbiters, c.arbiters) || r.Upsert != c.upsert || !r.OnConflict || r.Updated != c.updated || !slices.Equal(r.Old, c.old) {
			t.Errorf("%s:\n apply %s\n arbiters %v, upsert %t, on conflict %t\n updated %s\n old %v\nwant\n apply %s\n arbiters %v, upsert %t\n updated %s\n old %v",
				c.sql, r.Apply, r.Arbiters, r.Upsert, r.OnConflict, r.Updated, r.Old, c.apply, c.arbiters, c.upsert, c.updated, c.old)
		}
	}
}
