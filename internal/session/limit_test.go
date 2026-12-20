package session

import (
	"slices"
	"testing"
)

// TestLimitParameter: LIMIT and OFFSET that are not constants (WP2.9 part H, D10): the parameter is
// bigint, a NULL count is no limit, a NULL offset is 0, and a negative value is 2201W or 2201X,
// the offset's first (R9).
func TestLimitParameter(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE lim_t (a integer PRIMARY KEY)")
	mustRun(t, s, "INSERT INTO lim_t VALUES (1), (2), (3), (4), (5)")
	mustParse(t, s, "lo", "SELECT a FROM lim_t ORDER BY a LIMIT $1 OFFSET $2")
	mustParse(t, s, "l", "SELECT a FROM lim_t ORDER BY a LIMIT $1")
	mustParse(t, s, "o", "SELECT a FROM lim_t ORDER BY a OFFSET $1")
	mustParse(t, s, "mixed", "SELECT a FROM lim_t ORDER BY a LIMIT -1 OFFSET $1")
	mustParse(t, s, "fetch", "SELECT a FROM lim_t ORDER BY a FETCH FIRST $1 ROWS ONLY")
	mustParse(t, s, "ties", "SELECT a / 2 AS h FROM lim_t ORDER BY h FETCH FIRST $1 ROWS WITH TIES")
	mustParse(t, s, "tiesoff", "SELECT a / 2 AS h FROM lim_t ORDER BY h OFFSET $1 FETCH FIRST $2 ROWS WITH TIES")
	mustParse(t, s, "sub", "SELECT a FROM lim_t ORDER BY a LIMIT $1 OFFSET (SELECT $2::int8)")

	for _, name := range []string{"lo", "l", "o", "fetch", "ties"} {
		if d := describe(t, s, name); !slices.Equal(d.types, []uint32{20, 20}[:len(d.types)]) {
			t.Errorf("%s: parameter types %v, want int8", name, d.types)
		}
	}
	if d := describe(t, s, "lo"); len(d.types) != 2 {
		t.Errorf("lo: %d parameters, want 2", len(d.types))
	}

	for _, c := range []struct {
		name, stmt string
		vals       []any
		want       []string // the rows, or nil when the statement fails
		code, msg  string
	}{
		{"limit and offset", "lo", []any{"2", "1"}, []string{"2", "3"}, "", ""},
		{"limit 0", "lo", []any{"0", "0"}, []string{}, "", ""},
		{"limit over the rows", "lo", []any{"100", "0"}, []string{"1", "2", "3", "4", "5"}, "", ""},
		{"offset over the rows", "lo", []any{"2", "100"}, []string{}, "", ""},
		{"NULL limit", "lo", []any{nil, "3"}, []string{"4", "5"}, "", ""},
		{"NULL offset", "lo", []any{"2", nil}, []string{"1", "2"}, "", ""},
		{"both NULL", "lo", []any{nil, nil}, []string{"1", "2", "3", "4", "5"}, "", ""},
		{"negative limit", "lo", []any{"-1", "0"}, nil, "2201W", "LIMIT must not be negative"},
		{"negative offset", "lo", []any{"0", "-1"}, nil, "2201X", "OFFSET must not be negative"},
		{"both negative", "lo", []any{"-1", "-1"}, nil, "2201X", "OFFSET must not be negative"},
		{"limit alone", "l", []any{"3"}, []string{"1", "2", "3"}, "", ""},
		{"offset alone", "o", []any{"3"}, []string{"4", "5"}, "", ""},
		{"NULL offset alone", "o", []any{nil}, []string{"1", "2", "3", "4", "5"}, "", ""},
		{"negative offset alone", "o", []any{"-3"}, nil, "2201X", "OFFSET must not be negative"},
		{"constant limit, parameter offset", "mixed", []any{"2"}, nil, "2201W", "LIMIT must not be negative"},
		{"constant negative limit, negative offset", "mixed", []any{"-2"}, nil, "2201X", "OFFSET must not be negative"},
		{"fetch first", "fetch", []any{"2"}, []string{"1", "2"}, "", ""},
		{"fetch first NULL", "fetch", []any{nil}, []string{"1", "2", "3", "4", "5"}, "", ""},
		{"with ties", "ties", []any{"2"}, []string{"0", "1", "1"}, "", ""},
		{"with ties, count 1", "ties", []any{"1"}, []string{"0"}, "", ""},
		{"with ties, count 0", "ties", []any{"0"}, []string{}, "", ""},
		{"with ties, NULL count", "ties", []any{nil}, []string{"0", "1", "1", "2", "2"}, "", ""},
		{"with ties, negative count", "ties", []any{"-1"}, nil, "2201W", "LIMIT must not be negative"},
		{"with ties and an offset", "tiesoff", []any{"1", "1"}, []string{"1", "1"}, "", ""},
		{"with ties, offset 1, count 0", "tiesoff", []any{"1", "0"}, []string{}, "", ""},
		{"with ties, negative offset and count", "tiesoff", []any{"-1", "-1"}, nil, "2201X", "OFFSET must not be negative"},
		{"limit and a sub-select offset", "sub", []any{"2", "1"}, []string{"2", "3"}, "", ""},
		{"limit and a negative sub-select offset", "sub", []any{"-1", "-1"}, nil, "2201X", "OFFSET must not be negative"},
	} {
		t.Run(c.name, func(t *testing.T) {
			mustBind(t, s, "", c.stmt, c.vals...)
			if c.code != "" {
				_, err := execPortal(s, "")
				wantErr(t, err, c.code, c.msg)
				mustSync(t, s)
				return
			}
			got, _ := rowsAndTag(t, mustExec(t, s, ""))
			if got == nil {
				got = []string{}
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("rows %q, want %q", got, c.want)
			}
		})
	}
}

