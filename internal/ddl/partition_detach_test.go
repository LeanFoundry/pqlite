package ddl

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestDetachPartition: ALTER TABLE ... DETACH PARTITION (ATExecDetachPartition, tablecmds.c:21662) of a partition that has rows: the
// rows go to a SQLite table of its own, which the root's table no longer holds them in, and the catalog rows are those that
// tests/golden/ddl/partition_detach.sql shows.
func TestDetachPartition(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_dt (id int NOT NULL, v text, n int DEFAULT 7, CONSTRAINT ddl_dt_v CHECK (v <> 'x'), CONSTRAINT ddl_dt_pos CHECK (id > 0)) PARTITION BY LIST (id)`)
	e.run(`CREATE TABLE ddl_dt1 PARTITION OF ddl_dt FOR VALUES IN (1, 2)`)
	e.run(`CREATE TABLE ddl_dt2 PARTITION OF ddl_dt FOR VALUES IN (3)`)
	e.run(`ALTER TABLE ddl_dt1 ADD CONSTRAINT ddl_dt1_own CHECK (n < 100)`)
	e.insertRows("ddl_dt1", "c1, c2, c3", "(1, 'one', 10)", "(2, 'two', 20)")
	e.insertRows("ddl_dt2", "c1, c2, c3", "(3, 'three', 30)")
	root := e.phys("ddl_dt")
	dt1 := e.oidOf("ddl_dt1")

	e.run(`ALTER TABLE ddl_dt DETACH PARTITION ddl_dt1`)
	own := e.phys("ddl_dt1")
	if own == root || own != "t"+dt1 {
		t.Errorf("SQLite table of the detached table %s, want t%s and not the root's %s", own, dt1, root)
	}
	e.check(
		qw{`SELECT c1, c2, c3 FROM ` + root + ` ORDER BY c1`, "[[3 three 30]]"},
		qw{`SELECT c1, c2, c3 FROM ` + own + ` ORDER BY c1`, "[[1 one 10] [2 two 20]]"},
		qw{`SELECT relname, relispartition, relhassubclass, relchecks FROM pg_class WHERE relname IN ('ddl_dt', 'ddl_dt1', 'ddl_dt2') ORDER BY 1`,
			"[[ddl_dt 0 1 2] [ddl_dt1 0 0 3] [ddl_dt2 1 0 2]]"},
		qw{`SELECT inhrelid = ` + dt1 + ` FROM pg_inherits`, "[[0]]"},
		qw{`SELECT attname, attnotnull, attislocal, attinhcount FROM pg_attribute WHERE attrelid = ` + dt1 + ` AND attnum > 0 ORDER BY attnum`, "[[id 1 1 0] [v 0 1 0] [n 0 1 0]]"},
		qw{`SELECT conname, contype, conislocal, coninhcount FROM pg_constraint WHERE conrelid = ` + dt1 + ` ORDER BY conname`,
			"[[ddl_dt1_own c 1 0] [ddl_dt_id_not_null n 1 0] [ddl_dt_pos c 1 0] [ddl_dt_v c 1 0]]"},
		qw{`SELECT count(*) FROM pg_depend WHERE classid = 1259 AND refclassid = 1259 AND objid = ` + dt1, "[[0]]"},
	)
	cl := e.class("ddl_dt1")
	if cl.IsPartition || cl.PartBound != "" || cl.Parent != 0 || cl.Root != 0 {
		t.Errorf("class of the detached table: partition %v, bound %q, parent %d, root %d", cl.IsPartition, cl.PartBound, cl.Parent, cl.Root)
	}
	// The detached table checks what the partition constraint no longer does, and the root routes without it.
	exec := func(sql string) error { _, err := e.x.Conn.Exec(context.Background(), sql); return err }
	for _, c := range []struct {
		sql string
		ok  bool
	}{
		{`INSERT INTO ` + own + ` (c1, c2) VALUES (9, 'nine')`, true},
		{`INSERT INTO ` + own + ` (c1, c2) VALUES (0, 'zero')`, false},
		{`INSERT INTO ` + own + ` (c1, c2) VALUES (5, 'x')`, false},
		{`INSERT INTO ` + own + ` (c1, c2, c3) VALUES (5, 'five', 100)`, false},
		{`INSERT INTO ` + root + ` (c1, c2) VALUES (1, 'back')`, false},
		{`INSERT INTO ` + root + ` (c1, c2, c3) VALUES (3, 'three', 500)`, true},
	} {
		if err := exec(c.sql); (err == nil) != c.ok {
			t.Errorf("%s: error %v, want ok %v", c.sql, err, c.ok)
		}
	}
	e.run(`ALTER TABLE ddl_dt DETACH PARTITION ddl_dt2`)
	e.run(`ALTER TABLE ddl_dt2 ADD COLUMN extra int`)
	e.check(qw{`SELECT c1, c2, c3, c4 FROM ` + e.phys("ddl_dt2") + ` ORDER BY c1`, "[[3 three 30 <nil>] [3 three 500 <nil>]]"})
}

// TestDetachPartitionErrors: the codes and messages of ATExecDetachPartition, ATSimplePermissions and RemoveInheritance.
func TestDetachPartitionErrors(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_de (a int, b text) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_de1 PARTITION OF ddl_de FOR VALUES IN (1)`)
	e.run(`CREATE TABLE ddl_de_other (a int, b text) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_de_other1 PARTITION OF ddl_de_other FOR VALUES IN (1)`)
	e.run(`CREATE TABLE ddl_de_plain (a int, b text)`)
	e.run(`CREATE VIEW ddl_de_view AS SELECT 1 AS a`)
	e.run(`CREATE INDEX ddl_de_idx ON ddl_de (b)`)
	e.settle()
	for _, c := range []struct{ sql, rel, kind string }{
		{`ALTER TABLE ddl_de_plain DETACH PARTITION ddl_de1`, "ddl_de_plain", "tables"},
		{`ALTER TABLE ddl_de_view DETACH PARTITION ddl_de1`, "ddl_de_view", "views"},
		{`ALTER TABLE ddl_de_idx DETACH PARTITION ddl_de1`, "ddl_de_idx", "partitioned indexes"},
	} {
		pe := e.wantFail(c.sql, "42809", `ALTER action DETACH PARTITION cannot be performed on relation "`+c.rel+`"`, "")
		if want := "This operation is not supported for " + c.kind + "."; pe.Detail != want {
			t.Errorf("%s: detail %q, want %q", c.sql, pe.Detail, want)
		}
	}
	// The partition is opened as a table: an index is not one, whatever the statement.
	e.run(`CREATE INDEX ddl_de_own ON ddl_de1 (a)`)
	e.settle()
	for _, c := range []struct{ rel, kind string }{{"ddl_de_idx", "partitioned indexes"}, {"ddl_de_own", "indexes"}} {
		for _, tail := range []string{"", " FINALIZE", " CONCURRENTLY"} {
			pe := e.wantFail(`ALTER TABLE ddl_de DETACH PARTITION `+c.rel+tail, "42809", `cannot open relation "`+c.rel+`"`, "")
			if want := "This operation is not supported for " + c.kind + "."; pe.Detail != want {
				t.Errorf("%s%s: detail %q, want %q", c.rel, tail, pe.Detail, want)
			}
		}
	}
	pe := e.wantFail(`ALTER TABLE ddl_de_plain DETACH PARTITION ddl_de1 FINALIZE`, "42809", `ALTER action DETACH PARTITION ... FINALIZE cannot be performed on relation "ddl_de_plain"`, "")
	if want := "This operation is not supported for tables."; pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
	e.wantFail(`ALTER TABLE ddl_de DETACH PARTITION ddl_de_nosuch`, "42P01", `relation "ddl_de_nosuch" does not exist`, "")
	e.wantFail(`ALTER TABLE ddl_de DETACH PARTITION ddl_de_nosuch FINALIZE`, "42P01", `relation "ddl_de_nosuch" does not exist`, "")
	for _, p := range []string{"ddl_de_plain", "ddl_de_other1", "ddl_de", "ddl_de_view"} {
		e.wantFail(`ALTER TABLE ddl_de DETACH PARTITION `+p, "42P01", `relation "`+p+`" is not a partition of relation "ddl_de"`, "")
	}
	e.wantFail(`ALTER TABLE ddl_de DETACH PARTITION ddl_de_plain FINALIZE`, "42P01", `relation "ddl_de_plain" is not a partition of relation "ddl_de"`, "")
	pe = e.wantFail(`ALTER TABLE ddl_de DETACH PARTITION ddl_de1 FINALIZE`, "55000", `cannot complete detaching partition "ddl_de1"`, "")
	if want := "There's no pending concurrent detach."; pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
	if n := e.scalar(`SELECT count(*) FROM pg_inherits WHERE inhrelid = ` + e.oidOf("ddl_de1")); n != "1" {
		t.Errorf("%s rows of pg_inherits for the partition after the errors", n)
	}
	// IF EXISTS skips the table that is missing, and nothing else.
	if _, err := e.exec(`ALTER TABLE IF EXISTS ddl_de_nosuch DETACH PARTITION ddl_de1`); err != nil {
		t.Errorf("IF EXISTS: %v", err)
	}
	// The error of the default partition of CONCURRENTLY comes before the name of the partition is looked up.
	e.run(`CREATE TABLE ddl_de_def PARTITION OF ddl_de DEFAULT`)
	e.settle()
	for _, p := range []string{"ddl_de1", "ddl_de_nosuch", "ddl_de_def"} {
		e.wantFail(`ALTER TABLE ddl_de DETACH PARTITION `+p+` CONCURRENTLY`, "55000", "cannot detach partitions concurrently when a default partition exists", "")
	}
}

