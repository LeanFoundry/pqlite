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

// TestPhysIndexDDLNumeric: a numeric key is indexed by its sort key pgi(-20, key), which is NULL for NULL and
// compares as PostgreSQL does (KD5). The text is the same for the plain, DESC, composite, NULLS NOT DISTINCT
// (whose companion index has the sort key in its ifnull), partial, hash and expression forms.
func TestPhysIndexDDLNumeric(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.run(`CREATE TABLE ddl_pn (a integer, n numeric, m numeric(8,2), c char(3))`)
	tbl := e.class("ddl_pn").OID
	for _, c := range []struct {
		sql, name string
		want      []string // %[1]d is the OID of the table, %[2]d the one of the index
	}{
		{`CREATE INDEX ddl_pn_1 ON ddl_pn (n)`, "ddl_pn_1", []string{`CREATE INDEX i%[2]d ON t%[1]d (pgi(-20, c2))`}},
		{`CREATE INDEX ddl_pn_2 ON ddl_pn (n DESC, a)`, "ddl_pn_2", []string{`CREATE INDEX i%[2]d ON t%[1]d (pgi(-20, c2) DESC, c1)`}},
		{`CREATE UNIQUE INDEX ddl_pn_3 ON ddl_pn (a, m)`, "ddl_pn_3", []string{`CREATE UNIQUE INDEX i%[2]d ON t%[1]d (c1, pgi(-20, c3))`, `CREATE UNIQUE INDEX i%[2]df ON t%[1]d (c1, c3)`}},
		{`CREATE UNIQUE INDEX ddl_pn_4 ON ddl_pn (m, c) NULLS NOT DISTINCT`, "ddl_pn_4",
			[]string{`CREATE UNIQUE INDEX i%[2]d ON t%[1]d (pgi(-20, c3), c4)`,
				`CREATE UNIQUE INDEX i%[2]dn ON t%[1]d (c3 IS NULL, ifnull(pgi(-20, c3), 0), c4 IS NULL, ifnull(c4, 0) COLLATE RTRIM)`,
				`CREATE UNIQUE INDEX i%[2]df ON t%[1]d (c3, c4)`}},
		{`CREATE INDEX ddl_pn_5 ON ddl_pn (n) WHERE n > 0`, "ddl_pn_5", []string{`CREATE INDEX i%[2]d ON t%[1]d (pgi(-20, c2)) WHERE (pgi(-20, c2) > pgi(-20, pgi(1740, 0)))`}},
		{`CREATE INDEX ddl_pn_6 ON ddl_pn USING hash (n)`, "ddl_pn_6", []string{`CREATE INDEX i%[2]d ON t%[1]d (pgi(-20, c2))`}},
		{`CREATE UNIQUE INDEX ddl_pn_7 ON ddl_pn (a) INCLUDE (n)`, "ddl_pn_7", []string{`CREATE UNIQUE INDEX i%[2]d ON t%[1]d (c1)`}},
		{`CREATE UNIQUE INDEX ddl_pn_8 ON ddl_pn ((n * 2)) NULLS NOT DISTINCT`, "ddl_pn_8",
			[]string{`CREATE UNIQUE INDEX i%[2]d ON t%[1]d (pgi(-20, pgi(1726, c2, pgi(1740, 2))))`,
				`CREATE UNIQUE INDEX i%[2]dn ON t%[1]d ((pgi(1726, c2, pgi(1740, 2))) IS NULL, ifnull(pgi(-20, pgi(1726, c2, pgi(1740, 2))), 0))`}},
	} {
		e.run(c.sql)
		cl := e.class(c.name)
		got, err := PhysIndexDDL(ctx, e.x.Tx.Snapshot, cl.OID)
		if err != nil {
			t.Fatal(err)
		}
		var want []string
		for _, w := range c.want {
			want = append(want, fmt.Sprintf(w, tbl, cl.OID))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s\n got  %q\n want %q", c.sql, got, want)
		}
	}
}

