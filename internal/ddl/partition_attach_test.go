package ddl

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
)

// qw is a query and the rows that it gives, as e.rows prints them.
type qw struct{ sql, want string }

func (e *env) check(cases ...qw) {
	e.t.Helper()
	for _, c := range cases {
		if got := fmt.Sprint(e.rows(c.sql)); got != c.want {
			e.t.Errorf("%s\n got  %s\n want %s", c.sql, got, c.want)
		}
	}
}

// sqlite runs a statement on the SQLite tables, which the catalog has no say in.
func (e *env) sqlite(sql string) {
	e.t.Helper()
	if _, err := e.x.Conn.Exec(context.Background(), sql); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

// oidOf is the pg_class OID of the table or index name.
func (e *env) oidOf(name string) string {
	return e.scalar(`SELECT oid FROM pg_class WHERE relname = ?`, name)
}

// TestAttachPartition: ALTER TABLE ... ATTACH PARTITION (ATExecAttachPartition, tablecmds.c:21000) of a table that has rows: the
// rows go to the SQLite table of the root, the table of the source goes, and the catalog rows are those that
// tests/golden/ddl/partition_attach.sql shows.
func TestAttachPartition(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_at (id int NOT NULL, v text, CONSTRAINT ddl_at_v CHECK (v <> 'x'), CONSTRAINT ddl_at_pos CHECK (id > 0)) PARTITION BY LIST (id)`)
	e.run(`CREATE TABLE ddl_at1 PARTITION OF ddl_at FOR VALUES IN (1)`)
	e.run(`CREATE TABLE ddl_ats (id int NOT NULL, v text, CONSTRAINT ddl_at_v CHECK (v <> 'x'), CONSTRAINT ddl_at_pos CHECK (id > 0), CONSTRAINT ddl_ats_own CHECK (v <> 'q'))`)
	e.insertRows("ddl_ats", "c1, c2", "(2, 'two')", "(3, 'three')")
	e.insertRows("ddl_at1", "c1, c2", "(1, 'one')")
	oldTable := e.phys("ddl_ats")
	root := e.phys("ddl_at")
	if oldTable == root {
		t.Fatalf("the source and the root have the table %s", root)
	}
	ats := e.oidOf("ddl_ats")

	e.run(`ALTER TABLE ddl_at ATTACH PARTITION ddl_ats FOR VALUES IN (2, 3)`)
	if got := e.rows(`SELECT name FROM sqlite_schema WHERE type = 'table' AND name = ?`, oldTable); len(got) != 0 {
		t.Errorf("SQLite table %s of the attached table is still there", oldTable)
	}
	if got := e.phys("ddl_ats"); got != root {
		t.Errorf("SQLite table of the partition %s, want that of the root %s", got, root)
	}
	e.check(
		qw{`SELECT c1, c2 FROM ` + root + ` ORDER BY c1`, "[[1 one] [2 two] [3 three]]"},
		qw{`SELECT relname, relispartition, relhassubclass, relchecks FROM pg_class WHERE relname IN ('ddl_at', 'ddl_ats') ORDER BY 1`, "[[ddl_at 0 1 2] [ddl_ats 1 0 3]]"},
		qw{`SELECT p.relname, inhseqno FROM pg_inherits JOIN pg_class p ON p.oid = inhparent WHERE inhrelid = ` + ats, "[[ddl_at 1]]"},
		qw{`SELECT attname, attnotnull, attislocal, attinhcount FROM pg_attribute WHERE attrelid = ` + ats + ` AND attnum > 0 ORDER BY attnum`, "[[id 1 0 1] [v 0 0 1]]"},
		qw{`SELECT conname, contype, conislocal, coninhcount FROM pg_constraint WHERE conrelid = ` + ats + ` ORDER BY conname`,
			"[[ddl_at_pos c 0 1] [ddl_at_v c 0 1] [ddl_ats_id_not_null n 0 1] [ddl_ats_own c 1 0]]"},
		qw{`SELECT deptype, r.relname FROM pg_depend d JOIN pg_class r ON r.oid = d.refobjid WHERE d.classid = 1259 AND d.refclassid = 1259 AND d.objid = ` + ats, "[[a ddl_at]]"},
	)
	cl := e.class("ddl_ats")
	if !cl.IsPartition || cl.PartBound == "" || cl.Parent != e.class("ddl_at").OID || cl.Root != cl.Parent {
		t.Errorf("class of the partition: partition %v, bound %q, parent %d, root %d", cl.IsPartition, cl.PartBound, cl.Parent, cl.Root)
	}

	// The root's table routes by the bound of the new partition, and checks the partition's own CHECK for its rows.
	exec := func(sql string) error { _, err := e.x.Conn.Exec(context.Background(), sql); return err }
	if err := exec(`INSERT INTO ` + root + ` (c1, c2) VALUES (4, 'four')`); err == nil {
		t.Errorf("the root takes a row that no partition has")
	}
	if err := exec(`INSERT INTO ` + root + ` (c1, c2) VALUES (2, 'q')`); err == nil {
		t.Errorf("the root takes a row that the CHECK of the partition refuses")
	}
	if err := exec(`INSERT INTO ` + root + ` (c1, c2) VALUES (1, 'q')`); err != nil {
		t.Errorf("the CHECK of the partition holds for the rows of another one: %v", err)
	}
	if err := exec(`INSERT INTO ` + root + ` (c1, c2) VALUES (3, 'x')`); err == nil {
		t.Errorf("the root takes a row that the inherited CHECK refuses")
	}
}

// TestAttachPartitionErrors: the checks of ATExecAttachPartition and CreateInheritance, in PostgreSQL's order, with its
// codes, messages and positions.
func TestAttachPartitionErrors(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.withTemp()
	e.run(`CREATE TABLE ddl_ae (a int, b text, CONSTRAINT ddl_ae_b CHECK (b <> '')) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_ae1 PARTITION OF ddl_ae FOR VALUES IN (1)`)
	e.run(`CREATE TABLE ddl_ae_plain (a int, b text)`)
	e.run(`CREATE TABLE ddl_ae_src (a int, b text, CONSTRAINT ddl_ae_b CHECK (b <> ''))`)
	e.run(`CREATE VIEW ddl_ae_view AS SELECT 1 AS a, 'x'::text AS b`)
	e.run(`CREATE SEQUENCE ddl_ae_seq`)
	e.run(`CREATE TABLE ddl_ae_sub PARTITION OF ddl_ae FOR VALUES IN (5) PARTITION BY LIST (a)`)
	e.run(`CREATE TEMP TABLE ddl_ae_tmp (a int, b text, CONSTRAINT ddl_ae_b CHECK (b <> ''))`)
	e.settle()

	// The relations.
	for _, c := range []struct{ sql, rel, kind string }{
		{`ALTER TABLE ddl_ae_plain ATTACH PARTITION ddl_ae_src FOR VALUES IN (2)`, "ddl_ae_plain", "tables"},
		{`ALTER TABLE ddl_ae_view ATTACH PARTITION ddl_ae_src FOR VALUES IN (2)`, "ddl_ae_view", "views"},
		{`ALTER TABLE ddl_ae ATTACH PARTITION ddl_ae_view FOR VALUES IN (2)`, "ddl_ae_view", "views"},
		{`ALTER TABLE ddl_ae ATTACH PARTITION ddl_ae_seq FOR VALUES IN (2)`, "ddl_ae_seq", "sequences"},
	} {
		pe := e.wantFail(c.sql, "42809", `ALTER action ATTACH PARTITION cannot be performed on relation "`+c.rel+`"`, "")
		if want := "This operation is not supported for " + c.kind + "."; pe.Detail != want {
			t.Errorf("%s: detail %q, want %q", c.sql, pe.Detail, want)
		}
	}
	e.wantFail(`ALTER TABLE ddl_ae ATTACH PARTITION ddl_ae_nosuch FOR VALUES IN (2)`, "42P01", `relation "ddl_ae_nosuch" does not exist`, "")
	e.wantFail(`ALTER TABLE ddl_ae ATTACH PARTITION ddl_ae1 FOR VALUES IN (2)`, "42809", `"ddl_ae1" is already a partition`, "")
	pe := e.wantFail(`ALTER TABLE ddl_ae ATTACH PARTITION ddl_ae FOR VALUES IN (2)`, "42P07", "circular inheritance not allowed", "")
	if pe.Detail != `"ddl_ae" is already a child of "ddl_ae".` {
		t.Errorf("circular: detail %q", pe.Detail)
	}
	pe = e.wantFail(`ALTER TABLE ddl_ae_sub ATTACH PARTITION ddl_ae FOR VALUES IN (9)`, "42P07", "circular inheritance not allowed", "")
	if pe.Detail != `"ddl_ae_sub" is already a child of "ddl_ae".` {
		t.Errorf("circular: detail %q", pe.Detail)
	}
	e.wantFail(`ALTER TABLE ddl_ae ATTACH PARTITION ddl_ae_tmp FOR VALUES IN (7)`, "42809", `cannot attach a temporary relation as partition of permanent relation "ddl_ae"`, "")

	// The bound comes before the table is looked up, and is checked against the partitions.
	e.wantFail(`ALTER TABLE ddl_ae ATTACH PARTITION ddl_ae_nosuch FOR VALUES FROM (1) TO (2)`, "42P16", "invalid bound specification for a list partition", "FROM")
	e.wantFail(`ALTER TABLE ddl_ae ATTACH PARTITION ddl_ae_src FOR VALUES IN (1)`, "42P17", `partition "ddl_ae_src" would overlap partition "ddl_ae1"`, "1)")
	e.wantFail(`ALTER TABLE ddl_ae ATTACH PARTITION ddl_ae_src FOR VALUES IN ('x')`, "22P02", `invalid input syntax for type integer: "x"`, "'x'")

	// The columns.
	e.run(`CREATE TABLE ddl_ae_c1 (a int, b text, extra int, CONSTRAINT ddl_ae_b CHECK (b <> ''))`)
	e.run(`CREATE TABLE ddl_ae_c2 (a int, CONSTRAINT ddl_ae_b CHECK (true))`)
	e.run(`CREATE TABLE ddl_ae_c3 (a int, b varchar, CONSTRAINT ddl_ae_b CHECK (b <> ''))`)
	e.run(`CREATE TABLE ddl_ae_c4 (a bigint, b text, CONSTRAINT ddl_ae_b CHECK (b <> ''))`)
	e.run(`CREATE TABLE ddl_ae_c5 (a int, b text COLLATE "C", CONSTRAINT ddl_ae_b CHECK (b <> ''))`)
	e.run(`CREATE TABLE ddl_ae_c6 (a int, b text GENERATED ALWAYS AS ('x') STORED, CONSTRAINT ddl_ae_b CHECK (b <> ''))`)
	e.run(`CREATE TABLE ddl_ae_c7 (a int GENERATED ALWAYS AS IDENTITY, b text, CONSTRAINT ddl_ae_b CHECK (b <> ''))`)
	e.settle()
	for _, c := range []struct{ table, code, msg, detail string }{
		{"ddl_ae_c1", "42804", `table "ddl_ae_c1" contains column "extra" not found in parent "ddl_ae"`, "The new partition may contain only the columns present in parent."},
		{"ddl_ae_c2", "42804", `child table is missing column "b"`, ""},
		{"ddl_ae_c3", "42804", `child table "ddl_ae_c3" has different type for column "b"`, ""},
		{"ddl_ae_c4", "42804", `child table "ddl_ae_c4" has different type for column "a"`, ""},
		{"ddl_ae_c5", "42P21", `child table "ddl_ae_c5" has different collation for column "b"`, ""},
		{"ddl_ae_c6", "42804", `column "b" in child table must not be a generated column`, ""},
		{"ddl_ae_c7", "55000", `table "ddl_ae_c7" being attached contains an identity column "a"`, "The new partition may not contain an identity column."},
	} {
		pe := e.wantFail(`ALTER TABLE ddl_ae ATTACH PARTITION `+c.table+` FOR VALUES IN (2)`, c.code, c.msg, "")
		if pe.Detail != c.detail {
			t.Errorf("%s: detail %q, want %q", c.table, pe.Detail, c.detail)
		}
	}

	// The NOT NULL and the CHECK that the partitioned table has.
	e.run(`CREATE TABLE ddl_an (id int NOT NULL, v text, CONSTRAINT ddl_an_v CHECK (v <> 'x'), CONSTRAINT ddl_an_pos CHECK (id > 0)) PARTITION BY LIST (id)`)
	e.run(`CREATE TABLE ddl_an_s1 (id int, v text, CONSTRAINT ddl_an_v CHECK (v <> 'x'), CONSTRAINT ddl_an_pos CHECK (id > 0))`)
	e.run(`CREATE TABLE ddl_an_s2 (id int NOT NULL, v text, CONSTRAINT ddl_an_pos CHECK (id > 0))`)
	e.run(`CREATE TABLE ddl_an_s3 (id int NOT NULL, v text, CONSTRAINT ddl_an_v CHECK (v <> 'y'), CONSTRAINT ddl_an_pos CHECK (id > 0))`)
	e.run(`CREATE TABLE ddl_an_s4 (id int NOT NULL, v text, CONSTRAINT ddl_an_v CHECK (v <> 'x') NO INHERIT, CONSTRAINT ddl_an_pos CHECK (id > 0))`)
	e.run(`CREATE TABLE ddl_an_s5 (id int NOT NULL, v text, CONSTRAINT ddl_an_v CHECK (v <> 'x'), CONSTRAINT ddl_an_pos CHECK (id > 0))`)
	e.run(`ALTER TABLE ddl_an_s5 DROP CONSTRAINT ddl_an_v`)
	e.run(`ALTER TABLE ddl_an_s5 ADD CONSTRAINT ddl_an_v CHECK (v <> 'x') NOT VALID`)
	e.settle()
	for _, c := range []struct{ table, code, msg string }{
		{"ddl_an_s1", "42804", `column "id" in child table "ddl_an_s1" must be marked NOT NULL`},
		{"ddl_an_s2", "42804", `child table is missing constraint "ddl_an_v"`},
		{"ddl_an_s3", "42804", `child table "ddl_an_s3" has different definition for check constraint "ddl_an_v"`},
		{"ddl_an_s4", "42P17", `constraint "ddl_an_v" conflicts with non-inherited constraint on child table "ddl_an_s4"`},
		{"ddl_an_s5", "42P17", `constraint "ddl_an_v" conflicts with NOT VALID constraint on child table "ddl_an_s5"`},
	} {
		e.wantFail(`ALTER TABLE ddl_an ATTACH PARTITION `+c.table+` FOR VALUES IN (1)`, c.code, c.msg, "")
	}
}

// TestAttachPartitionBounds: the rows of the source are tested against the partition constraint, which a partition of a
// partition and the default partition change, and the rows of the default partition against what the new bound takes.
func TestAttachPartitionBounds(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_ab (a int, b text) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_ab1 PARTITION OF ddl_ab FOR VALUES IN (1)`)
	e.run(`CREATE TABLE ddl_abs (a int, b text)`)
	e.insertRows("ddl_abs", "c1, c2", "(2, 'two')", "(3, 'three')", "(NULL, 'none')")
	e.settle()
	e.wantFail(`ALTER TABLE ddl_ab ATTACH PARTITION ddl_abs FOR VALUES IN (2)`, "23514", `partition constraint of relation "ddl_abs" is violated by some row`, "")
	e.sqlite(`DELETE FROM ` + e.phys("ddl_abs") + ` WHERE c1 = 3`)
	e.settle()
	e.wantFail(`ALTER TABLE ddl_ab ATTACH PARTITION ddl_abs FOR VALUES IN (2)`, "23514", `partition constraint of relation "ddl_abs" is violated by some row`, "")
	e.sqlite(`DELETE FROM ` + e.phys("ddl_abs") + ` WHERE c1 IS NULL`)
	e.run(`ALTER TABLE ddl_ab ATTACH PARTITION ddl_abs FOR VALUES IN (2)`)
	e.check(qw{`SELECT c1, c2 FROM ` + e.phys("ddl_ab") + ` ORDER BY c1`, "[[2 two]]"})

	// A default partition: the new bound must not take a row that is in it, and a table that becomes it must hold the rest.
	e.run(`CREATE TABLE ddl_ad (a int, b text) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_ad1 PARTITION OF ddl_ad FOR VALUES IN (1, 2)`)
	e.run(`CREATE TABLE ddl_add PARTITION OF ddl_ad DEFAULT`)
	e.insertRows("ddl_ad", "c1, c2", "(3, 'x')", "(4, 'y')")
	e.run(`CREATE TABLE ddl_ad3 (a int, b text)`)
	e.insertRows("ddl_ad3", "c1, c2", "(3, 'z')")
	e.settle()
	e.wantFail(`ALTER TABLE ddl_ad ATTACH PARTITION ddl_ad3 FOR VALUES IN (3)`, "23514", `updated partition constraint for default partition "ddl_add" would be violated by some row`, "")
	e.sqlite(`DELETE FROM ` + e.phys("ddl_ad") + ` WHERE c1 = 3`)
	e.run(`ALTER TABLE ddl_ad ATTACH PARTITION ddl_ad3 FOR VALUES IN (3)`)
	e.check(qw{`SELECT c1, c2 FROM ` + e.phys("ddl_ad") + ` ORDER BY c1`, "[[3 z] [4 y]]"})
	e.run(`CREATE TABLE ddl_adx (a int, b text)`)
	e.settle()
	e.wantFail(`ALTER TABLE ddl_ad ATTACH PARTITION ddl_adx DEFAULT`, "42P17", `partition "ddl_adx" conflicts with existing default partition "ddl_add"`, "DEFAULT")

	e.run(`CREATE TABLE ddl_an (a int, b text) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_an1 PARTITION OF ddl_an FOR VALUES IN (1)`)
	e.run(`CREATE TABLE ddl_and (a int, b text)`)
	e.insertRows("ddl_and", "c1, c2", "(1, 'q')", "(2, 'r')")
	e.settle()
	e.wantFail(`ALTER TABLE ddl_an ATTACH PARTITION ddl_and DEFAULT`, "23514", `partition constraint of relation "ddl_and" is violated by some row`, "")
	e.sqlite(`DELETE FROM ` + e.phys("ddl_and") + ` WHERE c1 = 1`)
	e.run(`ALTER TABLE ddl_an ATTACH PARTITION ddl_and DEFAULT`)
	e.check(qw{`SELECT partdefid = ` + e.oidOf("ddl_and") + ` FROM pg_partitioned_table WHERE partrelid = ` + e.oidOf("ddl_an"), "[[1]]"})
}