// TestPreventInBlockDetachConcurrently: DETACH CONCURRENTLY is refused in a transaction block, and from a function, before the
// statement is looked at (utility.c:1288), as is the name of a table that is not there.
func TestPreventInBlockDetachConcurrently(t *testing.T) {
	for _, sql := range []string{`ALTER TABLE t DETACH PARTITION p CONCURRENTLY`, `ALTER TABLE IF EXISTS t DETACH PARTITION p CONCURRENTLY`} {
		wantErr(t, PreventInBlock(parseOne(t, sql), true), "25001", "ALTER TABLE ... DETACH CONCURRENTLY cannot run inside a transaction block")
		wantErr(t, PreventIn(parseOne(t, sql), false, false), "25001", "ALTER TABLE ... DETACH CONCURRENTLY cannot be executed from a function")
		if err := PreventInBlock(parseOne(t, sql), false); err != nil {
			t.Errorf("%s outside a block: %v", sql, err)
		}
	}
	for _, sql := range []string{`ALTER TABLE t DETACH PARTITION p`, `ALTER TABLE t DETACH PARTITION p FINALIZE`, `ALTER TABLE t ADD COLUMN c int`} {
		if err := PreventInBlock(parseOne(t, sql), true); err != nil {
			t.Errorf("%s in a block: %v", sql, err)
		}
	}
}

