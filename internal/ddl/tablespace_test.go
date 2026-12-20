package ddl

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog"
)

// tablespace returns the pg_tablespace row of name, or nil.
func (e *env) tablespace(name string) *catalog.Tablespace {
	e.t.Helper()
	ts, err := e.x.Tx.TablespaceByName(context.Background(), name)
	if err != nil {
		e.t.Fatal(err)
	}
	return ts
}

// wantOptions checks the spcoptions of a tablespace.
func (e *env) wantOptions(name string, want ...string) {
	e.t.Helper()
	ts := e.tablespace(name)
	if ts == nil {
		e.t.Fatalf("tablespace %s does not exist", name)
	}
	if fmt.Sprint(ts.Options) != fmt.Sprint(want) {
		e.t.Errorf("spcoptions of %s: %q, want %q", name, ts.Options, want)
	}
	// What a query of the catalog returns is the text array of the row.
	got := e.scalar(`SELECT count(*) FROM pg_tablespace WHERE spcname = ? AND (spcoptions IS NULL) = ?`, name, len(want) == 0)
	if got != "1" {
		e.t.Errorf("spcoptions of %s is NULL: %v, want %v", name, got != "1", len(want) != 0)
	}
}

// TestTablespaceDDL: CREATE, ALTER ... RENAME, ALTER ... SET and RESET, and DROP TABLESPACE write
// pg_tablespace rows only, with the checks of tablespace.c (211, 398, 937, 1025) in their order.
func TestTablespaceDDL(t *testing.T) {
	e := newEnv(t)
	e.settle()
	e.x.AllowInPlaceTablespaces = true
	version := e.x.Tx.Version()

	// CreateTableSpace: the row, its owner, and spcoptions.
	if tag, err := e.exec(`CREATE TABLESPACE ddl_tsp_a LOCATION ''`); err != nil || tag != "CREATE TABLESPACE" {
		t.Fatalf("CREATE TABLESPACE: %q, %v", tag, err)
	}
	a := e.tablespace("ddl_tsp_a")
	if a == nil || a.Owner != 10 || a.OID < 16384 || a.Options != nil {
		t.Fatalf("pg_tablespace row %+v, want owner 10, an OID from NewOID and no options", a)
	}
	if e.x.Tx.Version() == version {
		t.Error("the catalog version did not change")
	}
	if _, err := e.exec(`CREATE TABLESPACE ddl_tsp_b OWNER postgres LOCATION '' WITH (random_page_cost = 2)`); err != nil {
		t.Fatal(err)
	}
	e.wantOptions("ddl_tsp_b", "random_page_cost=2")
	if b := e.tablespace("ddl_tsp_b"); b.Owner != 10 || b.OID == a.OID {
		t.Errorf("row %+v", b)
	}
	if _, err := e.exec(`CREATE TABLESPACE ddl_tsp_o OWNER CURRENT_USER LOCATION '/ddl_tsp/dir/' WITH (effective_io_concurrency = 10, seq_page_cost = 1.5, maintenance_io_concurrency = 0)`); err != nil {
		t.Fatal(err)
	}
	e.wantOptions("ddl_tsp_o", "effective_io_concurrency=10", "seq_page_cost=1.5", "maintenance_io_concurrency=0")
	e.wantOptions("ddl_tsp_a")
	if got := e.scalar(`SELECT count(*) FROM pg_tablespace`); got != "5" {
		t.Errorf("%s tablespaces, want 5", got)
	}

	// ALTER TABLESPACE ... RENAME TO (RenameTableSpace): the OID stays.
	if tag, err := e.exec(`ALTER TABLESPACE ddl_tsp_b RENAME TO ddl_tsp_c`); err != nil || tag != "ALTER TABLESPACE" {
		t.Fatalf("RENAME: %q, %v", tag, err)
	}
	if c := e.tablespace("ddl_tsp_c"); c == nil || e.tablespace("ddl_tsp_b") != nil {
		t.Fatal("RENAME did not move the row")
	} else {
		e.wantOptions("ddl_tsp_c", "random_page_cost=2")
	}

	// ALTER TABLESPACE ... SET and RESET (AlterTableSpaceOptions): a new value replaces the old, the others stay.
	for _, c := range []struct {
		sql  string
		want []string
	}{
		{`ALTER TABLESPACE ddl_tsp_c SET (seq_page_cost = 3)`, []string{"random_page_cost=2", "seq_page_cost=3"}},
		{`ALTER TABLESPACE ddl_tsp_c SET (random_page_cost = 0.5, effective_io_concurrency = 1000)`, []string{"seq_page_cost=3", "random_page_cost=0.5", "effective_io_concurrency=1000"}},
		{`ALTER TABLESPACE ddl_tsp_c RESET (random_page_cost, nosuch)`, []string{"seq_page_cost=3", "effective_io_concurrency=1000"}},
		{`ALTER TABLESPACE ddl_tsp_c RESET (effective_io_concurrency)`, []string{"seq_page_cost=3"}},
		{`ALTER TABLESPACE ddl_tsp_c RESET (seq_page_cost)`, nil},
		{`ALTER TABLESPACE ddl_tsp_c RESET (seq_page_cost)`, nil},
		{`ALTER TABLESPACE ddl_tsp_c RESET (toast.seq_page_cost, nosuch.x)`, nil},
		{`ALTER TABLESPACE ddl_tsp_c SET (seq_page_cost = 3)`, []string{"seq_page_cost=3"}},
		{`ALTER TABLESPACE ddl_tsp_c RESET (toast.seq_page_cost)`, []string{"seq_page_cost=3"}},
		{`ALTER TABLESPACE ddl_tsp_c RESET (seq_page_cost)`, nil},
	} {
		if tag, err := e.exec(c.sql); err != nil || tag != "ALTER TABLESPACE" {
			t.Fatalf("%s: %q, %v", c.sql, tag, err)
		}
		e.wantOptions("ddl_tsp_c", c.want...)
	}

	// The errors, each one leaves the rows as they were.
	rows := e.rows(`SELECT oid, spcname, spcowner, spcoptions FROM pg_tablespace ORDER BY oid`)
	for _, c := range []struct{ sql, code, msg, detail string }{
		{`CREATE TABLESPACE ddl_tsp_c LOCATION ''`, "42710", `tablespace "ddl_tsp_c" already exists`, ""},
		{`CREATE TABLESPACE pg_ddl_tsp LOCATION ''`, "42939", `unacceptable tablespace name "pg_ddl_tsp"`, `The prefix "pg_" is reserved for system tablespaces.`},
		{`CREATE TABLESPACE pg_default LOCATION ''`, "42939", `unacceptable tablespace name "pg_default"`, `The prefix "pg_" is reserved for system tablespaces.`},
		{`CREATE TABLESPACE ddl_tsp_x LOCATION 'relative/dir'`, "42P17", `tablespace location must be an absolute path`, ""},
		{`CREATE TABLESPACE ddl_tsp_x LOCATION ' /a'`, "42P17", `tablespace location must be an absolute path`, ""},
		{`CREATE TABLESPACE ddl_tsp_x LOCATION '/a''b'`, "42602", `tablespace location cannot contain single quotes`, ""},
		{`CREATE TABLESPACE ddl_tsp_x LOCATION 'a''b'`, "42602", `tablespace location cannot contain single quotes`, ""},
		{`CREATE TABLESPACE ddl_tsp_x LOCATION '/` + strings.Repeat("d", 1000) + `'`, "42P17", `tablespace location "/` + strings.Repeat("d", 1000) + `" is too long`, ""},
		{`CREATE TABLESPACE ddl_tsp_x LOCATION '/` + strings.Repeat("d", 970) + `'`, "42P17", `tablespace location "/` + strings.Repeat("d", 970) + `" is too long`, ""}, // 971 + 54 > MAXPGPATH
		{`CREATE TABLESPACE pg_x LOCATION 'relative'`, "42P17", `tablespace location must be an absolute path`, ""},
		{`CREATE TABLESPACE ddl_tsp_x OWNER ddl_nosuch LOCATION 'relative'`, "42704", `role "ddl_nosuch" does not exist`, ""},
		{`CREATE TABLESPACE ddl_tsp_x LOCATION '' WITH (nosuch = 1)`, "22023", `unrecognized parameter "nosuch"`, ""},
		{`CREATE TABLESPACE ddl_tsp_x LOCATION '' WITH (toast.random_page_cost = 1)`, "22023", `unrecognized parameter namespace "toast"`, ""},
		{`CREATE TABLESPACE ddl_tsp_x LOCATION '' WITH (fillfactor = 50)`, "22023", `unrecognized parameter "fillfactor"`, ""},
		{`CREATE TABLESPACE ddl_tsp_x LOCATION '' WITH (random_page_cost = 1, random_page_cost = 2)`, "22023", `parameter "random_page_cost" specified more than once`, ""},
		{`CREATE TABLESPACE ddl_tsp_x LOCATION '' WITH (random_page_cost = -1)`, "22023", `value -1 out of bounds for option "random_page_cost"`,
			`Valid values are between "0.000000" and "` + fmt.Sprintf("%.6f", 1.7976931348623157e308) + `".`},
		{`CREATE TABLESPACE ddl_tsp_x LOCATION '' WITH (seq_page_cost = 'x')`, "22023", `invalid value for floating point option "seq_page_cost": x`, ""},
		{`CREATE TABLESPACE ddl_tsp_x LOCATION '' WITH (effective_io_concurrency = 1001)`, "22023", `value 1001 out of bounds for option "effective_io_concurrency"`, `Valid values are between "0" and "1000".`},
		{`CREATE TABLESPACE ddl_tsp_x LOCATION '' WITH (maintenance_io_concurrency = 'x')`, "22023", `invalid value for integer option "maintenance_io_concurrency": x`, ""},
		{`ALTER TABLESPACE ddl_tsp_nosuch RENAME TO ddl_tsp_y`, "42704", `tablespace "ddl_tsp_nosuch" does not exist`, ""},
		{`ALTER TABLESPACE ddl_tsp_c RENAME TO pg_ddl_tsp`, "42939", `unacceptable tablespace name "pg_ddl_tsp"`, `The prefix "pg_" is reserved for system tablespaces.`},
		{`ALTER TABLESPACE ddl_tsp_c RENAME TO pg_default`, "42939", `unacceptable tablespace name "pg_default"`, `The prefix "pg_" is reserved for system tablespaces.`},
		{`ALTER TABLESPACE ddl_tsp_c RENAME TO ddl_tsp_a`, "42710", `tablespace "ddl_tsp_a" already exists`, ""},
		{`ALTER TABLESPACE ddl_tsp_nosuch SET (seq_page_cost = 1)`, "42704", `tablespace "ddl_tsp_nosuch" does not exist`, ""},
		{`ALTER TABLESPACE ddl_tsp_nosuch RESET (seq_page_cost)`, "42704", `tablespace "ddl_tsp_nosuch" does not exist`, ""},
		{`ALTER TABLESPACE ddl_tsp_c SET (nosuch = 1)`, "22023", `unrecognized parameter "nosuch"`, ""},
		{`ALTER TABLESPACE ddl_tsp_c SET (random_page_cost = -0.5)`, "22023", `value -0.5 out of bounds for option "random_page_cost"`,
			`Valid values are between "0.000000" and "` + fmt.Sprintf("%.6f", 1.7976931348623157e308) + `".`},
		{`ALTER TABLESPACE ddl_tsp_c SET (toast.seq_page_cost = 1)`, "22023", `unrecognized parameter namespace "toast"`, ""},
		{`ALTER TABLESPACE ddl_tsp_c RESET (seq_page_cost = 1)`, "42601", `RESET must not include values for parameters`, ""},
		{`ALTER TABLESPACE ddl_tsp_c RESET (toast.a = 1)`, "42601", `RESET must not include values for parameters`, ""},
		{`DROP TABLESPACE ddl_tsp_nosuch`, "42704", `tablespace "ddl_tsp_nosuch" does not exist`, ""},
		{`DROP TABLESPACE pg_default`, "42501", `permission denied for tablespace pg_default`, ""},
		{`DROP TABLESPACE pg_global`, "42501", `permission denied for tablespace pg_global`, ""},
	} {
		pe := e.wantExec(c.sql, c.code, c.msg, "")
		if pe.Detail != c.detail {
			t.Errorf("%s: detail %q, want %q", c.sql, pe.Detail, c.detail)
		}
	}
	if got := e.rows(`SELECT oid, spcname, spcowner, spcoptions FROM pg_tablespace ORDER BY oid`); fmt.Sprint(got) != fmt.Sprint(rows) {
		t.Errorf("pg_tablespace after the errors: %v, want %v", got, rows)
	}
	if len(e.notices) != 0 {
		t.Errorf("notices %v", e.notices)
	}

	// An absolute location is no check of the file system, and the same with a location that is empty and the GUC off.
	e.run(`CREATE TABLESPACE ddl_tsp_abs LOCATION '/ddl_tsp/does/not/exist'`)
	e.x.AllowInPlaceTablespaces = false
	e.wantExec(`CREATE TABLESPACE ddl_tsp_x LOCATION ''`, "42P17", `tablespace location must be an absolute path`, "")
	e.x.AllowInPlaceTablespaces = true

	// DROP TABLESPACE: IF EXISTS is a NOTICE.
	if _, err := e.exec(`DROP TABLESPACE IF EXISTS ddl_tsp_nosuch`); err != nil {
		t.Fatal(err)
	}
	if n := e.notices; len(n) != 1 || n[0].Severity != "NOTICE" || n[0].Code != "00000" || n[0].Message != `tablespace "ddl_tsp_nosuch" does not exist, skipping` {
		t.Errorf("notices %+v", n)
	}
	e.notices = nil
	if tag, err := e.exec(`DROP TABLESPACE ddl_tsp_abs`); err != nil || tag != "DROP TABLESPACE" {
		t.Fatalf("DROP TABLESPACE: %q, %v", tag, err)
	}
	if e.tablespace("ddl_tsp_abs") != nil {
		t.Error("DROP TABLESPACE left the row")
	}
	// The name is free again, with a new OID.
	old := e.tablespace("ddl_tsp_a").OID
	e.run(`DROP TABLESPACE ddl_tsp_a`)
	e.run(`CREATE TABLESPACE ddl_tsp_a LOCATION ''`)
	if e.tablespace("ddl_tsp_a").OID == old {
		t.Error("a new tablespace got the OID of the dropped one")
	}

	// A transaction block: CREATE and DROP are refused before anything else is looked at, RENAME and SET are not.
	e.x.InBlock = true
	e.wantExec(`CREATE TABLESPACE ddl_tsp_x LOCATION ''`, "25001", `CREATE TABLESPACE cannot run inside a transaction block`, "")
	e.wantExec(`CREATE TABLESPACE pg_x LOCATION 'relative'`, "25001", `CREATE TABLESPACE cannot run inside a transaction block`, "")
	e.wantExec(`DROP TABLESPACE ddl_tsp_c`, "25001", `DROP TABLESPACE cannot run inside a transaction block`, "")
	e.wantExec(`DROP TABLESPACE ddl_tsp_nosuch`, "25001", `DROP TABLESPACE cannot run inside a transaction block`, "")
	e.wantExec(`DROP TABLESPACE IF EXISTS ddl_tsp_nosuch`, "25001", `DROP TABLESPACE cannot run inside a transaction block`, "")
	e.run(`ALTER TABLESPACE ddl_tsp_c RENAME TO ddl_tsp_r`)
	e.run(`ALTER TABLESPACE ddl_tsp_r SET (seq_page_cost = 4)`)
	e.x.InBlock = false
	e.x.TopLevel = false
	e.wantExec(`CREATE TABLESPACE ddl_tsp_x LOCATION ''`, "25001", `CREATE TABLESPACE cannot be executed from a function`, "")
	e.x.TopLevel = true

	// ROLLBACK takes the rows and the version back.
	e.end("ROLLBACK")
	e.begin()
	e.setPath()
	if e.tablespace("ddl_tsp_a") != nil || e.tablespace("ddl_tsp_r") != nil || e.tablespace("ddl_tsp_c") != nil || e.tablespace("ddl_tsp_o") != nil {
		t.Error("ROLLBACK left a tablespace")
	}
	if got := e.scalar(`SELECT count(*) FROM pg_tablespace`); got != "2" {
		t.Errorf("%s tablespaces after ROLLBACK, want pg_default and pg_global", got)
	}
	if v := e.x.Tx.Version(); v != version {
		t.Errorf("catalog version after ROLLBACK %d, before the transaction %d", v, version)
	}
}

