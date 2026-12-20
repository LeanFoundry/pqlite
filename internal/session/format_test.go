package session

import "testing"

// TestFormatWholeRowAndVariadic: a whole-row argument of format() is written as a record is, and VARIADIC takes the
// elements of an array as the arguments. The expected values were written by PostgreSQL 18.7.
func TestFormatWholeRowAndVariadic(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, `CREATE TABLE fw (a int, b text); INSERT INTO fw VALUES (1, 'q'), (2, NULL)`)
	assertRows(t, rowsText(t, s, `SELECT format('%s', fw) FROM fw ORDER BY a`), [][]string{{"(1,q)"}, {"(2,)"}})
	assertRows(t, rowsText(t, s, `SELECT format('%s|%L', fw.*, fw) FROM fw WHERE a = 1`), [][]string{{`(1,q)|'(1,q)'`}})
	assertRows(t, rowsText(t, s, `SELECT format('%s %s', VARIADIC ARRAY['a','b'])`), [][]string{{"a b"}})
	assertRows(t, rowsText(t, s, `SELECT format('%s', VARIADIC ARRAY[1,2])`), [][]string{{"1"}})
	assertRows(t, rowsText(t, s, `SELECT format('%2$s-%1$s', VARIADIC ARRAY[1,2])`), [][]string{{"2-1"}})
	assertRows(t, rowsText(t, s, `SELECT format('%s %L', VARIADIC ARRAY['a', NULL])`), [][]string{{"a NULL"}})
	assertRows(t, rowsText(t, s, `SELECT format('x', VARIADIC NULL::text[])`), [][]string{{"x"}})
	assertRows(t, rowsText(t, s, `SELECT format('%*s|', VARIADIC ARRAY[3,4])`), [][]string{{"  4|"}})
	assertRows(t, rowsText(t, s, `SELECT format('%s', VARIADIC ARRAY[[1,2],[3,4]])`), [][]string{{"1"}})
	_, err := run(s, `SELECT format('%s %s', VARIADIC NULL::text[])`)
	wantErr(t, err, "22023", "too few arguments for format()")
	_, err = run(s, `SELECT format('%s %s', VARIADIC ARRAY['a'])`)
	wantErr(t, err, "22023", "too few arguments for format()")
	_, err = run(s, `SELECT format('%s', VARIADIC '{}'::int[])`)
	wantErr(t, err, "22023", "too few arguments for format()")
	_, err = run(s, `SELECT format('%s', VARIADIC 'a'::text)`)
	wantErr(t, err, "42804", "VARIADIC argument must be an array")
}
