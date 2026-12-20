package session

import "testing"

// TestNumericForeignKey: a foreign key between numeric columns compares by value (a child 1.00 references a parent
// 1.0), reports the stored text in the 23503 and 23001 messages, and runs NO ACTION, RESTRICT, CASCADE and SET NULL
// (tests/golden/types/numeric/fkey.out, recorded from PostgreSQL 18.7).
func TestNumericForeignKey(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE nf_p (id numeric PRIMARY KEY, note text)"},
		{sql: "INSERT INTO nf_p VALUES (1.0, 'one'), (2.5, 'two'), (3, 'three'), (4.0, 'four')"},
		{sql: "CREATE TABLE nf_c (id int, p numeric REFERENCES nf_p (id))"},
		{sql: "INSERT INTO nf_c VALUES (1, 1.00), (2, 2.50), (3, 3.000), (4, NULL)"},
		{sql: "SELECT id, p FROM nf_c ORDER BY id", rows: []string{"1|1.00", "2|2.50", "3|3.000", "4|<null>"}},
		// The child side: the key in the message is the child's text.
		{sql: "INSERT INTO nf_c VALUES (5, 9)", code: "23503", msg: `insert or update on table "nf_c" violates foreign key constraint "nf_c_p_fkey"`,
			detail: `Key (p)=(9) is not present in table "nf_p".`},
		{sql: "INSERT INTO nf_c VALUES (6, 1.10)", code: "23503", msg: `insert or update on table "nf_c" violates foreign key constraint "nf_c_p_fkey"`,
			detail: `Key (p)=(1.10) is not present in table "nf_p".`},
		{sql: "INSERT INTO nf_c VALUES (7, 'NaN')", code: "23503", msg: `insert or update on table "nf_c" violates foreign key constraint "nf_c_p_fkey"`,
			detail: `Key (p)=(NaN) is not present in table "nf_p".`},
		{sql: "UPDATE nf_c SET p = 9 WHERE id = 1", code: "23503", msg: `insert or update on table "nf_c" violates foreign key constraint "nf_c_p_fkey"`,
			detail: `Key (p)=(9) is not present in table "nf_p".`},
		{sql: "UPDATE nf_c SET p = 2.5000 WHERE id = 2"},
		{sql: "INSERT INTO nf_c VALUES (8, 4), (9, 8.0)", code: "23503", msg: `insert or update on table "nf_c" violates foreign key constraint "nf_c_p_fkey"`,
			detail: `Key (p)=(8.0) is not present in table "nf_p".`},
		{sql: "SELECT count(*) FROM nf_c", rows: []string{"4"}},
		// The parent side, NO ACTION: the key in the message is the parent's text, and a scale-only change is no break.
		{sql: "DELETE FROM nf_p WHERE id = 1.00", code: "23503", msg: `update or delete on table "nf_p" violates foreign key constraint "nf_c_p_fkey" on table "nf_c"`,
			detail: `Key (id)=(1.0) is still referenced from table "nf_c".`},
		{sql: "UPDATE nf_p SET id = 1.5 WHERE id = 1", code: "23503", msg: `update or delete on table "nf_p" violates foreign key constraint "nf_c_p_fkey" on table "nf_c"`,
			detail: `Key (id)=(1.0) is still referenced from table "nf_c".`},
		{sql: "UPDATE nf_p SET id = 1.00 WHERE id = 1"},
		{sql: "DELETE FROM nf_p WHERE id = 4.0"},
		{sql: "SELECT id, note FROM nf_p ORDER BY id", rows: []string{"1.00|one", "2.5|two", "3|three"}},
		// A child that moves to a key of another scale is no violation; one that moves to a missing key is.
		{sql: "UPDATE nf_c SET p = 3 WHERE id = 1"},
		{sql: "UPDATE nf_c SET p = 1.0 WHERE id = 1"},
		{sql: "DELETE FROM nf_c"},
		{sql: "DROP TABLE nf_c"},
		{sql: "DROP TABLE nf_p"},
	})
}