// TestTablespaceNotEmpty: a tablespace that a table or an index is in cannot be dropped, and the
// table, the index and the index of a constraint record theirs in reltablespace.
func TestTablespaceNotEmpty(t *testing.T) {
	e := newEnv(t)
	e.x.AllowInPlaceTablespaces = true
	e.run(`CREATE TABLESPACE ddl_tsn_a LOCATION ''`)
	e.run(`CREATE TABLESPACE ddl_tsn_b LOCATION ''`)
	a, b := e.tablespace("ddl_tsn_a").OID, e.tablespace("ddl_tsn_b").OID
	e.run(`CREATE TABLE ddl_tsn_t (a integer PRIMARY KEY USING INDEX TABLESPACE ddl_tsn_b, b integer UNIQUE) TABLESPACE ddl_tsn_a`)
	e.run(`CREATE INDEX ddl_tsn_i ON ddl_tsn_t (b) TABLESPACE ddl_tsn_a`)
	e.run(`CREATE TABLE ddl_tsn_d (a integer) TABLESPACE pg_default`)
	e.run(`CREATE TABLE ddl_tsn_n (a integer)`)
	e.run(`CREATE INDEX ddl_tsn_di ON ddl_tsn_d (a)`)
	e.run(`CREATE INDEX ddl_tsn_dti ON ddl_tsn_d (a) TABLESPACE pg_default`)
	for name, want := range map[string]uint32{"ddl_tsn_t": a, "ddl_tsn_t_pkey": b, "ddl_tsn_t_b_key": 0, "ddl_tsn_i": a,
		"ddl_tsn_d": 0, "ddl_tsn_n": 0, "ddl_tsn_di": 0, "ddl_tsn_dti": 0} {
		if got := e.class(name).Tablespace; got != want {
			t.Errorf("reltablespace of %s is %d, want %d", name, got, want)
		}
	}
	e.settle()

	// Both are in use; the error leaves the row.
	for _, name := range []string{"ddl_tsn_a", "ddl_tsn_b"} {
		e.wantExec(`DROP TABLESPACE `+name, "55000", `tablespace "`+name+`" is not empty`, "")
		if e.tablespace(name) == nil {
			t.Errorf("DROP TABLESPACE %s that failed removed the row", name)
		}
	}
	// IF EXISTS does not make it a NOTICE.
	e.wantExec(`DROP TABLESPACE IF EXISTS ddl_tsn_a`, "55000", `tablespace "ddl_tsn_a" is not empty`, "")

	// The table takes its indexes along.
	e.run(`DROP TABLE ddl_tsn_t`)
	e.run(`DROP TABLESPACE ddl_tsn_a`)
	e.run(`DROP TABLESPACE ddl_tsn_b`)
	if e.tablespace("ddl_tsn_a") != nil || e.tablespace("ddl_tsn_b") != nil {
		t.Error("an empty tablespace was not dropped")
	}

	// An index alone keeps a tablespace.
	e.run(`CREATE TABLESPACE ddl_tsn_c LOCATION ''`)
	e.run(`CREATE INDEX ddl_tsn_ci ON ddl_tsn_n (a) TABLESPACE ddl_tsn_c`)
	e.wantExec(`DROP TABLESPACE ddl_tsn_c`, "55000", `tablespace "ddl_tsn_c" is not empty`, "")
	e.run(`DROP INDEX ddl_tsn_ci`)
	e.run(`DROP TABLESPACE ddl_tsn_c`)

	// A table that was rolled back leaves nothing in the tablespace.
	e.run(`CREATE TABLESPACE ddl_tsn_e LOCATION ''`)
	e.settle()
	e.run(`CREATE TABLE ddl_tsn_r (a integer) TABLESPACE ddl_tsn_e`)
	e.wantExec(`DROP TABLESPACE ddl_tsn_e`, "55000", `tablespace "ddl_tsn_e" is not empty`, "")
	e.end("ROLLBACK")
	e.begin()
	e.setPath()
	e.run(`DROP TABLESPACE ddl_tsn_e`)
	e.checkPhys()
}

// TestTablespaceOIDFirst: CreateTableSpace takes the OID of the tablespace before it validates the options
// (tablespace.c:326, 337), so a CREATE that fails on an option uses one.
func TestTablespaceOIDFirst(t *testing.T) {
	e := newEnv(t)
	e.x.AllowInPlaceTablespaces = true
	e.run(`CREATE TABLESPACE ddl_tso_a LOCATION ''`)
	a := e.tablespace("ddl_tso_a").OID
	e.wantExec(`CREATE TABLESPACE ddl_tso_x LOCATION '' WITH (nosuch = 1)`, "22023", `unrecognized parameter "nosuch"`, "")
	e.wantExec(`CREATE TABLESPACE ddl_tso_a LOCATION ''`, "42710", `tablespace "ddl_tso_a" already exists`, "")
	e.run(`CREATE TABLESPACE ddl_tso_b LOCATION ''`)
	if b := e.tablespace("ddl_tso_b").OID; b != a+2 {
		t.Errorf("OID %d, want %d: the failed option check used one, the duplicate name none", b, a+2)
	}
}
