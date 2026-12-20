package session

import "testing"

// TestIndexPredicateSQLFunction: a partial index whose predicate calls an IMMUTABLE function defined in SQL, River's
// river_job_unique_idx, is made, SQLite evaluates the function inlined, and ON CONFLICT with the same predicate finds it.
// The answers are those of PostgreSQL 18.7 for these statements.
func TestIndexPredicateSQLFunction(t *testing.T) {
	s := open(t, nil)
	runAll(t, s, "CREATE SCHEMA q", "CREATE TYPE q.st AS ENUM ('available', 'cancelled', 'running')",
		"CREATE TABLE q.job (id bigserial PRIMARY KEY, state q.st NOT NULL, k int, bits bit(8))",
		`CREATE FUNCTION q.in_mask(bitmask bit(8), state q.st) RETURNS boolean LANGUAGE sql IMMUTABLE AS $$
			SELECT CASE state WHEN 'available' THEN get_bit(bitmask, 7) WHEN 'cancelled' THEN get_bit(bitmask, 6)
				WHEN 'running' THEN get_bit(bitmask, 1) ELSE 0 END = 1 $$`,
		"CREATE UNIQUE INDEX job_uq ON q.job (k) WHERE k IS NOT NULL AND bits IS NOT NULL AND q.in_mask(bits, state)")
	const dup = "23505"
	insert := func(state, k, bits string) string {
		return "INSERT INTO q.job (state, k, bits) VALUES ('" + state + "', " + k + ", " + bits + ")"
	}
	mustRun(t, s, insert("available", "1", "B'00000001'"))
	wantSQLErr(t, s, insert("available", "1", "B'00000001'"), dup, `duplicate key value violates unique constraint "job_uq"`)
	// The row is outside the index when its state is not in the mask, or the mask or the key is NULL.
	mustRun(t, s, insert("running", "1", "B'00000001'"))
	mustRun(t, s, insert("available", "1", "B'00000010'"))
	mustRun(t, s, insert("available", "1", "NULL"))
	mustRun(t, s, insert("available", "NULL", "B'00000001'"))
	mustRun(t, s, insert("cancelled", "2", "B'00000010'"))
	wantSQLErr(t, s, insert("cancelled", "2", "B'00000011'"), dup, `duplicate key value violates unique constraint "job_uq"`)
	// An UPDATE that moves a row into the index.
	wantSQLErr(t, s, "UPDATE q.job SET state = 'available' WHERE state = 'running'", dup, `duplicate key value violates unique constraint "job_uq"`)

	const arbiter = " ON CONFLICT (k) WHERE k IS NOT NULL AND bits IS NOT NULL AND q.in_mask(bits, state)"
	if got := rowsOf(t, s, insert("available", "7", "B'00000001'")+arbiter+" DO UPDATE SET state = 'running' RETURNING state"); len(got) != 1 || got[0] != "available" {
		t.Errorf("first insert returned %q, want available", got)
	}
	if got := rowsOf(t, s, insert("available", "7", "B'00000001'")+arbiter+" DO UPDATE SET state = 'running' RETURNING state"); len(got) != 1 || got[0] != "running" {
		t.Errorf("conflicting insert returned %q, want running", got)
	}
	if got := rowsOf(t, s, insert("available", "7", "B'00000001'")+arbiter+" DO NOTHING RETURNING id"); len(got) != 1 {
		t.Errorf("insert of a row that the index does not hold returned %q, want one row", got)
	}
}
