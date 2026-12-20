package ddl

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestPartitionCreate: CREATE TABLE ... PARTITION BY LIST and ... PARTITION OF (DefineRelation, tablecmds.c:786;
// StorePartitionKey, heap.c:4291; transformPartitionBound, parse_utilcmd.c:4296; check_new_partition_bound,
// partbounds.c:2896) and the shapes that tests/golden/ddl/partitioned.sql runs.
func TestPartitionCreate(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_pr (a text NOT NULL, b int DEFAULT 5 CHECK (b > 0), c text GENERATED ALWAYS AS (a || 'x') STORED, CONSTRAINT ddl_pr_chk CHECK (length(a) < 10)) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_pp1 PARTITION OF ddl_pr FOR VALUES IN ('x', 'y', 'x')`)
	e.run(`CREATE TABLE ddl_pp2 PARTITION OF ddl_pr FOR VALUES IN ('z', NULL)`)

	for _, c := range []struct{ sql, want string }{
		{`SELECT relname, relkind, relispartition, relhassubclass, relam, relnatts, relchecks, relfilenode = oid FROM pg_class WHERE relname LIKE 'ddl\_p%' ESCAPE '\' ORDER BY relname`,
			"[[ddl_pp1 r 1 0 2 3 2 1] [ddl_pp2 r 1 0 2 3 2 1] [ddl_pr p 0 1 0 3 2 0]]"},
		{`SELECT c.relname, p.relname, inhseqno FROM pg_inherits JOIN pg_class c ON c.oid = inhrelid JOIN pg_class p ON p.oid = inhparent ORDER BY 1`, "[[ddl_pp1 ddl_pr 1] [ddl_pp2 ddl_pr 1]]"},
		{`SELECT c.relname, partstrat, partnatts, partdefid FROM pg_partitioned_table JOIN pg_class c ON c.oid = partrelid`, "[[ddl_pr l 1 0]]"},
		{`SELECT c.relname, attname, attnotnull, atthasdef, attgenerated, attislocal, attinhcount FROM pg_attribute JOIN pg_class c ON c.oid = attrelid
			WHERE c.relname IN ('ddl_pr', 'ddl_pp1') AND attnum > 0 ORDER BY 1, attnum`,
			"[[ddl_pp1 a 1 0  0 1] [ddl_pp1 b 0 1  0 1] [ddl_pp1 c 0 1 s 0 1] [ddl_pr a 1 0  1 0] [ddl_pr b 0 1  1 0] [ddl_pr c 0 1 s 1 0]]"},
		{`SELECT c.relname, conname, contype, conislocal, coninhcount FROM pg_constraint JOIN pg_class c ON c.oid = conrelid WHERE c.relname IN ('ddl_pr', 'ddl_pp1') ORDER BY 1, 2`,
			"[[ddl_pp1 ddl_pr_a_not_null n 0 1] [ddl_pp1 ddl_pr_b_check c 0 1] [ddl_pp1 ddl_pr_chk c 0 1] [ddl_pr ddl_pr_a_not_null n 1 0] [ddl_pr ddl_pr_b_check c 1 0] [ddl_pr ddl_pr_chk c 1 0]]"},
		{`SELECT c.relname, adnum FROM pg_attrdef JOIN pg_class c ON c.oid = adrelid WHERE c.relname IN ('ddl_pr', 'ddl_pp1') ORDER BY 1, 2`, "[[ddl_pp1 2] [ddl_pp1 3] [ddl_pr 2] [ddl_pr 3]]"},
		{`SELECT o.relname, objsubid, r.relname, refobjsubid, deptype FROM pg_depend JOIN pg_class o ON o.oid = objid JOIN pg_class r ON r.oid = refobjid
			WHERE classid = 1259 AND refclassid = 1259 AND o.relname IN ('ddl_pr', 'ddl_pp1') ORDER BY 1, 2`,
			"[[ddl_pp1 0 ddl_pr 0 a] [ddl_pr 1 ddl_pr 0 i]]"},
	} {
		if got := fmt.Sprint(e.rows(c.sql)); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.sql, got, c.want)
		}
	}
	// The SQLite table is the root's alone, and checks that a partition takes the row.
	if n := len(e.rows(`SELECT name FROM sqlite_schema WHERE type = 'table' AND name IN (?, ?)`, e.phys("ddl_pp1"), e.phys("ddl_pp2"))); n != 1 {
		t.Errorf("%d SQLite tables for the partitions, want the one of the root", n)
	}
	root := e.phys("ddl_pr")
	if got := e.schemaText("ddl_pr"); !strings.Contains(got, "CONSTRAINT p"+strings.TrimPrefix(root, "t")+" CHECK (") {
		t.Errorf("SQLite table %s", got)
	}
	e.insertRows("ddl_pr", "c1, c2", "('x', 1)", "('z', 2)")
	if _, err := e.x.Conn.Exec(context.Background(), "INSERT INTO "+root+" (c1, c2) VALUES ('q', 1)"); err == nil {
		t.Errorf("SQLite takes a row that no partition has")
	}

	// A default partition takes the rest: no routing check, and the key row names it.
	e.run(`CREATE TABLE ddl_pp3 PARTITION OF ddl_pr DEFAULT`)
	if got := e.schemaText("ddl_pr"); strings.Contains(got, "CONSTRAINT p") {
		t.Errorf("SQLite table with a default partition %s", got)
	}
	if got := fmt.Sprint(e.rows(`SELECT relname FROM pg_class WHERE oid = (SELECT partdefid FROM pg_partitioned_table)`)); got != "[[ddl_pp3]]" {
		t.Errorf("partdefid %s", got)
	}
	e.insertRows("ddl_pr", "c1, c2", "('q', 1)")
	e.checkPhys()

	// A partition has no SQLite table of its own, so SET UNLOGGED changes its catalog row alone; the root has none.
	e.run(`ALTER TABLE ddl_pp1 SET UNLOGGED`)
	if got := fmt.Sprint(e.rows(`SELECT relname, relpersistence FROM pg_class WHERE relname IN ('ddl_pp1', 'ddl_pr') ORDER BY 1`)); got != "[[ddl_pp1 u] [ddl_pr p]]" {
		t.Errorf("persistence %s", got)
	}
	e.run(`ALTER TABLE ddl_pp1 SET LOGGED`)
	e.checkPhys()
	e.settle()
	e.fails(`ALTER TABLE ddl_pr SET UNLOGGED`, "42809", `ALTER action SET UNLOGGED cannot be performed on relation "ddl_pr"`)

	// The errors; each position is that of PostgreSQL's parser_errposition.
	e.settle()
	e.wantFail(`CREATE TABLE ddl_pp4 PARTITION OF ddl_pr DEFAULT`, "42P17", `partition "ddl_pp4" conflicts with existing default partition "ddl_pp3"`, "DEFAULT")
	e.wantFail(`CREATE TABLE ddl_pp4 PARTITION OF ddl_pr FOR VALUES IN ('y')`, "42P17", `partition "ddl_pp4" would overlap partition "ddl_pp1"`, "'y'")
	e.wantFail(`CREATE TABLE ddl_pp4 PARTITION OF ddl_pr FOR VALUES IN (NULL)`, "42P17", `partition "ddl_pp4" would overlap partition "ddl_pp2"`, "NULL")
	e.wantFail(`CREATE TABLE ddl_pp4 PARTITION OF ddl_pr FOR VALUES FROM ('a') TO ('b')`, "42P16", "invalid bound specification for a list partition", "FROM")
	e.wantFail(`CREATE TABLE ddl_pp4 PARTITION OF ddl_pr FOR VALUES IN ('q')`, "23514", `updated partition constraint for default partition "ddl_pp3" would be violated by some row`, "")
	e.wantFail(`CREATE TABLE ddl_pp4 PARTITION OF ddl_pp1 FOR VALUES IN ('q')`, "42P17", `"ddl_pp1" is not partitioned`, "")
	e.wantFail(`CREATE TABLE ddl_pp4 PARTITION OF ddl_pnone FOR VALUES IN ('q')`, "42P01", `relation "ddl_pnone" does not exist`, "")

	// The key.
	// A partitioned table has no storage parameters (partitioned_table_reloptions, reloptions.c:2120); TOAST ones are ignored.
	for _, with := range []string{`fillfactor = 70`, `nope = 1`, `autovacuum_enabled = false`} {
		pe := e.wantFail(`CREATE TABLE ddl_pe (a int) PARTITION BY LIST (a) WITH (`+with+`)`, "42809", "cannot specify storage parameters for a partitioned table", "")
		if pe.Hint != "Specify storage parameters for its leaf partitions instead." {
			t.Errorf("WITH (%s): hint %q", with, pe.Hint)
		}
	}
	e.wantFail(`CREATE TABLE ddl_pe (a int) PARTITION BY LIST (a) WITH (nope.nope = 1)`, "22023", `unrecognized parameter namespace "nope"`, "")
	e.run(`CREATE TABLE ddl_pe_t (a int) PARTITION BY LIST (a) WITH (toast.autovacuum_enabled = false, oids = false)`)
	if got := e.class("ddl_pe_t").Options; len(got) != 0 {
		t.Errorf("reloptions %v of a partitioned table, want none", got)
	}
	e.run(`DROP TABLE ddl_pe_t`)
	e.settle()
	e.wantFail(`CREATE UNLOGGED TABLE ddl_pe (a int) PARTITION BY LIST (a)`, "0A000", "partitioned tables cannot be unlogged", "")
	e.wantFail(`CREATE TABLE ddl_pe (a int, b int) PARTITION BY LIST (a, b)`, "42P17", `cannot use "list" partition strategy with more than one column`, "")
	e.wantFail(`CREATE TABLE ddl_pe (a int) PARTITION BY LIST (nope)`, "42703", `column "nope" named in partition key does not exist`, "nope")
	e.wantFail(`CREATE TABLE ddl_pe (a int) PARTITION BY LIST (xmin)`, "42P17", `cannot use system column "xmin" in partition key`, "xmin")
	e.wantFail(`CREATE TABLE ddl_pe (a int, g int GENERATED ALWAYS AS (a + 1) STORED) PARTITION BY LIST (g)`, "42P17", "cannot use generated column in partition key", "g)")

	// The bound values are coerced to the key type as an assignment does.
	e.run(`CREATE TABLE ddl_pi (a int, b text) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_pi1 PARTITION OF ddl_pi FOR VALUES IN (1, 2, '3', 4 + 1, (2 + 2)::int)`)
	e.settle()
	e.wantFail(`CREATE TABLE ddl_pi2 PARTITION OF ddl_pi FOR VALUES IN ('x')`, "22P02", `invalid input syntax for type integer: "x"`, "'x'")
	e.wantFail(`CREATE TABLE ddl_pi2 PARTITION OF ddl_pi FOR VALUES IN (3)`, "42P17", `partition "ddl_pi2" would overlap partition "ddl_pi1"`, "3)")
	e.wantFail(`CREATE TABLE ddl_pi2 PARTITION OF ddl_pi FOR VALUES IN (a)`, "0A000", "cannot use column reference in partition bound expression", "a)")
	e.wantFail(`CREATE TABLE ddl_pi2 PARTITION OF ddl_pi FOR VALUES IN ((SELECT 1))`, "0A000", "cannot use subquery in partition bound", "(SELECT")

	// What D6 and D7 leave out is 0A000.
	e.wantFail(`CREATE TABLE ddl_pe (a int) PARTITION BY HASH (a)`, "0A000", "PARTITION BY HASH is not supported in pqlite yet", "")
	e.wantFail(`CREATE TABLE ddl_pe (a int) PARTITION BY LIST ((a + 1))`, "0A000", "partition key expressions are not supported in pqlite yet", "")
	e.wantFail(`CREATE TABLE ddl_pe (a text) PARTITION BY LIST (a COLLATE "C")`, "0A000", "collations and operator classes in a partition key are not supported in pqlite yet", "")
	e.wantFail(`CREATE TABLE ddl_pi2 PARTITION OF ddl_pi (a) FOR VALUES IN (6)`, "0A000", "column definitions in PARTITION OF are not supported in pqlite yet", "")
	e.wantFail(`CREATE TABLE ddl_pi2 PARTITION OF ddl_pi FOR VALUES IN (random()::int)`, "0A000", "a partition bound that is not a constant after folding is not supported in pqlite yet", "random()")
	e.wantFail(`CREATE TABLE ddl_pe (a point) PARTITION BY LIST (a)`, "0A000", "type point is not supported in pqlite yet", "")
}

