package ddl

import "testing"

// TestForeignKeyDateTimeTypes: a foreign key between columns of one date or time type works through SQLite's own
// comparison; one between two different such types is 0A000 (S6), although PostgreSQL accepts it, because the
// columns store days and microseconds.
func TestForeignKeyDateTimeTypes(t *testing.T) {
	e := newEnv(t)
	e.run(`CREATE TABLE ddl_dt_d (a date PRIMARY KEY)`)
	e.run(`CREATE TABLE ddl_dt_s (a timestamp PRIMARY KEY)`)
	e.run(`CREATE TABLE ddl_dt_z (a timestamptz PRIMARY KEY)`)
	e.settle()
	e.run(`CREATE TABLE ddl_dt_x1 (a date REFERENCES ddl_dt_d, b timestamp REFERENCES ddl_dt_s, c timestamptz REFERENCES ddl_dt_z)`)
	for _, c := range []struct{ col, parent, from, to string }{
		{"date", "ddl_dt_s", "date", "timestamp without time zone"},
		{"date", "ddl_dt_z", "date", "timestamp with time zone"},
		{"timestamp", "ddl_dt_d", "timestamp without time zone", "date"},
		{"timestamp", "ddl_dt_z", "timestamp without time zone", "timestamp with time zone"},
		{"timestamptz", "ddl_dt_d", "timestamp with time zone", "date"},
		{"timestamptz", "ddl_dt_s", "timestamp with time zone", "timestamp without time zone"},
	} {
		e.wantFail(`CREATE TABLE ddl_dt_x2 (a `+c.col+` REFERENCES `+c.parent+`)`, "0A000",
			`foreign keys between columns of types `+c.from+` and `+c.to+` are not supported in pqlite yet`, "")
	}
}
