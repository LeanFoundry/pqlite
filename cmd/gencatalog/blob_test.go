package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/catalog/bootstrap"
)

const repoRoot = "../.."

func TestBlobRoundTrip(t *testing.T) {
	r := generated(t)
	blob, err := r.blob()
	if err != nil {
		t.Fatal(err)
	}
	checkBlobMatches(t, r, blob)
}

// checkBlobMatches decodes blob through the bootstrap reader and compares it with r.
func checkBlobMatches(t *testing.T, r *result, blob []byte) {
	t.Helper()
	var cur *table
	next := 0
	rowN := 0
	err := bootstrap.Read(bytes.NewReader(blob),
		func(c *bootstrap.Catalog) error {
			if cur != nil && rowN != len(cur.rows) {
				t.Errorf("%s: %d rows read, want %d", cur.name, rowN, len(cur.rows))
			}
			if next >= len(r.tables) {
				t.Fatalf("blob has more catalogs than the generator")
			}
			cur = r.tables[next]
			next++
			rowN = 0
			if c.Name != cur.name || uint32(c.OID) != cur.oid || uint32(c.RowTypeOID) != cur.rowTypeOID ||
				c.Shared != cur.shared || c.Bootstrap != cur.bootstrap || len(c.Columns) != len(cur.cols) ||
				len(c.Indexes) != len(cur.indexes) {
				t.Fatalf("catalog %+v differs from generated %s", c, cur.name)
			}
			for i, ix := range c.Indexes {
				w := cur.indexes[i]
				if ix.Name != w.name || ix.OID != w.oid || ix.Unique != w.unique || ix.Primary != w.primary ||
					ix.Method != w.method || len(ix.Keys) != len(w.keys) {
					t.Fatalf("%s index %d: %+v, want %+v", cur.name, i, ix, w)
				}
				for k, key := range ix.Keys {
					if key.Column != w.keys[k].column || key.OpClass != w.keys[k].opclass {
						t.Fatalf("%s index %d key %d: %+v, want %+v", cur.name, i, k, key, w.keys[k])
					}
				}
			}
			for i, col := range c.Columns {
				w := cur.cols[i]
				if col.Name != w.Name || col.Type != w.Type || col.NotNull != w.NotNull ||
					(col.Default == nil) != (w.Default == nil) ||
					(w.Default != nil && (col.Default.Text != w.Default.S || col.Default.Null != w.Default.Null)) {
					t.Fatalf("%s column %d: %+v, want %+v", cur.name, i, col, w)
				}
			}
			return nil
		},
		func(row []bootstrap.Value) error {
			want := cur.rows[rowN]
			rowN++
			for i, v := range row {
				if v.Text != want[i].S || v.Null != want[i].Null {
					t.Fatalf("%s row %d column %s: %+v, want %+v", cur.name, rowN, cur.cols[i].Name, v, want[i])
				}
			}
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if next != len(r.tables) || rowN != len(cur.rows) {
		t.Errorf("read %d catalogs, last with %d rows; want %d", next, rowN, len(r.tables))
	}
}

func TestNullAndEmptyAreDistinct(t *testing.T) {
	r := generated(t)
	proc := r.table("pg_proc")
	var sawNull, sawEmpty bool
	for _, row := range proc.rows {
		if row[proc.colIndex("proallargtypes")].Null {
			sawNull = true
		}
		if v := row[proc.colIndex("proargtypes")]; v.S == "" && !v.Null {
			sawEmpty = true
		}
	}
	if !sawNull || !sawEmpty {
		t.Fatalf("test data lacks NULL (%v) or empty string (%v)", sawNull, sawEmpty)
	}
	blob, err := r.blob()
	if err != nil {
		t.Fatal(err)
	}
	var nulls, empties int
	var cur *bootstrap.Catalog
	err = bootstrap.Read(bytes.NewReader(blob),
		func(c *bootstrap.Catalog) error { cur = c; return nil },
		func(row []bootstrap.Value) error {
			if cur.Name != "pg_proc" {
				return nil
			}
			for i, c := range cur.Columns {
				switch {
				case c.Name == "proallargtypes" && row[i].Null:
					nulls++
				case c.Name == "proargtypes" && !row[i].Null && row[i].Text == "":
					empties++
				}
			}
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if nulls == 0 || empties == 0 {
		t.Errorf("after decoding: %d NULLs, %d empty strings", nulls, empties)
	}
}

func TestGenerationIsReproducible(t *testing.T) {
	first := outputs(t, mustGenerate(t))
	second := outputs(t, mustGenerate(t))
	for name, b := range first {
		if !bytes.Equal(b, second[name]) {
			t.Errorf("%s differs between two runs", name)
		}
	}
	// A gzip header with no timestamp, name or comment: flags 0, mtime 0.
	blob := first["blob"]
	if len(blob) < 10 || blob[0] != 0x1f || blob[1] != 0x8b || blob[3] != 0 || !bytes.Equal(blob[4:8], []byte{0, 0, 0, 0}) {
		t.Errorf("gzip header % x carries metadata", blob[:min(10, len(blob))])
	}
}

func mustGenerate(t *testing.T) *result {
	t.Helper()
	r, err := generate(catalogDir)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func outputs(t *testing.T, r *result) map[string][]byte {
	t.Helper()
	blob, err := r.blob()
	if err != nil {
		t.Fatal(err)
	}
	oids, err := r.oidSource()
	if err != nil {
		t.Fatal(err)
	}
	fmgr, err := r.fmgroidsSource()
	if err != nil {
		t.Fatal(err)
	}
	return map[string][]byte{"blob": blob, "oid.go": oids, "fmgroids.go": fmgr, "builtins.tsv": r.builtinsTSV()}
}

// TestGeneratedFilesAreCurrent compares the committed outputs with a fresh run. The blob is compared
// by content, not bytes, so a new Go release's compress/flate cannot fail it.
func TestGeneratedFilesAreCurrent(t *testing.T) {
	r := generated(t)
	out := outputs(t, r)
	for name, path := range map[string]string{
		"oid.go":       "internal/pgoid/oid.go",
		"fmgroids.go":  "internal/pgoid/fmgroids.go",
		"builtins.tsv": "docs/builtins.tsv",
	} {
		got, err := os.ReadFile(filepath.Join(repoRoot, path))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, out[name]) {
			t.Errorf("%s is stale: run go generate ./internal/catalog/bootstrap", path)
		}
	}
	committed, err := os.ReadFile(filepath.Join(repoRoot, "internal/catalog/bootstrap/catalog.bin.gz"))
	if err != nil {
		t.Fatal(err)
	}
	checkBlobMatches(t, r, committed)
}