// TestPartitionRange: PARTITION BY RANGE and the bounds of its partitions (ComputePartitionAttrs, tablecmds.c:20520;
// transformPartitionBound, parse_utilcmd.c:4296; check_new_partition_bound, partbounds.c:3097) and the shapes that
// tests/golden/ddl/partitioned_range.sql runs; each position is that of PostgreSQL's parser_errposition.
func TestPartitionRange(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_rg (a int NOT NULL, b text) PARTITION BY RANGE (a)`)
	e.run(`CREATE TABLE ddl_rg1 PARTITION OF ddl_rg FOR VALUES FROM (MINVALUE) TO (10)`)
	e.run(`CREATE TABLE ddl_rg2 PARTITION OF ddl_rg FOR VALUES FROM (10) TO (20)`)
	e.run(`CREATE TABLE ddl_rg3 PARTITION OF ddl_rg FOR VALUES FROM (1 + 29) TO (MAXVALUE)`)
	for _, c := range []struct{ sql, want string }{
		{`SELECT c.relname, partstrat, partnatts, partdefid FROM pg_partitioned_table JOIN pg_class c ON c.oid = partrelid`, "[[ddl_rg r 1 0]]"},
		{`SELECT relname, relkind, relispartition FROM pg_class WHERE relname LIKE 'ddl\_rg%' ESCAPE '\' ORDER BY 1`, "[[ddl_rg p 0] [ddl_rg1 r 1] [ddl_rg2 r 1] [ddl_rg3 r 1]]"},
	} {
		if got := fmt.Sprint(e.rows(c.sql)); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.sql, got, c.want)
		}
	}
	// The root's SQLite table refuses a row that no bound takes: the lower bound is in, the upper one is out.
	root := e.phys("ddl_rg")
	if got := e.schemaText("ddl_rg"); !strings.Contains(got, "CONSTRAINT p"+strings.TrimPrefix(root, "t")+" CHECK (") {
		t.Errorf("SQLite table %s", got)
	}
	e.insertRows("ddl_rg", "c1, c2", "(-5, 'm')", "(0, 'z')", "(9, 'n')", "(10, 'o')", "(19, 'p')", "(30, 'q')", "(999999, 'r')")
	for _, bad := range []string{"NULL", "20", "29"} {
		if _, err := e.x.Conn.Exec(context.Background(), "INSERT INTO "+root+" (c1, c2) VALUES ("+bad+", 'x')"); err == nil {
			t.Errorf("SQLite takes the key %s that no partition has", bad)
		}
	}
	e.checkPhys()

	// A gap fits a partition, an overlap, an empty range and a second default are 42P17 at the datum that PostgreSQL names.
	e.run(`CREATE TABLE ddl_rg4 PARTITION OF ddl_rg FOR VALUES FROM (22) TO (25)`)
	e.settle()
	for _, c := range []struct{ sql, msg, at string }{
		{`FOR VALUES FROM (5) TO (15)`, `partition "ddl_rge" would overlap partition "ddl_rg1"`, "5) TO"},
		{`FOR VALUES FROM (-5) TO (5)`, `partition "ddl_rge" would overlap partition "ddl_rg1"`, "-5) TO"},
		{`FOR VALUES FROM (19) TO (21)`, `partition "ddl_rge" would overlap partition "ddl_rg2"`, "19) TO"},
		{`FOR VALUES FROM (10) TO (20)`, `partition "ddl_rge" would overlap partition "ddl_rg2"`, "10) TO"},
		{`FOR VALUES FROM (20) TO (23)`, `partition "ddl_rge" would overlap partition "ddl_rg4"`, "23)"},
		{`FOR VALUES FROM (24) TO (31)`, `partition "ddl_rge" would overlap partition "ddl_rg4"`, "24) TO"},
		{`FOR VALUES FROM (29) TO (31)`, `partition "ddl_rge" would overlap partition "ddl_rg3"`, "31)"},
		{`FOR VALUES FROM (MINVALUE) TO (MAXVALUE)`, `partition "ddl_rge" would overlap partition "ddl_rg1"`, "MINVALUE) TO"},
	} {
		e.wantFail(`CREATE TABLE ddl_rge PARTITION OF ddl_rg `+c.sql, "42P17", c.msg, c.at)
	}
	pe := e.wantFail(`CREATE TABLE ddl_rge PARTITION OF ddl_rg FOR VALUES FROM (50) TO (40)`, "42P17", `empty range bound specified for partition "ddl_rge"`, "50)")
	if pe.Detail != "Specified lower bound (50) is greater than or equal to upper bound (40)." {
		t.Errorf("detail %q", pe.Detail)
	}
	pe = e.wantFail(`CREATE TABLE ddl_rge PARTITION OF ddl_rg FOR VALUES FROM (MAXVALUE) TO (MINVALUE)`, "42P17", `empty range bound specified for partition "ddl_rge"`, "MAXVALUE)")
	if pe.Detail != "Specified lower bound (MAXVALUE) is greater than or equal to upper bound (MINVALUE)." {
		t.Errorf("detail %q", pe.Detail)
	}

	// The default partition takes the rest, and the new bound must leave its rows alone.
	e.run(`CREATE TABLE ddl_rgd PARTITION OF ddl_rg DEFAULT`)
	e.insertRows("ddl_rg", "c1, c2", "(26, 'd')")
	e.settle()
	e.wantFail(`CREATE TABLE ddl_rge PARTITION OF ddl_rg FOR VALUES FROM (26) TO (28)`, "23514", `updated partition constraint for default partition "ddl_rgd" would be violated by some row`, "")
	e.wantFail(`CREATE TABLE ddl_rge PARTITION OF ddl_rg DEFAULT`, "42P17", `partition "ddl_rge" conflicts with existing default partition "ddl_rgd"`, "DEFAULT")
	e.run(`CREATE TABLE ddl_rge PARTITION OF ddl_rg FOR VALUES FROM (27) TO (28)`)

	// The bound syntax.
	e.wantFail(`CREATE TABLE ddl_rgx PARTITION OF ddl_rg FOR VALUES IN (1)`, "42P16", "invalid bound specification for a range partition", "IN")
	e.wantFail(`CREATE TABLE ddl_rgx PARTITION OF ddl_rg FOR VALUES FROM (1, 2) TO (3)`, "42P16", "FROM must specify exactly one value per partitioning column", "")
	e.wantFail(`CREATE TABLE ddl_rgx PARTITION OF ddl_rg FOR VALUES FROM (1) TO (3, 4)`, "42P16", "TO must specify exactly one value per partitioning column", "")
	e.wantFail(`CREATE TABLE ddl_rgx PARTITION OF ddl_rg FOR VALUES FROM (NULL) TO (3)`, "42P17", "cannot specify NULL in range bound", "")
	e.wantFail(`CREATE TABLE ddl_rgx PARTITION OF ddl_rg FOR VALUES FROM ('x') TO (3)`, "22P02", `invalid input syntax for type integer: "x"`, "'x')")

	// Several columns: each bound is the tuple, MINVALUE and MAXVALUE end it, and the first column that differs is named.
	e.run(`CREATE TABLE ddl_rm (a int, b int, c text) PARTITION BY RANGE (a, b)`)
	e.run(`CREATE TABLE ddl_rm1 PARTITION OF ddl_rm FOR VALUES FROM (MINVALUE, MINVALUE) TO (1, 1)`)
	e.run(`CREATE TABLE ddl_rm2 PARTITION OF ddl_rm FOR VALUES FROM (1, 1) TO (1, 10)`)
	e.run(`CREATE TABLE ddl_rm3 PARTITION OF ddl_rm FOR VALUES FROM (1, 10) TO (1, MAXVALUE)`)
	e.run(`CREATE TABLE ddl_rm4 PARTITION OF ddl_rm FOR VALUES FROM (2, MINVALUE) TO (2, 5)`)
	e.run(`CREATE TABLE ddl_rm5 PARTITION OF ddl_rm FOR VALUES FROM (2, 5) TO (3, MINVALUE)`)
	e.run(`CREATE TABLE ddl_rm6 PARTITION OF ddl_rm FOR VALUES FROM (3, 0) TO (MAXVALUE, MAXVALUE)`)
	if got := fmt.Sprint(e.rows(`SELECT partstrat, partnatts FROM pg_partitioned_table WHERE partrelid = (SELECT oid FROM pg_class WHERE relname = 'ddl_rm')`)); got != "[[r 2]]" {
		t.Errorf("key of ddl_rm %s", got)
	}
	if got := e.scalar(`SELECT count(*) FROM pg_depend WHERE classid = 1259 AND objid = (SELECT oid FROM pg_class WHERE relname = 'ddl_rm') AND objsubid > 0 AND deptype = 'i'`); got != "2" {
		t.Errorf("%s internal dependencies of the key columns on ddl_rm, want 2", got)
	}
	e.insertRows("ddl_rm", "c1, c2, c3", "(0, 100, 'rm1')", "(1, 0, 'rm1')", "(1, 1, 'rm2')", "(1, 10, 'rm3')", "(2, -5, 'rm4')", "(2, 5, 'rm5')", "(3, 0, 'rm6')", "(2147483647, 1, 'rm6')")
	root = e.phys("ddl_rm")
	for _, bad := range []string{"3, -1", "1, NULL", "NULL, 1"} {
		if _, err := e.x.Conn.Exec(context.Background(), "INSERT INTO "+root+" (c1, c2) VALUES ("+bad+")"); err == nil {
			t.Errorf("SQLite takes the key (%s) that no partition has", bad)
		}
	}
	e.settle()
	for _, c := range []struct{ sql, msg, at string }{
		{`FROM (1, 5) TO (1, 7)`, `partition "ddl_rme" would overlap partition "ddl_rm2"`, "5) TO"},
		{`FROM (2, 4) TO (2, 6)`, `partition "ddl_rme" would overlap partition "ddl_rm4"`, "4) TO"},
		{`FROM (0, 0) TO (1, 2)`, `partition "ddl_rme" would overlap partition "ddl_rm1"`, "0, 0)"},
		{`FROM (1, MAXVALUE) TO (2, 1)`, `partition "ddl_rme" would overlap partition "ddl_rm4"`, "1)"},
	} {
		e.wantFail(`CREATE TABLE ddl_rme PARTITION OF ddl_rm FOR VALUES `+c.sql, "42P17", c.msg, c.at)
	}
	pe = e.wantFail(`CREATE TABLE ddl_rme PARTITION OF ddl_rm FOR VALUES FROM (1, 5) TO (1, 2)`, "42P17", `empty range bound specified for partition "ddl_rme"`, "5)")
	if pe.Detail != "Specified lower bound (1, 5) is greater than or equal to upper bound (1, 2)." {
		t.Errorf("detail %q", pe.Detail)
	}
	e.wantFail(`CREATE TABLE ddl_rme PARTITION OF ddl_rm FOR VALUES FROM (MAXVALUE, 1) TO (MAXVALUE, 2)`, "42804", "every bound following MAXVALUE must also be MAXVALUE", "1)")
	e.wantFail(`CREATE TABLE ddl_rme PARTITION OF ddl_rm FOR VALUES FROM (MINVALUE, 1) TO (2, 1)`, "42804", "every bound following MINVALUE must also be MINVALUE", "1)")

	// Every column of the key is in a unique index, with the name of the first that is not.
	pe = e.wantFail(`CREATE TABLE ddl_rk (a int, b int, PRIMARY KEY (a)) PARTITION BY RANGE (a, b)`, "0A000", "unique constraint on partitioned table must include all partitioning columns", "")
	if pe.Detail != `PRIMARY KEY constraint on table "ddl_rk" lacks column "b" which is part of the partition key.` {
		t.Errorf("detail %q", pe.Detail)
	}
	e.run(`CREATE TABLE ddl_rk (a int, b int, c int, PRIMARY KEY (b, a)) PARTITION BY RANGE (a, b)`)
	e.settle()
	pe = e.wantFail(`CREATE UNIQUE INDEX ddl_rk_ac ON ddl_rk (a, c)`, "0A000", "unique constraint on partitioned table must include all partitioning columns", "")
	if pe.Detail != `UNIQUE constraint on table "ddl_rk" lacks column "b" which is part of the partition key.` {
		t.Errorf("detail %q", pe.Detail)
	}
	e.run(`CREATE UNIQUE INDEX ddl_rk_abc ON ddl_rk (c, b, a)`)
}

// TestPartitionIndexes: indexes, primary keys and foreign keys of partitioned tables (DefineIndex, indexcmds.c:545;
// the partition key check at indexcmds.c:1019): the partitioned index is a catalog row of relkind I and one SQLite
// index of the tree's table, and a partition has none of its own (D7, D8).
func TestPartitionIndexes(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_ps (cache_name varchar NOT NULL, id int NOT NULL, payload text, PRIMARY KEY (cache_name, id)) PARTITION BY LIST (cache_name)`)
	e.run(`CREATE TABLE ddl_pk (cache_name varchar NOT NULL, id int NOT NULL, key text NOT NULL, PRIMARY KEY (cache_name, key),
		FOREIGN KEY (cache_name, id) REFERENCES ddl_ps (cache_name, id) ON DELETE CASCADE) PARTITION BY LIST (cache_name)`)
	e.run(`CREATE INDEX IF NOT EXISTS ddl_pk_id_idx ON ddl_pk (cache_name, id)`)
	e.run(`CREATE INDEX IF NOT EXISTS ddl_pk_id_idx ON ddl_pk (cache_name, id)`)
	e.run(`CREATE TABLE ddl_ps_a PARTITION OF ddl_ps FOR VALUES IN ('a')`)
	e.run(`CREATE TABLE ddl_pk_a PARTITION OF ddl_pk FOR VALUES IN ('a')`)

	for _, c := range []struct{ sql, want string }{
		{`SELECT relname, relkind, relhasindex, relispartition, relam, relfilenode FROM pg_class WHERE relname LIKE 'ddl\_p%' ESCAPE '\' ORDER BY relname`,
			"[[ddl_pk p 1 0 0 0] [ddl_pk_a r 0 1 2 " + e.scalar(`SELECT relfilenode FROM pg_class WHERE relname = 'ddl_pk_a'`) + "] [ddl_pk_id_idx I 0 0 403 0] [ddl_pk_pkey I 0 0 403 0] " +
				"[ddl_ps p 1 0 0 0] [ddl_ps_a r 0 1 2 " + e.scalar(`SELECT relfilenode FROM pg_class WHERE relname = 'ddl_ps_a'`) + "] [ddl_ps_pkey I 0 0 403 0]]"},
		{`SELECT c.relname, i.relname, indisunique, indisprimary, indisvalid, indnatts, indnkeyatts FROM pg_index JOIN pg_class c ON c.oid = indrelid JOIN pg_class i ON i.oid = indexrelid
			WHERE c.relname LIKE 'ddl\_p%' ESCAPE '\' ORDER BY 2`,
			"[[ddl_pk ddl_pk_id_idx 0 0 1 2 2] [ddl_pk ddl_pk_pkey 1 1 1 2 2] [ddl_ps ddl_ps_pkey 1 1 1 2 2]]"},
		{`SELECT c.relname, conname, contype, connoinherit, conislocal, coninhcount FROM pg_constraint JOIN pg_class c ON c.oid = conrelid
			WHERE c.relname LIKE 'ddl\_p%' ESCAPE '\' AND contype IN ('p', 'f') ORDER BY 1, 2`,
			"[[ddl_pk ddl_pk_cache_name_id_fkey f 0 1 0] [ddl_pk ddl_pk_pkey p 1 1 0] [ddl_ps ddl_ps_pkey p 1 1 0]]"},
	} {
		if got := fmt.Sprint(e.rows(c.sql)); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.sql, got, c.want)
		}
	}
	// The SQLite indexes are those of the root's table: the primary key and the index, none for the partitions.
	if got := len(e.sqliteIndexes("ddl_pk")); got != 2 {
		t.Errorf("%d SQLite indexes of ddl_pk, want 2: %v", got, e.sqliteIndexes("ddl_pk"))
	}
	if got := fmt.Sprint(e.sqliteIndexes("ddl_ps")); !strings.HasSuffix(got, " ON "+e.phys("ddl_ps")+" (c1, c2)]") {
		t.Errorf("SQLite indexes of ddl_ps %s", got)
	}
	// The foreign key is native and cascades, across the roots.
	e.insertRows("ddl_ps", "c1, c2", "('a', 1)")
	e.insertRows("ddl_pk", "c1, c2, c3", "('a', 1, 'k')")
	if _, err := e.x.Conn.Exec(context.Background(), "INSERT INTO "+e.phys("ddl_pk")+" (c1, c2, c3) VALUES ('a', 9, 'j')"); err == nil {
		t.Errorf("SQLite takes a row that the foreign key refuses")
	}
	if _, err := e.x.Conn.Exec(context.Background(), "DELETE FROM "+e.phys("ddl_ps")); err != nil {
		t.Fatal(err)
	}
	if got := e.scalar(`SELECT count(*) FROM ` + e.phys("ddl_pk")); got != "0" {
		t.Errorf("%s rows of ddl_pk after the delete of the referenced row", got)
	}

	// A partition has no indexes of its own: a plain one is catalog only, a unique one is refused.
	e.run(`CREATE INDEX ddl_ps_a_payload ON ddl_ps_a (payload)`)
	if got := fmt.Sprint(e.rows(`SELECT relkind, relam FROM pg_class WHERE relname = 'ddl_ps_a_payload'`)); got != "[[i 403]]" {
		t.Errorf("index of a partition %s", got)
	}
	if got := len(e.sqliteIndexes("ddl_ps_a")); got != 1 {
		t.Errorf("%d SQLite indexes of the tree of ddl_ps, want the primary key only", got)
	}
	e.run(`ALTER INDEX ddl_ps_a_payload RENAME TO ddl_ps_a_payload2`)
	e.run(`COMMENT ON INDEX ddl_pk_id_idx IS 'c'`)
	e.run(`DROP INDEX ddl_ps_a_payload2`)
	e.run(`CREATE INDEX ddl_pk_id_idx3 ON ddl_pk (id)`)
	e.run(`DROP INDEX ddl_pk_id_idx3`)
	if got := len(e.sqliteIndexes("ddl_pk")); got != 2 {
		t.Errorf("%d SQLite indexes of ddl_pk after the drop, want 2", got)
	}
	if got, _, err := e.deparser().IndexDef(context.Background(), e.class("ddl_pk_id_idx").OID, 0, PrettyFlags(false)); err != nil || got != "CREATE INDEX ddl_pk_id_idx ON ONLY public.ddl_pk USING btree (cache_name, id)" {
		t.Errorf("indexdef %s, %v", got, err)
	}

	e.run(`CREATE TABLE ddl_pe (a int, b int) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_pe_p PARTITION OF ddl_pe FOR VALUES IN (1)`)
	e.fails(`CREATE TABLE ddl_pe1 (a int, b int, PRIMARY KEY (b)) PARTITION BY LIST (a)`, "0A000", "unique constraint on partitioned table must include all partitioning columns")
	pe := e.fails(`CREATE UNIQUE INDEX ON ddl_pe (b)`, "0A000", "unique constraint on partitioned table must include all partitioning columns")
	if want := `UNIQUE constraint on table "ddl_pe" lacks column "a" which is part of the partition key.`; pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
	e.fails(`CREATE UNIQUE INDEX ON ddl_pe ((b + a))`, "0A000", "unique constraint on partitioned table must include all partitioning columns")
	e.run(`CREATE UNIQUE INDEX ON ddl_pe (b, a)`)
	e.fails(`CREATE INDEX CONCURRENTLY ON ddl_pe (b)`, "0A000", `cannot create index on partitioned table "ddl_pe" concurrently`)
	e.fails(`CREATE INDEX ON ONLY ddl_pe (b)`, "0A000", "indexes ON ONLY a partitioned table are not supported in pqlite yet")
	e.fails(`CREATE UNIQUE INDEX ON ddl_pe_p (a, b)`, "0A000", "unique indexes and constraints on a partition are not supported in pqlite yet")
	e.fails(`CREATE TABLE ddl_pf (a int REFERENCES ddl_ps_a (id))`, "0A000", "foreign keys that reference a partition are not supported in pqlite yet")
	e.fails(`CREATE TABLE ddl_pf (a varchar, b int, FOREIGN KEY (a, b) REFERENCES ddl_ps_a (cache_name, id))`, "0A000", "foreign keys that reference a partition are not supported in pqlite yet")
	e.run(`CREATE TABLE ddl_pg (a varchar, b int, FOREIGN KEY (a, b) REFERENCES ddl_ps (cache_name, id))`)
	e.fails(`ALTER INDEX ddl_pk_id_idx OWNER TO CURRENT_USER`, "42809", `cannot change owner of index "ddl_pk_id_idx"`)
	e.fails(`ALTER INDEX ddl_pk_id_idx SET (fillfactor = 70)`, "42809", `ALTER action SET cannot be performed on relation "ddl_pk_id_idx"`)
	e.checkPhys()
}

