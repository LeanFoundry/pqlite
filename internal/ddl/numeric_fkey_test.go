package ddl

import (
	"context"
	"database/sql/driver"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestPhysDDLNumericCollation: a numeric column is TEXT COLLATE PGNUM whatever its typmod, with NOT NULL after it; the
// other types have the declarations that they had. A foreign key between numeric columns is the clause of any other,
// and a column added later has the collation too.
func TestPhysDDLNumericCollation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.run(`CREATE TABLE ddl_pc (a integer, n numeric NOT NULL, m numeric(8,2), c char(3), t text, g numeric)`)
	e.run(`ALTER TABLE ddl_pc DROP COLUMN g`)
	e.run(`ALTER TABLE ddl_pc ADD COLUMN h numeric(5)`)
	tbl := e.class("ddl_pc").OID
	got, err := PhysDDL(ctx, e.x.Tx.Snapshot, tbl)
	want := fmt.Sprintf(`CREATE TABLE t%d (c1 INTEGER, c2 TEXT COLLATE PGNUM NOT NULL, c3 TEXT COLLATE PGNUM, c4 TEXT COLLATE RTRIM, c5 TEXT, c6, c7 TEXT COLLATE PGNUM)`, tbl)
	if err != nil || got != want {
		t.Errorf("PhysDDL: %q, %v\n want %q", got, err, want)
	}
	e.run(`CREATE TABLE ddl_pc_p (id numeric PRIMARY KEY)`)
	e.run(`CREATE TABLE ddl_pc_c (a integer, p numeric(10,1) REFERENCES ddl_pc_p (id) ON DELETE CASCADE ON UPDATE SET NULL DEFERRABLE)`)
	c, p := e.class("ddl_pc_c").OID, e.class("ddl_pc_p").OID
	got, err = PhysDDL(ctx, e.x.Tx.Snapshot, c)
	want = fmt.Sprintf(`CREATE TABLE t%d (c1 INTEGER, c2 TEXT COLLATE PGNUM, CONSTRAINT k%d FOREIGN KEY (c2) REFERENCES t%d(c1) ON UPDATE SET NULL ON DELETE CASCADE DEFERRABLE INITIALLY IMMEDIATE)`,
		c, e.constraints(c)["ddl_pc_c_p_fkey"].OID, p)
	if err != nil || got != want {
		t.Errorf("PhysDDL of the child: %q, %v\n want %q", got, err, want)
	}
}

// sqliteIndexes are the SQLite indexes of the table name as name=statement, sorted.
func (e *env) sqliteIndexes(name string) []string {
	e.t.Helper()
	var out []string
	for _, r := range e.rows(`SELECT name || '=' || sql FROM sqlite_schema WHERE type = 'index' AND tbl_name = ? AND name GLOB 'i[0-9]*' ORDER BY name`, e.phys(name)) {
		out = append(out, r[0])
	}
	return out
}