// A LIMIT parameter that is not a bigint fails at Bind, as in tests/golden/extended/limit.
func TestLimitParameterNotBigint(t *testing.T) {
	s := open(t, nil)
	mustParse(t, s, "lo", "SELECT 1 LIMIT $1 OFFSET $2")
	pe := wantErr(t, bindTo(s, "", "lo", "abc", "0"), "22P02", `invalid input syntax for type bigint: "abc"`)
	if pe.Where != "unnamed portal parameter $1 = '...'" {
		t.Errorf("CONTEXT %q", pe.Where)
	}
}

// TestLimitSimpleProtocol: a LIMIT or OFFSET that is not a constant also runs in the simple protocol.
func TestLimitSimpleProtocol(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE lim_s (g integer PRIMARY KEY)")
	mustRun(t, s, "INSERT INTO lim_s VALUES (1), (2), (3), (4), (5)")
	for _, c := range []struct {
		sql  string
		want []string
	}{
		{"SELECT g FROM lim_s ORDER BY g LIMIT (SELECT 2)", []string{"1", "2"}},
		{"SELECT g FROM lim_s ORDER BY g LIMIT (SELECT 2) OFFSET (SELECT 1 + 1)", []string{"3", "4"}},
		{"SELECT g FROM lim_s ORDER BY g OFFSET (SELECT NULL::int)", []string{"1", "2", "3", "4", "5"}},
	} {
		rows, _ := rowsAndTag(t, mustRun(t, s, c.sql))
		if !slices.Equal(rows, c.want) {
			t.Errorf("%s: rows %q, want %q", c.sql, rows, c.want)
		}
	}
	_, err := run(s, "SELECT 1 LIMIT (SELECT -1)")
	wantErr(t, err, "2201W", "LIMIT must not be negative")
	_, err = run(s, "SELECT 1 LIMIT (SELECT -1) OFFSET (SELECT -1)")
	wantErr(t, err, "2201X", "OFFSET must not be negative")
}

// A LIMIT that uses a column of an outer query is 0A000: SQLite resolves it without the outer query's columns.
func TestLimitOuterColumn(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE lim_o (a integer PRIMARY KEY)")
	mustRun(t, s, "INSERT INTO lim_o VALUES (1), (2), (3)")
	for _, sql := range []string{
		"SELECT a FROM lim_o t WHERE EXISTS (SELECT 1 FROM lim_o u LIMIT t.a - 1) ORDER BY a",
		"SELECT a, (SELECT max(g) FROM (SELECT a AS g FROM lim_o ORDER BY g LIMIT t.a) s) FROM lim_o t",
		"SELECT a FROM lim_o t WHERE EXISTS (SELECT 1 FROM lim_o u OFFSET t.a)",
	} {
		_, err := run(s, sql)
		wantErr(t, err, "0A000", "a LIMIT or OFFSET that uses a column of an outer query is not supported in pqlite yet")
	}
}

// WITH TIES with a count that is not a constant gives the errors of the count and the offset even when no row
// comes (recompute_limits runs before the first row).
func TestLimitTiesEmptyInput(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE lim_e (a integer PRIMARY KEY)")
	mustRun(t, s, "INSERT INTO lim_e VALUES (1), (2)")
	_, err := run(s, "SELECT a FROM lim_e WHERE a > 10 ORDER BY a FETCH FIRST (SELECT -1) ROWS WITH TIES")
	wantErr(t, err, "2201W", "LIMIT must not be negative")
	_, err = run(s, "SELECT a FROM lim_e WHERE a > 10 ORDER BY a OFFSET (SELECT -1) ROWS FETCH FIRST 1 ROWS WITH TIES")
	wantErr(t, err, "2201X", "OFFSET must not be negative")
	mustParse(t, s, "e", "SELECT a FROM lim_e WHERE a > 10 ORDER BY a FETCH FIRST $1 ROWS WITH TIES")
	mustBind(t, s, "", "e", "-1")
	_, err = execPortal(s, "")
	wantErr(t, err, "2201W", "LIMIT must not be negative")
	mustSync(t, s)
	mustBind(t, s, "", "e", "1")
	if rows, _ := rowsAndTag(t, mustExec(t, s, "")); len(rows) != 0 {
		t.Errorf("rows %q, want none", rows)
	}
}

// A volatile count runs once, so it is allowed alone; with an offset or WITH TIES it would run twice and is 0A000.
func TestLimitVolatile(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE lim_v (a integer PRIMARY KEY)")
	mustRun(t, s, "INSERT INTO lim_v VALUES (1), (2), (3)")
	for i := 0; i < 10; i++ {
		rows, _ := rowsAndTag(t, mustRun(t, s, "SELECT a FROM lim_v ORDER BY a LIMIT (random() * 3)::int8"))
		if len(rows) > 3 {
			t.Fatalf("rows %q, want at most 3", rows)
		}
	}
	for _, sql := range []string{
		"SELECT a FROM lim_v ORDER BY a LIMIT 1 OFFSET (random() * 3)::int8",
		"SELECT a FROM lim_v ORDER BY a LIMIT (random() * 3)::int8 OFFSET 1",
		"SELECT a FROM lim_v ORDER BY a FETCH FIRST ((random() * 3)::int8) ROWS WITH TIES",
	} {
		_, err := run(s, sql)
		wantErr(t, err, "0A000", "a volatile LIMIT or OFFSET is not supported in pqlite yet")
	}
}