// TestAttachPartitionTree: a partitioned table becomes a partition, with its own partitions below it, in the one SQLite
// table of the root: its rows are tested for each leaf, and the leaf that has a row that is out of the bound is named.
func TestAttachPartitionTree(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_ar (k int, s text, v int) PARTITION BY RANGE (k)`)
	e.run(`CREATE TABLE ddl_ar_lo PARTITION OF ddl_ar FOR VALUES FROM (0) TO (10)`)
	e.run(`CREATE TABLE ddl_ps (k int, s text, v int) PARTITION BY LIST (s)`)
	e.run(`CREATE TABLE ddl_ps_a PARTITION OF ddl_ps FOR VALUES IN ('a')`)
	e.run(`CREATE TABLE ddl_ps_bc PARTITION OF ddl_ps FOR VALUES IN ('b', 'c')`)
	e.run(`CREATE TABLE ddl_ps_d PARTITION OF ddl_ps DEFAULT`)
	e.insertRows("ddl_ps", "c1, c2, c3", "(11, 'a', 1)", "(12, 'b', 2)", "(19, 'c', 3)", "(15, 'z', 4)", "(25, 'a', 5)")
	e.settle()
	e.wantFail(`ALTER TABLE ddl_ar ATTACH PARTITION ddl_ps FOR VALUES FROM (10) TO (20)`, "23514", `partition constraint of relation "ddl_ps_a" is violated by some row`, "")
	e.wantFail(`ALTER TABLE ddl_ar ATTACH PARTITION ddl_ps FOR VALUES FROM (10) TO (10)`, "42P17", `empty range bound specified for partition "ddl_ps"`, "10)")
	e.wantFail(`ALTER TABLE ddl_ar ATTACH PARTITION ddl_ps FOR VALUES FROM (5) TO (20)`, "42P17", `partition "ddl_ps" would overlap partition "ddl_ar_lo"`, "5)")
	e.sqlite(`DELETE FROM ` + e.phys("ddl_ps") + ` WHERE c1 = 25`)
	tables := []string{e.phys("ddl_ps"), e.phys("ddl_ps_a")}
	e.run(`ALTER TABLE ddl_ar ATTACH PARTITION ddl_ps FOR VALUES FROM (10) TO (20)`)
	root := e.phys("ddl_ar")
	for _, name := range []string{"ddl_ps", "ddl_ps_a", "ddl_ps_bc", "ddl_ps_d"} {
		if got := e.phys(name); got != root {
			t.Errorf("SQLite table of %s is %s, want %s", name, got, root)
		}
	}
	if tables[0] == root || len(e.rows(`SELECT name FROM sqlite_schema WHERE type = 'table' AND name = ?`, tables[0])) != 0 {
		t.Errorf("SQLite table %s of the attached table is still there", tables[0])
	}
	e.check(
		qw{`SELECT c1, c2, c3 FROM ` + root + ` ORDER BY c1`, "[[11 a 1] [12 b 2] [15 z 4] [19 c 3]]"},
		qw{`SELECT c.relname, p.relname, c.relkind FROM pg_inherits JOIN pg_class c ON c.oid = inhrelid JOIN pg_class p ON p.oid = inhparent WHERE c.relname LIKE 'ddl\_p%' ESCAPE '\' ORDER BY 1`,
			"[[ddl_ps ddl_ar p] [ddl_ps_a ddl_ps r] [ddl_ps_bc ddl_ps r] [ddl_ps_d ddl_ps r]]"},
		qw{`SELECT c.relname, attislocal, attinhcount FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid WHERE c.relname IN ('ddl_ps', 'ddl_ps_a') AND attnum = 1 ORDER BY 1`,
			"[[ddl_ps 0 1] [ddl_ps_a 0 1]]"},
	)
	// The rows are routed through both levels, and the SQLite table refuses the rest.
	exec := func(sql string) error { _, err := e.x.Conn.Exec(context.Background(), sql); return err }
	for sql, ok := range map[string]bool{
		`INSERT INTO ` + root + ` (c1, c2) VALUES (13, 'b')`: true,
		`INSERT INTO ` + root + ` (c1, c2) VALUES (14, 'q')`: true,
		`INSERT INTO ` + root + ` (c1, c2) VALUES (3, 'a')`:  true,
		`INSERT INTO ` + root + ` (c1, c2) VALUES (20, 'a')`: false,
	} {
		if err := exec(sql); (err == nil) != ok {
			t.Errorf("%s: %v", sql, err)
		}
	}
}

