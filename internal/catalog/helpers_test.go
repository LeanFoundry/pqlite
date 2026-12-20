package catalog

import (
	"bufio"
	"context"
	"database/sql/driver"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

var templatePath string

// TestMain builds one database with Init; newDB copies it.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "catalog-test")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := func() int {
		defer os.RemoveAll(dir)
		templatePath = filepath.Join(dir, "template.db")
		db, err := sqlitex.Open(sqlitex.Options{Path: templatePath})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if err := Init(context.Background(), db.Writer(), InitOptions{}); err != nil {
			fmt.Fprintln(os.Stderr, "Init:", err)
			db.Close()
			return 1
		}
		if err := db.Close(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return m.Run()
	}()
	os.Exit(code)
}

// newDB returns a copy of the initialised database, open, and closes it at the end of the test.
func newDB(t testing.TB) *sqlitex.DB {
	t.Helper()
	b, err := os.ReadFile(templatePath)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "pqlite.db")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sqlitex.Open(sqlitex.Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// rows runs a query and returns every row.
func rows(t testing.TB, c *sqlitex.Conn, sql string, args ...driver.Value) [][]driver.Value {
	t.Helper()
	r, err := c.Query(context.Background(), sql, args...)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	defer r.Close()
	var out [][]driver.Value
	for {
		dest := make([]driver.Value, len(r.Columns()))
		if err := r.Next(dest); err == io.EOF {
			return out
		} else if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		out = append(out, dest)
	}
}

// scalar returns the one value of a query.
func scalar(t testing.TB, c *sqlitex.Conn, sql string, args ...driver.Value) driver.Value {
	t.Helper()
	r := rows(t, c, sql, args...)
	if len(r) != 1 || len(r[0]) != 1 {
		t.Fatalf("%s: %d rows, want one value", sql, len(r))
	}
	return r[0][0]
}

func exec(t testing.TB, c *sqlitex.Conn, sql string, args ...driver.Value) {
	t.Helper()
	if _, err := c.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// tsv is a recorded testdata file: the column names and the rows, a NULL as nil.
type tsv struct {
	cols []string
	rows [][]*string
}

// readTSV reads testdata/<name>.tsv, whose values are strconv.Quote'd, or \N for NULL.
func readTSV(t testing.TB, name string) *tsv {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name+".tsv"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out tsv
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if rest, ok := strings.CutPrefix(line, "#cols\t"); ok {
			out.cols = strings.Split(rest, "\t")
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		row := make([]*string, len(f))
		for i, v := range f {
			if v == `\N` {
				continue
			}
			s, err := strconv.Unquote(v)
			if err != nil {
				t.Fatalf("%s: %q: %v", name, v, err)
			}
			row[i] = &s
		}
		out.rows = append(out.rows, row)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return &out
}

func (x *tsv) col(name string) int {
	for i, c := range x.cols {
		if c == name {
			return i
		}
	}
	panic("no column " + name)
}

func str(p *string) string {
	if p == nil {
		return `\N`
	}
	return strconv.Quote(*p)
}

// codecs returns the pgtypes codec of every column of a catalog, nil for a type that has none.
func codecs(t testing.TB, table string) map[string]pgtypes.Type {
	t.Helper()
	b, err := loadBlob("postgres")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range b.cats {
		if c.Name != table {
			continue
		}
		m := map[string]pgtypes.Type{}
		for _, col := range c.Columns {
			ti := b.types[col.Type]
			if strings.HasPrefix(col.Type, "reg") {
				ti = b.types["oid"]
			}
			m[col.Name], _ = pgtypes.Lookup(ti.oid)
		}
		return m
	}
	t.Fatalf("no catalog %s", table)
	return nil
}

// out prints a stored value as PostgreSQL's output function would; NULL is nil.
func out(t testing.TB, typ pgtypes.Type, v driver.Value) *string {
	t.Helper()
	if v == nil {
		return nil
	}
	if typ == nil {
		t.Fatalf("a value %v in a column with no codec", v)
	}
	s, err := typ.Out(v, pgtypes.DefaultEnv())
	if err != nil {
		t.Fatalf("Out(%v): %v", v, err)
	}
	return &s
}