// TestDetachPartitionDefault: the default partition holds what the detached partition held, from then on, and detaching the default
// one leaves the table without.
func TestDetachPartitionDefault(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_dd (a int, b text) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_dd1 PARTITION OF ddl_dd FOR VALUES IN (1, 2)`)
	e.run(`CREATE TABLE ddl_dd3 PARTITION OF ddl_dd FOR VALUES IN (3)`)
	e.run(`CREATE TABLE ddl_ddd PARTITION OF ddl_dd DEFAULT`)
	root := e.phys("ddl_dd")
	e.insertRows("ddl_dd", "c1, c2", "(1, 'one')", "(3, 'three')", "(4, 'four')", "(NULL, 'null')")
	e.run(`ALTER TABLE ddl_dd DETACH PARTITION ddl_dd3`)
	exec := func(sql string) error { _, err := e.x.Conn.Exec(context.Background(), sql); return err }
	if err := exec(`INSERT INTO ` + root + ` (c1, c2) VALUES (3, 'again')`); err != nil {
		t.Errorf("the default partition does not take the key of the detached one: %v", err)
	}
	e.check(
		qw{`SELECT c1, c2 FROM ` + e.phys("ddl_dd3"), "[[3 three]]"},
		qw{`SELECT partdefid = ` + e.oidOf("ddl_ddd") + ` FROM pg_partitioned_table`, "[[1]]"},
	)
	e.run(`ALTER TABLE ddl_dd DETACH PARTITION ddl_ddd`)
	e.check(
		qw{`SELECT partdefid FROM pg_partitioned_table`, "[[0]]"},
		qw{`SELECT c1, c2 FROM ` + e.phys("ddl_ddd") + ` ORDER BY c1`, "[[<nil> null] [3 again] [4 four]]"},
		qw{`SELECT c1, c2 FROM ` + root, "[[1 one]]"},
	)
	if err := exec(`INSERT INTO ` + root + ` (c1, c2) VALUES (9, 'nine')`); err == nil {
		t.Errorf("the root takes a row that no partition has, as it has no default")
	}
	if err := exec(`INSERT INTO ` + e.phys("ddl_ddd") + ` (c1, c2) VALUES (1, 'free')`); err != nil {
		t.Errorf("the detached default partition is bound: %v", err)
	}
}

// TestDetachPartitionTree: a partition that is partitioned takes its sub-partitions, and their rows, to a table that routes
// them itself; the other partitions of the root stay.
func TestDetachPartitionTree(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_dp (a int, b int, c text) PARTITION BY RANGE (a)`)
	e.run(`CREATE TABLE ddl_dp1 PARTITION OF ddl_dp FOR VALUES FROM (0) TO (100) PARTITION BY LIST (b)`)
	e.run(`CREATE TABLE ddl_dp1a PARTITION OF ddl_dp1 FOR VALUES IN (1)`)
	e.run(`CREATE TABLE ddl_dp1b PARTITION OF ddl_dp1 DEFAULT`)
	e.run(`CREATE TABLE ddl_dp2 PARTITION OF ddl_dp FOR VALUES FROM (100) TO (200)`)
	root := e.phys("ddl_dp")
	e.insertRows("ddl_dp", "c1, c2, c3", "(1, 1, 'a')", "(2, 2, 'b')", "(150, 1, 'c')")
	e.run(`ALTER TABLE ddl_dp DETACH PARTITION ddl_dp1`)
	own := e.phys("ddl_dp1")
	if own == root || e.phys("ddl_dp1a") != own || e.phys("ddl_dp1b") != own {
		t.Errorf("tables: detached %s, its partitions %s and %s, root %s", own, e.phys("ddl_dp1a"), e.phys("ddl_dp1b"), root)
	}
	e.check(
		qw{`SELECT c1, c2, c3 FROM ` + root, "[[150 1 c]]"},
		qw{`SELECT c1, c2, c3 FROM ` + own + ` ORDER BY c1`, "[[1 1 a] [2 2 b]]"},
		qw{`SELECT relname, relispartition, relkind FROM pg_class WHERE relname LIKE 'ddl_dp%' AND relkind IN ('r', 'p') ORDER BY 1`,
			"[[ddl_dp 0 p] [ddl_dp1 0 p] [ddl_dp1a 1 r] [ddl_dp1b 1 r] [ddl_dp2 1 r]]"},
	)
	exec := func(sql string) error { _, err := e.x.Conn.Exec(context.Background(), sql); return err }
	// The detached table routes by its own key, and is bound by no range.
	if err := exec(`INSERT INTO ` + own + ` (c1, c2) VALUES (500, 3)`); err != nil {
		t.Errorf("the detached table is bound by its old range: %v", err)
	}
	if err := exec(`INSERT INTO ` + root + ` (c1, c2) VALUES (50, 3)`); err == nil {
		t.Errorf("the root takes a row of the range that it lost")
	}
	e.run(`ALTER TABLE ddl_dp1 DETACH PARTITION ddl_dp1a`)
	e.check(
		qw{`SELECT c1, c2 FROM ` + e.phys("ddl_dp1a"), "[[1 1]]"},
		qw{`SELECT c1, c2 FROM ` + own + ` ORDER BY c1`, "[[2 2] [500 3]]"},
	)
}