// TestAttachPartitionIndexes: an index of the partitioned table that the source has a matching one of is attached to it
// (AttachPartitionEnsureIndexes, tablecmds.c:21323; IndexSetParentIndex and ConstraintSetParentConstraint), and a unique
// index that it has none for is 0A000, as is one of the source that the partitioned table has none for.
func TestAttachPartitionIndexes(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_ax (id int, k int, v int, PRIMARY KEY (id, k)) PARTITION BY RANGE (k)`)
	e.run(`CREATE INDEX ddl_ax_v ON ddl_ax (v)`)
	e.run(`CREATE TABLE ddl_ax1 (id int NOT NULL, k int NOT NULL, v int, PRIMARY KEY (id, k))`)
	e.run(`CREATE INDEX ddl_ax1_v ON ddl_ax1 (v)`)
	e.run(`CREATE INDEX ddl_ax1_extra ON ddl_ax1 (id, v)`)
	e.insertRows("ddl_ax1", "c1, c2, c3", "(1, 1, 10)", "(2, 2, 20)")
	e.run(`ALTER TABLE ddl_ax ATTACH PARTITION ddl_ax1 FOR VALUES FROM (0) TO (10)`)
	ax1 := e.oidOf("ddl_ax1")
	e.check(
		qw{`SELECT c1, c2, c3 FROM ` + e.phys("ddl_ax") + ` ORDER BY c1`, "[[1 1 10] [2 2 20]]"},
		qw{`SELECT i.relname, i.relispartition, i.relkind, p.relname FROM pg_class i LEFT JOIN pg_inherits h ON h.inhrelid = i.oid LEFT JOIN pg_class p ON p.oid = h.inhparent
			WHERE i.oid IN (SELECT indexrelid FROM pg_index WHERE indrelid = ` + ax1 + `) ORDER BY 1`,
			"[[ddl_ax1_extra 0 i <nil>] [ddl_ax1_pkey 1 i ddl_ax_pkey] [ddl_ax1_v 1 i ddl_ax_v]]"},
		qw{`SELECT inhseqno FROM pg_inherits WHERE inhrelid = ` + e.oidOf("ddl_ax1_v"), "[[1]]"},
		qw{`SELECT relname, relhassubclass FROM pg_class WHERE relname IN ('ddl_ax_pkey', 'ddl_ax_v') ORDER BY 1`, "[[ddl_ax_pkey 1] [ddl_ax_v 1]]"},
		qw{`SELECT conname, conislocal, coninhcount, conparentid = (SELECT oid FROM pg_constraint WHERE conname = 'ddl_ax_pkey') FROM pg_constraint WHERE conrelid = ` + ax1 + ` AND contype = 'p'`,
			"[[ddl_ax1_pkey 0 1 1]]"},
	)
	idx := func(name string) catalog.ObjectAddress {
		var oid uint32
		fmt.Sscan(e.oidOf(name), &oid)
		return catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: oid}
	}
	if got, want := e.depList(idx("ddl_ax1_v")), []string{"P:ddl_ax_v.0", "S:ddl_ax1.0", "a:ddl_ax1.3"}; !slices.Equal(got, want) {
		t.Errorf("dependencies of the attached index %v, want %v", got, want)
	}
	if got, want := e.depList(idx("ddl_ax1_extra")), []string{"a:ddl_ax1.1", "a:ddl_ax1.3"}; !slices.Equal(got, want) {
		t.Errorf("dependencies of the other index %v, want %v", got, want)
	}
	e.settle()
	e.fails(`DROP INDEX ddl_ax1_v`, "2BP01", "cannot drop index ddl_ax1_v because index ddl_ax_v requires it")
	e.fails(`DROP INDEX ddl_ax1_pkey`, "2BP01", "cannot drop index ddl_ax1_pkey because index ddl_ax_pkey requires it")
	e.fails(`ALTER TABLE ddl_ax1 DROP CONSTRAINT ddl_ax1_pkey`, "42P16", `cannot drop inherited constraint "ddl_ax1_pkey" of relation "ddl_ax1"`)
	e.run(`DROP INDEX ddl_ax1_extra`)
	// Dropping the partitioned table takes the partition and the rows of pg_inherits of its indexes.
	e.run(`DROP TABLE ddl_ax`)
	e.check(qw{`SELECT count(*) FROM pg_inherits`, "[[0]]"}, qw{`SELECT count(*) FROM pg_depend WHERE deptype IN ('P', 'S')`, "[[0]]"})

	// A unique index of the source that no index of the partitioned table matches is 0A000 (D7).
	e.run(`CREATE TABLE ddl_au (a int, b int) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_au1 (a int, b int)`)
	e.run(`CREATE UNIQUE INDEX ddl_au1_b ON ddl_au1 (b)`)
	e.settle()
	e.wantFail(`ALTER TABLE ddl_au ATTACH PARTITION ddl_au1 FOR VALUES IN (1)`, "0A000", "ATTACH PARTITION of a table with a unique index or constraint that the partitioned table has no matching index for is not supported in pqlite yet", "")
	// An index of the partitioned table that the source lacks is not cloned (a known difference), and its rows are checked by the root's.
	e.run(`CREATE TABLE ddl_av (id int, k int, PRIMARY KEY (id, k)) PARTITION BY LIST (k)`)
	e.run(`CREATE TABLE ddl_av1 (id int NOT NULL, k int NOT NULL)`)
	e.insertRows("ddl_av1", "c1, c2", "(1, 1)", "(1, 1)")
	e.settle()
	// PostgreSQL builds the primary key on the source and says "could not create unique index"; the one of the root's SQLite
	// table gives SQLite's own error, and nothing is attached.
	if _, err := e.exec(`ALTER TABLE ddl_av ATTACH PARTITION ddl_av1 FOR VALUES IN (1)`); err == nil || !strings.Contains(strings.ToLower(err.Error()), "unique") {
		t.Errorf("duplicate rows for an index that the source lacks: %v", err)
	}
	e.end("ROLLBACK")
	e.begin()

	// The key of a partitioned source must be in the unique indexes of the tree (R5).
	e.run(`CREATE TABLE ddl_ak (a int NOT NULL, b int NOT NULL, c int, PRIMARY KEY (a, b)) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_ak_p (a int NOT NULL, b int NOT NULL, c int) PARTITION BY LIST (c)`)
	e.run(`CREATE TABLE ddl_ak_q (a int NOT NULL, b int NOT NULL, c int) PARTITION BY LIST (b)`)
	e.run(`CREATE TABLE ddl_ak_n (a int, b int, c int)`)
	e.settle()
	pe := e.wantFail(`ALTER TABLE ddl_ak ATTACH PARTITION ddl_ak_p FOR VALUES IN (1)`, "0A000", "unique constraint on partitioned table must include all partitioning columns", "")
	if want := `PRIMARY KEY constraint on table "ddl_ak_p" lacks column "c" which is part of the partition key.`; pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
	e.run(`ALTER TABLE ddl_ak ATTACH PARTITION ddl_ak_q FOR VALUES IN (1)`)
	e.settle()
	e.wantFail(`ALTER TABLE ddl_ak ATTACH PARTITION ddl_ak_n FOR VALUES IN (2)`, "42804", `column "a" in child table "ddl_ak_n" must be marked NOT NULL`, "")
}

// TestAttachPartitionKeys: the foreign keys of the partitioned table, which the rows of the source must satisfy, and what
// pqlite leaves out: a table that a foreign key references and one that has foreign keys of its own.
func TestAttachPartitionKeys(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_fref (id int PRIMARY KEY)`)
	e.insertRows("ddl_fref", "c1", "(1)", "(2)")
	e.run(`CREATE TABLE ddl_fk (id int, k int, r int, CONSTRAINT ddl_fk_r_fkey FOREIGN KEY (r) REFERENCES ddl_fref (id)) PARTITION BY RANGE (k)`)
	e.run(`CREATE TABLE ddl_f1 (id int, k int, r int)`)
	e.insertRows("ddl_f1", "c1, c2, c3", "(1, 1, 1)", "(2, 2, 9)", "(3, 3, NULL)")
	e.settle()
	pe := e.wantFail(`ALTER TABLE ddl_fk ATTACH PARTITION ddl_f1 FOR VALUES FROM (0) TO (10)`, "23503", `insert or update on table "ddl_f1" violates foreign key constraint "ddl_fk_r_fkey"`, "")
	if want := `Key (r)=(9) is not present in table "ddl_fref".`; pe.Detail != want || pe.Table != "ddl_f1" || pe.Constraint != "ddl_fk_r_fkey" {
		t.Errorf("detail %q, table %q, constraint %q", pe.Detail, pe.Table, pe.Constraint)
	}
	e.sqlite(`DELETE FROM ` + e.phys("ddl_f1") + ` WHERE c3 = 9`)
	e.run(`ALTER TABLE ddl_fk ATTACH PARTITION ddl_f1 FOR VALUES FROM (0) TO (10)`)
	e.check(qw{`SELECT c1, c2, c3 FROM ` + e.phys("ddl_fk") + ` ORDER BY c1`, "[[1 1 1] [3 3 <nil>]]"})

	// The name of the key in the error is the one that PostgreSQL gives the key it adds to the partition.
	e.run(`CREATE TABLE ddl_f2 (id int, k int, r int, CONSTRAINT ddl_fk_r_fkey CHECK (r > 0))`)
	e.insertRows("ddl_f2", "c1, c2, c3", "(1, 11, 8)")
	e.settle()
	e.wantFail(`ALTER TABLE ddl_fk ATTACH PARTITION ddl_f2 FOR VALUES FROM (10) TO (20)`, "23503", `insert or update on table "ddl_f2" violates foreign key constraint "ddl_fk_r_fkey_1"`, "")

	// A foreign key of the partitioned table to the source (tablecmds.c:12111).
	e.run(`CREATE TABLE ddl_ft (id int PRIMARY KEY, k int, r int)`)
	e.run(`CREATE TABLE ddl_fu (id int, k int, r int REFERENCES ddl_ft (id)) PARTITION BY RANGE (k)`)
	e.settle()
	e.wantFail(`ALTER TABLE ddl_fu ATTACH PARTITION ddl_ft FOR VALUES FROM (0) TO (10)`, "0A000", `cannot attach table "ddl_ft" as a partition because it is referenced by foreign key "ddl_fu_r_fkey"`, "")

	// A table that a foreign key of another table references would keep its rows in PostgreSQL; pqlite has no table to keep
	// them in, and refuses (R1).
	e.run(`CREATE TABLE ddl_tgt (id int, k int, r int, PRIMARY KEY (id, k))`)
	e.run(`CREATE TABLE ddl_chd (id int, t int, tk int, FOREIGN KEY (t, tk) REFERENCES ddl_tgt (id, k) ON DELETE CASCADE)`)
	e.insertRows("ddl_tgt", "c1, c2, c3", "(1, 1, 1)")
	e.insertRows("ddl_chd", "c1, c2, c3", "(1, 1, 1)")
	e.run(`CREATE TABLE ddl_pp (id int, k int, r int, PRIMARY KEY (id, k)) PARTITION BY RANGE (k)`)
	e.settle()
	e.wantFail(`ALTER TABLE ddl_pp ATTACH PARTITION ddl_tgt FOR VALUES FROM (0) TO (10)`, "0A000", "ATTACH PARTITION of a table that a foreign key references is not supported in pqlite yet", "")
	e.check(qw{`SELECT count(*) FROM ` + e.phys("ddl_chd"), "[[1]]"}, qw{`SELECT count(*) FROM ` + e.phys("ddl_tgt"), "[[1]]"})

	// A foreign key of the source (D7).
	e.run(`CREATE TABLE ddl_fs (id int, k int, r int REFERENCES ddl_fref (id))`)
	e.run(`CREATE TABLE ddl_fq (id int, k int, r int) PARTITION BY RANGE (k)`)
	e.settle()
	e.wantFail(`ALTER TABLE ddl_fq ATTACH PARTITION ddl_fs FOR VALUES FROM (0) TO (10)`, "0A000", "ATTACH PARTITION of a table that has foreign keys is not supported in pqlite yet", "")
}

