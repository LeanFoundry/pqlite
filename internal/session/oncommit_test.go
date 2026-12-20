package session

import "testing"

// ON COMMIT DROP drops the table, with what depends on it, when the transaction commits, and the
// rows of the table were there until then.
func TestOnCommitDrop(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "BEGIN"},
		{sql: "CREATE TEMP TABLE oc_d (a int PRIMARY KEY) ON COMMIT DROP"},
		{sql: "CREATE VIEW oc_dv AS SELECT a FROM oc_d"},
		{sql: "INSERT INTO oc_d VALUES (1), (2)"},
		{sql: "SELECT count(*) FROM oc_d", rows: []string{"2"}},
		{sql: "COMMIT"},
		{sql: "SELECT * FROM oc_d", code: "42P01", msg: `relation "oc_d" does not exist`, pos: 15},
		{sql: "SELECT * FROM oc_dv", code: "42P01", msg: `relation "oc_dv" does not exist`, pos: 15},
		{sql: "SELECT count(*) FROM pg_class WHERE relname LIKE 'oc\\_d%'", rows: []string{"0"}},
		{sql: "SELECT count(*) FROM pg_constraint WHERE conname LIKE 'oc\\_d%'", rows: []string{"0"}},
	})
	// The drop sends no notice and the name is free again.
	c := mustRun(t, s, "CREATE TEMP TABLE oc_d (a int)")
	if len(c.notices) != 0 {
		t.Errorf("notices: %v", c.notices)
	}
	mustRun(t, s, "DROP TABLE oc_d")
}

// ON COMMIT DELETE ROWS empties the table at every commit, with the rows of the transaction visible
// until then; a table that has a savepoint rolled back keeps no more.
func TestOnCommitDeleteRows(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TEMP TABLE oc_r (a serial PRIMARY KEY, b int) ON COMMIT DELETE ROWS"},
		{sql: "CREATE INDEX oc_ri ON oc_r (b)"},
		{sql: "BEGIN"},
		{sql: "INSERT INTO oc_r (b) VALUES (1)"},
		{sql: "SAVEPOINT s"},
		{sql: "INSERT INTO oc_r (b) VALUES (2)"},
		{sql: "ROLLBACK TO s"},
		{sql: "SELECT b FROM oc_r", rows: []string{"1"}},
		{sql: "COMMIT"},
		{sql: "SELECT count(*) FROM oc_r", rows: []string{"0"}},
		{sql: "BEGIN"},
		{sql: "INSERT INTO oc_r (b) VALUES (3)"},
		{sql: "ROLLBACK"},
		{sql: "SELECT count(*) FROM oc_r", rows: []string{"0"}},
		{sql: "BEGIN"},
		{sql: "INSERT INTO oc_r (b) VALUES (4)"},
		{sql: "COMMIT"},
		{sql: "INSERT INTO oc_r (b) VALUES (5)"},
		{sql: "SELECT count(*) FROM oc_r", rows: []string{"0"}},
		{sql: "BEGIN"},
		{sql: "INSERT INTO oc_r (b) VALUES (6)"},
		{sql: "SELECT count(*) FROM oc_r", rows: []string{"1"}},
		{sql: "COMMIT"},
		{sql: "SELECT count(*) FROM oc_r", rows: []string{"0"}},
	})
}

// A statement outside a block commits at its end: ON COMMIT DROP drops the table at once, DELETE ROWS
// empties it before anything can read the row.
func TestOnCommitAutocommit(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TEMP TABLE oc_a (a int) ON COMMIT DROP"},
		{sql: "SELECT * FROM oc_a", code: "42P01", msg: `relation "oc_a" does not exist`, pos: 15},
		{sql: "CREATE TEMP TABLE oc_b (a int) ON COMMIT DELETE ROWS"},
		{sql: "INSERT INTO oc_b VALUES (1)"},
		{sql: "SELECT count(*) FROM oc_b", rows: []string{"0"}},
		// One query string is one transaction: both statements commit together.
		{sql: "INSERT INTO oc_b VALUES (1); SELECT count(*) FROM oc_b", rows: []string{"1"}},
		{sql: "SELECT count(*) FROM oc_b", rows: []string{"0"}},
	})
}