// TestNumericForeignKeyActions: RESTRICT is 23001, CASCADE and SET NULL follow the parent key by value, and a key of
// the child that is equal by value to the parent's old key is found whatever its scale.
func TestNumericForeignKeyActions(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE na_r (id numeric PRIMARY KEY)"},
		{sql: "INSERT INTO na_r VALUES (5.0), (6.0)"},
		{sql: "CREATE TABLE na_rc (id int, p numeric REFERENCES na_r (id) ON DELETE RESTRICT ON UPDATE RESTRICT)"},
		{sql: "INSERT INTO na_rc VALUES (1, 5.00)"},
		{sql: "DELETE FROM na_r WHERE id = 5", code: "23001", msg: `update or delete on table "na_r" violates RESTRICT setting of foreign key constraint "na_rc_p_fkey" on table "na_rc"`,
			detail: `Key (id)=(5.0) is referenced from table "na_rc".`},
		{sql: "UPDATE na_r SET id = 8 WHERE id = 5.000", code: "23001", msg: `update or delete on table "na_r" violates RESTRICT setting of foreign key constraint "na_rc_p_fkey" on table "na_rc"`,
			detail: `Key (id)=(5.0) is referenced from table "na_rc".`},
		{sql: "DELETE FROM na_r WHERE id = 6"},
		{sql: "SELECT id FROM na_r", rows: []string{"5.0"}},

		{sql: "CREATE TABLE na_cp (id numeric PRIMARY KEY)"},
		{sql: "INSERT INTO na_cp VALUES (1.0), (2.0), (3.0)"},
		{sql: "CREATE TABLE na_cc (id int, p numeric REFERENCES na_cp (id) ON DELETE CASCADE ON UPDATE CASCADE)"},
		{sql: "INSERT INTO na_cc VALUES (1, 1.00), (2, 1.0), (3, 2.000), (4, 3)"},
		{sql: "DELETE FROM na_cp WHERE id = 2"},
		{sql: "SELECT id, p FROM na_cc ORDER BY id", rows: []string{"1|1.00", "2|1.0", "4|3"}},
		{sql: "UPDATE na_cp SET id = 10 WHERE id = 1"},
		{sql: "SELECT id, p FROM na_cc ORDER BY id", rows: []string{"1|10", "2|10", "4|3"}},
		{sql: "DELETE FROM na_cp WHERE id = 10.000"},
		{sql: "SELECT id, p FROM na_cc ORDER BY id", rows: []string{"4|3"}},

		{sql: "CREATE TABLE na_np (id numeric PRIMARY KEY)"},
		{sql: "INSERT INTO na_np VALUES (1.0), (2.0)"},
		{sql: "CREATE TABLE na_nc (id int, p numeric REFERENCES na_np (id) ON DELETE SET NULL)"},
		{sql: "INSERT INTO na_nc VALUES (1, 1.00), (2, 2.00), (3, 1)"},
		{sql: "DELETE FROM na_np WHERE id = 1"},
		{sql: "SELECT id, p FROM na_nc ORDER BY id", rows: []string{"1|<null>", "2|2.00", "3|<null>"}},

		// SET DEFAULT is refused for every type.
		{sql: "CREATE TABLE na_dc (p numeric DEFAULT 1 REFERENCES na_np (id) ON DELETE SET DEFAULT)", code: "0A000", msg: "ON DELETE SET DEFAULT is not supported in pqlite yet"},
	})
}