// TestAttachPartitionRefused: what pqlite leaves out of ATTACH PARTITION is 0A000, and nothing has changed.
func TestAttachPartitionRefused(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_rf (a int, b text, g int GENERATED ALWAYS AS (a * 2) STORED) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_rf_order (b text, a int, g int GENERATED ALWAYS AS (a * 2) STORED)`)
	e.run(`CREATE TABLE ddl_rf_gen (a int, b text, g int GENERATED ALWAYS AS (a * 3) STORED)`)
	e.run(`CREATE TABLE ddl_rf_ok (a int, b text, g int GENERATED ALWAYS AS (a * 2) STORED)`)
	e.run(`CREATE TABLE ddl_rf_nv (a int, b text, g int GENERATED ALWAYS AS (a * 2) STORED)`)
	e.run(`ALTER TABLE ddl_rf_nv ADD CONSTRAINT ddl_rf_nv_c CHECK (a < 100) NOT VALID`)
	e.insertRows("ddl_rf_ok", "c1, c2", "(1, 'one')")
	e.settle()
	e.wantFail(`ALTER TABLE ddl_rf ATTACH PARTITION ddl_rf_order FOR VALUES IN (1)`, "0A000", "ATTACH PARTITION of a table whose columns are not in the order of those of the partitioned table is not supported in pqlite yet", "")
	e.wantFail(`ALTER TABLE ddl_rf ATTACH PARTITION ddl_rf_gen FOR VALUES IN (1)`, "0A000", "ATTACH PARTITION of a table whose generated column has another expression than the partitioned table's is not supported in pqlite yet", "")
	e.wantFail(`ALTER TABLE ddl_rf ATTACH PARTITION ddl_rf_nv FOR VALUES IN (1)`, "0A000", "ATTACH PARTITION of a table with a NOT VALID constraint is not supported in pqlite yet", "")
	if n := e.scalar(`SELECT count(*) FROM pg_inherits`); n != "0" {
		t.Errorf("%s rows of pg_inherits after the refusals", n)
	}
	// A generated column is computed again in the SQLite table of the root.
	e.run(`ALTER TABLE ddl_rf ATTACH PARTITION ddl_rf_ok FOR VALUES IN (1)`)
	e.check(qw{`SELECT c1, c2, c3 FROM ` + e.phys("ddl_rf"), "[[1 one 2]]"})
	if got := e.schemaText("ddl_rf"); !strings.Contains(got, "GENERATED ALWAYS AS") {
		t.Errorf("SQLite table %s", got)
	}
}

// TestAttachPartitionSlots: a partition has a slot for each column of the partitioned table, a dropped one too, since the
// tree is one SQLite table that names a column by its number. A table with fewer slots is given dropped columns up to
// those of the partitioned table, as a partition made of it would have them; one with more is 0A000.
func TestAttachPartitionSlots(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_sl (a int, b text, z int) PARTITION BY LIST (a)`)
	e.run(`ALTER TABLE ddl_sl DROP COLUMN z`)
	e.run(`CREATE TABLE ddl_sl_s (a int, b text)`)
	e.insertRows("ddl_sl_s", "c1, c2", "(1, 'one')")
	e.run(`ALTER TABLE ddl_sl ATTACH PARTITION ddl_sl_s FOR VALUES IN (1)`)
	slots := `SELECT attnum, attisdropped, attislocal, attinhcount FROM pg_attribute WHERE attrelid = ` + e.oidOf("ddl_sl_s") + ` AND attnum > 0 ORDER BY attnum`
	e.check(
		qw{slots, "[[1 0 0 1] [2 0 0 1] [3 1 0 1]]"},
		qw{`SELECT relnatts FROM pg_class WHERE relname = 'ddl_sl_s'`, "[[3]]"},
	)
	e.run(`ALTER TABLE ddl_sl ADD COLUMN w int DEFAULT 7`)
	e.check(
		qw{`SELECT attnum, attname, attisdropped FROM pg_attribute WHERE attrelid = ` + e.oidOf("ddl_sl_s") + ` AND attnum > 0 ORDER BY attnum`, "[[1 a 0] [2 b 0] [3 ........pg.dropped.3........ 1] [4 w 0]]"},
		qw{`SELECT relnatts FROM pg_class WHERE relname = 'ddl_sl_s'`, "[[4]]"},
	)

	// A partitioned table that is attached gives each table of its tree the slots.
	e.run(`CREATE TABLE ddl_sl3 (a int, b text) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_sl3_s (a int, b text) PARTITION BY LIST (b)`)
	e.run(`CREATE TABLE ddl_sl3_s1 PARTITION OF ddl_sl3_s FOR VALUES IN ('x')`)
	e.run(`ALTER TABLE ddl_sl3 ADD COLUMN c int`)
	e.run(`ALTER TABLE ddl_sl3 DROP COLUMN c`)
	e.run(`ALTER TABLE ddl_sl3 ATTACH PARTITION ddl_sl3_s FOR VALUES IN (1)`)
	for _, name := range []string{"ddl_sl3_s", "ddl_sl3_s1"} {
		e.check(qw{`SELECT attnum, attisdropped FROM pg_attribute WHERE attrelid = ` + e.oidOf(name) + ` AND attnum > 0 ORDER BY attnum`, "[[1 0] [2 0] [3 1]]"})
	}
	e.run(`ALTER TABLE ddl_sl3 ADD COLUMN d int`)
	for _, name := range []string{"ddl_sl3_s", "ddl_sl3_s1"} {
		e.check(qw{`SELECT attnum, attname FROM pg_attribute WHERE attrelid = ` + e.oidOf(name) + ` AND attnum = 4`, "[[4 d]]"})
	}

	// A table with a dropped slot beyond the columns of the partitioned table.
	e.run(`CREATE TABLE ddl_sl4 (a int, b text) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_sl4_s (a int, b text, z int)`)
	e.run(`ALTER TABLE ddl_sl4_s DROP COLUMN z`)
	e.settle()
	e.wantFail(`ALTER TABLE ddl_sl4 ATTACH PARTITION ddl_sl4_s FOR VALUES IN (1)`, "0A000", "ATTACH PARTITION of a table with more column slots, dropped columns included, than the partitioned table is not supported in pqlite yet", "")
}

