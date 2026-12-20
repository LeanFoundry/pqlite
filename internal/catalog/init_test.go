package catalog

import (
	"context"
	"database/sql/driver"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog/bootstrap"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// compareRows checks the rows of a recorded file against the table. A row is found by the integer
// columns in key; cols gives the columns to compare for it, keep selects the rows to check.
func compareRows(t *testing.T, w *sqlitex.Conn, table string, x *tsv, key []string, cols func(row []*string) []string, keep func(row []*string) bool) {
	t.Helper()
	cod := codecs(t, table)
	where := make([]string, len(key))
	for i, k := range key {
		where[i] = `"` + k + `" = ?`
	}
	n := 0
	for _, row := range x.rows {
		if keep != nil && !keep(row) {
			continue
		}
		n++
		names := x.cols
		if cols != nil {
			names = cols(row)
		}
		args := make([]driver.Value, len(key))
		for i, k := range key {
			v, err := strconv.ParseInt(*row[x.col(k)], 10, 64)
			if err != nil {
				t.Fatalf("%s key %s: %v", table, k, err)
			}
			args[i] = v
		}
		got := rows(t, w, `SELECT "`+strings.Join(names, `", "`)+`" FROM "`+table+`" WHERE `+strings.Join(where, " AND "), args...)
		if len(got) != 1 {
			t.Errorf("%s %v: %d rows, want 1", table, args, len(got))
			continue
		}
		for i, c := range names {
			if g, want := str(out(t, cod[c], got[0][i])), str(row[x.col(c)]); g != want {
				t.Errorf("%s %v column %s = %s, want %s", table, args, c, g, want)
			}
		}
	}
	if n == 0 {
		t.Errorf("%s: no rows compared", table)
	}
}

type refCount struct {
	table, filter string
	count         int
}

// readCounts reads testdata/counts.tsv: table, filter (empty for none), count.
func readCounts(t *testing.T) []refCount {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "counts.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	var out []refCount
	for _, line := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		n, err := strconv.Atoi(f[2])
		if len(f) != 3 || err != nil {
			t.Fatalf("counts.tsv: bad line %q", line)
		}
		out = append(out, refCount{f[0], f[1], n})
	}
	return out
}

func TestRefCounts(t *testing.T) {
	w := newDB(t).Writer()
	counts := readCounts(t)
	if len(counts) != 15 {
		t.Fatalf("%d counts, want 15", len(counts))
	}
	for _, c := range counts {
		q := `SELECT count(*) FROM "` + c.table + `"`
		if c.filter != "" {
			q += " WHERE " + c.filter
		}
		if got := scalar(t, w, q); got != int64(c.count) {
			t.Errorf("%s: %v rows, want %d", q, got, c.count)
		}
	}
}

func TestRefRows(t *testing.T) {
	w := newDB(t).Writer()
	for _, table := range []string{"pg_type", "pg_operator", "pg_cast", "pg_namespace", "pg_proc"} {
		t.Run(table, func(t *testing.T) {
			x := readTSV(t, table)
			var cols func([]*string) []string
			if table == "pg_proc" {
				// system_functions.sql turns some internal functions into SQL ones: compare what
				// it leaves alone.
				lang := x.col("prolang")
				cols = func(row []*string) []string {
					if *row[lang] == "14" {
						return []string{"oid", "proname", "pronamespace", "prorettype", "proargtypes", "pronargs"}
					}
					return x.cols
				}
			}
			compareRows(t, w, table, x, []string{"oid"}, cols, nil)
		})
	}
}

func TestRefAttributes(t *testing.T) {
	w := newDB(t).Writer()
	x := readTSV(t, "pg_attribute")
	compareRows(t, w, "pg_attribute", x, []string{"attrelid", "attnum"}, nil, nil)
	if got := scalar(t, w, `SELECT count(*) FROM pg_attribute`); got != int64(len(x.rows)) {
		t.Errorf("%v pg_attribute rows, want %d", got, len(x.rows))
	}
}

func TestRefClass(t *testing.T) {
	w := newDB(t).Writer()
	x := readTSV(t, "pg_class")
	compareRows(t, w, "pg_class", x, []string{"oid"}, nil, nil)
	if got := scalar(t, w, `SELECT count(*) FROM pg_class`); got != int64(len(x.rows)) {
		t.Errorf("%v pg_class rows, want %d", got, len(x.rows))
	}
}