// A DELETE ROWS table that a table without that setting references makes the commit fail and roll
// back (heap_truncate_check_FKs); the same setting on both is fine, and so is a self-reference.
func TestOnCommitForeignKeyCombination(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "BEGIN"},
		{sql: "CREATE TEMP TABLE oc_p (a int PRIMARY KEY) ON COMMIT DELETE ROWS"},
		{sql: "CREATE TEMP TABLE oc_c (a int REFERENCES oc_p)"},
		{sql: "COMMIT", code: "0A000", msg: "unsupported ON COMMIT and foreign key combination",
			detail: `Table "oc_c" references "oc_p", but they do not have the same ON COMMIT setting.`},
		{sql: "SELECT count(*) FROM pg_class WHERE relname IN ('oc_p', 'oc_c')", rows: []string{"0"}},
		// The referencing table is the one that is emptied; so are both of them; a self-reference.
		{sql: "BEGIN"},
		{sql: "CREATE TEMP TABLE oc_p (a int PRIMARY KEY)"},
		{sql: "CREATE TEMP TABLE oc_c (a int REFERENCES oc_p) ON COMMIT DELETE ROWS"},
		{sql: "CREATE TEMP TABLE oc_q (a int PRIMARY KEY) ON COMMIT DELETE ROWS"},
		{sql: "CREATE TEMP TABLE oc_r (a int REFERENCES oc_q ON DELETE RESTRICT NOT DEFERRABLE) ON COMMIT DELETE ROWS"},
		{sql: "CREATE TEMP TABLE oc_s (a int PRIMARY KEY, b int REFERENCES oc_s) ON COMMIT DELETE ROWS"},
		// The key is added to a table made before the one it references.
		{sql: "CREATE TEMP TABLE oc_t (a int) ON COMMIT DELETE ROWS"},
		{sql: "CREATE TEMP TABLE oc_w (a int PRIMARY KEY) ON COMMIT DELETE ROWS"},
		{sql: "ALTER TABLE oc_t ADD FOREIGN KEY (a) REFERENCES oc_w ON DELETE RESTRICT NOT DEFERRABLE"},
		{sql: "INSERT INTO oc_w VALUES (1)"},
		{sql: "INSERT INTO oc_t VALUES (1)"},
		{sql: "INSERT INTO oc_p VALUES (1)"},
		{sql: "INSERT INTO oc_c VALUES (1)"},
		{sql: "INSERT INTO oc_q VALUES (1)"},
		{sql: "INSERT INTO oc_r VALUES (1)"},
		{sql: "INSERT INTO oc_s VALUES (1, 1)"},
		{sql: "COMMIT"},
		{sql: "SELECT (SELECT count(*) FROM oc_p), (SELECT count(*) FROM oc_c), (SELECT count(*) FROM oc_q), (SELECT count(*) FROM oc_r), (SELECT count(*) FROM oc_s), (SELECT count(*) FROM oc_t) + (SELECT count(*) FROM oc_w)",
			rows: []string{"1|0|0|0|0|0"}},
		{sql: "DROP TABLE oc_c, oc_p, oc_r, oc_q, oc_s, oc_t, oc_w"},
	})
}

// heap_truncate looks at no row, so a RESTRICT key that a row of the list still holds, from a table to itself
// or round a cycle of tables, does not stop the commit.
func TestOnCommitRestrictCycle(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "BEGIN"},
		{sql: "CREATE TEMP TABLE oc_s (id int PRIMARY KEY, p int REFERENCES oc_s ON DELETE RESTRICT) ON COMMIT DELETE ROWS"},
		{sql: "INSERT INTO oc_s VALUES (1, NULL), (2, 1)"},
		{sql: "CREATE TEMP TABLE oc_a (id int PRIMARY KEY, b int) ON COMMIT DELETE ROWS"},
		{sql: "CREATE TEMP TABLE oc_b (id int PRIMARY KEY, a int REFERENCES oc_a ON DELETE RESTRICT) ON COMMIT DELETE ROWS"},
		{sql: "ALTER TABLE oc_a ADD FOREIGN KEY (b) REFERENCES oc_b ON DELETE RESTRICT"},
		{sql: "INSERT INTO oc_a VALUES (1, NULL)"},
		{sql: "INSERT INTO oc_b VALUES (1, 1)"},
		{sql: "UPDATE oc_a SET b = 1"},
		{sql: "COMMIT"},
		{sql: "SELECT (SELECT count(*) FROM oc_s) + (SELECT count(*) FROM oc_a) + (SELECT count(*) FROM oc_b)", rows: []string{"0"}},
	})
}