// TestNumericForeignKeyScaleOnlyUpdate is KU3: the parent key 10 becomes 10.00. SQLite sees the same value and runs no
// action, so the child keeps its text and the key is not RESTRICTed. PostgreSQL compares the images of the two keys, finds
// them different, and cascades 10.00 to the child (fkey.out; the RESTRICT and SET NULL results are from the source,
// ri_triggers.c:1410 and 3186, not recorded). The test pins what pqlite does today, a difference from PostgreSQL.
func TestNumericForeignKeyScaleOnlyUpdate(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE ns_p (id numeric PRIMARY KEY)"},
		{sql: "INSERT INTO ns_p VALUES (10)"},
		{sql: "CREATE TABLE ns_c (p numeric REFERENCES ns_p (id) ON UPDATE CASCADE)"},
		{sql: "INSERT INTO ns_c VALUES (10)"},
		{sql: "UPDATE ns_p SET id = 10.00"},
		{sql: "SELECT id FROM ns_p", rows: []string{"10.00"}},
		{sql: "SELECT p FROM ns_c", rows: []string{"10"}}, // PostgreSQL: 10.00
		{sql: "UPDATE ns_p SET id = 11"},
		{sql: "SELECT p FROM ns_c", rows: []string{"11"}},
		{sql: "DROP TABLE ns_c"},
		{sql: "DROP TABLE ns_p"},
		{sql: "CREATE TABLE ns_rp (id numeric PRIMARY KEY)"},
		{sql: "INSERT INTO ns_rp VALUES (5.0)"},
		{sql: "CREATE TABLE ns_rc (p numeric REFERENCES ns_rp (id) ON UPDATE RESTRICT)"},
		{sql: "INSERT INTO ns_rc VALUES (5)"},
		{sql: "UPDATE ns_rp SET id = 5.00"}, // PostgreSQL: 23001
		{sql: "UPDATE ns_rp SET id = 6", code: "23001", msg: `update or delete on table "ns_rp" violates RESTRICT setting of foreign key constraint "ns_rc_p_fkey" on table "ns_rc"`,
			detail: `Key (id)=(5.00) is referenced from table "ns_rc".`},
		{sql: "DROP TABLE ns_rc"},
		{sql: "DROP TABLE ns_rp"},
	})
}

// TestNumericForeignKeyDeferred: a deferred numeric key is checked at COMMIT, and a parent that arrives first, at
// another scale, satisfies it.
func TestNumericForeignKeyDeferred(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE nd_p (id numeric PRIMARY KEY)"},
		{sql: "CREATE TABLE nd_c (p numeric REFERENCES nd_p (id) DEFERRABLE INITIALLY DEFERRED)"},
		{sql: "BEGIN"},
		{sql: "INSERT INTO nd_c VALUES (1.0)"},
		{sql: "SELECT count(*) FROM nd_c", rows: []string{"1"}},
		{sql: "COMMIT", code: "23503", msg: `insert or update on table "nd_c" violates foreign key constraint "nd_c_p_fkey"`,
			detail: `Key (p)=(1.0) is not present in table "nd_p".`},
		{sql: "SELECT count(*) FROM nd_c", rows: []string{"0"}},
		{sql: "BEGIN"},
		{sql: "INSERT INTO nd_c VALUES (2.0)"},
		{sql: "INSERT INTO nd_p VALUES (2.00)"},
		{sql: "COMMIT"},
		{sql: "SELECT p FROM nd_c", rows: []string{"2.0"}},
		// The parent side, deferred: the key may go and come back at another scale before COMMIT.
		{sql: "BEGIN"},
		{sql: "DELETE FROM nd_p WHERE id = 2"},
		{sql: "INSERT INTO nd_p VALUES (2.000)"},
		{sql: "COMMIT"},
		{sql: "SELECT id FROM nd_p", rows: []string{"2.000"}},
		{sql: "BEGIN"},
		{sql: "DELETE FROM nd_p WHERE id = 2"},
		{sql: "COMMIT", code: "23503", msg: `insert or update on table "nd_c" violates foreign key constraint "nd_c_p_fkey"`,
			detail: `Key (p)=(2.0) is not present in table "nd_p".`},
		{sql: "DROP TABLE nd_c"},
		{sql: "DROP TABLE nd_p"},
	})
}

