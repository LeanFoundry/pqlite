package session

import "testing"

// TestNewRelationStats: relpages and reltuples of a new relation, as PostgreSQL 18.7 writes them: a table, view or
// materialized view has 0 and -1 (never analyzed), a sequence its one page with one tuple, an index of an empty table
// its metapage and no tuple.
func TestNewRelationStats(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE rs_t (a int PRIMARY KEY, d int GENERATED ALWAYS AS IDENTITY);
		CREATE INDEX rs_i ON rs_t (a);
		CREATE SEQUENCE rs_s;
		CREATE VIEW rs_v AS SELECT 1 AS x;
	`)
	assertRows(t, rowsText(t, s, `SELECT relname, relkind, relpages, reltuples FROM pg_class WHERE relname LIKE 'rs\_%' ORDER BY relname`), [][]string{
		{"rs_i", "i", "1", "0"}, {"rs_s", "S", "1", "1"},
		{"rs_t", "r", "0", "-1"}, {"rs_t_d_seq", "S", "1", "1"}, {"rs_t_pkey", "i", "1", "0"}, {"rs_v", "v", "0", "-1"},
	})
}

// TestIndexRelTuples: CREATE INDEX of a table that has rows sets reltuples of the index to the rows that it holds and of
// the table to the rows that the build read, as index_update_stats does; an empty table stays at -1.
func TestIndexRelTuples(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE rt_t (a int, b int);
		CREATE INDEX rt_i0 ON rt_t (a);
		INSERT INTO rt_t VALUES (1, 1), (2, NULL), (3, 3), (4, NULL), (5, 5), (6, NULL), (7, 7), (8, NULL), (9, 9), (10, NULL);
		CREATE INDEX rt_i1 ON rt_t (a);
		CREATE INDEX rt_i2 ON rt_t (a) WHERE a > 7;
		CREATE UNIQUE INDEX rt_i3 ON rt_t ((a + 1));
		ALTER TABLE rt_t ADD PRIMARY KEY (a);
	`)
	const q = `SELECT relname, reltuples FROM pg_class WHERE relname LIKE 'rt\_%' ORDER BY relname`
	assertRows(t, rowsText(t, s, q), [][]string{{"rt_i0", "0"}, {"rt_i1", "10"}, {"rt_i2", "3"}, {"rt_i3", "10"}, {"rt_t", "10"}, {"rt_t_pkey", "10"}})
	mustRun(t, s, `INSERT INTO rt_t VALUES (11, 1), (12, 1), (13, 1), (14, 1), (15, 1); CREATE INDEX rt_i4 ON rt_t (a)`)
	assertRows(t, rowsText(t, s, q), [][]string{{"rt_i0", "0"}, {"rt_i1", "10"}, {"rt_i2", "3"}, {"rt_i3", "10"}, {"rt_i4", "15"}, {"rt_t", "15"}, {"rt_t_pkey", "10"}})
	mustRun(t, s, `CREATE TABLE rt_e (a int); CREATE INDEX rt_ei ON rt_e (a)`)
	assertRows(t, rowsText(t, s, `SELECT relname, reltuples FROM pg_class WHERE relname LIKE 'rt\_e%' ORDER BY relname`), [][]string{{"rt_e", "-1"}, {"rt_ei", "0"}})
}