// TestPartitionDrop: DROP of a partition and of a root (heap_drop_with_catalog, heap.c:2132), TRUNCATE of both
// (ExecuteTruncate, tablecmds.c:1883) and the ALTER TABLE subcommands that D9 refuses.
func TestPartitionDrop(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	count := func(table string) string { return e.scalar(`SELECT count(*) FROM ` + e.phys(table)) }
	routing := func() bool { return strings.Contains(e.schemaText("ddl_pd"), "CONSTRAINT p") }
	e.run(`CREATE TABLE ddl_pd (k varchar NOT NULL, id int NOT NULL, PRIMARY KEY (k, id)) PARTITION BY LIST (k)`)
	e.run(`CREATE TABLE ddl_pd_a PARTITION OF ddl_pd FOR VALUES IN ('a')`)
	e.run(`CREATE TABLE ddl_pd_b PARTITION OF ddl_pd FOR VALUES IN ('b')`)
	e.run(`CREATE TABLE ddl_pd_d PARTITION OF ddl_pd DEFAULT`)
	e.insertRows("ddl_pd", "c1, c2", "('a', 1)", "('b', 2)", "('z', 3)", "('a', 4)")
	partdef := func() string {
		return e.scalar(`SELECT partdefid FROM pg_partitioned_table WHERE partrelid = (SELECT oid FROM pg_class WHERE relname = 'ddl_pd')`)
	}
	inherits := func() string {
		return fmt.Sprint(e.rows(`SELECT c.relname FROM pg_inherits JOIN pg_class c ON c.oid = inhrelid WHERE inhparent = (SELECT oid FROM pg_class WHERE relname = 'ddl_pd') ORDER BY 1`))
	}

	// TRUNCATE: ONLY of the root is an error, a partition takes its own rows, the root all of them.
	pe := e.fails(`TRUNCATE ONLY ddl_pd`, "42809", "cannot truncate only a partitioned table")
	if want := "Do not specify the ONLY keyword, or use TRUNCATE ONLY on the partitions directly."; pe.Hint != want {
		t.Errorf("hint %q, want %q", pe.Hint, want)
	}
	e.run(`TRUNCATE ddl_pd_a`)
	if got := count("ddl_pd"); got != "2" {
		t.Errorf("%s rows after TRUNCATE of a partition, want 2", got)
	}
	e.run(`TRUNCATE ONLY ddl_pd_b`)
	if got := e.scalar(`SELECT c1 FROM ` + e.phys("ddl_pd")); got != "z" {
		t.Errorf("row %s after TRUNCATE ONLY of a partition, want z", got)
	}
	e.run(`TRUNCATE ddl_pd`)
	if got := count("ddl_pd"); got != "0" {
		t.Errorf("%s rows after TRUNCATE of the root", got)
	}
	e.insertRows("ddl_pd", "c1, c2", "('a', 1)", "('b', 2)", "('z', 3)", "('a', 4)")

	// A foreign key to the root restricts the truncate of the root and of a partition, as PostgreSQL's copies of it do.
	e.run(`CREATE TABLE ddl_pd_f (k varchar, id int, FOREIGN KEY (k, id) REFERENCES ddl_pd)`)
	pe = e.fails(`TRUNCATE ddl_pd`, "0A000", "cannot truncate a table referenced in a foreign key constraint")
	if want := `Table "ddl_pd_f" references "ddl_pd".`; pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
	pe = e.fails(`TRUNCATE ddl_pd_a`, "0A000", "cannot truncate a table referenced in a foreign key constraint")
	if want := `Table "ddl_pd_f" references "ddl_pd_a".`; pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
	e.insertRows("ddl_pd_f", "c1, c2", "('a', 1)")
	e.fails(`DROP TABLE ddl_pd_a`, "0A000", "DROP of a partition of a table that a foreign key references is not supported in pqlite yet")
	e.run(`TRUNCATE ddl_pd_a, ddl_pd_f`)
	if got := count("ddl_pd"); got != "2" {
		t.Errorf("%s rows after TRUNCATE of a partition and the table that references it, want 2", got)
	}
	e.run(`TRUNCATE ddl_pd CASCADE`)
	e.run(`DROP TABLE ddl_pd_f`)
	e.insertRows("ddl_pd", "c1, c2", "('a', 1)", "('b', 2)", "('z', 3)", "('a', 4)")

	// DROP of the default partition: its rows go, the root has a routing CHECK again.
	if partdef() == "0" || !strings.Contains(inherits(), "ddl_pd_d") {
		t.Fatalf("partdefid %s, partitions %s", partdef(), inherits())
	}
	if routing() {
		t.Errorf("a routing CHECK on a table with a default partition")
	}
	e.run(`DROP TABLE ddl_pd_d`)
	if got, want := count("ddl_pd"), "3"; got != want {
		t.Errorf("%s rows after the drop of the default partition, want %s", got, want)
	}
	if got := partdef(); got != "0" {
		t.Errorf("partdefid %s after the drop of the default partition", got)
	}
	if got := inherits(); got != "[[ddl_pd_a] [ddl_pd_b]]" {
		t.Errorf("partitions %s", got)
	}
	if !routing() {
		t.Errorf("no routing CHECK after the drop of the default partition")
	}
	if _, err := e.x.Conn.Exec(context.Background(), "INSERT INTO "+e.phys("ddl_pd")+" (c1, c2) VALUES ('z', 9)"); err == nil {
		t.Errorf("SQLite takes a row that no partition takes")
	}

	// DROP of a partition: its rows go with it, and the others stay.
	e.run(`DROP TABLE ddl_pd_a`)
	if got := fmt.Sprint(e.rows(`SELECT c1, c2 FROM ` + e.phys("ddl_pd"))); got != "[[b 2]]" {
		t.Errorf("rows %s after the drop of a partition, want [[b 2]]", got)
	}
	if got := e.scalar(`SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl\_pd\_a%' ESCAPE '\'`); got != "0" {
		t.Errorf("%s pg_class rows of the dropped partition", got)
	}
	if got := e.scalar(`SELECT relhassubclass FROM pg_class WHERE relname = 'ddl_pd'`); got != "1" {
		t.Errorf("relhassubclass %s", got)
	}
	e.run(`CREATE TABLE ddl_pd_a PARTITION OF ddl_pd FOR VALUES IN ('a')`)
	e.run(`DROP TABLE ddl_pd_b, ddl_pd_a`)
	if got := inherits(); got != "[]" {
		t.Errorf("partitions %s", got)
	}

	// ALTER TABLE: what the subcommands that this test names refuse is in TestPartitionAlter, and ADD, DROP, ALTER COLUMN TYPE and RENAME COLUMN are in TestPartitionColumns.
	e.run(`CREATE TABLE ddl_pd_c PARTITION OF ddl_pd FOR VALUES IN ('c')`)
	e.run(`ALTER TABLE ddl_pd OWNER TO CURRENT_USER`)
	e.run(`ALTER TABLE ddl_pd_c OWNER TO CURRENT_USER`)
	e.run(`ALTER TABLE ddl_pd_c SET UNLOGGED`)
	e.run(`ALTER TABLE ddl_pd_c SET LOGGED`)
	for _, sql := range []string{
		`ALTER TABLE ddl_pd REPLICA IDENTITY FULL`,
	} {
		e.fails(sql, "0A000", "ALTER TABLE on partitioned tables is not supported in pqlite yet")
	}

	// DROP of the root takes its partitions with their rows.
	e.insertRows("ddl_pd", "c1, c2", "('c', 1)")
	e.run(`DROP TABLE ddl_pd`)
	if got := e.scalar(`SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl\_pd%' ESCAPE '\'`); got != "0" {
		t.Errorf("%s pg_class rows after the drop of the root", got)
	}
	if got := e.scalar(`SELECT count(*) FROM pg_partitioned_table`) + e.scalar(`SELECT count(*) FROM pg_inherits`); got != "00" {
		t.Errorf("rows of pg_partitioned_table and pg_inherits after the drop of the root: %s", got)
	}
}

// TestPartkeyDef: pg_get_partkeydef (ruleutils.c:1925) of a partitioned table, and NULL for a relation that is not.
func TestPartkeyDef(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_pkd (cache_name varchar NOT NULL, "Id" int NOT NULL) PARTITION BY LIST (cache_name)`)
	e.run(`CREATE TABLE ddl_pkd2 ("Id" int NOT NULL, k int) PARTITION BY LIST ("Id")`)
	e.run(`CREATE TABLE ddl_pkd_a PARTITION OF ddl_pkd FOR VALUES IN ('a')`)
	for _, c := range []struct {
		table, want string
		found       bool
	}{
		{"ddl_pkd", "LIST (cache_name)", true},
		{"ddl_pkd2", `LIST ("Id")`, true},
		{"ddl_pkd_a", "", false},
	} {
		got, found, err := e.deparser().PartKeyDef(context.Background(), e.class(c.table).OID)
		if err != nil || found != c.found || got != c.want {
			t.Errorf("%s: %q, %v, %v; want %q, %v", c.table, got, found, err, c.want, c.found)
		}
	}
}

// TestPartBoundDef: pg_get_expr of a relpartbound (get_rule_expr, ruleutils.c:10477).
func TestPartBoundDef(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_pbd (k varchar NOT NULL) PARTITION BY LIST (k)`)
	e.run(`CREATE TABLE ddl_pbd_a PARTITION OF ddl_pbd FOR VALUES IN ('a', 'b''c', NULL)`)
	e.run(`CREATE TABLE ddl_pbd_d PARTITION OF ddl_pbd DEFAULT`)
	e.run(`CREATE TABLE ddl_pbd2 (k int) PARTITION BY LIST (k)`)
	e.run(`CREATE TABLE ddl_pbd2_a PARTITION OF ddl_pbd2 FOR VALUES IN (1, -2, 30)`)
	for _, c := range []struct{ table, want string }{
		{"ddl_pbd_a", `FOR VALUES IN ('a', 'b''c', NULL)`},
		{"ddl_pbd_d", "DEFAULT"},
		{"ddl_pbd2_a", `FOR VALUES IN (1, '-2', 30)`},
	} {
		cl := e.class(c.table)
		for _, relid := range []uint32{cl.OID, 0} {
			got, found, err := e.deparser().GetExpr(context.Background(), cl.PartBound, relid, PrettyFlags(false))
			if err != nil || !found || got != c.want {
				t.Errorf("%s with relid %d: %q, %v, %v; want %q", c.table, relid, got, found, err, c.want)
			}
		}
	}
	if _, found, err := e.deparser().GetExpr(context.Background(), e.class("ddl_pbd_a").PartBound, 4000000000, PrettyFlags(false)); err != nil || found {
		t.Errorf("a relation that does not exist: found %v, %v", found, err)
	}
}

