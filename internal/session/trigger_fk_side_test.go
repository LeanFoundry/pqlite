package session

import "testing"

// A row trigger on a table that a foreign key relates does not change the side that the error of a broken key names: an
// UPDATE or DELETE that leaves a child row without its parent is "update or delete on table ... still referenced", and
// an UPDATE of the referencing column of a table that references itself is the referencing side's (S4-4).
func TestTriggerForeignKeySide(t *testing.T) {
	s := open(t, nil)
	runAll(t, s,
		"CREATE FUNCTION fks_pass() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF TG_OP = 'DELETE' THEN RETURN OLD; END IF; RETURN NEW; END $$",
		"CREATE TABLE fks_p (id int PRIMARY KEY)", "CREATE TABLE fks_c (id int PRIMARY KEY, p int REFERENCES fks_p)",
		"INSERT INTO fks_p VALUES (1), (2)", "INSERT INTO fks_c VALUES (1, 1)",
		"CREATE TABLE fks_s (id int PRIMARY KEY, parent int REFERENCES fks_s)", "INSERT INTO fks_s VALUES (1, 2), (2, NULL)")
	parent := func(sql, table, fk, key, from string) {
		t.Helper()
		wantDetail(t, s, sql, "23503", `update or delete on table "`+table+`" violates foreign key constraint "`+fk+`" on table "`+from+`"`,
			"Key ("+key+")=(1) is still referenced from table \""+from+`".`)
	}
	for _, when := range []string{"BEFORE", "AFTER"} {
		runAll(t, s, "CREATE TRIGGER fks_t "+when+" UPDATE OR DELETE ON fks_p FOR EACH ROW EXECUTE FUNCTION fks_pass()")
		parent("UPDATE fks_p SET id = id + 10", "fks_p", "fks_c_p_fkey", "id", "fks_c")
		parent("DELETE FROM fks_p", "fks_p", "fks_c_p_fkey", "id", "fks_c")
		runAll(t, s, "DROP TRIGGER fks_t ON fks_p")
		runAll(t, s, "CREATE TRIGGER fks_t "+when+" UPDATE OR DELETE ON fks_s FOR EACH ROW EXECUTE FUNCTION fks_pass()")
		wantDetail(t, s, "UPDATE fks_s SET id = id + 10", "23503", `update or delete on table "fks_s" violates foreign key constraint "fks_s_parent_fkey" on table "fks_s"`,
			`Key (id)=(2) is still referenced from table "fks_s".`)
		wantDetail(t, s, "UPDATE fks_s SET parent = 99", "23503", `insert or update on table "fks_s" violates foreign key constraint "fks_s_parent_fkey"`,
			`Key (parent)=(99) is not present in table "fks_s".`)
		runAll(t, s, "DROP TRIGGER fks_t ON fks_s")
	}
	runAll(t, s, "CREATE TRIGGER fks_t BEFORE INSERT OR UPDATE ON fks_c FOR EACH ROW EXECUTE FUNCTION fks_pass()")
	wantDetail(t, s, "UPDATE fks_c SET p = 5", "23503", `insert or update on table "fks_c" violates foreign key constraint "fks_c_p_fkey"`,
		`Key (p)=(5) is not present in table "fks_p".`)
}
