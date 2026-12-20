package session

import "testing"

// TestLockTakesNoSnapshot: LOCK TABLE looks its relations up on the current catalog and takes no snapshot (PostgreSQL 18.7
// gave the counts and accepted the SET TRANSACTION statements below): a REPEATABLE READ transaction sees what was
// committed before its first query that is not a LOCK, and the characteristics may still be set.
func TestLockTakesNoSnapshot(t *testing.T) {
	a, b := openTwo(t)
	runAll(t, a, `CREATE TABLE lr (a int)`, `INSERT INTO lr VALUES (1)`)

	runAll(t, a, `BEGIN ISOLATION LEVEL REPEATABLE READ`, `LOCK TABLE lr IN ACCESS SHARE MODE`)
	runAll(t, b, `INSERT INTO lr VALUES (2)`)
	wantOne(t, a, `SELECT count(*) FROM lr`, "2")
	runAll(t, a, `COMMIT`)

	runAll(t, a, `BEGIN ISOLATION LEVEL REPEATABLE READ`, `LOCK TABLE lr IN ACCESS SHARE MODE`)
	runAll(t, b, `INSERT INTO lr VALUES (3)`)
	runAll(t, a, `LOCK TABLE lr IN SHARE MODE`)
	wantOne(t, a, `SELECT count(*) FROM lr`, "3")
	runAll(t, a, `COMMIT`)

	runAll(t, a, `BEGIN`, `LOCK TABLE lr IN SHARE MODE`, `SET TRANSACTION ISOLATION LEVEL SERIALIZABLE`, `COMMIT`)
	runAll(t, a, `BEGIN READ ONLY`, `LOCK TABLE lr IN ACCESS SHARE MODE`, `SET TRANSACTION READ WRITE`, `COMMIT`)
	wantSQLErr(t, a, `BEGIN; LOCK TABLE lr IN ACCESS SHARE MODE; SELECT 1; SET TRANSACTION ISOLATION LEVEL SERIALIZABLE`, "25001",
		"SET TRANSACTION ISOLATION LEVEL must be called before any query")
	runAll(t, a, `ROLLBACK`)
}