// TestParentKeyIndex: a unique index that a foreign key can reference and that has a numeric key gets the plain index
// i<oid>f, always (QK2); it goes with its index, is made again by ALTER COLUMN TYPE, and is one of the targets of ON
// CONFLICT. No other index has one, and it has no pg_class or pg_index row (KD8, KD9).
func TestParentKeyIndex(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.run(`CREATE TABLE ddl_pk (id numeric PRIMARY KEY, a integer, b numeric(10,2), c integer, d numeric, e numeric, f numeric, g numeric)`)
	e.run(`CREATE UNIQUE INDEX ddl_pk_ab ON ddl_pk (a DESC, b)`)
	e.run(`CREATE UNIQUE INDEX ddl_pk_c ON ddl_pk (c)`)
	e.run(`CREATE INDEX ddl_pk_d ON ddl_pk (d)`)
	e.run(`CREATE UNIQUE INDEX ddl_pk_e ON ddl_pk (e) WHERE e > 0`)
	e.run(`CREATE UNIQUE INDEX ddl_pk_f ON ddl_pk ((f * 2))`)
	e.run(`CREATE UNIQUE INDEX ddl_pk_g ON ddl_pk (g) NULLS NOT DISTINCT INCLUDE (a)`)
	tbl := e.class("ddl_pk").OID
	id := func(name string) uint32 { return e.class(name).OID }
	want := []string{
		fmt.Sprintf(`i%d=CREATE UNIQUE INDEX i%d ON t%d (pgi(-20, c1))`, id("ddl_pk_pkey"), id("ddl_pk_pkey"), tbl),
		fmt.Sprintf(`i%df=CREATE UNIQUE INDEX i%df ON t%d (c1)`, id("ddl_pk_pkey"), id("ddl_pk_pkey"), tbl),
		fmt.Sprintf(`i%d=CREATE UNIQUE INDEX i%d ON t%d (c2 DESC, pgi(-20, c3))`, id("ddl_pk_ab"), id("ddl_pk_ab"), tbl),
		fmt.Sprintf(`i%df=CREATE UNIQUE INDEX i%df ON t%d (c2, c3)`, id("ddl_pk_ab"), id("ddl_pk_ab"), tbl),
		fmt.Sprintf(`i%d=CREATE UNIQUE INDEX i%d ON t%d (c4)`, id("ddl_pk_c"), id("ddl_pk_c"), tbl),
		fmt.Sprintf(`i%d=CREATE INDEX i%d ON t%d (pgi(-20, c5))`, id("ddl_pk_d"), id("ddl_pk_d"), tbl),
		fmt.Sprintf(`i%d=CREATE UNIQUE INDEX i%d ON t%d (pgi(-20, c6)) WHERE (pgi(-20, c6) > pgi(-20, pgi(1740, 0)))`, id("ddl_pk_e"), id("ddl_pk_e"), tbl),
		fmt.Sprintf(`i%d=CREATE UNIQUE INDEX i%d ON t%d (pgi(-20, pgi(1726, c7, pgi(1740, 2))))`, id("ddl_pk_f"), id("ddl_pk_f"), tbl),
		fmt.Sprintf(`i%d=CREATE UNIQUE INDEX i%d ON t%d (pgi(-20, c8))`, id("ddl_pk_g"), id("ddl_pk_g"), tbl),
		fmt.Sprintf(`i%df=CREATE UNIQUE INDEX i%df ON t%d (c8)`, id("ddl_pk_g"), id("ddl_pk_g"), tbl),
		fmt.Sprintf(`i%dn=CREATE UNIQUE INDEX i%dn ON t%d (c8 IS NULL, ifnull(pgi(-20, c8), 0))`, id("ddl_pk_g"), id("ddl_pk_g"), tbl),
	}
	slices.Sort(want)
	if got := e.sqliteIndexes("ddl_pk"); !slices.Equal(got, want) {
		t.Errorf("SQLite indexes:\n got  %q\n want %q", got, want)
	}

	// The catalog has the 7 indexes and no more: i<oid>f is not a relation.
	if got := e.scalar(`SELECT count(*) FROM pg_index WHERE indrelid = ?`, int64(tbl)); got != "7" {
		t.Errorf("%s pg_index rows, want 7", got)
	}
	if got := e.scalar(`SELECT count(*) FROM pg_class c JOIN pg_index i ON i.indexrelid = c.oid WHERE i.indrelid = ? AND c.relkind = 'i'`, int64(tbl)); got != "7" {
		t.Errorf("%s pg_class rows of those indexes, want 7", got)
	}
	if got := e.scalar(`SELECT count(*) FROM pg_class WHERE relkind = 'i' AND relname LIKE 'ddl\_pk%' ESCAPE '\'`); got != "7" {
		t.Errorf("%s index relations in pg_class, want 7", got)
	}

	// ON CONFLICT names every SQLite index of the key: the sort key, then i<oid>n, then i<oid>f.
	snap := e.x.Tx.Snapshot
	for _, c := range []struct {
		name string
		want [][]string
	}{
		{"ddl_pk_pkey", [][]string{{"pgi(-20, c1)"}, {"c1"}}},
		{"ddl_pk_ab", [][]string{{"c2", "pgi(-20, c3)"}, {"c2", "c3"}}},
		{"ddl_pk_c", [][]string{{"c4"}}},
		{"ddl_pk_g", [][]string{{"pgi(-20, c8)"}, {"c8 IS NULL", "ifnull(pgi(-20, c8), 0)"}, {"c8"}}},
	} {
		_, ix := e.indexRow(c.name)
		got, _, err := PhysConflictTargets(ctx, snap, ix, e.class("ddl_pk"))
		if err != nil || !equalTerms(got, c.want) {
			t.Errorf("%s: targets %q, %v, want %q", c.name, got, err, c.want)
		}
	}

	// The index takes i<oid>f with it, whether it goes alone or with its constraint or table.
	e.run(`DROP INDEX ddl_pk_ab`)
	e.run(`ALTER TABLE ddl_pk DROP CONSTRAINT ddl_pk_pkey`)
	if got := e.sqliteIndexes("ddl_pk"); len(got) != 7 {
		t.Errorf("SQLite indexes after the drops: %q, want 7", got)
	}
	e.run(`DROP INDEX ddl_pk_g`)

	// ALTER COLUMN TYPE makes it for a column that becomes numeric and drops it for one that stops being.
	e.run(`CREATE TABLE ddl_pk_t (k integer PRIMARY KEY, w integer UNIQUE)`)
	e.run(`ALTER TABLE ddl_pk_t ALTER COLUMN k TYPE numeric`)
	names := func() string {
		var out []string
		for _, s := range e.sqliteIndexes("ddl_pk_t") {
			out = append(out, s[:strings.Index(s, "=")])
		}
		return strings.Join(out, " ")
	}
	k, w := id("ddl_pk_t_pkey"), id("ddl_pk_t_w_key")
	if got, want := names(), fmt.Sprintf("i%d i%df i%d", k, k, w); got != want {
		t.Errorf("after ALTER TYPE to numeric: %s, want %s", got, want)
	}
	e.run(`ALTER TABLE ddl_pk_t ALTER COLUMN k TYPE bigint`)
	if got, want := names(), fmt.Sprintf("i%d i%d", k, w); got != want {
		t.Errorf("after ALTER TYPE to bigint: %s, want %s", got, want)
	}
	e.run(`DROP TABLE ddl_pk_t`)
	e.run(`DROP TABLE ddl_pk`)
}

