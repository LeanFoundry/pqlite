package sqlitex

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgnum"
)

// numericTexts are numerals that differ in scale, sign, size and kind, in no order.
var numericTexts = []string{"NaN", "Infinity", "-Infinity", "1", "1.0", "1.00", "-1", "-1.000", "1.0001", "-1.0001", "1.00000001",
	"10000", "10000.00", "9999.9999", "-9999", "0.0001", "0.00009999", "0", "0.00", "-0", "1e-16383", "9" + strings.Repeat("9", 40), "2.5", "2.50"}

// TestCollationPGNUM: the PGNUM collation orders numeral text by value as pgnum.Cmp does, so values that differ only in
// scale are equal and a UNIQUE index or PRIMARY KEY refuses them (KD8). The writer and a reader both have it.
func TestCollationPGNUM(t *testing.T) {
	f := open(t, func(o *Options) { o.PoolSize = 1 })
	w := f.db.Writer()
	exec(t, w, "CREATE TABLE n(v TEXT COLLATE PGNUM)")
	for _, s := range numericTexts {
		exec(t, w, "INSERT INTO n VALUES (?)", s)
	}
	want := slices.Clone(numericTexts)
	slices.SortStableFunc(want, pgnum.CompareText)
	r, err := f.db.OpenReader()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for name, c := range map[string]*Conn{"writer": w, "reader": r} {
		got, err := queryAll(c, "SELECT v FROM n ORDER BY v, rowid")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: ORDER BY v = %q, want %q", name, got, want)
		}
		for _, p := range [][3]string{{"1", "1.00", "1"}, {"1.0001", "1", "0"}, {"-0", "0.00", "1"}, {"NaN", "NaN", "1"}, {"Infinity", "NaN", "0"}, {"-1", "-1.0001", "0"}} {
			if got := scalar(t, c, "SELECT ? = ? COLLATE PGNUM", p[0], p[1]); got != p[2] {
				t.Errorf("%s: %s = %s COLLATE PGNUM is %s, want %s", name, p[0], p[1], got, p[2])
			}
		}
	}
	// A comparison with the column has its collation, whichever side the column is on.
	for _, sql := range []string{"SELECT count(*) FROM n WHERE v = '1.000'", "SELECT count(*) FROM n WHERE '1.000' = v"} {
		if got := scalar(t, w, sql); got != "3" {
			t.Errorf("%s = %s, want 3 (1, 1.0, 1.00)", sql, got)
		}
	}
	// A random sample against the Go comparison, so that a disagreement of the callback with Cmp shows up.
	rng := rand.New(rand.NewPCG(1, 2))
	exec(t, w, "CREATE TABLE m(v TEXT COLLATE PGNUM)")
	var rnd []string
	for i := 0; i < 500; i++ {
		s := fmt.Sprintf("%d.%0*d", rng.IntN(40)-20, 1+rng.IntN(4), rng.IntN(10))
		rnd = append(rnd, s)
		exec(t, w, "INSERT INTO m VALUES (?)", s)
	}
	slices.SortStableFunc(rnd, pgnum.CompareText)
	got, err := queryAll(r, "SELECT v FROM m ORDER BY v, rowid")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, rnd) {
		t.Errorf("random sample: reader order differs from pgnum.CompareText")
	}

	exec(t, w, "CREATE TABLE u(v TEXT COLLATE PGNUM PRIMARY KEY, w TEXT COLLATE PGNUM UNIQUE)")
	exec(t, w, "INSERT INTO u VALUES ('1.0', '2.5')")
	for _, row := range [][2]string{{"1.00", "3"}, {"3", "2.50"}} {
		if _, err := w.Exec(t.Context(), "INSERT INTO u VALUES (?, ?)", row[0], row[1]); err == nil {
			t.Errorf("INSERT %v: no error, want a unique violation", row)
		}
	}
	exec(t, w, "INSERT INTO u VALUES ('1.5', '2.51')")
	if got := scalar(t, w, "SELECT count(*) FROM u WHERE v = '1.50'"); got != "1" {
		t.Errorf("lookup of 1.50 found %s rows, want 1", got)
	}
}