func TestRefIndex(t *testing.T) {
	w := newDB(t).Writer()
	x := readTSV(t, "pg_index")
	compareRows(t, w, "pg_index", x, []string{"indexrelid"}, nil, nil)
	if got := scalar(t, w, `SELECT count(*) FROM pg_index`); got != int64(len(x.rows)) {
		t.Errorf("%v pg_index rows, want %d", got, len(x.rows))
	}
}

func TestRefDatabase(t *testing.T) {
	w := newDB(t).Writer()
	x := readTSV(t, "pg_database")
	if len(x.rows) != 3 {
		t.Fatalf("%d recorded databases, want 3", len(x.rows))
	}
	compareRows(t, w, "pg_database", x, []string{"oid"}, func([]*string) []string {
		return []string{"oid", "datname", "datistemplate", "datallowconn"}
	}, nil)
	if got := scalar(t, w, `SELECT count(*) FROM pg_database`); got != int64(3) {
		t.Errorf("%v databases, want 3", got)
	}
}

var tokens = []string{"NAMEDATALEN", "SIZEOF_POINTER", "ALIGNOF_POINTER", "FLOAT8PASSBYVAL", "POSTGRES", "ENCODING",
	"LC_COLLATE", "LC_CTYPE", "LOCALE_PROVIDER", "DATLOCALE", "ICU_RULES"}

func TestNoTokens(t *testing.T) {
	w := newDB(t).Writer()
	b, err := loadBlob("postgres")
	if err != nil {
		t.Fatal(err)
	}
	in := "('" + strings.Join(tokens, "', '") + "')"
	for _, c := range b.cats {
		for _, col := range c.Columns {
			ti := b.types[col.Type]
			if typ, ok := pgtypes.Lookup(ti.oid); !ok || typ.Storage() != "TEXT" {
				continue
			}
			q := `SELECT count(*) FROM "` + c.Name + `" WHERE "` + col.Name + `" IN ` + in
			if n := scalar(t, w, q); n != int64(0) {
				t.Errorf("%s.%s: %v values are tokens", c.Name, col.Name, n)
			}
		}
	}
	if got := scalar(t, w, `SELECT rolname FROM pg_authid WHERE oid = 10`); got != "postgres" {
		t.Errorf("pg_authid 10 rolname = %v, want postgres", got)
	}
}

func TestStorageFallbacks(t *testing.T) {
	b, err := loadBlob("postgres")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, c := range b.cats {
		for _, col := range c.Columns {
			ti, ok := b.types[col.Type]
			if !ok {
				t.Fatalf("%s.%s: no pg_type row for %s", c.Name, col.Name, col.Type)
			}
			if _, ok := pgtypes.Lookup(ti.oid); !ok {
				seen[col.Type] = true
			}
		}
	}
	var got []string
	for name := range seen {
		got = append(got, name)
	}
	slices.Sort(got)
	want := []string{"_aclitem", "_pg_statistic", "anyarray", "pg_dependencies", "pg_lsn", "pg_mcv_list", "pg_ndistinct"}
	if !slices.Equal(got, want) {
		t.Errorf("column types without a codec: %v, want %v", got, want)
	}
	for _, name := range want {
		if _, ok := fallbackStorage(name); !ok {
			t.Errorf("no fallback storage for %s", name)
		}
	}
}

// A non-NULL pg_node_tree value fails initdb (D2): the type's codec refuses input.
func TestNodeTreeRejected(t *testing.T) {
	typ, ok := pgtypes.Lookup(pgoid.PG_NODE_TREEOID)
	if !ok {
		t.Fatal("no codec for pg_node_tree")
	}
	s := &catState{cat: &bootstrap.Catalog{Name: "pg_test"}, cols: []column{{"expr", typ}}}
	err := s.insertRow(&initState{}, []bootstrap.Value{{Text: "{CONST}"}})
	if err == nil || !strings.Contains(err.Error(), "pg_test.expr") || !strings.Contains(err.Error(), "pg_node_tree") {
		t.Errorf("insertRow of a pg_node_tree value gave %v, want an error naming pg_test.expr and pg_node_tree", err)
	}
}

