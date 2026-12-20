package session

import "testing"

// TestBitTypes: bit(n) and bit varying(n) as literals, casts, operators, functions and a column, with the values that
// PostgreSQL 18.7 gave for the same statements; River's job-state bitmask function is the one in the last block.
func TestBitTypes(t *testing.T) {
	s := open(t, nil)
	for _, c := range []struct{ sql, want string }{
		{`SELECT B'1010', X'1F', pg_typeof(B'1010')`, "1010|00011111|bit"},
		{`SELECT '101'::bit(3), '101'::bit varying(5), '1'::bit, pg_typeof('1'::bit)`, "101|101|1|bit"},
		{`SELECT '101'::bit, '10101'::varbit(3), '101'::bit(4)`, "1|101|1010"},
		{`SELECT 5::bit(8), (-1)::bit(4), 5::bigint::bit(70), 255::bit(3)`,
			"00000101|1111|0000000000000000000000000000000000000000000000000000000000000000000101|111"},
		{`SELECT B'0101'::int4, B'11111111111111111111111111111111'::int4, B'1'::int8, B''::int4`, "5|-1|1|0"},
		{`SELECT B'1' || B'01', B'1100' & B'1010', B'1100' | B'1010', B'1100' # B'1010', ~B'1100'`, "101|1000|1110|0110|0011"},
		{`SELECT B'1100' << 1, B'1100' >> 1, B'1100' << 9, B'1100' >> -1`, "1000|0110|0000|1000"},
		{`SELECT get_bit(B'1010', 0), get_bit(B'1010', 3), set_bit(B'1010', 0, 0), set_bit(B'1010', 3, 1)`, "1|0|0010|1011"},
		{`SELECT length(B'10101'), bit_length(B'10101'), octet_length(B'10101'), bit_count(B'1011')`, "5|5|1|3"},
		{`SELECT B'101' = B'101', B'101' < B'11', B'1' < B'10', B'0' < B'00', B'1' <> B'1', B'01' < B'1'`, "t|t|t|t|f|t"},
		{`SELECT '101'::text::bit(3), B'101'::text, B'101'::varchar`, "101|101|101"},
		{`SELECT B'101'::bit(5), B'101'::varbit, B'10101'::bit(3)`, "10100|101|101"},
		{`SELECT B'1' = '1'::varbit, B'101' || '0'::varbit, '1'::varbit || B'0'`, "t|1010|10"},
		{`SELECT ARRAY[B'1', B'10'], pg_typeof(ARRAY[B'1']), '{101,010}'::bit(3)[]`, "{1,10}|bit[]|{101,010}"},
		{`SELECT format_type(1560, 8), format_type(1562, 8), format_type(1562, -1)`, "bit(8)|bit varying(8)|bit varying"},
		{`SELECT B'101' < ANY (ARRAY[B'11']), B'101' = ANY ('{101,111}'::bit(3)[])`, "t|t"},
	} {
		wantOne(t, s, c.sql, c.want)
	}
	for _, c := range []struct{ sql, code, msg string }{
		{`SELECT B'1x'`, "22P02", `"x" is not a valid binary digit`},
		{`SELECT X'1G'`, "22P02", `"G" is not a valid hexadecimal digit`},
		{`SELECT B'11' & B'1'`, "22026", "cannot AND bit strings of different sizes"},
		{`SELECT get_bit(B'1010', 4)`, "2202E", "bit index 4 out of valid range (0..3)"},
		{`SELECT set_bit(B'1010', 1, 2)`, "22023", "new bit must be 0 or 1"},
		{`SELECT B'100000000000000000000000000000000'::int4`, "22003", "integer out of range"},
		{`SELECT 5::bit(0)`, "22023", "length for type bit must be at least 1"},
	} {
		wantSQLErr(t, s, c.sql, c.code, c.msg)
	}

	// A column: the typmod checks on assignment, and the order, DISTINCT and a unique index that SQLite gives.
	runAll(t, s,
		`CREATE TABLE bt (id int, b bit(8), v varbit(5))`,
		`INSERT INTO bt VALUES (1, B'10101010', B'101'), (2, X'FF', B''), (3, NULL, NULL)`)
	wantSQLErr(t, s, `INSERT INTO bt VALUES (4, B'1', B'1')`, "22026", "bit string length 1 does not match type bit(8)")
	wantSQLErr(t, s, `INSERT INTO bt VALUES (4, B'10101010', B'101010')`, "22001", "bit string too long for type bit varying(5)")
	for _, c := range []struct{ sql, want string }{
		{`SELECT string_agg(id::text, ',' ORDER BY b NULLS LAST) FROM bt`, "1,2,3"},
		{`SELECT string_agg(id::text, ',' ORDER BY v NULLS LAST) FROM bt`, "2,1,3"},
		{`SELECT id FROM bt WHERE b = B'11111111'`, "2"},
		{`SELECT count(DISTINCT b) FROM bt`, "2"},
		{`SELECT pg_typeof(b), pg_typeof(v) FROM bt LIMIT 1`, "bit|bit varying"},
		{`SELECT string_agg(attname || ' ' || format_type(atttypid, atttypmod), ', ' ORDER BY attnum) FROM pg_attribute WHERE attrelid = 'bt'::regclass AND attnum > 0`,
			"id integer, b bit(8), v bit varying(5)"},
	} {
		wantOne(t, s, c.sql, c.want)
	}
	runAll(t, s, `CREATE UNIQUE INDEX bt_b ON bt (b)`)
	wantSQLErr(t, s, `INSERT INTO bt VALUES (9, B'10101010', NULL)`, "23505", `duplicate key value violates unique constraint "bt_b"`)

	// River's bitmask function.
	runAll(t, s,
		`CREATE TYPE jstate AS ENUM ('available', 'cancelled', 'completed')`,
		`CREATE FUNCTION jb_state_in_bitmask(bitmask BIT(8), state jstate) RETURNS boolean LANGUAGE SQL IMMUTABLE AS $$
			SELECT CASE state WHEN 'available' THEN get_bit(bitmask, 7) WHEN 'cancelled' THEN get_bit(bitmask, 6) WHEN 'completed' THEN get_bit(bitmask, 5) END >= 1; $$`)
	wantOne(t, s, `SELECT jb_state_in_bitmask(B'10000000', 'available'), jb_state_in_bitmask(B'00000001', 'available'), jb_state_in_bitmask('00000010', 'cancelled')`, "f|t|t")

	// Parameters: declared as bit and as bit varying, and inferred from the column they fill.
	mustParse(t, s, "p1", `SELECT $1, pg_typeof($1), $2::varbit, get_bit($1, 0)`, 1560, 1562)
	mustBind(t, s, "", "p1", "101", "01")
	if rows, tag := rowsAndTag(t, mustExec(t, s, "")); tag != "SELECT 1" || len(rows) != 1 || rows[0] != "101|bit|01|1" {
		t.Errorf("bit parameters: %q %s", rows, tag)
	}
	mustSync(t, s)
	mustParse(t, s, "p2", `INSERT INTO bt (id, b) VALUES ($1, $2)`)
	mustBind(t, s, "", "p2", "7", "00001111")
	mustExec(t, s, "")
	mustSync(t, s)
	wantOne(t, s, `SELECT b FROM bt WHERE id = 7`, "00001111")
}