// TestDetachPartitionIndexes: the detached table has the indexes of its own that PostgreSQL gives it: the indexes of the tree's
// root that it had no index for, named as for a table of its own, and those that were attached to them, free of them.
func TestDetachPartitionIndexes(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_di (id int, k int, v int, w text, PRIMARY KEY (id, k), UNIQUE (k, w)) PARTITION BY RANGE (k)`)
	e.run(`CREATE INDEX ddl_di_v ON ddl_di (v)`)
	e.run(`CREATE INDEX ddl_di_lw ON ddl_di (lower(w)) WHERE v > 0`)
	e.run(`CREATE TABLE ddl_di1 PARTITION OF ddl_di FOR VALUES FROM (0) TO (10)`)
	e.run(`CREATE TABLE ddl_di2 (id int NOT NULL, k int NOT NULL, v int, w text, PRIMARY KEY (id, k), UNIQUE (k, w))`)
	e.run(`CREATE INDEX ddl_di2_v ON ddl_di2 (v)`)
	e.run(`CREATE INDEX ddl_di2_own ON ddl_di2 (w)`)
	e.run(`ALTER TABLE ddl_di ATTACH PARTITION ddl_di2 FOR VALUES FROM (10) TO (20)`)
	e.insertRows("ddl_di", "c1, c2, c3, c4", "(1, 1, 5, 'a')", "(1, 11, 6, 'b')", "(2, 12, 7, 'c')")
	di1, di2 := e.oidOf("ddl_di1"), e.oidOf("ddl_di2")

	e.run(`ALTER TABLE ddl_di DETACH PARTITION ddl_di1`)
	e.run(`ALTER TABLE ddl_di DETACH PARTITION ddl_di2`)
	idxs := `SELECT i.relname, i.relkind, i.relispartition, indisunique, indisprimary FROM pg_index JOIN pg_class i ON i.oid = indexrelid WHERE indrelid = ? ORDER BY 1`
	e.check(
		qw{strings.Replace(idxs, "?", di1, 1), "[[ddl_di1_k_w_key i 0 1 0] [ddl_di1_lower_idx i 0 0 0] [ddl_di1_pkey i 0 1 1] [ddl_di1_v_idx i 0 0 0]]"},
		qw{strings.Replace(idxs, "?", di2, 1), "[[ddl_di2_k_w_key i 0 1 0] [ddl_di2_lower_idx i 0 0 0] [ddl_di2_own i 0 0 0] [ddl_di2_pkey i 0 1 1] [ddl_di2_v i 0 0 0]]"},
		qw{`SELECT c.relname, conname, contype, conislocal, coninhcount, conparentid FROM pg_constraint k JOIN pg_class c ON c.oid = conrelid WHERE c.relname IN ('ddl_di1', 'ddl_di2') AND contype IN ('p', 'u') ORDER BY 1, 2`,
			"[[ddl_di1 ddl_di1_k_w_key u 1 0 0] [ddl_di1 ddl_di1_pkey p 1 0 0] [ddl_di2 ddl_di2_k_w_key u 1 0 0] [ddl_di2 ddl_di2_pkey p 1 0 0]]"},
		qw{`SELECT count(*) FROM pg_inherits`, "[[0]]"},
		qw{`SELECT count(*) FROM pg_depend WHERE deptype IN ('P', 'S')`, "[[0]]"},
		qw{`SELECT relhasindex FROM pg_class WHERE relname = 'ddl_di1'`, "[[1]]"},
	)
	// The SQLite tables have the indexes: a duplicate key is refused.
	exec := func(sql string) error { _, err := e.x.Conn.Exec(context.Background(), sql); return err }
	for tbl, k := range map[string]int{"ddl_di1": 1, "ddl_di2": 11} {
		if err := exec(`INSERT INTO ` + e.phys(tbl) + ` (c1, c2, c3, c4) VALUES (1, ` + strconv.Itoa(k) + `, 0, 'dup')`); err == nil {
			t.Errorf("%s takes a duplicate primary key", tbl)
		}
	}
	if err := exec(`INSERT INTO ` + e.phys("ddl_di2") + ` (c1, c2, c3, c4) VALUES (3, 11, 0, 'b')`); err == nil {
		t.Errorf("ddl_di2 takes a duplicate of its own unique index")
	}
	// The indexes can be dropped on their own.
	e.run(`DROP INDEX ddl_di1_v_idx`)
	e.run(`DROP INDEX ddl_di2_v`)
	if got := e.rows(`SELECT relname FROM pg_class WHERE relname LIKE 'ddl\_di\_%' ESCAPE '\' AND relkind IN ('I', 'i') ORDER BY 1`); !slices.Equal(flatten(got), []string{"ddl_di_k_w_key", "ddl_di_lw", "ddl_di_pkey", "ddl_di_v"}) {
		t.Errorf("indexes of the root %v", got)
	}
}

func flatten(rows [][]string) []string {
	var out []string
	for _, r := range rows {
		out = append(out, strings.Join(r, " "))
	}
	return out
}

