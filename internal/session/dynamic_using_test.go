package session

import "testing"

// TestExecuteUsingTriggerRow: NEW and OLD of a trigger are $1 of EXECUTE with the row type of the table, so that
// ($1).col selects a column (the count triggers of Zitadel do this, with column names that the trigger gets as arguments).
func TestExecuteUsingTriggerRow(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `
		CREATE TABLE eu_t (a int, b text);
		CREATE TABLE eu_log (n serial, op text, a int, b text);
		CREATE FUNCTION eu_f() RETURNS trigger LANGUAGE plpgsql AS $$
		DECLARE x int; y text; q text := format('SELECT ($1).%I, ($1).%I', TG_ARGV[0], TG_ARGV[1]);
		BEGIN
			IF TG_OP = 'DELETE' THEN
				EXECUTE q INTO x, y USING (OLD);
			ELSE
				EXECUTE q INTO x, y USING NEW;
			END IF;
			INSERT INTO eu_log (op, a, b) VALUES (TG_OP, x, y);
			RETURN NULL;
		END $$;
		CREATE TRIGGER eu_tr AFTER INSERT OR DELETE ON eu_t FOR EACH ROW EXECUTE FUNCTION eu_f('a', 'b');
		INSERT INTO eu_t VALUES (1, 'one'), (2, NULL);
		DELETE FROM eu_t WHERE a = 1;
	`)
	assertRows(t, rowsText(t, s, `SELECT op, a, b FROM eu_log ORDER BY n`),
		[][]string{{"INSERT", "1", "one"}, {"INSERT", "2", "<NULL>"}, {"DELETE", "1", "one"}})
}