// TestPartitionBoundEqual: two partitions overlap when their values are equal for the btree operator class of the key,
// whatever the text of the constants (check_new_partition_bound, partbounds.c:2896).
func TestPartitionBoundEqual(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_pq_n (k numeric) PARTITION BY LIST (k)`)
	e.run(`CREATE TABLE ddl_pq_n1 PARTITION OF ddl_pq_n FOR VALUES IN (1.0)`)
	e.fails(`CREATE TABLE ddl_pq_n2 PARTITION OF ddl_pq_n FOR VALUES IN (1.00)`, "42P17", `partition "ddl_pq_n2" would overlap partition "ddl_pq_n1"`)
	e.run(`CREATE TABLE ddl_pq_n3 PARTITION OF ddl_pq_n FOR VALUES IN (2, 2.0, 3)`)
	e.run(`CREATE TABLE ddl_pq_f (k float8) PARTITION BY LIST (k)`)
	e.run(`CREATE TABLE ddl_pq_f1 PARTITION OF ddl_pq_f FOR VALUES IN (0)`)
	e.fails(`CREATE TABLE ddl_pq_f2 PARTITION OF ddl_pq_f FOR VALUES IN ('-0')`, "42P17", `partition "ddl_pq_f2" would overlap partition "ddl_pq_f1"`)
	e.run(`CREATE TABLE ddl_pq_f3 PARTITION OF ddl_pq_f FOR VALUES IN ('NaN')`)
	e.fails(`CREATE TABLE ddl_pq_f4 PARTITION OF ddl_pq_f FOR VALUES IN ('nan')`, "42P17", `partition "ddl_pq_f4" would overlap partition "ddl_pq_f3"`)
	e.run(`CREATE TABLE ddl_pq_b (k char(3)) PARTITION BY LIST (k)`)
	e.run(`CREATE TABLE ddl_pq_b1 PARTITION OF ddl_pq_b FOR VALUES IN ('a')`)
	e.fails(`CREATE TABLE ddl_pq_b2 PARTITION OF ddl_pq_b FOR VALUES IN ('a  ')`, "42P17", `partition "ddl_pq_b2" would overlap partition "ddl_pq_b1"`)
}

// TestPartitionNoInherit: a partitioned table has no NO INHERIT constraint.
func TestPartitionNoInherit(t *testing.T) {
	e := newEnv(t)
	const nn = "not-null constraints on partitioned tables cannot be NO INHERIT"
	e.fails(`CREATE TABLE ddl_pni (a int NOT NULL NO INHERIT) PARTITION BY LIST (a)`, "0A000", nn)
	e.fails(`CREATE TABLE ddl_pni (a int, NOT NULL a NO INHERIT) PARTITION BY LIST (a)`, "0A000", nn)
	e.fails(`CREATE TABLE ddl_pni (a int, w int, CHECK (w < 5) NO INHERIT) PARTITION BY LIST (a)`, "42P16", `cannot add NO INHERIT constraint to partitioned table "ddl_pni"`)
	e.fails(`CREATE TABLE ddl_pni (a int, w int CHECK (w < 5) NO INHERIT) PARTITION BY LIST (a)`, "42P16", `cannot add NO INHERIT constraint to partitioned table "ddl_pni"`)
	e.fails(`CREATE TABLE ddl_pni (a int NOT NULL NO INHERIT, w int CHECK (w < 5) NO INHERIT) PARTITION BY LIST (a)`, "0A000", nn)
	e.run(`CREATE TABLE ddl_pni (a int NOT NULL, w int CHECK (w < 5)) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_pni2 (a int NOT NULL NO INHERIT, w int CHECK (w < 5) NO INHERIT)`)
}

// TestPartitionMany: a list partitioned table has more than the 997 partitions that SQLite's expression depth
// of 1000 allows for the routing CHECK, the OR of the conditions of the partitions, and for the probe of the
// default partition, which ANDs the bound with the NOT of that OR.
func TestPartitionMany(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_pm (a int, b int) PARTITION BY LIST (a)`)
	for i := 1; i <= 1000; i++ {
		if _, err := e.exec(fmt.Sprintf(`CREATE TABLE ddl_pm_%d PARTITION OF ddl_pm FOR VALUES IN (%d)`, i, i)); err != nil {
			t.Fatalf("partition %d: %v", i, err)
		}
	}
	e.checkPhys()
	e.run(`CREATE TABLE ddl_pm_d PARTITION OF ddl_pm DEFAULT`)
	e.run(`CREATE TABLE ddl_pm_1001 PARTITION OF ddl_pm FOR VALUES IN (1001)`)

	// The same for RANGE, where each bound is an AND of a few terms.
	e.run(`CREATE TABLE ddl_pr (a int, b int) PARTITION BY RANGE (a, b)`)
	for i := 1; i <= 500; i++ {
		if _, err := e.exec(fmt.Sprintf(`CREATE TABLE ddl_pr_%d PARTITION OF ddl_pr FOR VALUES FROM (%d, 0) TO (%d, 0)`, i, i, i+1)); err != nil {
			t.Fatalf("range partition %d: %v", i, err)
		}
	}
	e.checkPhys()
	e.run(`CREATE TABLE ddl_pr_d PARTITION OF ddl_pr DEFAULT`)
	e.run(`CREATE TABLE ddl_pr_501 PARTITION OF ddl_pr FOR VALUES FROM (501, 0) TO (502, 0)`)
}

// TestPartitionInstallResolvesRoot: a partition has the SQLite table of the root of its tree, so installing the DDL of
// a partition writes that of the root, with its foreign key and its CHECK (PhysDDL and installDDL resolve a tree member
// to its root in one place).
func TestPartitionInstallResolvesRoot(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	ctx := context.Background()
	e.run(`CREATE TABLE ddl_ir_pk (id int PRIMARY KEY)`)
	e.run(`CREATE TABLE ddl_ir (a int, b int CHECK (b > 0), r int REFERENCES ddl_ir_pk) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_ir1 PARTITION OF ddl_ir FOR VALUES IN (1)`)
	e.run(`CREATE TABLE ddl_ir2 PARTITION OF ddl_ir FOR VALUES IN (2) PARTITION BY LIST (b)`)
	e.run(`CREATE TABLE ddl_ir2a PARTITION OF ddl_ir2 FOR VALUES IN (1)`)
	want := e.schemaText("ddl_ir")
	if !strings.Contains(want, "CASE") {
		t.Fatalf("the routing CHECK of a tree with two levels has no CASE: %s", want)
	}
	for _, frag := range []string{"FOREIGN KEY", "CHECK ((c2", "CONSTRAINT p"} {
		if !strings.Contains(want, frag) {
			t.Fatalf("SQLite table of the root lacks %q: %s", frag, want)
		}
	}
	leaf := e.class("ddl_ir1")
	if got, err := PhysDDL(ctx, e.x.Tx.Snapshot, leaf.OID); err != nil || got != want {
		t.Errorf("PhysDDL(partition) = %s, %v; want the root's %s", got, err, want)
	}
	if err := installDDL(ctx, e.x, leaf.OID); err != nil {
		t.Fatal(err)
	}
	if got := e.schemaText("ddl_ir"); got != want {
		t.Errorf("after installDDL(partition):\n got  %s\n want %s", got, want)
	}
	// The same for a partitioned partition and the partition below it: the table is the root's, at every depth.
	for _, name := range []string{"ddl_ir2", "ddl_ir2a"} {
		cl := e.class(name)
		if got, err := PhysDDL(ctx, e.x.Tx.Snapshot, cl.OID); err != nil || got != want {
			t.Errorf("PhysDDL(%s) = %s, %v; want the root's %s", name, got, err, want)
		}
		if err := installDDL(ctx, e.x, cl.OID); err != nil {
			t.Fatal(err)
		}
		if got := e.schemaText("ddl_ir"); got != want {
			t.Errorf("after installDDL(%s):\n got  %s\n want %s", name, got, want)
		}
	}
	e.checkPhys()
}

// TestPartitionSub: a partition that is partitioned itself (DefineRelation, tablecmds.c:1021; StorePartitionKey,
// heap.c:3777): its rows are those of the root's SQLite table, whose routing CHECK has a level of CASE for each
// partitioned table, and the unique indexes of the tree must include the key of every level (DefineIndex, indexcmds.c:1019).
func TestPartitionSub(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_sp (a int NOT NULL, b int NOT NULL, c text, PRIMARY KEY (a, b)) PARTITION BY RANGE (a)`)
	e.run(`CREATE TABLE ddl_sp1 PARTITION OF ddl_sp FOR VALUES FROM (0) TO (100) PARTITION BY LIST (b)`)
	e.run(`CREATE TABLE ddl_sp1a PARTITION OF ddl_sp1 FOR VALUES IN (1, 2)`)
	e.run(`CREATE TABLE ddl_sp1d PARTITION OF ddl_sp1 DEFAULT`)
	e.run(`CREATE TABLE ddl_sp2 PARTITION OF ddl_sp FOR VALUES FROM (100) TO (200)`)
	e.run(`CREATE TABLE ddl_sp3 PARTITION OF ddl_sp DEFAULT PARTITION BY RANGE (b)`)
	e.run(`CREATE TABLE ddl_sp3a PARTITION OF ddl_sp3 FOR VALUES FROM (MINVALUE) TO (0)`)
	for _, c := range []struct{ sql, want string }{
		{`SELECT c.relname, relkind, relispartition, relhassubclass, partstrat, partnatts, partdefid FROM pg_partitioned_table JOIN pg_class c ON c.oid = partrelid ORDER BY 1`,
			"[[ddl_sp p 0 1 r 1 " + fmt.Sprint(e.class("ddl_sp3").OID) + "] [ddl_sp1 p 1 1 l 1 " + fmt.Sprint(e.class("ddl_sp1d").OID) + "] [ddl_sp3 p 1 1 r 1 0]]"},
		{`SELECT relname, relkind, relispartition FROM pg_class WHERE relname LIKE 'ddl\_sp%' ESCAPE '\' AND relkind IN ('r', 'p') ORDER BY 1`,
			"[[ddl_sp p 0] [ddl_sp1 p 1] [ddl_sp1a r 1] [ddl_sp1d r 1] [ddl_sp2 r 1] [ddl_sp3 p 1] [ddl_sp3a r 1]]"},
		{`SELECT c.relname, p.relname FROM pg_inherits JOIN pg_class c ON c.oid = inhrelid JOIN pg_class p ON p.oid = inhparent ORDER BY 1`,
			"[[ddl_sp1 ddl_sp] [ddl_sp1a ddl_sp1] [ddl_sp1d ddl_sp1] [ddl_sp2 ddl_sp] [ddl_sp3 ddl_sp] [ddl_sp3a ddl_sp3]]"},
	} {
		if got := fmt.Sprint(e.rows(c.sql)); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.sql, got, c.want)
		}
	}
	// The key of the partitioned partition is one that its columns, which are the root's, own, and the table has deps on its opclass.
	if got := e.depList(catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: e.class("ddl_sp1").OID, SubID: 2}); len(got) == 0 {
		t.Errorf("no dependency of the key column of ddl_sp1: %v", got)
	}
	leaf := e.class("ddl_sp1a")
	if leaf.Root != e.class("ddl_sp").OID || leaf.Parent != e.class("ddl_sp1").OID {
		t.Errorf("root and parent of ddl_sp1a: %d, %d", leaf.Root, leaf.Parent)
	}

	// The tree as the catalog reads it: all the partitions, those that hold rows, and the keys that decide where a row goes.
	ctx := context.Background()
	names := func(cls []*catalog.Class, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		var n []string
		for _, c := range cls {
			n = append(n, c.Name)
		}
		return strings.Join(n, " ")
	}
	snap := e.x.Tx.Snapshot
	if got := names(snap.DescendantsOf(ctx, e.class("ddl_sp").OID)); got != "ddl_sp1 ddl_sp1a ddl_sp1d ddl_sp2 ddl_sp3 ddl_sp3a" {
		t.Errorf("DescendantsOf(ddl_sp) = %s", got)
	}
	if got := names(snap.LeavesOf(ctx, e.class("ddl_sp1").OID)); got != "ddl_sp1a ddl_sp1d" {
		t.Errorf("LeavesOf(ddl_sp1) = %s", got)
	}
	if got, err := snap.KeyAttrsBelow(ctx, e.class("ddl_sp").OID); err != nil || fmt.Sprint(got) != "[1 2 2]" {
		t.Errorf("KeyAttrsBelow(ddl_sp) = %v, %v", got, err)
	}
	if got, err := snap.KeyAttrsAbove(ctx, e.class("ddl_sp1a")); err != nil || fmt.Sprint(got) != "[2 1]" {
		t.Errorf("KeyAttrsAbove(ddl_sp1a) = %v, %v", got, err)
	}
	if got, err := snap.KeyAttrsAbove(ctx, e.class("ddl_sp2")); err != nil || fmt.Sprint(got) != "[1]" {
		t.Errorf("KeyAttrsAbove(ddl_sp2) = %v, %v", got, err)
	}

	// The CHECK of the root's table is the tree of CASEs, and the rows that a level cannot place are refused.
	root := e.phys("ddl_sp")
	text := e.schemaText("ddl_sp")
	if n := strings.Count(text, "CASE"); n != 3 {
		t.Errorf("%d CASE in the table of the root, want one for each partitioned table: %s", n, text)
	}
	e.insertRows("ddl_sp", "c1, c2", "(5, 1)", "(5, 2)", "(5, 77)", "(99, -3)", "(150, 9)", "(300, -1)", "(-4, -1)", "(200, -5)")
	for _, bad := range []string{"300, 5", "-4, 0", "-4, 5", "200, 0"} {
		if _, err := e.x.Conn.Exec(context.Background(), "INSERT INTO "+root+" (c1, c2) VALUES ("+bad+")"); err == nil {
			t.Errorf("SQLite takes the row (%s) that the partitioned partition of its default has no partition for", bad)
		}
	}
	e.checkPhys()

	// A partitioned default partition takes the rest, a leaf default under a partitioned one accepts all of its rows, and the
	// CHECK is not there for a tree whose every row finds a table.
	e.run(`CREATE TABLE ddl_sq (a int, b int) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_sq1 PARTITION OF ddl_sq DEFAULT PARTITION BY LIST (b)`)
	e.run(`CREATE TABLE ddl_sq1d PARTITION OF ddl_sq1 DEFAULT`)
	if got := e.schemaText("ddl_sq"); strings.Contains(got, "CHECK") {
		t.Errorf("a tree of defaults has a CHECK: %s", got)
	}
	e.run(`CREATE TABLE ddl_sq1a PARTITION OF ddl_sq1 FOR VALUES IN (1)`)
	if got := e.schemaText("ddl_sq"); strings.Contains(got, "CHECK") {
		t.Errorf("a tree that a default at every level takes has a CHECK: %s", got)
	}

	// The unique indexes of the tree include the key of each level.
	e.settle()
	pe := e.wantFail(`CREATE TABLE ddl_sp4 PARTITION OF ddl_sp FOR VALUES FROM (400) TO (500) PARTITION BY LIST (c)`, "0A000", "unique constraint on partitioned table must include all partitioning columns", "")
	if want := `PRIMARY KEY constraint on table "ddl_sp4" lacks column "c" which is part of the partition key.`; pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
	e.run(`CREATE TABLE ddl_sp4 PARTITION OF ddl_sp FOR VALUES FROM (400) TO (500) PARTITION BY RANGE (b, a)`)
	e.run(`CREATE TABLE ddl_su (a int, b int, c int) PARTITION BY RANGE (a)`)
	e.run(`CREATE TABLE ddl_su1 PARTITION OF ddl_su FOR VALUES FROM (0) TO (10) PARTITION BY LIST (b)`)
	e.settle()
	pe = e.wantFail(`CREATE UNIQUE INDEX ddl_su_i ON ddl_su (a, c)`, "0A000", "unique constraint on partitioned table must include all partitioning columns", "")
	if want := `UNIQUE constraint on table "ddl_su1" lacks column "b" which is part of the partition key.`; pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
	pe = e.wantFail(`CREATE UNIQUE INDEX ddl_su_i ON ddl_su (c)`, "0A000", "unique constraint on partitioned table must include all partitioning columns", "")
	if want := `UNIQUE constraint on table "ddl_su" lacks column "a" which is part of the partition key.`; pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
	e.run(`CREATE UNIQUE INDEX ddl_su_i ON ddl_su (b, a)`)

	// The bounds are those of the partitioned table above, whose condition the new one adds to its own, and a partition of the
	// default of a level must leave the default's rows alone.
	e.settle()
	e.wantFail(`CREATE TABLE ddl_sp1x PARTITION OF ddl_sp1 FOR VALUES IN (2)`, "42P17", `partition "ddl_sp1x" would overlap partition "ddl_sp1a"`, "2)")
	e.run(`CREATE TABLE ddl_sp3b PARTITION OF ddl_sp3 FOR VALUES FROM (0) TO (10)`)
	e.wantFail(`CREATE TABLE ddl_sp3c PARTITION OF ddl_sp3 FOR VALUES FROM (-4) TO (1)`, "42P17", `partition "ddl_sp3c" would overlap partition "ddl_sp3a"`, "-4) TO")
	e.run(`CREATE TABLE ddl_sp3d PARTITION OF ddl_sp3 DEFAULT`)
	e.insertRows("ddl_sp", "c1, c2", "(-4, 10)")
	e.settle()
	e.wantFail(`CREATE TABLE ddl_sp3c PARTITION OF ddl_sp3 FOR VALUES FROM (10) TO (20)`, "23514", `updated partition constraint for default partition "ddl_sp3d" would be violated by some row`, "")
	e.checkPhys()
}