// TestNumericForeignKeyShapes: a self reference, a composite (int, numeric) key, and a parent key that is a UNIQUE
// numeric(10,2) column with a child of plain numeric.
func TestNumericForeignKeyShapes(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE nh_s (id numeric PRIMARY KEY, parent numeric REFERENCES nh_s (id))"},
		{sql: "INSERT INTO nh_s VALUES (1.0, NULL), (2.0, 1.00), (3.0, 2)"},
		{sql: "INSERT INTO nh_s VALUES (4.0, 9)", code: "23503", msg: `insert or update on table "nh_s" violates foreign key constraint "nh_s_parent_fkey"`,
			detail: `Key (parent)=(9) is not present in table "nh_s".`},
		{sql: "INSERT INTO nh_s VALUES (10.0, 11.00), (11.0, NULL)"},
		{sql: "DELETE FROM nh_s WHERE id = 1.00", code: "23503", msg: `update or delete on table "nh_s" violates foreign key constraint "nh_s_parent_fkey" on table "nh_s"`,
			detail: `Key (id)=(1.0) is still referenced from table "nh_s".`},

		{sql: "CREATE TABLE nh_kp (a int, b numeric, PRIMARY KEY (a, b))"},
		{sql: "INSERT INTO nh_kp VALUES (1, 1.0), (1, 2.0), (2, 1.0)"},
		{sql: "CREATE TABLE nh_kc (id int, a int, b numeric, FOREIGN KEY (a, b) REFERENCES nh_kp (a, b))"},
		{sql: "INSERT INTO nh_kc VALUES (1, 1, 1.00), (2, 2, 1.000), (3, NULL, 3.0)"},
		{sql: "INSERT INTO nh_kc VALUES (4, 1, 3.0)", code: "23503", msg: `insert or update on table "nh_kc" violates foreign key constraint "nh_kc_a_b_fkey"`,
			detail: `Key (a, b)=(1, 3.0) is not present in table "nh_kp".`},
		{sql: "DELETE FROM nh_kp WHERE a = 1 AND b = 2"},
		{sql: "DELETE FROM nh_kp WHERE a = 1 AND b = 1", code: "23503", msg: `update or delete on table "nh_kp" violates foreign key constraint "nh_kc_a_b_fkey" on table "nh_kc"`,
			detail: `Key (a, b)=(1, 1.0) is still referenced from table "nh_kc".`},

		{sql: "CREATE TABLE nh_up (code numeric(10,2) UNIQUE, note text)"},
		{sql: "INSERT INTO nh_up VALUES (1.5, 'a'), (2, 'b')"},
		{sql: "CREATE TABLE nh_uc (c numeric REFERENCES nh_up (code))"},
		{sql: "INSERT INTO nh_uc VALUES (1.500), (2)"},
		{sql: "INSERT INTO nh_uc VALUES (1.505)", code: "23503", msg: `insert or update on table "nh_uc" violates foreign key constraint "nh_uc_c_fkey"`,
			detail: `Key (c)=(1.505) is not present in table "nh_up".`},
		{sql: "DELETE FROM nh_up WHERE code = 2", code: "23503", msg: `update or delete on table "nh_up" violates foreign key constraint "nh_uc_c_fkey" on table "nh_uc"`,
			detail: `Key (code)=(2.00) is still referenced from table "nh_uc".`},
	})
}

