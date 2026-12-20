package bootstrap

import (
	"bytes"
	"compress/gzip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
)

func TestEachWalksEmbeddedBlob(t *testing.T) {
	var cats, rows int
	var cur *Catalog
	err := Each(
		func(c *Catalog) error { cats++; cur = c; return nil },
		func(row []Value) error {
			rows++
			if len(row) != len(cur.Columns) {
				t.Fatalf("%s: row of %d values, %d columns", cur.Name, len(row), len(cur.Columns))
			}
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if cats != 64 || rows < 8000 {
		t.Errorf("%d catalogs, %d rows", cats, rows)
	}
}

// The reader must work on a stream that delivers one byte per Read, so it never needs the blob in one piece.
func TestReadStreams(t *testing.T) {
	var rows int
	err := Read(iotest.OneByteReader(bytes.NewReader(blob)),
		func(*Catalog) error { return nil },
		func([]Value) error { rows++; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if rows < 8000 {
		t.Errorf("%d rows", rows)
	}
}

func TestReadRejectsTruncatedBlob(t *testing.T) {
	err := Read(bytes.NewReader(blob[:len(blob)/2]),
		func(*Catalog) error { return nil },
		func([]Value) error { return nil })
	if err == nil {
		t.Error("truncated blob read without error")
	}
}

// collect reads the embedded blob into catalogs by name.
func collect(t *testing.T) map[string]*Catalog {
	t.Helper()
	cats := map[string]*Catalog{}
	err := Each(func(c *Catalog) error { cats[c.Name] = c; return nil }, func([]Value) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	return cats
}

func TestIndexDeclarations(t *testing.T) {
	cats := collect(t)
	byOID := func(cat string, oid uint32) *Index {
		for i := range cats[cat].Indexes {
			if cats[cat].Indexes[i].OID == oid {
				return &cats[cat].Indexes[i]
			}
		}
		t.Fatalf("%s has no index %d", cat, oid)
		return nil
	}
	if n := len(cats["pg_class"].Indexes); n != 3 {
		t.Errorf("pg_class has %d indexes, want 3", n)
	}
	if ix := byOID("pg_class", 2662); ix.Name != "pg_class_oid_index" || !ix.Unique || !ix.Primary || ix.Method != "btree" ||
		!slices.Equal(ix.Keys, []IndexKey{{"oid", "oid_ops"}}) {
		t.Errorf("index 2662: %+v", ix)
	}
	if ix := byOID("pg_class", 2663); !ix.Unique || ix.Primary {
		t.Errorf("index 2663: %+v", ix)
	}
	if ix := byOID("pg_class", 3455); ix.Unique || ix.Primary {
		t.Errorf("index 3455: %+v", ix)
	}
	if ix := byOID("pg_proc", 2691); !slices.Equal(ix.Keys, []IndexKey{{"proname", "name_ops"}, {"proargtypes", "oidvector_ops"}, {"pronamespace", "oid_ops"}}) {
		t.Errorf("index 2691 keys: %+v", ix.Keys)
	}
	n := 0
	for _, c := range cats {
		n += len(c.Indexes)
	}
	if n != 124 {
		t.Errorf("%d indexes, want 124", n)
	}
}

// The catalog row types and their arrays are rows of pg_type.
func TestCatalogRowTypes(t *testing.T) {
	names := map[uint32]string{}
	var cur *Catalog
	inRange := 0
	err := Each(func(c *Catalog) error { cur = c; return nil }, func(row []Value) error {
		if cur.Name != "pg_type" {
			return nil
		}
		oid, err := strconv.ParseUint(row[0].Text, 10, 32)
		if err != nil {
			return err
		}
		names[uint32(oid)] = row[1].Text
		if oid >= 10000 && oid < 12000 {
			inRange++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for oid, want := range map[uint32]string{10001: "pg_attrdef", 10000: "_pg_attrdef", 10052: "_pg_database", 10114: "pg_subscription_rel", 1248: "pg_database"} {
		if names[oid] != want {
			t.Errorf("pg_type %d is %q, want %q", oid, names[oid], want)
		}
	}
	if inRange != 115 {
		t.Errorf("%d rows in 10000..11999, want 115", inRange)
	}
}

// A version-1 blob, which has no index declarations, is not read.
func TestReadRejectsOldVersion(t *testing.T) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write([]byte("PQBK\x01\x00"))
	zw.Close()
	err := Read(&buf, func(*Catalog) error { return nil }, func([]Value) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "not a catalog blob") {
		t.Errorf("version 1 blob: %v, want an error", err)
	}
}
