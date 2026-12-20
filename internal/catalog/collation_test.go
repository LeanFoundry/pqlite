package catalog

import (
	"context"
	"errors"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

func TestCollation(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	// Two rows of one name: PostgreSQL prefers the one of the database encoding (UTF8, 6) over the
	// -1 row, and ignores one of another encoding.
	for _, row := range [][2]int64{{100001, -1}, {100002, 6}, {100003, 5}} {
		exec(t, db.Writer(), `INSERT INTO pg_collation (oid, collname, collnamespace, collowner, collprovider, collisdeterministic, collencoding)
			VALUES (?, 'dup', 11, 10, 'c', 1, ?)`, row[0], row[1])
	}
	exec(t, db.Writer(), `INSERT INTO pg_collation (oid, collname, collnamespace, collowner, collprovider, collisdeterministic, collencoding)
		VALUES (100004, 'other', 11, 10, 'c', 1, 5)`)
	c := NewCache(2 << 20)
	s, _ := reader(t, db, c)

	got, err := s.Collation(ctx, 950)
	if err != nil || got == nil {
		t.Fatalf("Collation(950) = %+v, %v", got, err)
	}
	if want := (Collation{OID: 950, Name: "C", Namespace: 11, Provider: 'c', Deterministic: true, Encoding: -1}); *got != want {
		t.Errorf("Collation(950) = %+v, want %+v", *got, want)
	}
	if got, err := s.Collation(ctx, 100); err != nil || got == nil || got.Name != "default" || got.Provider != 'd' {
		t.Errorf("Collation(100) = %+v, %v", got, err)
	}
	if got, err := s.Collation(ctx, 99999); err != nil || got != nil {
		t.Errorf("Collation(99999) = %+v, %v, want nil", got, err)
	}

	p, err := s.ResolveSearchPath(ctx, []string{"$user", "public"}, "postgres", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		schema, name string
		want         uint32
	}{
		{"", "C", 950},
		{"", "POSIX", 951},
		{"", "default", 100},
		{"", "ucs_basic", 962},
		{"", "nosuch", 0},
		{"pg_catalog", "C", 950},
		{"public", "C", 0},
		{"", "dup", 100002},
		{"", "other", 0},
	} {
		if got, err := s.CollationID(ctx, p, tc.schema, tc.name); err != nil || got != tc.want {
			t.Errorf("CollationID(%q, %q) = %d, %v, want %d", tc.schema, tc.name, got, err, tc.want)
		}
	}
	var pe *pgerr.Error
	if _, err := s.CollationID(ctx, p, "nosuch", "C"); !errors.As(err, &pe) || pe.Code != pgerr.UndefinedSchema {
		t.Errorf("CollationID in a missing schema: err = %v, want 3F000", err)
	}

	// The second lookup of a name and of an OID runs no query.
	before := c.queries.Load()
	if _, err := s.CollationID(ctx, p, "", "POSIX"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CollationID(ctx, p, "", "nosuch"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Collation(ctx, 951); err != nil {
		t.Fatal(err)
	}
	if n := c.queries.Load() - before; n != 0 {
		t.Errorf("repeated lookups ran %d queries, want 0", n)
	}
}