// TestDetachPartitionKeys: a foreign key of the tree is the detached table's own; a row of the table that a foreign key
// references, which the detached partition still holds, is 23503.
func TestDetachPartitionKeys(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_dk_ref (id int PRIMARY KEY)`)
	e.insertRows("ddl_dk_ref", "c1", "(1)", "(2)")
	e.run(`CREATE TABLE ddl_dk (id int, a int, CONSTRAINT ddl_dk_fk FOREIGN KEY (a) REFERENCES ddl_dk_ref (id)) PARTITION BY LIST (id)`)
	e.run(`CREATE TABLE ddl_dk1 PARTITION OF ddl_dk FOR VALUES IN (1)`)
	e.run(`CREATE TABLE ddl_dk2 PARTITION OF ddl_dk FOR VALUES IN (2)`)
	e.insertRows("ddl_dk", "c1, c2", "(1, 1)", "(2, 2)")
	e.run(`ALTER TABLE ddl_dk DETACH PARTITION ddl_dk1`)
	e.check(
		qw{`SELECT c.relname, conname, contype, conislocal, coninhcount, conparentid, confrelid = ` + e.oidOf("ddl_dk_ref") + `, connoinherit FROM pg_constraint k JOIN pg_class c ON c.oid = conrelid WHERE c.relname LIKE 'ddl_dk_' ORDER BY 1`,
			"[[ddl_dk1 ddl_dk_fk f 1 0 0 1 0]]"},
		qw{`SELECT count(*) FROM pg_depend WHERE classid = 2606 AND objid = (SELECT oid FROM pg_constraint WHERE conname = 'ddl_dk_fk' AND conrelid = ` + e.oidOf("ddl_dk1") + `)`, "[[3]]"},
	)
	exec := func(sql string) error { _, err := e.x.Conn.Exec(context.Background(), sql); return err }
	if err := exec(`INSERT INTO ` + e.phys("ddl_dk1") + ` (c1, c2) VALUES (1, 3)`); err == nil {
		t.Errorf("the detached table takes a row that its foreign key refuses")
	}
	if err := exec(`INSERT INTO ` + e.phys("ddl_dk1") + ` (c1, c2) VALUES (1, 2)`); err != nil {
		t.Errorf("the detached table refuses a row that its foreign key takes: %v", err)
	}

	// A foreign key to the partitioned table: its rows are looked at, and what is referenced of the partition is 23503.
	e.run(`CREATE TABLE ddl_dr (id int PRIMARY KEY, v text) PARTITION BY LIST (id)`)
	e.run(`CREATE TABLE ddl_dr1 PARTITION OF ddl_dr FOR VALUES IN (1)`)
	e.run(`CREATE TABLE ddl_dr2 PARTITION OF ddl_dr FOR VALUES IN (2)`)
	e.run(`CREATE TABLE ddl_dr_c (x int, r int, r2 int, CONSTRAINT ddl_dr_c_r FOREIGN KEY (r) REFERENCES ddl_dr (id))`)
	e.insertRows("ddl_dr", "c1, c2", "(1, 'one')", "(2, 'two')")
	e.insertRows("ddl_dr_c", "c1, c2", "(10, 2)", "(11, NULL)")
	e.settle()
	pe := e.wantFail(`ALTER TABLE ddl_dr DETACH PARTITION ddl_dr2`, "23503", `removing partition "ddl_dr2" violates foreign key constraint "ddl_dr_c_r_2"`, "")
	if want := `Key (r)=(2) is still referenced from table "ddl_dr_c".`; pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
	if pe.Table != "ddl_dr_c" || pe.Constraint != "ddl_dr_c_r_2" {
		t.Errorf("error is of table %q, constraint %q", pe.Table, pe.Constraint)
	}
	e.run(`ALTER TABLE ddl_dr DETACH PARTITION ddl_dr1`)
	e.check(
		qw{`SELECT c1, c2 FROM ` + e.phys("ddl_dr") + ` ORDER BY c1`, "[[2 two]]"},
		qw{`SELECT c1, c2 FROM ` + e.phys("ddl_dr1") + ` ORDER BY c1`, "[[1 one]]"},
	)
}

// TestDetachPartitionSelfKey: a foreign key of the tree to itself holds for the rows that stay if none refers to the detached partition.
func TestDetachPartitionSelfKey(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_ds (id int PRIMARY KEY, up int, CONSTRAINT ddl_ds_up FOREIGN KEY (up) REFERENCES ddl_ds (id)) PARTITION BY RANGE (id)`)
	e.run(`CREATE TABLE ddl_ds1 PARTITION OF ddl_ds FOR VALUES FROM (0) TO (10)`)
	e.run(`CREATE TABLE ddl_ds2 PARTITION OF ddl_ds FOR VALUES FROM (10) TO (20)`)
	e.insertRows("ddl_ds", "c1, c2", "(1, NULL)", "(2, 1)", "(11, NULL)", "(12, 1)")
	e.settle()
	pe := e.wantFail(`ALTER TABLE ddl_ds DETACH PARTITION ddl_ds1`, "23503", `removing partition "ddl_ds1" violates foreign key constraint "ddl_ds_up_1"`, "")
	if want := `Key (up)=(1) is still referenced from table "ddl_ds".`; pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
	e.run(`ALTER TABLE ddl_ds DETACH PARTITION ddl_ds2`)
	e.check(
		qw{`SELECT c1, c2 FROM ` + e.phys("ddl_ds2") + ` ORDER BY c1`, "[[11 <nil>] [12 1]]"},
		qw{`SELECT c1, c2 FROM ` + e.phys("ddl_ds") + ` ORDER BY c1`, "[[1 <nil>] [2 1]]"},
	)
}