// TestNumericForeignKeyAddConstraint: ALTER TABLE ADD FOREIGN KEY checks the rows that are there by value, and names the
// first row whose key is missing.
func TestNumericForeignKeyAddConstraint(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TABLE nv_p (id numeric PRIMARY KEY)"},
		{sql: "INSERT INTO nv_p VALUES (1.0)"},
		{sql: "CREATE TABLE nv_c (p numeric)"},
		{sql: "INSERT INTO nv_c VALUES (1.00), (5.5)"},
		{sql: "ALTER TABLE nv_c ADD FOREIGN KEY (p) REFERENCES nv_p (id)", code: "23503", msg: `insert or update on table "nv_c" violates foreign key constraint "nv_c_p_fkey"`,
			detail: `Key (p)=(5.5) is not present in table "nv_p".`},
		{sql: "DELETE FROM nv_c WHERE p = 5.5"},
		{sql: "ALTER TABLE nv_c ADD FOREIGN KEY (p) REFERENCES nv_p (id)"},
		{sql: "INSERT INTO nv_c VALUES (7)", code: "23503", msg: `insert or update on table "nv_c" violates foreign key constraint "nv_c_p_fkey"`,
			detail: `Key (p)=(7) is not present in table "nv_p".`},
		{sql: "SELECT conname, contype, confupdtype, confdeltype FROM pg_constraint WHERE conrelid = 'nv_c'::regclass", rows: []string{"nv_c_p_fkey|f|a|a"}},
		// A key that is added to an existing numeric column as a parent key, with rows already in the table.
		{sql: "CREATE TABLE nv_q (k numeric, note text)"},
		{sql: "INSERT INTO nv_q VALUES (1.0, 'a'), (2.50, 'b')"},
		{sql: "ALTER TABLE nv_q ADD UNIQUE (k)"},
		{sql: "CREATE TABLE nv_r (k numeric REFERENCES nv_q (k))"},
		{sql: "INSERT INTO nv_r VALUES (2.5), (1)"},
		{sql: "DELETE FROM nv_q WHERE k = 1", code: "23503", msg: `update or delete on table "nv_q" violates foreign key constraint "nv_r_k_fkey" on table "nv_r"`,
			detail: `Key (k)=(1.0) is still referenced from table "nv_r".`},
	})
}

// TestNumericForeignKeyTemp: ON COMMIT DELETE ROWS empties a numeric parent and its child together at commit, with the
// numeric keys of both indexes and the foreign key between them in place.
func TestNumericForeignKeyTemp(t *testing.T) {
	s := open(t, nil)
	runSteps(t, s, []seqStep{
		{sql: "CREATE TEMP TABLE nt_p (id numeric PRIMARY KEY, v numeric UNIQUE) ON COMMIT DELETE ROWS"},
		{sql: "CREATE TEMP TABLE nt_c (id int, p numeric REFERENCES nt_p (id) ON DELETE RESTRICT) ON COMMIT DELETE ROWS"},
		{sql: "BEGIN"},
		{sql: "INSERT INTO nt_p VALUES (1.0, 10), (2.50, 20)"},
		{sql: "INSERT INTO nt_c VALUES (1, 1.00), (2, 2.5), (3, 1)"},
		{sql: "INSERT INTO nt_c VALUES (4, 3)", code: "23503", msg: `insert or update on table "nt_c" violates foreign key constraint "nt_c_p_fkey"`,
			detail: `Key (p)=(3) is not present in table "nt_p".`},
		{sql: "ROLLBACK"},
		{sql: "BEGIN"},
		{sql: "INSERT INTO nt_p VALUES (1.0, 10), (2.50, 20)"},
		{sql: "INSERT INTO nt_c VALUES (1, 1.00), (2, 2.5), (3, 1)"},
		{sql: "SELECT count(*) FROM nt_c", rows: []string{"3"}},
		{sql: "COMMIT"},
		{sql: "SELECT (SELECT count(*) FROM nt_p), (SELECT count(*) FROM nt_c)", rows: []string{"0|0"}},
		{sql: "BEGIN"},
		{sql: "INSERT INTO nt_p VALUES (1.00, 10.0)"},
		{sql: "INSERT INTO nt_c VALUES (1, 1)"},
		{sql: "COMMIT"},
		{sql: "SELECT (SELECT count(*) FROM nt_p), (SELECT count(*) FROM nt_c)", rows: []string{"0|0"}},
	})
}