// TestAttachPartitionRefusalOrder: what pqlite refuses of a table that it could attach goes after every error that PostgreSQL
// gives for it, whatever the checks that come later say.
func TestAttachPartitionRefusalOrder(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_ao (a int, b text, CONSTRAINT ddl_ao_chk CHECK (a > 0)) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_ao_s1 (b text, a int)`)
	e.run(`CREATE TABLE ddl_ao_s2 (b text, a int, CONSTRAINT ddl_ao_chk CHECK (a > 0))`)
	e.insertRows("ddl_ao_s2", "c1, c2", "('x', 5)")
	e.settle()
	e.wantFail(`ALTER TABLE ddl_ao ATTACH PARTITION ddl_ao_s1 FOR VALUES IN (1)`, "42804", `child table is missing constraint "ddl_ao_chk"`, "")
	e.wantFail(`ALTER TABLE ddl_ao ATTACH PARTITION ddl_ao_s2 FOR VALUES IN (1)`, "0A000", "ATTACH PARTITION of a table whose columns are not in the order of those of the partitioned table is not supported in pqlite yet", "")

	// The NOT NULL of a column is the one of the column of that name, in whatever place it is.
	e.run(`CREATE TABLE ddl_ao5 (a int NOT NULL, b text) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_ao5_s1 (b text, a int NOT NULL)`)
	e.run(`CREATE TABLE ddl_ao5_s2 (b text, a int)`)
	e.settle()
	e.wantFail(`ALTER TABLE ddl_ao5 ATTACH PARTITION ddl_ao5_s1 FOR VALUES IN (1)`, "0A000", "ATTACH PARTITION of a table whose columns are not in the order of those of the partitioned table is not supported in pqlite yet", "")
	e.wantFail(`ALTER TABLE ddl_ao5 ATTACH PARTITION ddl_ao5_s2 FOR VALUES IN (1)`, "42804", `column "a" in child table "ddl_ao5_s2" must be marked NOT NULL`, "")

	// The generated column that has another expression, and the foreign key of the table: the rows come first.
	e.run(`CREATE TABLE ddl_ao2 (a int, g int GENERATED ALWAYS AS (a * 2) STORED) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_ao2_s (a int, g int GENERATED ALWAYS AS (a * 3) STORED)`)
	e.insertRows("ddl_ao2_s", "c1", "(5)")
	e.run(`CREATE TABLE ddl_ao3_ref (id int PRIMARY KEY)`)
	e.run(`CREATE TABLE ddl_ao3_s (a int, g int GENERATED ALWAYS AS (a * 2) STORED, r int REFERENCES ddl_ao3_ref (id))`)
	e.insertRows("ddl_ao3_s", "c1, c3", "(5, NULL)")
	e.run(`CREATE TABLE ddl_ao3 (a int, g int GENERATED ALWAYS AS (a * 2) STORED, r int) PARTITION BY LIST (a)`)
	e.settle()
	e.wantFail(`ALTER TABLE ddl_ao2 ATTACH PARTITION ddl_ao2_s FOR VALUES IN (1)`, "23514", `partition constraint of relation "ddl_ao2_s" is violated by some row`, "")
	e.wantFail(`ALTER TABLE ddl_ao3 ATTACH PARTITION ddl_ao3_s FOR VALUES IN (1)`, "23514", `partition constraint of relation "ddl_ao3_s" is violated by some row`, "")

	// The key that a unique index of the tree needs comes before the refusal for the foreign key.
	e.run(`CREATE TABLE ddl_ao4 (a int NOT NULL, b int NOT NULL, c int, PRIMARY KEY (a, b)) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_ao4_p (a int NOT NULL REFERENCES ddl_ao3_ref (id), b int NOT NULL, c int) PARTITION BY LIST (c)`)
	e.settle()
	e.wantFail(`ALTER TABLE ddl_ao4 ATTACH PARTITION ddl_ao4_p FOR VALUES IN (1)`, "0A000", "unique constraint on partitioned table must include all partitioning columns", "")
}

// TestAttachPartitionIndexKinds: ALTER INDEX ... ATTACH PARTITION is 0A000, and a partitioned index is no table to attach to.
func TestAttachPartitionIndexKinds(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_ai (a int, b text) PARTITION BY LIST (a)`)
	e.run(`CREATE INDEX ddl_ai_ix ON ddl_ai (b)`)
	e.run(`CREATE TABLE ddl_ai_s (a int, b text)`)
	e.run(`CREATE INDEX ddl_ai_s_ix ON ddl_ai_s (b)`)
	e.settle()
	e.wantFail(`ALTER INDEX ddl_ai_ix ATTACH PARTITION ddl_ai_s_ix`, "0A000", "ALTER INDEX ... ATTACH PARTITION is not supported in pqlite yet", "")
	e.wantFail(`ALTER TABLE ddl_ai_ix ATTACH PARTITION ddl_ai_s FOR VALUES IN (2)`, "42P17", `"ddl_ai_ix" is not a partitioned table`, "")
	pe := e.wantFail(`ALTER TABLE ddl_ai_s_ix ATTACH PARTITION ddl_ai_s FOR VALUES IN (2)`, "42809", `ALTER action ATTACH PARTITION cannot be performed on relation "ddl_ai_s_ix"`, "")
	if want := "This operation is not supported for indexes."; pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
}