func equalTerms(a, b [][]string) bool {
	return slices.EqualFunc(a, b, func(x, y []string) bool { return slices.Equal(x, y) })
}

// TestForeignKeyKeyTypeRefusals: a foreign key from an integer column to a numeric one is 0A000 (QK4), although
// PostgreSQL accepts it, and so is ON DELETE SET DEFAULT; the other direction is PostgreSQL's own error; numeric to
// numeric of any typmod is accepted.
func TestForeignKeyKeyTypeRefusals(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_kr_n (a numeric PRIMARY KEY)`)
	e.run(`CREATE TABLE ddl_kr_i (a integer PRIMARY KEY)`)
	e.settle()
	e.wantFail(`CREATE TABLE ddl_kr_x (a integer REFERENCES ddl_kr_n)`, "0A000", `foreign keys between columns of types integer and numeric are not supported in pqlite yet`, "")
	e.wantFail(`CREATE TABLE ddl_kr_x (a numeric REFERENCES ddl_kr_i)`, "42804", `foreign key constraint "ddl_kr_x_a_fkey" cannot be implemented`, "")
	e.wantFail(`CREATE TABLE ddl_kr_x (a numeric DEFAULT 1 REFERENCES ddl_kr_n ON DELETE SET DEFAULT)`, "0A000", `ON DELETE SET DEFAULT is not supported in pqlite yet`, "")
	e.run(`CREATE TABLE ddl_kr_y (a numeric(5,1) REFERENCES ddl_kr_n, b numeric REFERENCES ddl_kr_n (a))`)
}

// TestNumericForeignKeyEndToEnd: the foreign keys of numeric columns through a table's life, with the SQLite schema
// compared with the catalog after every statement (CheckPhys, which also runs integrity_check and foreign_key_check):
// every action, a self reference, a composite key, a key added later and dropped, a parent dropped with CASCADE. SQLite
// enforces the keys by value.
func TestNumericForeignKeyEndToEnd(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_ke_p (id numeric PRIMARY KEY, a integer, b numeric(10,2), UNIQUE (a, b))`)
	e.run(`CREATE TABLE ddl_ke_c (n numeric REFERENCES ddl_ke_p ON DELETE CASCADE ON UPDATE CASCADE, m numeric REFERENCES ddl_ke_p (id) ON DELETE SET NULL,
		a integer, b numeric, FOREIGN KEY (a, b) REFERENCES ddl_ke_p (a, b) DEFERRABLE INITIALLY DEFERRED)`)
	e.run(`CREATE TABLE ddl_ke_s (id numeric PRIMARY KEY, parent numeric REFERENCES ddl_ke_s)`)
	e.run(`CREATE TABLE ddl_ke_l (n numeric)`)
	p, c, s, l := e.phys("ddl_ke_p"), e.phys("ddl_ke_c"), e.phys("ddl_ke_s"), e.phys("ddl_ke_l")
	do := func(sql string, code string, args ...driver.Value) {
		t.Helper()
		// A statement that fails leaves the transaction as it was, as the savepoint of a statement does.
		_, err := e.x.Conn.Exec(ctx, sql, args...)
		if (code == "") != (err == nil) || code != "" && !isCode(err, code) {
			t.Errorf("%s %v: %v, want %q", sql, args, err, code)
		}
	}
	do(`INSERT INTO `+p+` VALUES ('1.0', 1, '1.50'), ('2', 1, '2.50'), ('3.00', 2, '1.50')`, "")
	do(`INSERT INTO `+c+` VALUES ('1.00', '2.000', 1, '1.5')`, "")
	do(`INSERT INTO `+c+` VALUES (NULL, NULL, 2, '1.500')`, "") // the composite key, by value
	do(`INSERT INTO `+c+` VALUES ('9', NULL, NULL, NULL)`, pgerr.ForeignKeyViolation)
	do(`INSERT INTO `+c+` VALUES (NULL, '9.0', NULL, NULL)`, pgerr.ForeignKeyViolation)
	e.checkPhys()
	childRows := func() string {
		return fmt.Sprint(e.rows(`SELECT ifnull(c1, 'null'), ifnull(c2, 'null') FROM ` + c + ` ORDER BY rowid`))
	}
	do(`UPDATE `+p+` SET c1 = '1.5' WHERE c1 = '1.00'`, "")
	if got := childRows(); got != "[[1.5 2.000] [null null]]" {
		t.Errorf("child after the cascade: %s", got)
	}
	do(`DELETE FROM `+p+` WHERE c1 = '2.0'`, "")
	if got := childRows(); got != "[[1.5 null] [null null]]" {
		t.Errorf("child after SET NULL: %s", got)
	}
	do(`INSERT INTO `+s+` VALUES ('1.0', NULL), ('2.0', '1.00'), ('3', '2')`, "")
	do(`INSERT INTO `+s+` VALUES ('4', '9')`, pgerr.ForeignKeyViolation)
	do(`DELETE FROM `+s+` WHERE c1 = '1'`, pgerr.ForeignKeyViolation)
	e.checkPhys()

	// A key added to a table that has rows, and dropped.
	do(`INSERT INTO `+l+` VALUES ('1.5'), ('7')`, "")
	e.settle()
	e.wantFail(`ALTER TABLE ddl_ke_l ADD FOREIGN KEY (n) REFERENCES ddl_ke_p (id)`, "23503", `insert or update on table "ddl_ke_l" violates foreign key constraint "ddl_ke_l_n_fkey"`, "")
	do(`DELETE FROM `+l+` WHERE c1 = '7'`, "")
	e.run(`ALTER TABLE ddl_ke_l ADD FOREIGN KEY (n) REFERENCES ddl_ke_p (id)`)
	do(`INSERT INTO `+l+` VALUES ('1.50000')`, "")
	do(`INSERT INTO `+l+` VALUES ('7')`, pgerr.ForeignKeyViolation)
	e.run(`ALTER TABLE ddl_ke_l DROP CONSTRAINT ddl_ke_l_n_fkey`)
	do(`INSERT INTO `+l+` VALUES ('7')`, "")

	// The parent goes with its keys, and its SQLite indexes with it.
	e.run(`DROP TABLE ddl_ke_p CASCADE`)
	e.run(`DROP TABLE ddl_ke_c`)
	e.run(`DROP TABLE ddl_ke_s`)
	e.run(`DROP TABLE ddl_ke_l`)
	if got := e.scalar(`SELECT count(*) FROM sqlite_schema WHERE type = 'index' AND tbl_name GLOB 't[0-9]*' AND name GLOB 'i[0-9]*'`); got != "0" {
		t.Errorf("%s SQLite indexes remain", got)
	}
}