// TestDetachConcurrently: with no default partition, DETACH CONCURRENTLY detaches as DETACH does, and gives the table a CHECK that is the
// partition constraint, unless the constraints of the table imply it already; the hash partition's is not (tablecmds.c:21780).
func TestDetachConcurrently(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_dc (a int, b text) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_dc1 PARTITION OF ddl_dc FOR VALUES IN (1)`)
	e.run(`CREATE TABLE ddl_dc2 PARTITION OF ddl_dc FOR VALUES IN (2)`)
	e.run(`CREATE TABLE ddl_dc3 PARTITION OF ddl_dc FOR VALUES IN (3)`)
	e.run(`ALTER TABLE ddl_dc3 ADD CONSTRAINT ddl_dc3_ck CHECK (a = 3 AND a IS NOT NULL)`)
	e.insertRows("ddl_dc", "c1, c2", "(1, 'a')", "(2, 'b')", "(3, 'c')")
	e.run(`ALTER TABLE ddl_dc DETACH PARTITION ddl_dc1 CONCURRENTLY`)
	e.run(`ALTER TABLE ddl_dc DETACH PARTITION ddl_dc2 CONCURRENTLY`)
	e.run(`ALTER TABLE ddl_dc DETACH PARTITION ddl_dc3 CONCURRENTLY`)
	e.check(
		qw{`SELECT c.relname, conname, contype, conislocal, coninhcount FROM pg_constraint k JOIN pg_class c ON c.oid = conrelid WHERE c.relname LIKE 'ddl_dc_' ORDER BY 1, 2`,
			"[[ddl_dc1 ddl_dc1_a_check c 1 0] [ddl_dc2 ddl_dc2_a_check c 1 0] [ddl_dc3 ddl_dc3_ck c 1 0]]"},
		qw{`SELECT relname, relispartition, relchecks FROM pg_class WHERE relname LIKE 'ddl_dc%' AND relkind IN ('r', 'p') ORDER BY 1`,
			"[[ddl_dc 0 0] [ddl_dc1 0 1] [ddl_dc2 0 1] [ddl_dc3 0 1]]"},
		qw{`SELECT c1, c2 FROM ` + e.phys("ddl_dc2"), "[[2 b]]"},
	)
	exec := func(sql string) error { _, err := e.x.Conn.Exec(context.Background(), sql); return err }
	if err := exec(`INSERT INTO ` + e.phys("ddl_dc1") + ` (c1, c2) VALUES (2, 'out')`); err == nil {
		t.Errorf("the detached table takes a row that its CHECK, the partition constraint, refuses")
	}
	if err := exec(`INSERT INTO ` + e.phys("ddl_dc1") + ` (c1, c2) VALUES (1, 'in')`); err != nil {
		t.Errorf("the detached table refuses a row that its CHECK takes: %v", err)
	}
}

// TestDetachAttachRoundTrip: a table that is detached can be attached again, to the same bound, or to another.
func TestDetachAttachRoundTrip(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_dg (id int NOT NULL, v text, PRIMARY KEY (id)) PARTITION BY RANGE (id)`)
	e.run(`CREATE TABLE ddl_dg1 PARTITION OF ddl_dg FOR VALUES FROM (0) TO (10)`)
	e.run(`CREATE TABLE ddl_dg2 PARTITION OF ddl_dg FOR VALUES FROM (10) TO (20)`)
	e.insertRows("ddl_dg", "c1, c2", "(1, 'one')", "(11, 'eleven')")
	e.run(`ALTER TABLE ddl_dg DETACH PARTITION ddl_dg1`)
	e.settle()
	e.wantFail(`ALTER TABLE ddl_dg ATTACH PARTITION ddl_dg1 FOR VALUES FROM (20) TO (30)`, "23514", `partition constraint of relation "ddl_dg1" is violated by some row`, "")
	e.run(`ALTER TABLE ddl_dg ATTACH PARTITION ddl_dg1 FOR VALUES FROM (0) TO (10)`)
	e.check(
		qw{`SELECT c1, c2 FROM ` + e.phys("ddl_dg") + ` ORDER BY c1`, "[[1 one] [11 eleven]]"},
		qw{`SELECT conname, conislocal, coninhcount, conparentid <> 0 FROM pg_constraint WHERE conrelid = ` + e.oidOf("ddl_dg1") + ` AND contype = 'p'`, "[[ddl_dg1_pkey 0 1 1]]"},
		qw{`SELECT count(*) FROM pg_class WHERE relname = 't' || ` + e.oidOf("ddl_dg1"), "[[0]]"},
	)
}

