package rewrite_test

import (
	"context"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
)

// TestInsertReplay: the Replay of an INSERT (WP2.6 Part E): Source selects the Vars that the target
// expressions use, with a tid column for the target rowid that the later parts fill, and Row computes the
// target expressions over them for one row of temp.pqlite_r. A single row has no Source. A source that reads
// the target is materialized. {t}, {u} and {s} stand for the SQLite name of the tables rep_t, rep_u, rep_s.
func TestInsertReplay(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE rep_t (a integer, b text DEFAULT 'dflt', c bigint DEFAULT 7)`)
	e.ddl(`CREATE TABLE rep_u (x integer, y text)`)
	e.ddl(`CREATE TABLE rep_s (id serial, n text)`)
	repl := strings.NewReplacer("{t}", e.table("rep_t"), "{u}", e.table("rep_u"), "{s}", e.table("rep_s"))
	cl, err := e.x.Tx.ClassByName(context.Background(), "rep_t", 2200)
	if err != nil || cl == nil {
		t.Fatalf("table: %v", err)
	}
	seq, err := e.x.Tx.ClassByName(context.Background(), "rep_s_id_seq", 2200)
	if err != nil || seq == nil {
		t.Fatalf("sequence: %v", err)
	}
	nextval := "pgi(480, pgv(1574, " + strconv.FormatUint(uint64(seq.OID), 10) + "))"
	const x = "INSERT OR REPLACE INTO temp.pqlite_x"
	const rowFrom = " FROM temp.pqlite_r AS w WHERE w.rowid = ?1"

	for _, c := range []struct {
		sql, source, cols, row, apply string
		hold                          bool
	}{
		{sql: `INSERT INTO rep_t VALUES (1, 'one', 10)`,
			row:   x + ` (rowid, c1, c2, c3) VALUES (1, 1, 'one', 10)`,
			apply: `INSERT INTO {t} (c1, c2, c3) SELECT c1, c2, c3 FROM temp.pqlite_x`},
		{sql: `INSERT INTO rep_t (a) VALUES (2)`,
			row:   x + ` (rowid, c1, c2, c3) VALUES (1, 2, 'dflt', 7)`,
			apply: `INSERT INTO {t} (c1, c2, c3) SELECT c1, c2, c3 FROM temp.pqlite_x`},
		{sql: `INSERT INTO rep_t DEFAULT VALUES`,
			row:   x + ` (rowid, c1, c2, c3) VALUES (1, NULL, 'dflt', 7)`,
			apply: `INSERT INTO {t} (c1, c2, c3) SELECT c1, c2, c3 FROM temp.pqlite_x`},
		{sql: `INSERT INTO rep_t (b, a) VALUES ('x', 3), ('y', 4)`,
			source: `SELECT r1_2.c2 AS v1, r1_2.c1 AS v2, NULL AS tid FROM (SELECT column1 AS c1, column2 AS c2 FROM (VALUES ('x', 3), ('y', 4))) AS r1_2`,
			cols:   `v1, v2, tid`,
			row:    x + ` (rowid, c1, c2, c3) SELECT 1, w.v1, w.v2, 7` + rowFrom,
			apply:  `INSERT INTO {t} (c1, c2, c3) SELECT c1, c2, c3 FROM temp.pqlite_x`},
		{sql: `INSERT INTO rep_u (y, x) SELECT b, a FROM rep_t WHERE c > 1`,
			source: `SELECT r1_2.c2 AS v1, r1_2.c1 AS v2, NULL AS tid FROM (SELECT r2_1.c2 AS c1, r2_1.c1 AS c2 FROM {t} AS r2_1 WHERE (r2_1.c3 > 1)) AS r1_2`,
			cols:   `v1, v2, tid`,
			row:    x + ` (rowid, c1, c2) SELECT 1, w.v1, w.v2` + rowFrom,
			apply:  `INSERT INTO {u} (c1, c2) SELECT c1, c2 FROM temp.pqlite_x`},
		// The target is read by the source: Source runs to the end before the first row is inserted.
		{sql: `INSERT INTO rep_t SELECT a + 1, b, c FROM rep_t`, hold: true},
		{sql: `INSERT INTO rep_t SELECT 1, 'a', 1 FROM rep_u WHERE x IN (SELECT a FROM rep_t)`,
			hold: true},
		// A serial default is drawn by Row, once for each row that the replay evaluates.
		{sql: `INSERT INTO rep_s (n) VALUES ('a'), ('b')`,
			source: `SELECT r1_2.c1 AS v1, NULL AS tid FROM (SELECT column1 AS c1 FROM (VALUES ('a'), ('b'))) AS r1_2`,
			cols:   `v1, tid`,
			row:    x + ` (rowid, c1, c2) SELECT 1, ` + nextval + `, w.v1` + rowFrom,
			apply:  `INSERT INTO {s} (c1, c2) SELECT c1, c2 FROM temp.pqlite_x`},
		// RETURNING does not change what the replay runs.
		{sql: `INSERT INTO rep_u VALUES (1, 'a') RETURNING x`,
			row:   x + ` (rowid, c1, c2) VALUES (1, 1, 'a')`,
			apply: `INSERT INTO {u} (c1, c2) SELECT c1, c2 FROM temp.pqlite_x`},
	} {
		p, err := e.plan(c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		r := p.Replay
		if r == nil {
			t.Errorf("%s: no Replay", c.sql)
			continue
		}
		if r.Rel == 0 || r.Cmd != analyze.CmdInsert {
			t.Errorf("%s: Replay %+v, want the target's OID and Cmd INSERT", c.sql, r)
		}
		if c.row == "" {
			// Only the kind of source is of interest.
			if r.Source == "" || r.Materialize != c.hold {
				t.Errorf("%s: Source %q, Materialize %v, want a source and Materialize %v", c.sql, r.Source, r.Materialize, c.hold)
			}
			continue
		}
		if got := r.Source; got != repl.Replace(c.source) {
			t.Errorf("%s:\n Source got: %s\n      want: %s", c.sql, got, repl.Replace(c.source))
		}
		if r.Cols != c.cols {
			t.Errorf("%s: Cols %q, want %q", c.sql, r.Cols, c.cols)
		}
		if got := r.Row; got != repl.Replace(c.row) {
			t.Errorf("%s:\n Row got: %s\n    want: %s", c.sql, got, repl.Replace(c.row))
		}
		if got := r.Apply; got != repl.Replace(c.apply) {
			t.Errorf("%s:\n Apply got: %s\n     want: %s", c.sql, got, repl.Replace(c.apply))
		}
		if r.Materialize != c.hold {
			t.Errorf("%s: Materialize %v, want %v", c.sql, r.Materialize, c.hold)
		}
	}
	if p, err := e.plan(`INSERT INTO rep_t VALUES (1, 'one', 10)`); err != nil || p.Replay.Rel != cl.OID {
		t.Errorf("Replay.Rel is not the OID %d of rep_t: %v", cl.OID, err)
	}
	if p, err := e.plan(`SELECT 1`); err != nil || p.Replay != nil {
		t.Errorf("SELECT 1: Replay %+v, error %v, want none", p.Replay, err)
	}
}

// TestUpdateDeleteReplay: the Replay of an UPDATE and a DELETE (WP2.6 Part F). Source is the worklist of the target rows,
// with the new values of the SET list as v<k>, the old value of every column that a foreign key references as
// o<attnum>, and the target rowid as tid. Row, for an UPDATE, puts the new row into temp.pqlite_x from the SET
// values and the columns of the table that the statement leaves; Apply changes only the SET columns, and the
// columns of a NOT VALID CHECK, at the rowid ?1. The target is always in Source, so the rows are materialized.
func TestUpdateDeleteReplay(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE rup_t (a integer, b text DEFAULT 'dflt', c bigint DEFAULT 7)`)
	e.ddl(`CREATE TABLE rup_p (id integer PRIMARY KEY, n integer, m integer UNIQUE)`)
	e.ddl(`CREATE TABLE rup_c (x integer REFERENCES rup_p, y integer REFERENCES rup_p (m))`)
	e.ddl(`CREATE TABLE rup_s (x integer, y text)`)
	e.ddl(`CREATE TABLE rup_n (a integer, b integer)`)
	e.ddl(`ALTER TABLE rup_n ADD CONSTRAINT rup_n_b CHECK (b > 0) NOT VALID`)
	repl := strings.NewReplacer("{t}", e.table("rup_t"), "{p}", e.table("rup_p"), "{s}", e.table("rup_s"), "{n}", e.table("rup_n"))
	const x = "INSERT OR REPLACE INTO temp.pqlite_x"
	const from = " FROM temp.pqlite_r AS w CROSS JOIN {t} ON {t}.rowid = w.tid WHERE w.rowid = ?1"

	for _, c := range []struct {
		sql, source, cols, row, apply string
		cmd                           analyze.CmdType
	}{
		{sql: `UPDATE rup_t SET a = 1 WHERE c > 1`, cmd: analyze.CmdUpdate,
			source: `SELECT 1 AS v1, r1_1.rowid AS tid FROM {t} AS r1_1 WHERE (r1_1.c3 > 1)`,
			cols:   `v1, tid`,
			row:    x + ` (rowid, c1, c2, c3) SELECT 1, w.v1, {t}.c2, {t}.c3` + from,
			apply:  `UPDATE {t} SET c1 = (SELECT c1 FROM temp.pqlite_x) WHERE rowid = ?1`},
		{sql: `UPDATE rup_t SET c = a + 1, b = DEFAULT`, cmd: analyze.CmdUpdate,
			source: `SELECT 'dflt' AS v1, pgi(481, pgi(-1, r1_1.c1 + 1)) AS v2, r1_1.rowid AS tid FROM {t} AS r1_1`,
			cols:   `v1, v2, tid`,
			row:    x + ` (rowid, c1, c2, c3) SELECT 1, {t}.c1, w.v1, w.v2` + from,
			apply:  `UPDATE {t} SET c2 = (SELECT c2 FROM temp.pqlite_x), c3 = (SELECT c3 FROM temp.pqlite_x) WHERE rowid = ?1`},
		// A column that a foreign key references is read as its old value.
		{sql: `UPDATE rup_p SET n = 1`, cmd: analyze.CmdUpdate,
			source: `SELECT 1 AS v1, r1_1.c1 AS o1, r1_1.c3 AS o3, r1_1.rowid AS tid FROM {p} AS r1_1`,
			cols:   `v1, o1, o3, tid`,
			row:    x + ` (rowid, c1, c2, c3) SELECT 1, {p}.c1, w.v1, {p}.c3` + strings.ReplaceAll(from, "{t}", "{p}"),
			apply:  `UPDATE {p} SET c2 = (SELECT c2 FROM temp.pqlite_x) WHERE rowid = ?1`},
		// The join of UPDATE ... FROM is the worklist's, and a row that it finds twice is one worklist row.
		{sql: `UPDATE rup_t SET a = rup_s.x FROM rup_s WHERE rup_s.y = rup_t.b`, cmd: analyze.CmdUpdate,
			source: `SELECT r1_2.c1 AS v1, r1_1.rowid AS tid FROM {t} AS r1_1 CROSS JOIN {s} AS r1_2 WHERE (r1_2.c2 = r1_1.c2)`,
			cols:   `v1, tid`,
			row:    x + ` (rowid, c1, c2, c3) SELECT 1, w.v1, {t}.c2, {t}.c3` + from,
			apply:  `UPDATE {t} SET c1 = (SELECT c1 FROM temp.pqlite_x) WHERE rowid = ?1`},
		// A SET that reads the table is evaluated by Source, on the table as the statement found it (R20).
		{sql: `UPDATE rup_t SET a = (SELECT max(a) FROM rup_t) + 1`, cmd: analyze.CmdUpdate,
			source: `SELECT pgi(-1, (SELECT pga(-30, c1) FROM (SELECT * FROM (SELECT c1 FROM (SELECT max(r2_1.c1) AS c1, count(*) AS cj FROM {t} AS r2_1)) LIMIT 2)) + 1) AS v1, r1_1.rowid AS tid FROM {t} AS r1_1`,
			cols:   `v1, tid`,
			row:    x + ` (rowid, c1, c2, c3) SELECT 1, w.v1, {t}.c2, {t}.c3` + from,
			apply:  `UPDATE {t} SET c1 = (SELECT c1 FROM temp.pqlite_x) WHERE rowid = ?1`},
		// The column of a NOT VALID CHECK is set again (R10, R12).
		{sql: `UPDATE rup_n SET a = 2`, cmd: analyze.CmdUpdate,
			source: `SELECT 2 AS v1, r1_1.rowid AS tid FROM {n} AS r1_1`,
			cols:   `v1, tid`,
			row:    x + ` (rowid, c1, c2) SELECT 1, w.v1, {n}.c2` + strings.ReplaceAll(from, "{t}", "{n}"),
			apply:  `UPDATE {n} SET c1 = (SELECT c1 FROM temp.pqlite_x), c2 = (SELECT c2 FROM temp.pqlite_x) WHERE rowid = ?1`},
		{sql: `DELETE FROM rup_t WHERE c > 1`, cmd: analyze.CmdDelete,
			source: `SELECT r1_1.rowid AS tid FROM {t} AS r1_1 WHERE (r1_1.c3 > 1)`,
			cols:   `tid`,
			apply:  `DELETE FROM {t} WHERE rowid = ?1`},
		{sql: `DELETE FROM rup_p WHERE n > 1`, cmd: analyze.CmdDelete,
			source: `SELECT r1_1.c1 AS o1, r1_1.c3 AS o3, r1_1.rowid AS tid FROM {p} AS r1_1 WHERE (r1_1.c2 > 1)`,
			cols:   `o1, o3, tid`,
			apply:  `DELETE FROM {p} WHERE rowid = ?1`},
		{sql: `DELETE FROM rup_t USING rup_s WHERE rup_s.y = rup_t.b RETURNING a`, cmd: analyze.CmdDelete,
			source: `SELECT r1_1.rowid AS tid FROM {t} AS r1_1 CROSS JOIN {s} AS r1_2 WHERE (r1_2.c2 = r1_1.c2)`,
			cols:   `tid`,
			apply:  `DELETE FROM {t} WHERE rowid = ?1`},
	} {
		p, err := e.plan(c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		r := p.Replay
		if r == nil {
			t.Errorf("%s: no Replay", c.sql)
			continue
		}
		if r.Cmd != c.cmd || !r.Materialize || r.Rel == 0 {
			t.Errorf("%s: Cmd %v, Materialize %v, Rel %d, want %v, true and the target's OID", c.sql, r.Cmd, r.Materialize, r.Rel, c.cmd)
		}
		for name, got := range map[string][2]string{
			"Source": {r.Source, c.source}, "Cols": {r.Cols, c.cols}, "Row": {r.Row, c.row}, "Apply": {r.Apply, c.apply},
		} {
			if want := repl.Replace(got[1]); got[0] != want {
				t.Errorf("%s:\n %s got: %s\n      want: %s", c.sql, name, got[0], want)
			}
		}
	}
}