// TestNumericIndexCatalogRows: the catalog rows of an index on a numeric column are those of any column index
// (KF5): indkey is the attnum, indexprs is empty, indclass is the default operator class of the access method
// and indcollation is 0; pg_constraint points at the index.
func TestNumericIndexCatalogRows(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_nc (id numeric PRIMARY KEY, v numeric(10,2) UNIQUE, n numeric)`)
	e.run(`CREATE INDEX ddl_nc_n ON ddl_nc (n DESC, id)`)
	e.run(`CREATE INDEX ddl_nc_h ON ddl_nc USING hash (n)`)
	tbl := e.class("ddl_nc")
	for _, c := range []struct {
		name            string
		am              uint32
		key             []int16
		unique, primary bool
	}{
		{"ddl_nc_pkey", btreeAM, []int16{1}, true, true},
		{"ddl_nc_v_key", btreeAM, []int16{2}, true, false},
		{"ddl_nc_n", btreeAM, []int16{3, 1}, false, false},
		{"ddl_nc_h", hashAM, []int16{3}, false, false},
	} {
		cl, ix := e.indexRow(c.name)
		var classes []uint32
		for range c.key {
			classes = append(classes, e.opclassOID("numeric_ops", c.am))
		}
		if cl.AM != c.am || ix.RelID != tbl.OID || !slices.Equal(ix.Key, c.key) || ix.Exprs != "" || ix.Pred != "" || !slices.Equal(ix.Class, classes) ||
			ix.Unique != c.unique || ix.Primary != c.primary || int(ix.NKeyAtts) != len(c.key) || slices.ContainsFunc(ix.Collation, func(c uint32) bool { return c != 0 }) {
			t.Errorf("%s: am %d, %+v; want am %d, key %v, class %v, unique %t, primary %t, no expressions, no predicate", c.name, cl.AM, ix, c.am, c.key, classes, c.unique, c.primary)
		}
	}
	if _, ix := e.indexRow("ddl_nc_n"); len(ix.Option) != 2 || ix.Option[0]&indoptDesc == 0 || ix.Option[1]&indoptDesc != 0 {
		t.Errorf("indoption of (n DESC, id) is %v", ix.Option)
	}
	cs := e.constraints(tbl.OID)
	for _, c := range []struct {
		name string
		typ  byte
		key  []int16
	}{{"ddl_nc_pkey", 'p', []int16{1}}, {"ddl_nc_v_key", 'u', []int16{2}}} {
		con := cs[c.name]
		if con == nil || con.Type != c.typ || !slices.Equal(con.Key, c.key) || con.IndID != e.class(c.name).OID || con.RelID != tbl.OID {
			t.Errorf("pg_constraint %s: %+v, want contype %c, conkey %v, conindid %d", c.name, con, c.typ, c.key, e.class(c.name).OID)
		}
	}
	for _, con := range cs {
		if con.Type == 'p' || con.Type == 'u' {
			delete(cs, con.Name)
		}
	}
	if len(cs) != 1 { // the NOT NULL constraint of the primary key column
		t.Errorf("other constraints %v, want only the NOT NULL one", cs)
	}
}

// TestNumericDuplicateKeyOnBuild: CREATE UNIQUE INDEX and ADD PRIMARY KEY or UNIQUE over rows whose keys are
// equal by value (1.0, 1.00) are 23505 with the stored text of the first of those rows (KD6). NULLs repeat only
// for NULLS NOT DISTINCT.
func TestNumericDuplicateKeyOnBuild(t *testing.T) {
	e := newEnv(t)
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_nd (id integer, n numeric, m numeric)`)
	e.insertRows("ddl_nd", "c1, c2, c3", "(1, '1.0', NULL)", "(2, '2', NULL)", "(3, '1.00', 5)", "(4, '2.5', 5.0)", "(5, '1.000', 5.00)")
	e.settle()
	for _, c := range []struct{ sql, name, detail string }{
		{`CREATE UNIQUE INDEX ddl_nd_u ON ddl_nd (n)`, "ddl_nd_u", "Key (n)=(1.0) is duplicated."},
		{`ALTER TABLE ddl_nd ADD PRIMARY KEY (n)`, "ddl_nd_pkey", "Key (n)=(1.0) is duplicated."},
		{`ALTER TABLE ddl_nd ADD UNIQUE (n, id)`, "", ""},
		{`ALTER TABLE ddl_nd ADD UNIQUE (m)`, "ddl_nd_m_key", "Key (m)=(5) is duplicated."},
		{`ALTER TABLE ddl_nd ADD UNIQUE NULLS NOT DISTINCT (m)`, "ddl_nd_m_key", "Key (m)=(5) is duplicated."},
		{`CREATE UNIQUE INDEX ddl_nd_p ON ddl_nd (n) WHERE id > 3`, "", ""},
		{`CREATE UNIQUE INDEX ddl_nd_q ON ddl_nd (n) WHERE id > 0`, "ddl_nd_q", "Key (n)=(1.0) is duplicated."},
	} {
		if c.name == "" {
			e.run(c.sql)
			e.settle()
			continue
		}
		pe := e.wantFail(c.sql, "23505", `could not create unique index "`+c.name+`"`, "")
		if pe.Detail != c.detail {
			t.Errorf("%s: detail %q, want %q", c.sql, pe.Detail, c.detail)
		}
	}
	// An expression key has the value of the first row too; the deparse of the expression is not what is tested here.
	pe := e.wantFail(`CREATE UNIQUE INDEX ddl_nd_x ON ddl_nd ((n * 2))`, "23505", `could not create unique index "ddl_nd_x"`, "")
	if !strings.HasSuffix(pe.Detail, "=(2.0) is duplicated.") {
		t.Errorf("expression: detail %q, want the value 2.0 of the first row", pe.Detail)
	}
	// A NULL key repeats under NULLS NOT DISTINCT, and NULLs sort last, so a repeated number comes first.
	for _, sql := range []string{`DELETE FROM ` + e.phys("ddl_nd") + ` WHERE c1 = 1`, `UPDATE ` + e.phys("ddl_nd") + ` SET c3 = NULL`} {
		if _, err := e.x.Conn.Exec(context.Background(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	e.settle()
	pe = e.wantFail(`CREATE UNIQUE INDEX ddl_nd_nn ON ddl_nd (m) NULLS NOT DISTINCT`, "23505", `could not create unique index "ddl_nd_nn"`, "")
	if pe.Detail != "Key (m)=(null) is duplicated." {
		t.Errorf("NULLS NOT DISTINCT: detail %q", pe.Detail)
	}
}

// TestAlterTypeToNumericIndexed: ALTER COLUMN TYPE to numeric of a column that a primary key, a unique
// constraint and an index have rebuilds their SQLite indexes over the sort key (KD10), with the operator class
// of numeric, and the rows are keyed by value afterwards. From numeric to an integer type they go back.
func TestAlterTypeToNumericIndexed(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_na (id integer PRIMARY KEY, k integer UNIQUE, w integer)`)
	e.run(`CREATE INDEX ddl_na_w ON ddl_na (w)`)
	e.insertRows("ddl_na", "c1, c2, c3", "(1, 10, 5)", "(2, 20, 6)")
	e.run(`ALTER TABLE ddl_na ALTER COLUMN k TYPE numeric`)
	e.run(`ALTER TABLE ddl_na ALTER COLUMN id TYPE numeric(10,2)`)
	e.run(`ALTER TABLE ddl_na ALTER COLUMN w TYPE numeric`)
	tbl := e.class("ddl_na").OID
	for _, c := range []struct {
		name string
		key  string
	}{{"ddl_na_pkey", "c1"}, {"ddl_na_k_key", "c2"}, {"ddl_na_w", "c3"}} {
		cl, ix := e.indexRow(c.name)
		if !slices.Equal(ix.Class, []uint32{e.opclassOID("numeric_ops", btreeAM)}) {
			t.Errorf("%s: indclass %v, want numeric_ops", c.name, ix.Class)
		}
		got, err := PhysIndexDDL(ctx, e.x.Tx.Snapshot, cl.OID)
		want := []string{fmt.Sprintf("CREATE %sINDEX i%d ON t%d (pgi(-20, %s))", map[bool]string{true: "UNIQUE ", false: ""}[ix.Unique], cl.OID, tbl, c.key)}
		if ix.Unique {
			want = append(want, fmt.Sprintf("CREATE UNIQUE INDEX i%df ON t%d (%s)", cl.OID, tbl, c.key))
		}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %q, %v, want %q", c.name, got, err, want)
		}
	}
	if got := e.rows(`SELECT c1, c2, c3 FROM ` + e.phys("ddl_na") + ` ORDER BY c1`); fmt.Sprint(got) != "[[1.00 10 5] [2.00 20 6]]" {
		t.Errorf("rows %v", got)
	}
	ins := fmt.Sprintf(`INSERT INTO t%d VALUES (?, ?, ?)`, tbl)
	for _, row := range [][]string{{"1.0", "30", "7"}, {"3", "10.0", "7"}} {
		if _, err := e.x.Conn.Exec(ctx, ins, row[0], row[1], row[2]); !isCode(err, pgerr.UniqueViolation) {
			t.Errorf("row %v: %v, want 23505", row, err)
		}
	}
	if _, err := e.x.Conn.Exec(ctx, ins, "3", "30.5", "5.0"); err != nil {
		t.Errorf("a new key: %v", err)
	}
	if got := e.rows(`SELECT c1 FROM ` + e.phys("ddl_na") + ` WHERE pgi(-20, c2) = pgi(-20, '30.50')`); fmt.Sprint(got) != "[[3]]" {
		t.Errorf("lookup by key: %v", got)
	}
	// And back: the indexes are over the columns again.
	e.run(`ALTER TABLE ddl_na ALTER COLUMN k TYPE bigint USING k::bigint`)
	_, ix := e.indexRow("ddl_na_k_key")
	if !slices.Equal(ix.Class, []uint32{e.opclassOID("int8_ops", btreeAM)}) {
		t.Errorf("indclass %v after numeric to bigint, want int8_ops", ix.Class)
	}
}

// TestNumericKeysEndToEnd: the keys of a numeric column through a table's life, with the SQLite schema compared
// with the catalog after every statement (CheckPhys): a primary key, a unique constraint of a typmod, a NULLS NOT
// DISTINCT one, a composite key and an index added and dropped. SQLite refuses a key that is equal by value.
func TestNumericKeysEndToEnd(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_ne (id numeric PRIMARY KEY, v numeric(10,2) UNIQUE, n numeric UNIQUE NULLS NOT DISTINCT, a integer, b numeric, UNIQUE (a, b))`)
	e.run(`CREATE INDEX ddl_ne_v ON ddl_ne (v DESC) WHERE v > 0`)
	tbl := e.phys("ddl_ne")
	ins := `INSERT INTO ` + tbl + ` VALUES (?, ?, ?, ?, ?)`
	for _, c := range []struct {
		row  []driver.Value
		code string
	}{
		{[]driver.Value{"1.0", "1.50", "1", int64(1), "1.0"}, ""},
		{[]driver.Value{"2", nil, nil, int64(1), "2"}, ""},
		{[]driver.Value{"1.00", "9", "9", int64(5), "5"}, pgerr.UniqueViolation},
		{[]driver.Value{"3", "1.5", "9", int64(5), "5"}, pgerr.UniqueViolation},
		{[]driver.Value{"3", "9", "1.000", int64(5), "5"}, pgerr.UniqueViolation},
		{[]driver.Value{"3", nil, nil, int64(5), "5"}, pgerr.UniqueViolation},
		{[]driver.Value{"3", "9", "9", int64(1), "1.00"}, pgerr.UniqueViolation},
		{[]driver.Value{"3", "9", "9", int64(2), "1.00"}, ""},
		{[]driver.Value{"4", "10", "10", nil, "1.00"}, ""},
		{[]driver.Value{"5", "11", "11", nil, "1.00"}, ""},
	} {
		// A statement that fails leaves the transaction as it was, as the savepoint of a statement does.
		_, err := e.x.Conn.Exec(ctx, ins, c.row...)
		if (c.code == "") != (err == nil) || c.code != "" && !isCode(err, c.code) {
			t.Errorf("%v: %v, want %q", c.row, err, c.code)
		}
	}
	e.checkPhys()
	if got := e.rows(`SELECT c1 FROM ` + tbl + ` ORDER BY pgi(-20, c1)`); fmt.Sprint(got) != "[[1.0] [2] [3] [4] [5]]" {
		t.Errorf("rows %v", got)
	}
	// An UPDATE to an equal key is refused by SQLite too.
	if _, err := e.x.Conn.Exec(ctx, `UPDATE `+tbl+` SET c1 = '2.0' WHERE c1 = '1.0'`); !isCode(err, pgerr.UniqueViolation) {
		t.Errorf("UPDATE to an equal key: %v, want 23505", err)
	}
	e.run(`ALTER TABLE ddl_ne DROP CONSTRAINT ddl_ne_v_key`)
	e.run(`CREATE INDEX ddl_ne_b ON ddl_ne (b, a)`)
	e.run(`DROP INDEX ddl_ne_b`)
	e.settle()
	if pe := e.wantFail(`ALTER TABLE ddl_ne ADD CONSTRAINT ddl_ne_b_key UNIQUE (b)`, "23505", `could not create unique index "ddl_ne_b_key"`, ""); pe.Detail != "Key (b)=(1.0) is duplicated." {
		t.Errorf("detail %q", pe.Detail)
	}
	e.run(`ALTER TABLE ddl_ne DROP CONSTRAINT ddl_ne_a_b_key`)
	e.run(`DROP TABLE ddl_ne`)
}