// TestDetachPartitionColumns: the detached table has the numbers of the columns of the tree, the dropped ones too, so that a
// column that is added later is the same in both, and its generated column is computed by its own table.
func TestDetachPartitionColumns(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_dn (a int, gone text, b int, g int GENERATED ALWAYS AS (a * 2) STORED) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_dn1 PARTITION OF ddl_dn FOR VALUES IN (1)`)
	e.run(`CREATE TABLE ddl_dn2 PARTITION OF ddl_dn FOR VALUES IN (2)`)
	e.run(`ALTER TABLE ddl_dn DROP COLUMN gone`)
	e.insertRows("ddl_dn", "c1, c3", "(1, 10)", "(2, 20)")
	e.run(`ALTER TABLE ddl_dn DETACH PARTITION ddl_dn1`)
	e.check(
		qw{`SELECT c1, c3, c4 FROM ` + e.phys("ddl_dn1"), "[[1 10 2]]"},
		qw{`SELECT attname, attnum, attisdropped, attgenerated FROM pg_attribute WHERE attrelid = ` + e.oidOf("ddl_dn1") + ` AND attnum > 0 ORDER BY attnum`,
			"[[a 1 0 ] [........pg.dropped.2........ 2 1 ] [b 3 0 ] [g 4 0 s]]"},
	)
	e.run(`ALTER TABLE ddl_dn1 ADD COLUMN extra int DEFAULT 5`)
	e.run(`ALTER TABLE ddl_dn ADD COLUMN extra int DEFAULT 5`)
	e.check(qw{`SELECT c1, c5 FROM ` + e.phys("ddl_dn1"), "[[1 5]]"}, qw{`SELECT c1, c5 FROM ` + e.phys("ddl_dn"), "[[2 5]]"})
	// An attach of the table as it is, a column added to both of them, takes its rows back.
	e.run(`ALTER TABLE ddl_dn ATTACH PARTITION ddl_dn1 FOR VALUES IN (1)`)
	e.check(qw{`SELECT c1, c3, c4, c5 FROM ` + e.phys("ddl_dn") + ` ORDER BY c1`, "[[1 10 2 5] [2 20 4 5]]"})
}

// TestDetachPartitionNotValid: a CHECK that is NOT VALID, of the tree or of the partition, holds rows that were never tested, and the
// detach moves them: the detached table keeps the constraint, not validated, and tests the rows that come after.
func TestDetachPartitionNotValid(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_dv (id int, v int) PARTITION BY LIST (id)`)
	e.run(`CREATE TABLE ddl_dv1 PARTITION OF ddl_dv FOR VALUES IN (1)`)
	e.insertRows("ddl_dv", "c1, c2", "(1, -1)", "(1, -5)")
	// e.run would fail on the integrity check of the rows that the CHECKs are not valid for.
	for _, sql := range []string{`ALTER TABLE ddl_dv ADD CONSTRAINT ddl_dv_pos CHECK (v > 0) NOT VALID`, `ALTER TABLE ddl_dv1 ADD CONSTRAINT ddl_dv1_own CHECK (v <> -5) NOT VALID`,
		`ALTER TABLE ddl_dv DETACH PARTITION ddl_dv1`} {
		if _, err := e.exec(sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	e.check(
		qw{`SELECT c1, c2 FROM ` + e.phys("ddl_dv1") + ` ORDER BY c2`, "[[1 -5] [1 -1]]"},
		qw{`SELECT conname, convalidated, conislocal, coninhcount FROM pg_constraint WHERE conrelid = ` + e.oidOf("ddl_dv1") + ` AND contype = 'c' ORDER BY 1`,
			"[[ddl_dv1_own 0 1 0] [ddl_dv_pos 0 1 0]]"},
	)
	exec := func(sql string) error { _, err := e.x.Conn.Exec(context.Background(), sql); return err }
	if err := exec(`INSERT INTO ` + e.phys("ddl_dv1") + ` (c1, c2) VALUES (1, -2)`); err == nil {
		t.Errorf("the detached table takes a row that its NOT VALID CHECK refuses")
	}
}

// TestDetachPartitionNotEnforced: a foreign key that is NOT ENFORCED holds the detach back as an enforced one does
// (GetParentedForeignKeyRefs does not look at conenforced), and the rows of the referencing table are not tested.
func TestDetachPartitionNotEnforced(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_dne (id int PRIMARY KEY, v text) PARTITION BY LIST (id)`)
	e.run(`CREATE TABLE ddl_dne1 PARTITION OF ddl_dne FOR VALUES IN (1)`)
	e.run(`CREATE TABLE ddl_dne2 PARTITION OF ddl_dne FOR VALUES IN (2)`)
	e.run(`CREATE TABLE ddl_dne_c (r int, CONSTRAINT ddl_dne_c_r FOREIGN KEY (r) REFERENCES ddl_dne (id) NOT ENFORCED)`)
	e.insertRows("ddl_dne", "c1, c2", "(1, 'a')", "(2, 'b')")
	e.insertRows("ddl_dne_c", "c1", "(1)", "(3)")
	e.settle()
	pe := e.wantFail(`ALTER TABLE ddl_dne DETACH PARTITION ddl_dne1`, "23503", `removing partition "ddl_dne1" violates foreign key constraint "ddl_dne_c_r_1"`, "")
	if want := `Key (r)=(1) is still referenced from table "ddl_dne_c".`; pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
	e.run(`ALTER TABLE ddl_dne DETACH PARTITION ddl_dne2`)
	e.check(qw{`SELECT c1 FROM ` + e.phys("ddl_dne2"), "[[2]]"})
}

// TestDetachPartitionSelfKeyDeps: the foreign key that a tree has to itself, as the detached table has it, is on the columns of the table
// and references the root's: the dependencies on the columns that it references stay with the root.
func TestDetachPartitionSelfKeyDeps(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_dy (id int PRIMARY KEY, up int, CONSTRAINT ddl_dy_up FOREIGN KEY (up) REFERENCES ddl_dy (id)) PARTITION BY RANGE (id)`)
	e.run(`CREATE TABLE ddl_dy1 PARTITION OF ddl_dy FOR VALUES FROM (0) TO (10)`)
	e.run(`CREATE TABLE ddl_dy2 PARTITION OF ddl_dy FOR VALUES FROM (10) TO (20)`)
	e.run(`ALTER TABLE ddl_dy DETACH PARTITION ddl_dy2`)
	root, own := e.oidOf("ddl_dy"), e.oidOf("ddl_dy2")
	e.check(qw{`SELECT refobjid = ` + root + `, refobjsubid, deptype FROM pg_depend WHERE classid = 2606 AND objid = (SELECT oid FROM pg_constraint WHERE conname = 'ddl_dy_up' AND conrelid = ` + own + `) AND refclassid = 1259 ORDER BY refobjid = ` + root + `, refobjsubid, deptype`,
		"[[0 0 n] [0 2 a] [1 1 n]]"}) // the primary key index, the column of the table, the column of the root
}

