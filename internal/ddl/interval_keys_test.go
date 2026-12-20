package ddl

import (
	"context"
	"database/sql/driver"
	"fmt"
	"slices"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgdt"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestForeignKeyIntervalRefused: a foreign key on an interval column is 0A000, as one between a numeric and an
// integer column is, because SQLite would compare the 16 bytes of the value, not the spans (S2).
func TestForeignKeyIntervalRefused(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_iv_p (a interval PRIMARY KEY)`)
	e.settle()
	e.wantFail(`CREATE TABLE ddl_iv_x (a interval REFERENCES ddl_iv_p)`, "0A000", `foreign keys on columns of type interval are not supported in pqlite yet`, "")
}

// TestIntervalKeys: an interval key is indexed by its sort key pgi(-21, key), and SQLite refuses a key that is
// equal as a span: 1 mon and 30 days, 1 day and 24:00:00.
func TestIntervalKeys(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.x.Conn.Data = e.x.Fn
	e.run(`CREATE TABLE ddl_ik (id interval PRIMARY KEY, v interval UNIQUE, a integer, b interval, UNIQUE (a, b))`)
	e.run(`CREATE INDEX ddl_ik_b ON ddl_ik (b DESC)`)
	tbl := e.class("ddl_ik").OID
	cl := e.class("ddl_ik_b")
	got, err := PhysIndexDDL(ctx, e.x.Tx.Snapshot, cl.OID)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{fmt.Sprintf(`CREATE INDEX i%d ON t%d (pgi(-21, c4) DESC)`, cl.OID, tbl)}; !slices.Equal(got, want) {
		t.Errorf("index DDL\n got  %q\n want %q", got, want)
	}
	// a unique index with an interval key has no i<oid>f index over the plain columns, which only a numeric key gets
	for _, name := range []string{"ddl_ik_pkey", "ddl_ik_v_key", "ddl_ik_a_b_key"} {
		got, err := PhysIndexDDL(ctx, e.x.Tx.Snapshot, e.class(name).OID)
		if err != nil || len(got) != 1 {
			t.Errorf("%s: %q, %v; want one statement", name, got, err)
		}
	}
	span := func(month, day int32, time int64) driver.Value {
		return pgdt.IntervalSend(pgdt.Interval{Month: month, Day: day, Time: time})
	}
	ins := `INSERT INTO ` + e.phys("ddl_ik") + ` VALUES (?, ?, ?, ?)`
	for _, c := range []struct {
		row  []driver.Value
		code string
	}{
		{[]driver.Value{span(1, 0, 0), span(0, 1, 0), int64(1), span(0, 0, 0)}, ""},
		{[]driver.Value{span(0, 30, 0), span(0, 2, 0), int64(2), span(0, 0, 0)}, pgerr.UniqueViolation},                // 30 days = 1 mon
		{[]driver.Value{span(0, 29, 0), span(0, 0, pgdt.UsecsPerDay), int64(2), span(0, 0, 0)}, pgerr.UniqueViolation}, // 24:00:00 = 1 day
		{[]driver.Value{span(0, 29, 0), span(0, 2, 0), int64(1), span(0, 0, 0)}, pgerr.UniqueViolation},                // (a, b) equal
		{[]driver.Value{span(0, 29, 0), span(0, 2, 0), int64(1), span(0, 0, 1)}, ""},
		{[]driver.Value{span(0, 28, 0), span(0, 3, 0), nil, nil}, ""},
		{[]driver.Value{span(0, 27, 0), span(0, 4, 0), nil, nil}, ""}, // NULLs are distinct
	} {
		_, err := e.x.Conn.Exec(ctx, ins, c.row...)
		if (c.code == "") != (err == nil) || c.code != "" && !isCode(err, c.code) {
			t.Errorf("%v: %v, want %q", c.row, err, c.code)
		}
	}
	e.checkPhys()
}