// TestPartitionBoundOfOtherStrategy: a partition whose bound is not of its parent's strategy (a catalog written by
// another version, or damaged) is an internal error where the qualification is worked out, and not a panic.
func TestPartitionBoundOfOtherStrategy(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_bs_r (a int, b int) PARTITION BY RANGE (a, b)`)
	e.run(`CREATE TABLE ddl_bs_r1 PARTITION OF ddl_bs_r FOR VALUES FROM (1, 1) TO (2, 2)`)
	e.run(`CREATE TABLE ddl_bs_l (a int) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_bs_l1 PARTITION OF ddl_bs_l FOR VALUES IN (1)`)
	ctx := context.Background()
	inRange, inList := *e.class("ddl_bs_r1"), *e.class("ddl_bs_l1")
	inRange.PartBound, inList.PartBound = e.class("ddl_bs_l1").PartBound, e.class("ddl_bs_r1").PartBound
	for _, c := range []*catalog.Class{&inRange, &inList} {
		_, err := analyze.PartitionLocalQual(ctx, e.x.Tx.Snapshot, c)
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != pgerr.InternalError || !strings.Contains(pe.Message, "partition bound") {
			t.Errorf("%s with the bound of the other strategy: %v", c.Name, err)
		}
	}
}

// TestPartitionIndexErrorOrder: a unique index whose columns lack the key of more than one partitioned partition is
// refused for the first of them in the order of the partition descriptor, which is that of the bounds (the smallest
// value of a LIST partition, the lower bound of a RANGE one, the DEFAULT partition last), as DefineIndex finds it, and
// not in the order the partitions were made.
func TestPartitionIndexErrorOrder(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_io (a int, b int, c int) PARTITION BY LIST (a)`)
	e.run(`CREATE TABLE ddl_io_x PARTITION OF ddl_io DEFAULT PARTITION BY LIST (c)`)
	e.run(`CREATE TABLE ddl_io_n PARTITION OF ddl_io FOR VALUES IN (NULL) PARTITION BY LIST (c)`)
	e.run(`CREATE TABLE ddl_io_b PARTITION OF ddl_io FOR VALUES IN (7, 2) PARTITION BY LIST (b)`)
	e.run(`CREATE TABLE ddl_io_c PARTITION OF ddl_io FOR VALUES IN (1, 9) PARTITION BY LIST (c)`)
	e.run(`CREATE TABLE ddl_ir (a int, b int, c int) PARTITION BY RANGE (a)`)
	e.run(`CREATE TABLE ddl_ir_d PARTITION OF ddl_ir DEFAULT PARTITION BY LIST (c)`)
	e.run(`CREATE TABLE ddl_ir_2 PARTITION OF ddl_ir FOR VALUES FROM (10) TO (20) PARTITION BY LIST (b)`)
	e.run(`CREATE TABLE ddl_ir_1 PARTITION OF ddl_ir FOR VALUES FROM (0) TO (10) PARTITION BY LIST (c)`)
	e.settle()
	for _, c := range []struct{ sql, table, col string }{
		{`CREATE UNIQUE INDEX ddl_io_i ON ddl_io (a)`, "ddl_io_c", "c"},
		{`CREATE UNIQUE INDEX ddl_ir_i ON ddl_ir (a)`, "ddl_ir_1", "c"},
	} {
		pe := e.wantFail(c.sql, "0A000", "unique constraint on partitioned table must include all partitioning columns", "")
		if want := `UNIQUE constraint on table "` + c.table + `" lacks column "` + c.col + `" which is part of the partition key.`; pe.Detail != want {
			t.Errorf("%s: detail %q, want %q", c.sql, pe.Detail, want)
		}
	}
	// With the column of the first given, the next in order is named.
	pe := e.wantFail(`CREATE UNIQUE INDEX ddl_io_i ON ddl_io (a, c)`, "0A000", "unique constraint on partitioned table must include all partitioning columns", "")
	if want := `UNIQUE constraint on table "ddl_io_b" lacks column "b" which is part of the partition key.`; pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
	pe = e.wantFail(`CREATE UNIQUE INDEX ddl_io_i ON ddl_io (a, b)`, "0A000", "unique constraint on partitioned table must include all partitioning columns", "")
	if want := `UNIQUE constraint on table "ddl_io_c" lacks column "c" which is part of the partition key.`; pe.Detail != want {
		t.Errorf("detail %q, want %q", pe.Detail, want)
	}
}

// TestPartitionAlter is tests/golden/ddl/partitioned_alter.sql: the subcommands of ALTER TABLE that a partitioned table and
// a partition take (ATPrepCmd, tablecmds.c:4927), the ones that go to the partitions below (ATSimpleRecursion) and the
// ones that do not.
func TestPartitionAlter(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_pal (id int, c1 text, c2 int DEFAULT 5, c3 text) PARTITION BY LIST (c1)`)
	e.run(`CREATE TABLE ddl_pal_a PARTITION OF ddl_pal FOR VALUES IN ('a') PARTITION BY RANGE (c2)`)
	e.run(`CREATE TABLE ddl_pal_a1 PARTITION OF ddl_pal_a FOR VALUES FROM (0) TO (10)`)
	e.run(`CREATE TABLE ddl_pal_b PARTITION OF ddl_pal FOR VALUES IN ('b')`)
	defaults := func() string {
		return fmt.Sprint(e.rows(`SELECT c.relname, a.attname, d.adnum FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid
			JOIN pg_attrdef d ON d.adrelid = c.oid AND d.adnum = a.attnum WHERE c.relname LIKE 'ddl\_pal%' ESCAPE '\' AND a.atthasdef ORDER BY 1, 2`))
	}
	if got := defaults(); got != "[[ddl_pal c2 3] [ddl_pal_a c2 3] [ddl_pal_a1 c2 3] [ddl_pal_b c2 3]]" {
		t.Fatalf("defaults %s", got)
	}

	// SET and DROP DEFAULT go down the tree, to every depth, unless ONLY.
	e.run(`ALTER TABLE ddl_pal ALTER COLUMN id SET DEFAULT 7`)
	if got := defaults(); !strings.Contains(got, "ddl_pal_a1 id 1") || !strings.Contains(got, "ddl_pal_b id 1") || !strings.Contains(got, "ddl_pal_a id 1") {
		t.Errorf("defaults after SET DEFAULT on the root %s", got)
	}
	e.run(`ALTER TABLE ONLY ddl_pal ALTER COLUMN c3 SET DEFAULT 'x'`)
	e.run(`ALTER TABLE ddl_pal_b ALTER COLUMN c2 DROP DEFAULT`)
	e.run(`ALTER TABLE ONLY ddl_pal_a ALTER COLUMN c2 DROP DEFAULT`)
	if got := defaults(); got != "[[ddl_pal c2 3] [ddl_pal c3 4] [ddl_pal id 1] [ddl_pal_a id 1] [ddl_pal_a1 c2 3] [ddl_pal_a1 id 1] [ddl_pal_b id 1]]" {
		t.Errorf("defaults after ONLY and a partition %s", got)
	}
	e.run(`ALTER TABLE ddl_pal ALTER COLUMN c2 DROP DEFAULT, ALTER COLUMN c2 SET DEFAULT 6`)
	if got := e.scalar(`SELECT count(*) FROM pg_attrdef WHERE adnum = 3`); got != "4" {
		t.Errorf("%s defaults of c2 after DROP and SET in one statement, want 4", got)
	}
	e.settle()
	e.fails(`ALTER TABLE ddl_pal ALTER COLUMN nope SET DEFAULT 1`, "42703", `column "nope" of relation "ddl_pal" does not exist`)
	e.fails(`ALTER TABLE ddl_pal_a1 ALTER COLUMN nope DROP DEFAULT`, "42703", `column "nope" of relation "ddl_pal_a1" does not exist`)
	e.fails(`ALTER TABLE ddl_pal ALTER COLUMN xmin SET DEFAULT 1`, "0A000", `cannot alter system column "xmin"`)

	// The partitions come level by level, each level in the order of OIDs, as find_all_inheritors gives them.
	if all, err := levelOrder(context.Background(), e.x, e.class("ddl_pal").OID); err != nil || fmt.Sprint(all) != fmt.Sprint([]uint32{
		e.class("ddl_pal_a").OID, e.class("ddl_pal_b").OID, e.class("ddl_pal_a1").OID}) {
		t.Errorf("levelOrder = %v, %v", all, err)
	}

	// SET STATISTICS and SET STORAGE too; the warning of a target that is too high comes once for each table.
	stat := func() string {
		return fmt.Sprint(e.rows(`SELECT c.relname, a.attname, a.attstattarget FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid
			WHERE c.relname LIKE 'ddl\_pal%' ESCAPE '\' AND a.attnum > 0 AND a.attstattarget IS NOT NULL ORDER BY 1, 2`))
	}
	e.run(`ALTER TABLE ddl_pal ALTER COLUMN c3 SET STATISTICS 100`)
	e.run(`ALTER TABLE ONLY ddl_pal_a ALTER COLUMN c1 SET STATISTICS 50`)
	if got := stat(); got != "[[ddl_pal c3 100] [ddl_pal_a c1 50] [ddl_pal_a c3 100] [ddl_pal_a1 c3 100] [ddl_pal_b c3 100]]" {
		t.Errorf("statistics targets %s", got)
	}
	e.notices = nil
	e.run(`ALTER TABLE ddl_pal ALTER COLUMN c2 SET STATISTICS 20000`)
	if len(e.notices) != 4 {
		t.Errorf("%d warnings, want one for each of the 4 tables", len(e.notices))
	}
	e.run(`ALTER TABLE ddl_pal ALTER COLUMN c3 SET STATISTICS -1`)
	if got := e.scalar(`SELECT count(*) FROM pg_attribute WHERE attstattarget = 100`); got != "0" {
		t.Errorf("%s targets left of 100", got)
	}
	e.run(`ALTER TABLE ddl_pal ALTER COLUMN c3 SET STORAGE external`)
	e.run(`ALTER TABLE ONLY ddl_pal_a ALTER COLUMN c1 SET STORAGE main`)
	if got := fmt.Sprint(e.rows(`SELECT c.relname, a.attstorage FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid
		WHERE c.relname LIKE 'ddl\_pal%' ESCAPE '\' AND a.attname IN ('c1', 'c3') ORDER BY 1, a.attname`)); got != "[[ddl_pal x] [ddl_pal e] [ddl_pal_a m] [ddl_pal_a e] [ddl_pal_a1 x] [ddl_pal_a1 e] [ddl_pal_b x] [ddl_pal_b e]]" {
		t.Errorf("storage %s", got)
	}

	// Column options are those of one table.
	e.run(`ALTER TABLE ddl_pal ALTER COLUMN c1 SET (n_distinct = 5)`)
	e.run(`ALTER TABLE ddl_pal_b ALTER COLUMN c3 SET (n_distinct_inherited = -0.5)`)
	opts := func(table string, num int16) string { return fmt.Sprint(e.attOptions(table, num)) }
	if got := opts("ddl_pal", 2) + opts("ddl_pal_b", 2) + opts("ddl_pal_b", 4) + opts("ddl_pal_a1", 2); got != "[n_distinct=5][][n_distinct_inherited=-0.5][]" {
		t.Errorf("attoptions %s", got)
	}

	// A partitioned table has no storage parameters, a partition those of a table.
	for _, sql := range []string{`SET (fillfactor = 70)`, `SET (nope = 1)`, `SET (autovacuum_enabled = false), SET (nope = 1)`} {
		pe := e.fails(`ALTER TABLE ddl_pal `+sql, "42809", "cannot specify storage parameters for a partitioned table")
		if pe.Hint != "Specify storage parameters for its leaf partitions instead." {
			t.Errorf("%s: hint %q", sql, pe.Hint)
		}
	}
	e.fails(`ALTER TABLE ONLY ddl_pal_a SET (fillfactor = 70)`, "42809", "cannot specify storage parameters for a partitioned table")
	e.fails(`ALTER TABLE ddl_pal SET (nope.nope = 1)`, "22023", `unrecognized parameter namespace "nope"`)
	e.fails(`ALTER TABLE ddl_pal RESET (fillfactor = 1)`, "42601", "RESET must not include values for parameters")
	e.run(`ALTER TABLE ddl_pal SET (toast.autovacuum_enabled = false)`)
	e.run(`ALTER TABLE ddl_pal RESET (fillfactor)`)
	e.run(`ALTER TABLE ddl_pal_b SET (fillfactor = 70)`)
	if got := fmt.Sprint(e.class("ddl_pal_b").Options, e.class("ddl_pal").Options, e.class("ddl_pal_a").Options); got != "[fillfactor=70] [] []" {
		t.Errorf("reloptions %s", got)
	}
	e.run(`ALTER TABLE ddl_pal_b RESET (fillfactor)`)

	// SET LOGGED and SET UNLOGGED are for tables, so a partitioned table, whatever its level, is 42809.
	for _, name := range []string{"ddl_pal", "ddl_pal_a"} {
		pe := e.fails(`ALTER TABLE `+name+` SET UNLOGGED, SET LOGGED`, "42809", `ALTER action SET UNLOGGED cannot be performed on relation "`+name+`"`)
		if pe.Detail != "This operation is not supported for partitioned tables." {
			t.Errorf("%s: detail %q", name, pe.Detail)
		}
	}

	// ENABLE and DISABLE TRIGGER: the triggers of the relation itself.
	e.run(`CREATE FUNCTION ddl_pal_f() RETURNS trigger AS 'ddltrig', 'trig_noop' LANGUAGE C`)
	e.run(`CREATE TRIGGER ddl_pal_t1 BEFORE INSERT ON ddl_pal_b FOR EACH ROW EXECUTE FUNCTION ddl_pal_f()`)
	e.run(`CREATE TRIGGER ddl_pal_t2 AFTER DELETE ON ddl_pal_b FOR EACH ROW EXECUTE FUNCTION ddl_pal_f()`)
	enabled := func() string {
		return fmt.Sprint(e.rows(`SELECT tgname, tgenabled FROM pg_trigger WHERE tgname LIKE 'ddl\_pal\_t%' ESCAPE '\' ORDER BY 1`))
	}
	e.run(`ALTER TABLE ddl_pal_b DISABLE TRIGGER ddl_pal_t1, ENABLE REPLICA TRIGGER ddl_pal_t2`)
	if got := enabled(); got != "[[ddl_pal_t1 D] [ddl_pal_t2 R]]" {
		t.Errorf("tgenabled %s", got)
	}
	e.run(`ALTER TABLE ddl_pal DISABLE TRIGGER ALL`)
	e.run(`ALTER TABLE ddl_pal_a ENABLE TRIGGER USER`)
	if got := enabled(); got != "[[ddl_pal_t1 D] [ddl_pal_t2 R]]" {
		t.Errorf("tgenabled after the partitioned tables %s", got)
	}
	e.run(`ALTER TABLE ddl_pal_b ENABLE TRIGGER ALL`)
	if got := enabled(); got != "[[ddl_pal_t1 O] [ddl_pal_t2 O]]" {
		t.Errorf("tgenabled after ENABLE TRIGGER ALL %s", got)
	}
	e.settle()
	e.fails(`ALTER TABLE ddl_pal DISABLE TRIGGER ddl_pal_t1`, "42704", `trigger "ddl_pal_t1" for table "ddl_pal" does not exist`)

	// What pqlite does not do on a partitioned table or a partition yet is 0A000, after the checks of the relation's kind
	// that PostgreSQL makes first, and a statement that fails changes nothing.
	for _, sql := range []string{
		`ALTER TABLE ddl_pal REPLICA IDENTITY FULL`,
		`ALTER TABLE ddl_pal ALTER COLUMN c2 SET DEFAULT 1, REPLICA IDENTITY FULL`,
	} {
		e.fails(sql, "0A000", "ALTER TABLE on partitioned tables is not supported in pqlite yet")
	}
	if got := e.scalar(`SELECT count(*) FROM pg_attrdef WHERE adnum = 3`); got != "4" {
		t.Errorf("%s defaults of c2 after a refused statement, want 4", got)
	}
}