// TestReplayWithParameters: a statement with parameters has a Replay (WP2.9 Part I, D9). Each text has its own
// ArgRefs, in the order the ?n of the text number them. A text that the replay runs with the row id as ?1 (a Row with a
// Source, an UPDATE's or DELETE's Apply, Updated) numbers its parameters from ?2. {t}, {u} and {k} stand for the SQLite
// name of the tables rpp_t, rpp_u, rpp_k.
func TestReplayWithParameters(t *testing.T) {
	e := newDMLEnv(t)
	e.ddl(`CREATE TABLE rpp_t (a integer, b text DEFAULT 'dflt', c bigint DEFAULT 7)`)
	e.ddl(`CREATE TABLE rpp_u (x integer, y text)`)
	e.ddl(`CREATE TABLE rpp_k (a integer PRIMARY KEY, b text, c integer)`)
	repl := strings.NewReplacer("{t}", e.table("rpp_t"), "{u}", e.table("rpp_u"), "{k}", e.table("rpp_k"))
	const x = "INSERT OR REPLACE INTO temp.pqlite_x"
	const rowFrom = " FROM temp.pqlite_r AS w WHERE w.rowid = ?1"
	const (
		int4, text, int8 = 23, 25, 20
	)
	type args = []int
	for _, c := range []struct {
		sql                                         string
		types                                       []uint32
		source, row, apply, updated                 string
		sourceArgs, rowArgs, applyArgs, updatedArgs args
		probe, update                               string // Conflict.Probe and Conflict.Update
		updateArgs                                  args
	}{
		{sql: `INSERT INTO rpp_t VALUES ($1, $2, $3)`, types: []uint32{int4, text, int8},
			row:     x + ` (rowid, c1, c2, c3) VALUES (1, ?1, ?2, ?3)`,
			apply:   `INSERT INTO {t} (c1, c2, c3) SELECT c1, c2, c3 FROM temp.pqlite_x`,
			rowArgs: args{1, 2, 3}},
		{sql: `INSERT INTO rpp_t (b, a) VALUES ($2, $1), ('y', $1)`, types: []uint32{int4, text},
			source:     `SELECT r1_2.c2 AS v1, r1_2.c1 AS v2, NULL AS tid FROM (SELECT column1 AS c1, column2 AS c2 FROM (VALUES (?1, ?2), ('y', ?3))) AS r1_2`,
			row:        x + ` (rowid, c1, c2, c3) SELECT 1, w.v1, w.v2, 7` + rowFrom,
			apply:      `INSERT INTO {t} (c1, c2, c3) SELECT c1, c2, c3 FROM temp.pqlite_x`,
			sourceArgs: args{2, 1, 1}},
		{sql: `INSERT INTO rpp_u (y, x) SELECT b, a FROM rpp_t WHERE c > $1 AND b <> $2`, types: []uint32{int8, text},
			source:     `SELECT r1_2.c2 AS v1, r1_2.c1 AS v2, NULL AS tid FROM (SELECT r2_1.c2 AS c1, r2_1.c1 AS c2 FROM {t} AS r2_1 WHERE ((r2_1.c3 > ?1) AND (r2_1.c2 <> ?2))) AS r1_2`,
			row:        x + ` (rowid, c1, c2) SELECT 1, w.v1, w.v2` + rowFrom,
			apply:      `INSERT INTO {u} (c1, c2) SELECT c1, c2 FROM temp.pqlite_x`,
			sourceArgs: args{1, 2}},
		{sql: `UPDATE rpp_t SET a = $1 WHERE c > $2`, types: []uint32{int4, int8},
			source:     `SELECT ?2 AS v1, r1_1.rowid AS tid FROM {t} AS r1_1 WHERE (r1_1.c3 > ?1)`,
			row:        x + ` (rowid, c1, c2, c3) SELECT 1, w.v1, {t}.c2, {t}.c3 FROM temp.pqlite_r AS w CROSS JOIN {t} ON {t}.rowid = w.tid WHERE w.rowid = ?1`,
			apply:      `UPDATE {t} SET c1 = (SELECT c1 FROM temp.pqlite_x) WHERE rowid = ?1`,
			sourceArgs: args{2, 1}},
		{sql: `DELETE FROM rpp_t WHERE c > $1`, types: []uint32{int8},
			source:     `SELECT r1_1.rowid AS tid FROM {t} AS r1_1 WHERE (r1_1.c3 > ?1)`,
			apply:      `DELETE FROM {t} WHERE rowid = ?1`,
			sourceArgs: args{1}},
		// DO UPDATE: the proposed row's parameters are Row's, those of the SET list and WHERE are Apply's (numbered from ?1) and
		// Updated's SET list (numbered from ?2, after the rowid of the existing row).
		{sql: `INSERT INTO rpp_k VALUES ($1, $2, 1) ON CONFLICT (a) DO UPDATE SET b = $3 WHERE rpp_k.c <> $4`, types: []uint32{int4, text, text, int4},
			row:     x + ` (rowid, c1, c2, c3) VALUES (1, ?1, ?2, 1)`,
			apply:   `INSERT INTO {k} AS r1_1 (c1, c2, c3) SELECT c1, c2, c3 FROM temp.pqlite_x WHERE 1 ON CONFLICT (c1) DO UPDATE SET c2 = ?1 WHERE CASE WHEN pgv(-44, r1_1.rowid) THEN 0 WHEN ((r1_1.c3 <> ?2)) THEN pgv(-45, r1_1.rowid) ELSE 0 END RETURNING rowid`,
			updated: x + ` (rowid, c1, c2, c3) SELECT 1, r1_1.c1, ?2, r1_1.c3 FROM temp.pqlite_x AS excluded CROSS JOIN {k} AS r1_1 ON r1_1.rowid = ?1`,
			// Conflict: the probe finds the conflicting row (-49) and updates nothing, the update is Updated with the WHERE
			// and has all the arguments of the clause.
			probe:      `INSERT INTO {k} AS r1_1 (c1, c2, c3) SELECT c1, c2, c3 FROM temp.pqlite_x WHERE 1 ON CONFLICT (c1) DO UPDATE SET c1 = c1 WHERE pgv(-49, r1_1.rowid) RETURNING rowid`,
			update:     x + ` (rowid, c1, c2, c3) SELECT 1, r1_1.c1, ?2, r1_1.c3 FROM temp.pqlite_x AS excluded CROSS JOIN {k} AS r1_1 ON r1_1.rowid = ?1 WHERE ((r1_1.c3 <> ?3))`,
			updateArgs: args{3, 4},
			rowArgs:    args{1, 2}, applyArgs: args{3, 4}, updatedArgs: args{3}},
	} {
		e.a.ParamTypes = c.types
		p, err := e.plan(c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		r := p.Replay
		if r == nil {
			t.Errorf("%s: no Replay", c.sql)
			continue
		}
		refs := func(a []rewrite.ArgRef) args {
			var n args
			for _, ref := range a {
				n = append(n, ref.Param)
			}
			return n
		}
		var probe, update string
		var updateArgs args
		if r.Conflict != nil {
			probe, update, updateArgs = r.Conflict.Probe, r.Conflict.Update, refs(r.Conflict.UpdateArgs)
		}
		for name, got := range map[string][2]any{
			"Probe": {probe, repl.Replace(c.probe)}, "Update": {update, repl.Replace(c.update)}, "UpdateArgs": {updateArgs, c.updateArgs},
			"Source": {r.Source, repl.Replace(c.source)}, "Row": {r.Row, repl.Replace(c.row)}, "Apply": {r.Apply, repl.Replace(c.apply)},
			"Updated": {r.Updated, repl.Replace(c.updated)}, "SourceArgs": {refs(r.SourceArgs), c.sourceArgs}, "RowArgs": {refs(r.RowArgs), c.rowArgs},
			"ApplyArgs": {refs(r.ApplyArgs), c.applyArgs}, "UpdatedArgs": {refs(r.UpdatedArgs), c.updatedArgs},
		} {
			if !reflect.DeepEqual(got[0], got[1]) {
				t.Errorf("%s:\n %s got: %v\n      want: %v", c.sql, name, got[0], got[1])
			}
		}
	}
}