// TestDetachConcurrentlyTree: the CHECK that CONCURRENTLY gives a partition that is partitioned is given to each partition below it, not
// local, as ADD CONSTRAINT does (ATAddCheckNNConstraint recurses).
func TestDetachConcurrentlyTree(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_dh (x int, y int) PARTITION BY LIST (x)`)
	e.run(`CREATE TABLE ddl_dh1 PARTITION OF ddl_dh FOR VALUES IN (1, 2) PARTITION BY LIST (y)`)
	e.run(`CREATE TABLE ddl_dh1a PARTITION OF ddl_dh1 FOR VALUES IN (1)`)
	e.run(`CREATE TABLE ddl_dh1b PARTITION OF ddl_dh1 FOR VALUES IN (2) PARTITION BY RANGE (y)`)
	e.run(`CREATE TABLE ddl_dh1b1 PARTITION OF ddl_dh1b FOR VALUES FROM (2) TO (3)`)
	e.run(`CREATE TABLE ddl_dh2 PARTITION OF ddl_dh FOR VALUES IN (3)`)
	e.run(`ALTER TABLE ddl_dh DETACH PARTITION ddl_dh1 CONCURRENTLY`)
	e.check(
		qw{`SELECT c.relname, conname, conislocal, coninhcount, connoinherit, convalidated FROM pg_constraint k JOIN pg_class c ON c.oid = conrelid WHERE c.relname LIKE 'ddl\_dh1%' ESCAPE '\' AND contype = 'c' ORDER BY 1`,
			"[[ddl_dh1 ddl_dh1_x_check 1 0 0 1] [ddl_dh1a ddl_dh1_x_check 0 1 0 1] [ddl_dh1b ddl_dh1_x_check 0 1 0 1] [ddl_dh1b1 ddl_dh1_x_check 0 1 0 1]]"},
		qw{`SELECT relname, relchecks FROM pg_class WHERE relname LIKE 'ddl\_dh1%' ESCAPE '\' AND relkind IN ('r', 'p') ORDER BY 1`,
			"[[ddl_dh1 1] [ddl_dh1a 1] [ddl_dh1b 1] [ddl_dh1b1 1]]"},
	)
}

// TestDetachPartitionAncestorIndexes: an index of a partitioned partition is an index of the partitions below it, and one of them that
// is detached from it keeps it, with those that the partitioned partition has from the tree's root, once each.
func TestDetachPartitionAncestorIndexes(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_dj (x int, y int, z int) PARTITION BY LIST (x)`)
	e.run(`CREATE TABLE ddl_dj1 PARTITION OF ddl_dj FOR VALUES IN (1, 2) PARTITION BY LIST (y)`)
	e.run(`CREATE TABLE ddl_dj1a PARTITION OF ddl_dj1 FOR VALUES IN (1)`)
	e.run(`CREATE TABLE ddl_dj1b PARTITION OF ddl_dj1 FOR VALUES IN (2)`)
	e.run(`CREATE INDEX ddl_dj1_z ON ddl_dj1 (z)`)
	e.run(`CREATE INDEX ddl_dj_y ON ddl_dj (y)`)
	e.insertRows("ddl_dj", "c1, c2, c3", "(1, 1, 9)", "(1, 2, 8)")
	e.run(`ALTER TABLE ddl_dj1 DETACH PARTITION ddl_dj1a`)
	idxs := `SELECT i.relname, i.relkind, i.relispartition FROM pg_index JOIN pg_class i ON i.oid = indexrelid WHERE indrelid = ` + e.oidOf("ddl_dj1a") + ` ORDER BY 1`
	e.check(qw{idxs, "[[ddl_dj1a_y_idx i 0] [ddl_dj1a_z_idx i 0]]"})
	// And in the SQLite table of the table: a row that the index would hold is found through it.
	if got := e.scalar(`SELECT count(*) FROM sqlite_schema WHERE type = 'index' AND tbl_name = '` + e.phys("ddl_dj1a") + `'`); got != "2" {
		t.Errorf("%s SQLite indexes on the detached table, want 2", got)
	}
}

// TestDetachPartitionKeyNumbers: the number in the name of the key that holds a detach back is that of the clone that PostgreSQL
// made of the foreign key for the partition: the partitions that the table had when the key was made in the order of the
// partition descriptor, depth first, the others in the order that they were made.
func TestDetachPartitionKeyNumbers(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_dq (id int PRIMARY KEY) PARTITION BY RANGE (id)`)
	e.run(`CREATE TABLE ddl_dq2 PARTITION OF ddl_dq FOR VALUES FROM (10) TO (20)`)
	e.run(`CREATE TABLE ddl_dq1 PARTITION OF ddl_dq FOR VALUES FROM (0) TO (10) PARTITION BY LIST (id)`)
	e.run(`CREATE TABLE ddl_dq1a PARTITION OF ddl_dq1 FOR VALUES IN (1)`)
	e.run(`CREATE TABLE ddl_dq_c (r int, CONSTRAINT ddl_dq_c_r FOREIGN KEY (r) REFERENCES ddl_dq (id))`)
	e.run(`CREATE TABLE ddl_dq3 PARTITION OF ddl_dq FOR VALUES FROM (20) TO (30)`)
	e.insertRows("ddl_dq", "c1", "(1)", "(11)", "(21)")
	e.insertRows("ddl_dq_c", "c1", "(1)", "(11)", "(21)")
	e.settle()
	// ddl_dq1, ddl_dq1a, ddl_dq2 in the order of the bounds; ddl_dq3 after the key.
	for _, c := range []struct{ part, name string }{{"ddl_dq1", "ddl_dq_c_r_1"}, {"ddl_dq2", "ddl_dq_c_r_3"}, {"ddl_dq3", "ddl_dq_c_r_4"}} {
		e.wantFail(`ALTER TABLE ddl_dq DETACH PARTITION `+c.part, "23503", `removing partition "`+c.part+`" violates foreign key constraint "`+c.name+`"`, "")
	}
	e.wantFail(`ALTER TABLE ddl_dq1 DETACH PARTITION ddl_dq1a`, "23503", `removing partition "ddl_dq1a" violates foreign key constraint "ddl_dq_c_r_2"`, "")
}