// TestPartitionColumns is tests/golden/ddl/partitioned_columns.sql for what only pqlite has to get right: the tree is one
// SQLite table, so a column that is added, dropped or retyped on the root changes that table once and the catalog rows of
// every partition in step, with the same number in each, and a partition made after a drop has the dropped slot too.
func TestPartitionColumns(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_pc (id int, k text, r int, v int DEFAULT 5, w text CHECK (length(w) < 5)) PARTITION BY LIST (k)`)
	e.run(`CREATE TABLE ddl_pc_a PARTITION OF ddl_pc FOR VALUES IN ('a') PARTITION BY RANGE (r)`)
	e.run(`CREATE TABLE ddl_pc_a1 PARTITION OF ddl_pc_a FOR VALUES FROM (0) TO (10)`)
	e.run(`CREATE TABLE ddl_pc_a2 PARTITION OF ddl_pc_a DEFAULT`)
	e.run(`CREATE TABLE ddl_pc_b PARTITION OF ddl_pc FOR VALUES IN ('b')`)
	e.run(`CREATE INDEX ddl_pc_v ON ddl_pc (v)`)
	e.insertRows("ddl_pc", "c1, c2, c3, c4, c5", "(1, 'a', 1, 10, 'p')", "(2, 'a', 20, 20, 'q')", "(3, 'b', 3, 30, 'r')")
	tree := []string{"ddl_pc", "ddl_pc_a", "ddl_pc_a1", "ddl_pc_a2", "ddl_pc_b"}
	// cols is "name:number:type:dropped" of the columns of the table, dropped ones included.
	cols := func(table string) string {
		var out []string
		for _, r := range e.rows(`SELECT attname, attnum, atttypid, attisdropped, attinhcount FROM pg_attribute WHERE attrelid = ? AND attnum > 0 ORDER BY attnum`,
			int64(e.class(table).OID)) {
			out = append(out, strings.Join(r[:4], ":"))
		}
		return strings.Join(out, " ")
	}
	same := func(what string) {
		t.Helper()
		want := cols(tree[0])
		for _, name := range tree[1:] {
			if got := cols(name); got != want {
				t.Errorf("%s: columns of %s\n got  %s\n want %s", what, name, got, want)
			}
		}
	}
	root := e.phys("ddl_pc")

	// ADD COLUMN: the SQLite table of the root takes it once, the default fills the rows that are there, and each
	// partition has the column with the root's number and its default.
	e.run(`ALTER TABLE ddl_pc ADD COLUMN c1 int DEFAULT 7, ADD COLUMN c2 text, ADD COLUMN c3 int GENERATED ALWAYS AS (r * 2) STORED`)
	same("ADD COLUMN")
	if got := fmt.Sprint(e.rows(`SELECT c1, c6, c7, c8 FROM ` + root + ` ORDER BY c1`)); got != "[[1 7 <nil> 2] [2 7 <nil> 40] [3 7 <nil> 6]]" {
		t.Errorf("rows after ADD COLUMN %s", got)
	}
	if got := e.scalar(`SELECT count(*) FROM pg_attrdef WHERE adnum IN (6, 8)`); got != "10" {
		t.Errorf("%s defaults of the new columns, want 10", got)
	}
	if got := e.scalar(`SELECT count(*) FROM pg_attribute WHERE attname = 'c3' AND attgenerated = 's'`); got != "5" {
		t.Errorf("%s generated columns c3, want 5", got)
	}
	e.fails(`ALTER TABLE ONLY ddl_pc ADD COLUMN z int`, "42P16", "column must be added to child tables too")
	e.fails(`ALTER TABLE ONLY ddl_pc ADD COLUMN z int NOT NULL`, "42P16", "column must be added to child tables too")
	e.fails(`ALTER TABLE ddl_pc_a ADD COLUMN IF NOT EXISTS z int`, "42809", "cannot add column to a partition")
	e.fails(`ALTER TABLE ddl_pc ADD COLUMN z int NOT NULL`, "23502", `column "z" of relation "ddl_pc_a1" contains null values`)
	e.fails(`ALTER TABLE ddl_pc ADD COLUMN z int GENERATED ALWAYS AS IDENTITY`, "0A000", "ADD COLUMN with an identity on a partitioned table is not supported in pqlite yet")
	if got := e.scalar(`SELECT count(*) FROM pg_attribute WHERE attname = 'z'`); got != "0" {
		t.Errorf("%s columns z after the refused statements", got)
	}

	// DROP COLUMN: the column is dropped in every table, and the SQLite table of the root writes it as a dropped one.
	e.run(`ALTER TABLE ddl_pc DROP COLUMN w, DROP COLUMN c1`)
	same("DROP COLUMN")
	if got := e.scalar(`SELECT count(*) FROM pg_attribute WHERE attisdropped AND attrelid IN (SELECT oid FROM pg_class WHERE relname LIKE 'ddl\_pc%' ESCAPE '\')`); got != "10" {
		t.Errorf("%s dropped columns, want 2 in each of 5 tables", got)
	}
	if got := e.scalar(`SELECT count(*) FROM pg_constraint WHERE conname = 'ddl_pc_w_check'`); got != "0" {
		t.Errorf("%s CHECK constraints on the dropped column, want none", got)
	}
	if got := e.scalar(`SELECT sum(relchecks) FROM pg_class WHERE relname LIKE 'ddl\_pc%' ESCAPE '\'`); got != "0" {
		t.Errorf("relchecks add up to %s after the CHECK went with its column, want 0", got)
	}

	// A partition made after a drop has the dropped slots, so that its numbers are those of the root.
	e.run(`CREATE TABLE ddl_pc_c PARTITION OF ddl_pc FOR VALUES IN ('c')`)
	tree = append(tree, "ddl_pc_c")
	same("a partition made after a drop")
	e.insertRows("ddl_pc", "c1, c2, c3", "(4, 'c', 4)")
	if got := fmt.Sprint(e.rows(`SELECT c1, c2, c3, c4, c6, c7, c8 FROM ` + root + ` WHERE c1 = 4`)); got != "[[4 c 4 <nil> <nil> <nil> 8]]" {
		t.Errorf("row of the new partition %s", got)
	}
	e.run(`ALTER TABLE ddl_pc ADD COLUMN c4 date DEFAULT '2026-12-18'`)
	same("ADD COLUMN after a drop")
	if got := e.scalar(`SELECT count(*) FROM ` + root + ` WHERE c9 IS NOT NULL`); got != "4" {
		t.Errorf("%s rows have the default of the new column, want 4", got)
	}

	// The key columns of every level, the partitions and ONLY are refused, with what PostgreSQL says.
	e.fails(`ALTER TABLE ddl_pc DROP COLUMN k`, "42P16", `cannot drop column "k" because it is part of the partition key of relation "ddl_pc"`)
	e.fails(`ALTER TABLE ddl_pc DROP COLUMN r`, "42P16", `cannot drop column "r" because it is part of the partition key of relation "ddl_pc_a"`)
	e.fails(`ALTER TABLE ddl_pc_b DROP COLUMN v`, "42P16", `cannot drop inherited column "v"`)
	e.fails(`ALTER TABLE ONLY ddl_pc DROP COLUMN v`, "42P16", "cannot drop column from only the partitioned table when partitions exist")
	e.fails(`ALTER TABLE ddl_pc DROP COLUMN v, ADD COLUMN z int NOT NULL`, "23502", `column "z" of relation "ddl_pc_a1" contains null values`)

	// ALTER COLUMN TYPE: the SQLite column is converted once, the index on it is built again, the defaults of the
	// partitions follow the column.
	e.run(`ALTER TABLE ddl_pc ALTER COLUMN v TYPE bigint, ALTER COLUMN id TYPE text USING id::text || '!'`)
	same("ALTER COLUMN TYPE")
	if got := fmt.Sprint(e.rows(`SELECT c1, typeof(c1), c4, typeof(c4) FROM ` + root + ` ORDER BY c1`)); got != "[[1! text 10 integer] [2! text 20 integer] [3! text 30 integer] [4! text <nil> null]]" {
		t.Errorf("rows after ALTER COLUMN TYPE %s", got)
	}
	if got := e.scalar(`SELECT group_concat(DISTINCT atttypid) FROM pg_attribute WHERE attname = 'v'`); got != "20" {
		t.Errorf("types of v %s, want 20 (bigint) in every table", got)
	}
	if got := e.scalar(`SELECT count(*) FROM pg_attrdef d JOIN pg_attribute a ON a.attrelid = d.adrelid AND a.attnum = d.adnum WHERE a.attname = 'v'`); got != "6" {
		t.Errorf("%s defaults of v, want 6", got)
	}
	e.fails(`ALTER TABLE ddl_pc ALTER COLUMN k TYPE varchar`, "42P16", `cannot alter column "k" because it is part of the partition key of relation "ddl_pc"`)
	e.fails(`ALTER TABLE ddl_pc ALTER COLUMN r TYPE bigint`, "42P16", `cannot alter column "r" because it is part of the partition key of relation "ddl_pc_a"`)
	e.fails(`ALTER TABLE ddl_pc_a1 ALTER COLUMN v TYPE int`, "42P16", `cannot alter inherited column "v"`)
	e.fails(`ALTER TABLE ONLY ddl_pc ALTER COLUMN v TYPE int`, "42P16", `type of inherited column "v" must be changed in child tables too`)

	// RENAME COLUMN: the key columns too, and the SQLite table keeps its columns, which are named by number.
	e.run(`ALTER TABLE ddl_pc RENAME COLUMN k TO kk`)
	e.run(`ALTER TABLE ddl_pc RENAME COLUMN r TO rr`)
	if got := e.scalar(`SELECT group_concat(attname) FROM pg_attribute WHERE attrelid = ? AND attnum IN (2, 3)`, int64(e.class("ddl_pc_a2").OID)); got != "kk,rr" {
		t.Errorf("names in a partition after RENAME COLUMN %s", got)
	}
	e.fails(`ALTER TABLE ddl_pc_a RENAME COLUMN v TO vv`, "42P16", `cannot rename inherited column "v"`)
	e.fails(`ALTER TABLE ONLY ddl_pc RENAME COLUMN v TO vv`, "42P16", `inherited column "v" must be renamed in child tables too`)
	e.fails(`ALTER TABLE ddl_pc RENAME COLUMN v TO rr`, "42701", `column "rr" of relation "ddl_pc_a" already exists`)
	e.fails(`ALTER TABLE ddl_pc RENAME CONSTRAINT ddl_pc_a_check TO x`, "42704", `constraint "ddl_pc_a_check" for table "ddl_pc" does not exist`)
}