func TestMeta(t *testing.T) {
	w := newDB(t).Writer()
	for key, want := range map[string]int64{"format_version": 1, "next_oid": 12000 + 192, "catalog_version": 1} {
		if got := scalar(t, w, `SELECT value FROM pqlite_meta WHERE key = ?`, key); got != want {
			t.Errorf("%s = %v (%T), want %d", key, got, got, want)
		}
	}
	ctx := context.Background()
	if err := CheckFormat(ctx, w); err != nil {
		t.Errorf("CheckFormat: %v", err)
	}
	exec(t, w, `UPDATE pqlite_meta SET value = 2 WHERE key = 'format_version'`)
	if err := CheckFormat(ctx, w); err == nil || !strings.Contains(err.Error(), "format_version") {
		t.Errorf("CheckFormat with version 2: %v", err)
	}
}

func TestIndexesExist(t *testing.T) {
	w := newDB(t).Writer()
	for _, name := range []string{"i2662", "i2691"} {
		if n := scalar(t, w, `SELECT count(*) FROM sqlite_schema WHERE type = 'index' AND name = ?`, name); n != int64(1) {
			t.Errorf("index %s: %v in sqlite_schema, want 1", name, n)
		}
	}
	if sql := scalar(t, w, `SELECT sql FROM sqlite_schema WHERE name = 'i2691'`); !strings.HasPrefix(sql.(string), "CREATE UNIQUE INDEX") {
		t.Errorf("i2691: %v", sql)
	}
	plan := rows(t, w, `EXPLAIN QUERY PLAN SELECT * FROM pg_proc WHERE oid = 1258`)
	if len(plan) != 1 || !strings.Contains(plan[0][3].(string), "i2690") {
		t.Errorf("plan %v does not use i2690", plan)
	}
}

// quote doubles a double quote, the way SQLite reads one in a quoted identifier.
func TestQuote(t *testing.T) {
	for in, want := range map[string]string{"pg_class": `"pg_class"`, `a"b`: `"a""b"`, `"`: `""""`} {
		if got := quote(in); got != want {
			t.Errorf("quote(%q) = %s, want %s", in, got, want)
		}
	}
}

// TestBootstrapConstraints compares the pg_constraint rows with the 192 recorded from PostgreSQL 18.7,
// in OID order and in every column except oid. PostgreSQL's OIDs are below 12000; ours run from 12000
// in file order (R40), and next_oid follows the last one. PostgreSQL records no pg_depend row for
// them: every object they depend on is pinned.
func TestBootstrapConstraints(t *testing.T) {
	w := newDB(t).Writer()
	x := readTSV(t, "pg_constraint")
	cod := codecs(t, "pg_constraint")
	if len(x.rows) != 192 {
		t.Fatalf("%d recorded constraints, want 192", len(x.rows))
	}
	got := rows(t, w, `SELECT "`+strings.Join(x.cols, `", "`)+`" FROM pg_constraint ORDER BY oid`)
	if len(got) != len(x.rows) {
		t.Fatalf("%d pg_constraint rows, want %d", len(got), len(x.rows))
	}
	oid := x.col("oid")
	for i, row := range x.rows {
		if got[i][oid] != int64(12000+i) {
			t.Fatalf("row %d (%s) has oid %v, want %d", i, *row[x.col("conname")], got[i][oid], 12000+i)
		}
		for j, c := range x.cols {
			if j == oid {
				continue
			}
			if g, want := str(out(t, cod[c], got[i][j])), str(row[j]); g != want {
				t.Errorf("%s column %s = %s, want %s", *row[x.col("conname")], c, g, want)
			}
		}
	}
	if got := scalar(t, w, `SELECT value FROM pqlite_meta WHERE key = 'next_oid'`); got != int64(12192) {
		t.Errorf("next_oid = %v, want 12192", got)
	}
	if got := scalar(t, w, `SELECT count(*) FROM pg_depend`); got != int64(0) {
		t.Errorf("%v pg_depend rows, want 0", got)
	}
	// One 'p' or 'u' row for each unique blob index, and one 'n' row for each key column of a primary key.
	b, err := loadBlob("postgres")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{}
	for _, c := range b.cats {
		for _, ix := range c.Indexes {
			switch {
			case ix.Primary:
				want["p"]++
				want["n"] += int64(len(ix.Keys))
			case ix.Unique:
				want["u"]++
			}
		}
	}
	for typ, n := range want {
		if got := scalar(t, w, `SELECT count(*) FROM pg_constraint WHERE contype = ?`, typ); got != n {
			t.Errorf("%v constraints of type %s, want %d", got, typ, n)
		}
	}
}