// An action registered in a transaction that rolled back, or whose table was dropped, does nothing
// later, and a rolled-back DROP keeps the action of the table.
func TestOnCommitAfterRollback(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "BEGIN"},
		{sql: "CREATE TEMP TABLE oc_x (a int) ON COMMIT DROP"},
		{sql: "ROLLBACK"},
		{sql: "BEGIN"},
		{sql: "SAVEPOINT s"},
		{sql: "CREATE TEMP TABLE oc_y (a int) ON COMMIT DROP"},
		{sql: "ROLLBACK TO s"},
		{sql: "CREATE TEMP TABLE oc_y (a int)"},
		{sql: "COMMIT"},
		{sql: "INSERT INTO oc_y VALUES (1)"},
		{sql: "SELECT count(*) FROM oc_y", rows: []string{"1"}},
		{sql: "CREATE TEMP TABLE oc_z (a int) ON COMMIT DELETE ROWS"},
		{sql: "DROP TABLE oc_z"},
		{sql: "CREATE TEMP TABLE oc_z (a int)"},
		{sql: "INSERT INTO oc_z VALUES (1)"},
		{sql: "SELECT count(*) FROM oc_z", rows: []string{"1"}},
		{sql: "CREATE TEMP TABLE oc_w (a int) ON COMMIT DELETE ROWS"},
		{sql: "BEGIN"},
		{sql: "DROP TABLE oc_w"},
		{sql: "ROLLBACK"},
		{sql: "BEGIN"},
		{sql: "INSERT INTO oc_w VALUES (1)"},
		{sql: "COMMIT"},
		{sql: "SELECT count(*) FROM oc_w", rows: []string{"0"}},
	})
	// A commit that SQLite refuses after the actions ran puts everything back, a dropped table and its action too.
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE oc_pp (a int PRIMARY KEY)"},
		{sql: "CREATE TABLE oc_pc (a int REFERENCES oc_pp DEFERRABLE INITIALLY DEFERRED)"},
		{sql: "CREATE TEMP TABLE oc_u (a int) ON COMMIT DELETE ROWS"},
		{sql: "BEGIN"},
		{sql: "DROP TABLE oc_u"},
		{sql: "INSERT INTO oc_pc VALUES (1)"},
	})
	if _, err := run(s, "COMMIT"); err == nil || errOf(t, err).Code != "23503" {
		t.Fatalf("COMMIT: %v, want 23503", err)
	}
	runSteps(t, s, []seqStep{
		{sql: "BEGIN"},
		{sql: "INSERT INTO oc_u VALUES (1)"},
		{sql: "COMMIT"},
		{sql: "SELECT count(*) FROM oc_u", rows: []string{"0"}},
		{sql: "DROP TABLE oc_pc, oc_pp"},
	})
}

// A transaction that never took the writer has nothing to empty: the rows of a DELETE ROWS table can only
// come from a transaction that wrote, and it holds the writer at its commit.
func TestOnCommitNoWriterNoWork(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TEMP TABLE oc_n (a int) ON COMMIT DELETE ROWS"},
		{sql: "BEGIN READ ONLY"},
		{sql: "SELECT count(*) FROM oc_n", rows: []string{"0"}},
	})
	if s.write != nil {
		t.Fatal("a read took the writer")
	}
	mustRun(t, s, "COMMIT")
	if s.write != nil || len(s.onCommits) != 1 {
		t.Errorf("writer %v, actions %d: the commit of a read-only transaction took the writer or lost the action", s.write, len(s.onCommits))
	}
	runSteps(t, s, []seqStep{
		{sql: "BEGIN"},
		{sql: "INSERT INTO oc_n VALUES (1)"},
		{sql: "COMMIT"},
		{sql: "SELECT count(*) FROM oc_n", rows: []string{"0"}},
	})
}

// ON COMMIT DELETE ROWS of tables in a foreign key deletes row by row, so every index entry that calls pgi (a numeric
// key, an expression) needs the function context on the connection at COMMIT; the next autocommit statement works too.
func TestOnCommitDeleteRowsIndexCallbacks(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TEMP TABLE zp (id int PRIMARY KEY, v numeric UNIQUE, w int) ON COMMIT DELETE ROWS"},
		{sql: "CREATE TEMP TABLE zc (pid int REFERENCES zp, n numeric UNIQUE, w int) ON COMMIT DELETE ROWS"},
		{sql: "CREATE INDEX zp_w ON zp ((w + 1))"},
		{sql: "CREATE INDEX zc_w ON zc ((w + 1))"},
		{sql: "BEGIN"},
		{sql: "INSERT INTO zp VALUES (1, 1.5, 7)"},
		{sql: "INSERT INTO zc VALUES (1, 2.5, 8)"},
		{sql: "COMMIT"},
		{sql: "SELECT (SELECT count(*) FROM zp) + (SELECT count(*) FROM zc)", rows: []string{"0"}},
		{sql: "INSERT INTO zp VALUES (1, 1.50, 7)"},
		{sql: "SELECT count(*) FROM zp", rows: []string{"0"}},
	})
}

// A temporary partition has its ON COMMIT action as a table has: DELETE ROWS empties the rows that the bound
// takes, DROP drops it, and the other partitions keep theirs.
func TestOnCommitPartition(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "BEGIN"},
		{sql: "CREATE TEMP TABLE oc_tp (a int, b int) PARTITION BY LIST (a)"},
		{sql: "CREATE TEMP TABLE oc_tp1 PARTITION OF oc_tp FOR VALUES IN (1) ON COMMIT DELETE ROWS"},
		{sql: "CREATE TEMP TABLE oc_tp2 PARTITION OF oc_tp FOR VALUES IN (2) ON COMMIT DROP"},
		{sql: "CREATE TEMP TABLE oc_tp3 PARTITION OF oc_tp FOR VALUES IN (3)"},
		{sql: "INSERT INTO oc_tp VALUES (1, 1), (2, 2), (3, 3)"},
		{sql: "SELECT count(*) FROM oc_tp", rows: []string{"3"}},
		{sql: "COMMIT"},
		{sql: "SELECT a FROM oc_tp", rows: []string{"3"}},
		{sql: "SELECT relname FROM pg_class WHERE relname LIKE 'oc\\_tp%' ORDER BY 1", rows: []string{"oc_tp", "oc_tp1", "oc_tp3"}},
	})
	mustRun(t, s, "DROP TABLE oc_tp")
}
