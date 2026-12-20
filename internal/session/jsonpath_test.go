package session

import "testing"

// The jsonpath type is a value of text that is read and printed by jsonpath_in and jsonpath_out. The golden file
// types/json/jsonpath has the values; TestJsonpathFunctions runs the paths.
func TestJsonpathValues(t *testing.T) {
	s := open(t, nil)
	rs := mustRun(t, s, `SELECT '  strict $.a[*]?(@>1)  '::jsonpath, 'lax $'::jsonpath::text, ('$.a' || '.b')::jsonpath`).sets[0]
	if got := rs.rows[0][0] + "|" + rs.rows[0][1] + "|" + rs.rows[0][2]; got != `strict $."a"[*]?(@ > 1)|$|$."a"."b"` {
		t.Errorf("got %s", got)
	}
	mustRun(t, s, `CREATE TABLE jp (p jsonpath)`)
	mustRun(t, s, `INSERT INTO jp VALUES ('$.a  ?(@ == 1)'), ($$strict $."b"$$)`)
	rs = mustRun(t, s, `SELECT p, pg_typeof(p) FROM jp ORDER BY p::text`).sets[0]
	if len(rs.rows) != 2 || rs.rows[0][0] != `$."a"?(@ == 1)` || rs.rows[1][0] != `strict $."b"` || rs.rows[1][1] != "jsonpath" {
		t.Errorf("rows %v", rs.rows)
	}
	for _, c := range []struct{ sql, code, msg string }{
		{`SELECT '$.'::jsonpath`, "42601", `syntax error at end of jsonpath input`},
		{`SELECT 'last'::jsonpath`, "42601", `LAST is allowed only in array subscripts`},
		{`SELECT '$ ? (@ like_regex "x" flag "x")'::jsonpath`, "0A000", `XQuery "x" flag (expanded regular expressions) is not implemented`},
	} {
		_, err := run(s, c.sql)
		wantErr(t, err, c.code, c.msg)
	}
}