// TestPartitionConstraints is ALTER TABLE of the CHECK and NOT NULL constraints of a partitioned tree, which the golden
// ddl/partitioned_constraints records from PostgreSQL 18.7: they recurse to the partitions, which are given clones
// (coninhcount 1, not local) or merge what they have; those of a partition alone are enforced on its rows and no others; a
// scan of the rows names the partition that holds them; and the one SQLite table of the tree is as PhysDDL says after each.
func TestPartitionConstraints(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_pn (id int, k text, r int, v int) PARTITION BY LIST (k)`)
	e.run(`CREATE TABLE ddl_pn_a PARTITION OF ddl_pn FOR VALUES IN ('a') PARTITION BY RANGE (r)`)
	e.run(`CREATE TABLE ddl_pn_a1 PARTITION OF ddl_pn_a FOR VALUES FROM (0) TO (10)`)
	e.run(`CREATE TABLE ddl_pn_a2 PARTITION OF ddl_pn_a DEFAULT`)
	e.run(`CREATE TABLE ddl_pn_b PARTITION OF ddl_pn FOR VALUES IN ('b')`)
	e.insertRows("ddl_pn", "c1, c2, c3, c4", "(1, 'a', 1, 10)", "(2, 'a', 20, 20)", "(3, 'b', 3, 30)")
	// cons is "table:name:type:local:inhcount:validated" of the constraints of the tables, sorted.
	cons := func(tables ...string) string {
		var out []string
		for _, tb := range tables {
			for _, r := range e.rows(`SELECT conname, contype, conislocal, coninhcount, convalidated FROM pg_constraint WHERE conrelid = ? AND contype IN ('c', 'n')`,
				int64(e.class(tb).OID)) {
				for _, i := range []int{2, 4} {
					r[i] = map[string]string{"0": "f", "1": "t"}[r[i]]
				}
				out = append(out, tb+":"+strings.Join(r, ":"))
			}
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	tree := []string{"ddl_pn", "ddl_pn_a", "ddl_pn_a1", "ddl_pn_a2", "ddl_pn_b"}
	del := func(where string) {
		t.Helper()
		if _, err := e.x.Conn.Exec(context.Background(), `DELETE FROM `+e.phys("ddl_pn")+` WHERE `+where); err != nil {
			t.Fatal(err)
		}
	}

	// ADD CHECK is stored in every table of the tree, and the rows of each partition are tested, the error naming the
	// partition that has them, in the order that the partitions come in.
	e.fails(`ALTER TABLE ddl_pn ADD CONSTRAINT ddl_pn_bad CHECK (v < 25)`, "23514", `check constraint "ddl_pn_bad" of relation "ddl_pn_b" is violated by some row`)
	e.fails(`ALTER TABLE ddl_pn ADD CONSTRAINT ddl_pn_bad CHECK (v < 15)`, "23514", `check constraint "ddl_pn_bad" of relation "ddl_pn_a2" is violated by some row`)
	e.fails(`ALTER TABLE ddl_pn_a ADD CONSTRAINT ddl_pn_bad CHECK (v < 15)`, "23514", `check constraint "ddl_pn_bad" of relation "ddl_pn_a2" is violated by some row`)
	e.fails(`ALTER TABLE ONLY ddl_pn ADD CONSTRAINT ddl_pn_c CHECK (v > 0)`, "42P16", "constraint must be added to child tables too")
	e.fails(`ALTER TABLE ONLY ddl_pn_a ADD CONSTRAINT ddl_pn_c CHECK (v > 0)`, "42P16", "constraint must be added to child tables too")
	e.fails(`ALTER TABLE ddl_pn ADD CONSTRAINT ddl_pn_c CHECK (v > 0) NO INHERIT`, "42P16", `cannot add NO INHERIT constraint to partitioned table "ddl_pn"`)
	e.run(`ALTER TABLE ddl_pn ADD CONSTRAINT ddl_pn_pos CHECK (v > 0)`)
	if got, want := cons(tree...), "ddl_pn:ddl_pn_pos:c:t:0:t ddl_pn_a:ddl_pn_pos:c:f:1:t ddl_pn_a1:ddl_pn_pos:c:f:1:t ddl_pn_a2:ddl_pn_pos:c:f:1:t ddl_pn_b:ddl_pn_pos:c:f:1:t"; !sameSet(got, want) {
		t.Errorf("after ADD CHECK\n got  %s\n want %s", got, want)
	}
	if got := e.scalar(`SELECT sum(relchecks) FROM pg_class WHERE relname LIKE 'ddl\_pn%' ESCAPE '\'`); got != "5" {
		t.Errorf("relchecks add up to %s, want 5", got)
	}

	// A CHECK of a partition alone is enforced for its rows and no other rows, and NO INHERIT is for a partition
	// that has none below it.
	e.fails(`ALTER TABLE ddl_pn_b ADD CONSTRAINT ddl_pn_b_v CHECK (v < 25)`, "23514", `check constraint "ddl_pn_b_v" of relation "ddl_pn_b" is violated by some row`)
	e.run(`ALTER TABLE ddl_pn_b ADD CONSTRAINT ddl_pn_b_v CHECK (v < 35)`)
	e.run(`ALTER TABLE ddl_pn_a ADD CONSTRAINT ddl_pn_a_v CHECK (v < 25)`)
	e.run(`ALTER TABLE ddl_pn_a1 ADD CONSTRAINT ddl_pn_a1_ni CHECK (v > 5) NO INHERIT`)
	if got := cons("ddl_pn_a", "ddl_pn_a1", "ddl_pn_b"); !sameSet(got, "ddl_pn_a:ddl_pn_pos:c:f:1:t ddl_pn_a:ddl_pn_a_v:c:t:0:t ddl_pn_a1:ddl_pn_pos:c:f:1:t ddl_pn_a1:ddl_pn_a_v:c:f:1:t ddl_pn_a1:ddl_pn_a1_ni:c:t:0:t ddl_pn_b:ddl_pn_pos:c:f:1:t ddl_pn_b:ddl_pn_b_v:c:t:0:t") {
		t.Errorf("after local CHECKs\n got  %s", got)
	}
	if got := e.schemaText("ddl_pn"); !strings.Contains(got, "CONSTRAINT k") {
		t.Errorf("the SQLite table of the tree has no guarded CHECK of a partition: %s", got)
	}
	if _, err := e.x.Conn.Exec(context.Background(), `INSERT INTO `+e.phys("ddl_pn")+` (c1, c2, c3, c4) VALUES (9, 'b', 1, 40)`); err == nil {
		t.Errorf("a row of ddl_pn_b that breaks its own CHECK was stored")
	}
	if _, err := e.x.Conn.Exec(context.Background(), `INSERT INTO `+e.phys("ddl_pn")+` (c1, c2, c3, c4) VALUES (9, 'a', 1, 4)`); err == nil {
		t.Errorf("a row of ddl_pn_a1 that breaks its own NO INHERIT CHECK was stored")
	}
	if _, err := e.x.Conn.Exec(context.Background(), `INSERT INTO `+e.phys("ddl_pn")+` (c1, c2, c3, c4) VALUES (9, 'a', 30, 4)`); err != nil {
		t.Errorf("a row of ddl_pn_a2 was refused by a CHECK of ddl_pn_a1: %v", err)
	}
	del("c1 = 9")

	// A name that is taken is merged only when the table above gives it, the partition having it as its own.
	e.run(`ALTER TABLE ddl_pn_b ADD CONSTRAINT ddl_pn_m CHECK (v > 1)`)
	e.fails(`ALTER TABLE ddl_pn ADD CONSTRAINT ddl_pn_m CHECK (v > 2)`, "42710", `constraint "ddl_pn_m" for relation "ddl_pn_b" already exists`)
	e.run(`ALTER TABLE ddl_pn ADD CONSTRAINT ddl_pn_m CHECK (v > 1)`)
	if got := e.lastNotice(); got != `NOTICE: merging constraint "ddl_pn_m" with inherited definition` {
		t.Errorf("notice %q", got)
	}
	if got := cons("ddl_pn_b"); !strings.Contains(got, "ddl_pn_b:ddl_pn_m:c:f:1:t") {
		t.Errorf("merged constraint: %s", got)
	}
	e.fails(`ALTER TABLE ddl_pn_b ADD CONSTRAINT ddl_pn_m CHECK (v > 1)`, "42710", `constraint "ddl_pn_m" for relation "ddl_pn_b" already exists`)

	// NOT VALID leaves the rows unread, VALIDATE reads those of the partitions that have it not valid.
	// (the row of ddl_pn_b that breaks it fails the integrity check of SQLite, so these do not check the table)
	ex := func(sql string) {
		t.Helper()
		if _, err := e.exec(sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	failsAs := func(sql, code, msg string) {
		t.Helper()
		e.settle()
		_, err := e.exec(sql)
		wantErr(t, err, code, msg)
		e.end("ROLLBACK")
		e.begin()
	}
	ex(`ALTER TABLE ddl_pn ADD CONSTRAINT ddl_pn_nv CHECK (v < 28) NOT VALID`)
	if got := cons(tree...); strings.Count(got, ":ddl_pn_nv:c:") != 5 || strings.Count(got, ":ddl_pn_nv:c:t:0:f")+strings.Count(got, ":ddl_pn_nv:c:f:1:f") != 5 {
		t.Errorf("NOT VALID clones: %s", got)
	}
	failsAs(`ALTER TABLE ddl_pn VALIDATE CONSTRAINT ddl_pn_nv`, "23514", `check constraint "ddl_pn_nv" of relation "ddl_pn_b" is violated by some row`)
	failsAs(`ALTER TABLE ONLY ddl_pn VALIDATE CONSTRAINT ddl_pn_nv`, "42P16", "constraint must be validated on child tables too")
	ex(`ALTER TABLE ddl_pn_a VALIDATE CONSTRAINT ddl_pn_nv`)
	if got := cons("ddl_pn", "ddl_pn_a", "ddl_pn_a1", "ddl_pn_b"); !strings.Contains(got, "ddl_pn_a1:ddl_pn_nv:c:f:1:t") || !strings.Contains(got, "ddl_pn:ddl_pn_nv:c:t:0:f") || !strings.Contains(got, "ddl_pn_b:ddl_pn_nv:c:f:1:f") {
		t.Errorf("after VALIDATE of ddl_pn_a: %s", got)
	}
	del("c1 = 3")
	e.run(`ALTER TABLE ddl_pn VALIDATE CONSTRAINT ddl_pn_nv`)
	if got := e.scalar(`SELECT count(*) FROM pg_constraint WHERE conname = 'ddl_pn_nv' AND convalidated`); got != "5" {
		t.Errorf("%s valid ddl_pn_nv, want 5", got)
	}

	// DROP CONSTRAINT: a partition cannot drop what it inherits; ONLY leaves the partitions the constraint as their own;
	// the table drops it from the partitions that have no other source.
	e.fails(`ALTER TABLE ddl_pn_a DROP CONSTRAINT ddl_pn_pos`, "42P16", `cannot drop inherited constraint "ddl_pn_pos" of relation "ddl_pn_a"`)
	e.run(`ALTER TABLE ONLY ddl_pn DROP CONSTRAINT ddl_pn_pos`)
	if got := cons("ddl_pn", "ddl_pn_a", "ddl_pn_a1", "ddl_pn_b"); strings.Contains(got, "ddl_pn:ddl_pn_pos") || !strings.Contains(got, "ddl_pn_a:ddl_pn_pos:c:t:0:t") ||
		!strings.Contains(got, "ddl_pn_a1:ddl_pn_pos:c:f:1:t") || !strings.Contains(got, "ddl_pn_b:ddl_pn_pos:c:t:0:t") {
		t.Errorf("after DROP ONLY: %s", got)
	}
	e.run(`ALTER TABLE ddl_pn_a DROP CONSTRAINT ddl_pn_pos`)
	e.run(`ALTER TABLE ddl_pn_b DROP CONSTRAINT ddl_pn_pos`)
	e.run(`ALTER TABLE ddl_pn DROP CONSTRAINT ddl_pn_nv`)
	e.run(`ALTER TABLE ddl_pn DROP CONSTRAINT IF EXISTS ddl_pn_nv`)
	if got := e.lastNotice(); got != `NOTICE: constraint "ddl_pn_nv" of relation "ddl_pn" does not exist, skipping` {
		t.Errorf("notice %q", got)
	}
	if got := e.scalar(`SELECT count(*) FROM pg_constraint WHERE conname IN ('ddl_pn_pos', 'ddl_pn_nv')`); got != "0" {
		t.Errorf("%s constraints left", got)
	}
	e.run(`ALTER TABLE ddl_pn DROP CONSTRAINT ddl_pn_m`)
	e.run(`ALTER TABLE ddl_pn_b DROP CONSTRAINT ddl_pn_b_v`)
	e.run(`ALTER TABLE ddl_pn_a DROP CONSTRAINT ddl_pn_a_v`)
	e.run(`ALTER TABLE ddl_pn_a1 DROP CONSTRAINT ddl_pn_a1_ni`)
	if got := e.scalar(`SELECT sum(relchecks) FROM pg_class WHERE relname LIKE 'ddl\_pn%' ESCAPE '\'`); got != "0" {
		t.Errorf("relchecks add up to %s, want 0", got)
	}
	if got := e.schemaText("ddl_pn"); strings.Contains(got, "CONSTRAINT k") {
		t.Errorf("a guarded CHECK is left in the SQLite table: %s", got)
	}

	// SET NOT NULL on a table is the constraint of the table and of each partition below, and its rows are scanned; on a
	// partition it is that partition's, and the column of the partitioned table stays NULL-able.
	e.insertRows("ddl_pn", "c1, c2, c3, c4", "(5, 'a', 2, NULL)")
	e.fails(`ALTER TABLE ONLY ddl_pn ALTER COLUMN v SET NOT NULL`, "42P16", "constraint must be added to child tables too")
	e.fails(`ALTER TABLE ddl_pn ALTER COLUMN v SET NOT NULL`, "23502", `column "v" of relation "ddl_pn_a1" contains null values`)
	e.run(`ALTER TABLE ddl_pn_b ALTER COLUMN v SET NOT NULL`)
	e.run(`ALTER TABLE ddl_pn_a2 ALTER COLUMN v SET NOT NULL`)
	if got := cons("ddl_pn", "ddl_pn_a2", "ddl_pn_b"); got != "ddl_pn_a2:ddl_pn_a2_v_not_null:n:t:0:t ddl_pn_b:ddl_pn_b_v_not_null:n:t:0:t" {
		t.Errorf("after SET NOT NULL on partitions: %s", got)
	}
	if _, err := e.x.Conn.Exec(context.Background(), `INSERT INTO `+e.phys("ddl_pn")+` (c1, c2, c3, c4) VALUES (9, 'b', 1, NULL)`); err == nil {
		t.Errorf("a NULL was stored in the NOT NULL column of ddl_pn_b")
	}
	if _, err := e.x.Conn.Exec(context.Background(), `INSERT INTO `+e.phys("ddl_pn")+` (c1, c2, c3, c4) VALUES (9, 'a', 1, NULL)`); err != nil {
		t.Errorf("a NULL in ddl_pn_a1 was refused: %v", err)
	}
	del("c1 IN (5, 9)")
	e.run(`ALTER TABLE ddl_pn_a ALTER COLUMN v SET NOT NULL`)
	e.run(`ALTER TABLE ddl_pn ALTER COLUMN v SET NOT NULL`)
	if got := cons(tree...); !sameSet(got, "ddl_pn:ddl_pn_v_not_null:n:t:0:t ddl_pn_a:ddl_pn_a_v_not_null:n:t:1:t ddl_pn_a1:ddl_pn_a_v_not_null:n:f:1:t ddl_pn_a2:ddl_pn_a2_v_not_null:n:t:1:t ddl_pn_b:ddl_pn_b_v_not_null:n:t:1:t") {
		t.Errorf("after SET NOT NULL: %s", got)
	}
	e.fails(`ALTER TABLE ddl_pn_a1 ALTER COLUMN v DROP NOT NULL`, "42P16", `column "v" is marked NOT NULL in parent table`)
	e.run(`ALTER TABLE ddl_pn DROP CONSTRAINT ddl_pn_v_not_null`)
	if got := cons(tree...); !sameSet(got, "ddl_pn_a:ddl_pn_a_v_not_null:n:t:0:t ddl_pn_a1:ddl_pn_a_v_not_null:n:f:1:t ddl_pn_a2:ddl_pn_a2_v_not_null:n:t:1:t ddl_pn_b:ddl_pn_b_v_not_null:n:t:0:t") {
		t.Errorf("after DROP of the NOT NULL of the root: %s", got)
	}
	e.run(`ALTER TABLE ddl_pn ALTER COLUMN v DROP NOT NULL`)
	e.run(`ALTER TABLE ddl_pn_a ALTER COLUMN v DROP NOT NULL`)
	e.run(`ALTER TABLE ddl_pn_a2 ALTER COLUMN v DROP NOT NULL`)
	e.run(`ALTER TABLE ddl_pn_b ALTER COLUMN v DROP NOT NULL`)
	if got := cons(tree...); got != "" {
		t.Errorf("constraints left: %s", got)
	}

	// ADD CONSTRAINT ... NOT NULL keeps the name of a partition that has one, and a table that has one of another name refuses.
	e.run(`ALTER TABLE ddl_pn_b ADD CONSTRAINT ddl_pn_rb NOT NULL r`)
	e.run(`ALTER TABLE ddl_pn ADD CONSTRAINT ddl_pn_r NOT NULL r`)
	if got := cons("ddl_pn", "ddl_pn_a1", "ddl_pn_b"); !sameSet(got, "ddl_pn:ddl_pn_r:n:t:0:t ddl_pn_a1:ddl_pn_r:n:f:1:t ddl_pn_b:ddl_pn_rb:n:t:1:t") {
		t.Errorf("after ADD CONSTRAINT NOT NULL: %s", got)
	}
	e.fails(`ALTER TABLE ddl_pn ADD CONSTRAINT ddl_pn_r2 NOT NULL r`, "55000", `cannot create not-null constraint "ddl_pn_r2" on column "r" of table "ddl_pn"`)
	e.fails(`ALTER TABLE ddl_pn ADD CONSTRAINT ddl_pn_n NOT NULL v NO INHERIT`, "0A000", "not-null constraints on partitioned tables cannot be NO INHERIT")

	// RENAME CONSTRAINT recurses; a partition cannot rename what it inherits, and ONLY needs a table without partitions.
	e.run(`ALTER TABLE ddl_pn ADD CONSTRAINT ddl_pn_w CHECK (v > 0)`)
	e.fails(`ALTER TABLE ddl_pn_a RENAME CONSTRAINT ddl_pn_w TO ddl_pn_x`, "42P16", `cannot rename inherited constraint "ddl_pn_w"`)
	e.fails(`ALTER TABLE ONLY ddl_pn RENAME CONSTRAINT ddl_pn_w TO ddl_pn_x`, "42P16", `inherited constraint "ddl_pn_w" must be renamed in child tables too`)
	e.fails(`ALTER TABLE ddl_pn RENAME CONSTRAINT ddl_pn_none TO ddl_pn_x`, "42704", `constraint "ddl_pn_none" for table "ddl_pn" does not exist`)
	e.fails(`ALTER TABLE ddl_pn RENAME CONSTRAINT ddl_pn_w TO ddl_pn_r`, "42710", `constraint "ddl_pn_r" for relation "ddl_pn_a" already exists`)
	e.run(`ALTER TABLE ddl_pn RENAME CONSTRAINT ddl_pn_w TO ddl_pn_x`)
	if got := e.scalar(`SELECT count(*) FROM pg_constraint WHERE conname = 'ddl_pn_x'`); got != "5" {
		t.Errorf("%s constraints ddl_pn_x after RENAME, want 5", got)
	}
	e.fails(`ALTER TABLE ddl_pn RENAME CONSTRAINT ddl_pn_r TO ddl_pn_rr`, "42704", `constraint "ddl_pn_r" for table "ddl_pn_b" does not exist`)
	e.fails(`ALTER TABLE ddl_pn_b RENAME CONSTRAINT ddl_pn_rb TO ddl_pn_rr`, "42P16", `cannot rename inherited constraint "ddl_pn_rb"`)
	e.run(`ALTER TABLE ddl_pn_a2 ADD CONSTRAINT ddl_pn_a2n NOT NULL id`)
	e.run(`ALTER TABLE ONLY ddl_pn_a2 RENAME CONSTRAINT ddl_pn_a2n TO ddl_pn_a2m`)
	if got := cons("ddl_pn_a2"); !strings.Contains(got, "ddl_pn_a2:ddl_pn_a2m:n:t:0:t") {
		t.Errorf("after RENAME of a NOT NULL: %s", got)
	}
	e.run(`ALTER TABLE ddl_pn_b ADD CONSTRAINT ddl_pn_bl CHECK (v < 99)`)
	e.run(`ALTER TABLE ONLY ddl_pn_b RENAME CONSTRAINT ddl_pn_bl TO ddl_pn_bl2`)
	e.run(`ALTER TABLE ddl_pn_b RENAME CONSTRAINT ddl_pn_bl2 TO ddl_pn_bl3`)
}

// sameSet reports whether the two lists of words, each a constraint, have the same words.
func sameSet(a, b string) bool {
	x, y := strings.Fields(a), strings.Fields(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

// TestPartitionConstraintsGone is what happens to the CHECK and NOT NULL that a partition has of its own when the partition,
// or the column they are on, goes: the SQLite table of the tree is written again without them.
func TestPartitionConstraintsGone(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_pg (id int, k text, v int) PARTITION BY LIST (k)`)
	e.run(`CREATE TABLE ddl_pg_a PARTITION OF ddl_pg FOR VALUES IN ('a')`)
	e.run(`CREATE TABLE ddl_pg_b PARTITION OF ddl_pg FOR VALUES IN ('b')`)
	e.run(`ALTER TABLE ddl_pg_b ADD CONSTRAINT ddl_pg_bv CHECK (v < 5)`)
	e.run(`ALTER TABLE ddl_pg_a ALTER COLUMN id SET NOT NULL`)
	if !strings.Contains(e.schemaText("ddl_pg"), "CONSTRAINT k") {
		t.Fatalf("no guarded CHECK in %s", e.schemaText("ddl_pg"))
	}
	e.run(`DROP TABLE ddl_pg_b`)
	if got := e.schemaText("ddl_pg"); strings.Count(got, "CONSTRAINT k") != 1 {
		t.Errorf("after DROP of the partition: %s", got)
	}
	e.run(`ALTER TABLE ddl_pg_a ADD CONSTRAINT ddl_pg_av CHECK (v < 5)`)
	e.run(`ALTER TABLE ddl_pg DROP COLUMN v`)
	if got := e.scalar(`SELECT count(*) FROM pg_constraint WHERE conname = 'ddl_pg_av'`); got != "0" {
		t.Errorf("%s constraints ddl_pg_av after DROP COLUMN", got)
	}
	if got := e.schemaText("ddl_pg"); strings.Count(got, "CONSTRAINT k") != 1 {
		t.Errorf("after DROP COLUMN: %s", got)
	}
	e.run(`ALTER TABLE ddl_pg_a ADD CONSTRAINT ddl_pg_ai CHECK (id < 5)`)
	e.run(`ALTER TABLE ddl_pg ALTER COLUMN id TYPE bigint`)
	e.insertRows("ddl_pg", "c1, c2", "(1, 'a')")
	if _, err := e.x.Conn.Exec(context.Background(), `INSERT INTO `+e.phys("ddl_pg")+` (c1, c2) VALUES (9, 'a')`); err == nil {
		t.Errorf("a row that breaks a CHECK of its partition was stored after ALTER COLUMN TYPE")
	}
	e.fails(`ALTER TABLE ddl_pg ALTER COLUMN id TYPE text USING id::text`, "42883", "operator does not exist: text < integer")
}

// A CHECK that a partition has of its own and merges with a NOT ENFORCED CHECK of the table above stays enforced
// for the rows of the partition, though it has coninhcount 1 then and the NOT ENFORCED one enforces nothing.
func TestPartitionConstraintsMergeNotEnforced(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_pe (k text, r int, v int) PARTITION BY LIST (k)`)
	e.run(`CREATE TABLE ddl_pe_b PARTITION OF ddl_pe FOR VALUES IN ('b')`)
	e.run(`CREATE TABLE ddl_pe_a PARTITION OF ddl_pe FOR VALUES IN ('a') PARTITION BY RANGE (r)`)
	e.run(`CREATE TABLE ddl_pe_a1 PARTITION OF ddl_pe_a FOR VALUES FROM (0) TO (10)`)
	e.run(`ALTER TABLE ddl_pe_b ADD CONSTRAINT m CHECK (v > 1)`)
	e.run(`ALTER TABLE ddl_pe_a1 ADD CONSTRAINT d CHECK (v > 1)`)
	e.run(`ALTER TABLE ddl_pe_a ADD CONSTRAINT d CHECK (v > 1) NOT ENFORCED`)
	e.run(`ALTER TABLE ddl_pe ADD CONSTRAINT m CHECK (v > 1) NOT ENFORCED`)
	ins := func(vals string) error {
		_, err := e.x.Conn.Exec(context.Background(), `INSERT INTO `+e.phys("ddl_pe")+` (c1, c2, c3) VALUES `+vals)
		return err
	}
	for _, v := range []string{"('b', 1, 0)", "('b', 1, 1)", "('a', 1, 0)", "('a', 1, 1)"} {
		if err := ins(v); err == nil {
			t.Errorf("the row %s that breaks an enforced CHECK was stored", v)
		}
	}
	if err := ins("('b', 1, 2), ('a', 1, 2)"); err != nil {
		t.Errorf("rows that break no enforced CHECK were refused: %v", err)
	}
	// The rows of other partitions and the NOT ENFORCED CHECKs of the tables above are not tested.
	e.run(`CREATE TABLE ddl_pe_c PARTITION OF ddl_pe FOR VALUES IN ('c')`)
	if err := ins("('c', 1, 0)"); err != nil {
		t.Errorf("a row of ddl_pe_c was refused: %v", err)
	}
}

// TestPartitionConstraintsKeys: foreign keys and the index constraints of ADD COLUMN on a partitioned table, and the forms
// that are not supported on a tree.
func TestPartitionConstraintsKeys(t *testing.T) {
	e := newEnv(t)
	e.x.Fn.Session = &seqSession{next: map[uint32]int64{}}
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_pk_ref (id int PRIMARY KEY)`)
	e.run(`CREATE TABLE ddl_pk (k text, r int) PARTITION BY LIST (k)`)
	e.run(`CREATE TABLE ddl_pk_a PARTITION OF ddl_pk FOR VALUES IN ('a')`)
	e.run(`CREATE TABLE ddl_pk_b PARTITION OF ddl_pk FOR VALUES IN ('b') PARTITION BY RANGE (r)`)
	e.run(`CREATE TABLE ddl_pk_b1 PARTITION OF ddl_pk_b DEFAULT`)
	e.insertRows("ddl_pk_ref", "c1", "(1)", "(2)")
	e.insertRows("ddl_pk", "c1, c2", "('a', 1)", "('a', 5)", "('b', 2)")
	ins := func(vals string) error {
		_, err := e.x.Conn.Exec(context.Background(), `INSERT INTO `+e.phys("ddl_pk")+` (c1, c2) VALUES `+vals)
		return err
	}

	// ADD FOREIGN KEY from a partitioned table: the rows of every partition are tested, and the key is enforced after.
	pe := e.fails(`ALTER TABLE ddl_pk ADD FOREIGN KEY (r) REFERENCES ddl_pk_ref`, "23503", `insert or update on table "ddl_pk" violates foreign key constraint "ddl_pk_r_fkey"`)
	if pe.Detail != `Key (r)=(5) is not present in table "ddl_pk_ref".` {
		t.Errorf("detail %q", pe.Detail)
	}
	if err := ins("('b', 9)"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.x.Conn.Exec(context.Background(), `DELETE FROM `+e.phys("ddl_pk")+` WHERE c2 IN (5, 9)`); err != nil {
		t.Fatal(err)
	}
	e.run(`ALTER TABLE ddl_pk ADD FOREIGN KEY (r) REFERENCES ddl_pk_ref`)
	for _, v := range []string{"('a', 7)", "('b', 7)"} {
		if err := ins(v); err == nil {
			t.Errorf("the row %s that has no key in the referenced table was stored", v)
		}
	}
	if err := ins("('a', 2), ('b', NULL)"); err != nil {
		t.Errorf("rows with a key or a NULL were refused: %v", err)
	}
	e.fails(`ALTER TABLE ddl_pk_a ADD FOREIGN KEY (r) REFERENCES ddl_pk_ref`, "0A000", "foreign keys on a partition are not supported in pqlite yet")

	// ADD COLUMN: CHECK and REFERENCES and serial are for every partition, UNIQUE and PRIMARY KEY lack the partition key.
	e.run(`ALTER TABLE ddl_pk ADD COLUMN c int DEFAULT 3 CHECK (c > 0), ADD COLUMN f int REFERENCES ddl_pk_ref, ADD COLUMN s serial`)
	if got := e.rows(`SELECT c3, c5 FROM ` + e.phys("ddl_pk") + ` ORDER BY c5`); len(got) != 4 || got[0][1] != "1" || got[3][1] != "4" || got[0][0] != "3" {
		t.Errorf("rows after ADD COLUMN %v", got)
	}
	cons := func(tb string) string {
		var out []string
		for _, r := range e.rows(`SELECT conname, contype, conislocal, coninhcount FROM pg_constraint WHERE conrelid = ? AND contype IN ('c', 'f')`, int64(e.class(tb).OID)) {
			out = append(out, strings.Join(r, ":"))
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	if got, want := cons("ddl_pk_b1"), "ddl_pk_c_check:c:0:1"; got != want {
		t.Errorf("constraints of ddl_pk_b1 %q, want %q", got, want)
	}
	if got, want := cons("ddl_pk"), "ddl_pk_c_check:c:1:0 ddl_pk_f_fkey:f:1:0 ddl_pk_r_fkey:f:1:0"; got != want {
		t.Errorf("constraints of ddl_pk %q, want %q", got, want)
	}
	if err := ins("('a', 1, 0, 0, 2)"); err == nil {
		t.Errorf("a row that breaks the CHECK of the new column was stored")
	}
	e.fails(`ALTER TABLE ddl_pk ADD COLUMN u int UNIQUE`, "0A000", `unique constraint on partitioned table must include all partitioning columns`)
	// The NOT NULL of a primary key column is tested when its subcommand is run, before the key is refused, so the table has no rows.
	e.run(`CREATE TABLE ddl_pk_e (k text, r int) PARTITION BY LIST (k)`)
	pe = e.fails(`ALTER TABLE ddl_pk_e ADD COLUMN u int PRIMARY KEY`, "0A000", `unique constraint on partitioned table must include all partitioning columns`)
	if pe.Detail != `PRIMARY KEY constraint on table "ddl_pk_e" lacks column "k" which is part of the partition key.` {
		t.Errorf("detail %q", pe.Detail)
	}

	// The index constraints that a tree does not take.
	e.fails(`ALTER TABLE ddl_pk_a ADD UNIQUE (k, r)`, "0A000", "unique and primary key constraints on a partition are not supported in pqlite yet")
	e.fails(`ALTER TABLE ddl_pk_b ADD UNIQUE (k, r)`, "0A000", "unique and primary key constraints on a partition are not supported in pqlite yet")
	e.fails(`ALTER TABLE ONLY ddl_pk ADD UNIQUE (k, r)`, "0A000", "unique and primary key constraints on only a partitioned table that has partitions are not supported in pqlite yet")
	e.fails(`ALTER TABLE ddl_pk ALTER CONSTRAINT ddl_pk_r_fkey DEFERRABLE`, "0A000", "ALTER TABLE on partitioned tables is not supported in pqlite yet")
	e.fails(`ALTER TABLE ddl_pk_b ALTER CONSTRAINT ddl_pk_c_check NO INHERIT`, "0A000", "ALTER TABLE on partitioned tables is not supported in pqlite yet")
}
