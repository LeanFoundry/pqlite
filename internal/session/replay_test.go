package session

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The golden files tests/golden/{guc,smoke}/*.sql were recorded with psql -X
// -a -q against PostgreSQL 18.7 as pg_regress runs it. replay feeds them to a
// session and renders the answers the way psql does, so the output can be
// compared byte for byte.

// goldenConfig is the server the recording ran against: PostgreSQL's limits
// instead of pqlite's, and its version string.
var goldenConfig = Config{Settings: map[string]string{
	"max_connections":                     "100",
	"authentication_timeout":              "1min",
	"lock_timeout":                        "0",
	"idle_in_transaction_session_timeout": "0",
	"server_version":                      "18.7 (Debian 18.7-1.pgdg12+5)",
}}

// goldenStartup is pg_regress's environment (PGAPPNAME, PGTZ, PGDATESTYLE,
// PGOPTIONS) as libpq turns it into a startup packet.
var goldenStartup = map[string]string{
	"application_name": "pg_regress",
	"timezone":         "America/Los_Angeles",
	"datestyle":        "Postgres, MDY",
	"options":          "-c intervalstyle=postgres_verbose",
}

// replay returns psql's output for the golden file area/name.
func replay(t *testing.T, area, name string) (got, want string) {
	t.Helper()
	dir := filepath.Join("..", "..", "tests", "golden", area)
	sql, err := os.ReadFile(filepath.Join(dir, name+".sql"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(filepath.Join(dir, name+".out"))
	if err != nil {
		t.Fatal(err)
	}
	s := openWith(t, goldenConfig, goldenStartup)
	var b strings.Builder
	sqlstate := false
	for _, line := range strings.Split(strings.TrimSuffix(string(sql), "\n"), "\n") {
		b.WriteString(line + "\n")
		switch {
		case line == "" || strings.HasPrefix(line, "--"):
			continue
		case line == `\set VERBOSITY sqlstate`:
			sqlstate = true
			continue
		}
		b.WriteString(psqlOutput(t, s, strings.ReplaceAll(line, `\;`, ";"), sqlstate))
	}
	return b.String(), string(out)
}

// psqlOutput runs the query line and returns what psql prints for it: the result sets, then the
// error.
func psqlOutput(t *testing.T, s *Session, line string, sqlstate bool) string {
	c := &capture{}
	err := s.Simple(context.Background(), line, c)
	sets := c.sets
	if err != nil && len(sets) > 0 && !sets[len(sets)-1].complete {
		sets = sets[:len(sets)-1] // the statement that failed sent its RowDescription first; psql prints only the error
	}
	var b strings.Builder
	for _, rs := range sets {
		b.WriteString(psqlTable(rs))
	}
	if err != nil {
		b.WriteString(psqlError(t, err, line, sqlstate))
	}
	return b.String()
}

// A statement that fails after a SET in the same query string: the SET sent a tag but no set, so
// the failed statement's set is told apart by having no Complete, not by counting tags.
func TestPsqlOutputDropsOnlyTheFailedSet(t *testing.T) {
	s := open(t, nil)
	cases := []struct{ sql, want string }{
		{"SET application_name = 'x'; SELECT 1/x FROM (VALUES (0)) v(x)", "ERROR:  division by zero\n"},
		{"SELECT 1 AS a; SELECT 1/x FROM (VALUES (0)) v(x)", " a \n---\n 1\n(1 row)\n\nERROR:  division by zero\n"},
	}
	for _, tc := range cases {
		if got := psqlOutput(t, s, tc.sql, false); got != tc.want {
			t.Errorf("%s:\ngot  %q\nwant %q", tc.sql, got, tc.want)
		}
	}
}

// psqlError renders an error as psql prints it: the message, the LINE and caret lines of a position
// in query, DETAIL and HINT.
func psqlError(t *testing.T, err error, query string, sqlstate bool) string {
	pe := errOf(t, err)
	if sqlstate {
		return "ERROR:  " + pe.Code + "\n"
	}
	s := "ERROR:  " + pe.Message + "\n"
	if pe.Position > 0 {
		s += psqlPosition(t, query, pe.Position)
	}
	if pe.Detail != "" {
		s += "DETAIL:  " + pe.Detail + "\n"
	}
	if pe.Hint != "" {
		s += "HINT:  " + pe.Hint + "\n"
	}
	return s
}

// psqlPosition is reportErrorPosition of libpq (fe-protocol3.c:1202) for a query of one line that
// fits the display (60 columns) and is ASCII without tabs: the line, and a caret under the
// character at the 1-based position pos. Anything else would need the line cut and counted by
// libpq's rules, so the test stops instead of guessing.
func psqlPosition(t *testing.T, query string, pos int) string {
	t.Helper()
	q := []rune(query)
	if len(q) > 60 || strings.ContainsAny(query, "\t\r\n") || len(q) != len(query) || pos > len(q)+1 {
		t.Fatalf("psqlPosition does not render position %d of %q", pos, query)
	}
	const prefix = "LINE 1: "
	return prefix + query + "\n" + strings.Repeat(" ", len(prefix)+pos-1) + "^\n"
}

// rightAligned reports whether psql right-aligns a column of this type: the
// numeric types (int2, int4, int8, oid, float4, float8, numeric).
func rightAligned(oid uint32) bool {
	switch oid {
	case 20, 21, 23, 26, 700, 701, 1700:
		return true
	}
	return false
}

// psqlTable renders a result set in psql's aligned format.
func psqlTable(rs resultSet) string {
	width := make([]int, len(rs.cols))
	for i, c := range rs.cols {
		width[i] = len([]rune(c))
		for _, row := range rs.rows {
			width[i] = max(width[i], len([]rune(row[i])))
		}
	}
	var b strings.Builder
	for i, c := range rs.cols {
		if i > 0 {
			b.WriteString("|")
		}
		n := len([]rune(c))
		b.WriteString(" " + strings.Repeat(" ", (width[i]-n)/2) + c + strings.Repeat(" ", (width[i]-n+1)/2) + " ")
	}
	b.WriteString("\n")
	for i := range rs.cols {
		if i > 0 {
			b.WriteString("+")
		}
		b.WriteString(strings.Repeat("-", width[i]+2))
	}
	b.WriteString("\n")
	for _, row := range rs.rows {
		for i, v := range row {
			if i > 0 {
				b.WriteString("|")
			}
			pad := strings.Repeat(" ", width[i]-len([]rune(v)))
			if rightAligned(rs.oids[i]) {
				b.WriteString(" " + pad + v)
				if i < len(row)-1 {
					b.WriteString(" ")
				}
				continue
			}
			b.WriteString(" " + v)
			if i < len(row)-1 {
				b.WriteString(pad + " ")
			}
		}
		b.WriteString("\n")
	}
	if len(rs.rows) == 1 {
		b.WriteString("(1 row)\n\n")
	} else {
		b.WriteString("(" + strconv.Itoa(len(rs.rows)) + " rows)\n\n")
	}
	return b.String()
}

func TestGoldenReplay(t *testing.T) {
	for _, c := range [][2]string{
		{"guc", "set_show"}, {"guc", "errors"}, {"guc", "errors_sqlstate"}, {"guc", "placeholders"},
		{"guc", "transaction"}, {"guc", "functions"}, {"smoke", "select1"},
		{"select", "values"}, {"select", "rules"}, {"select", "catalog"}, {"dml", "constraint_insert"},
		{"types/array", "arrays_basic"}, {"types/array", "arrays_funcs"}, {"types/array", "arrays_table"},
		{"types/array", "arrays_agg"}, {"types/array", "arrays_srf"},
	} {
		t.Run(c[0]+"/"+c[1], func(t *testing.T) {
			got, want := replay(t, c[0], c[1])
			if got != want {
				t.Fatalf("output differs from tests/golden/%s/%s.out at:\n%s", c[0], c[1], firstDiff(got, want))
			}
		})
	}
}

// firstDiff shows the first differing line of got and want with its neighbours.
func firstDiff(got, want string) string {
	g, w := strings.Split(got, "\n"), strings.Split(want, "\n")
	for i := 0; i < len(g) || i < len(w); i++ {
		var gl, wl string
		if i < len(g) {
			gl = g[i]
		}
		if i < len(w) {
			wl = w[i]
		}
		if gl != wl {
			lo := max(0, i-3)
			return "context:\n" + strings.Join(w[lo:i], "\n") + "\ngot:  " + gl + "\nwant: " + wl
		}
	}
	return "(equal)"
}

// SHOW ALL lists the 400 settings of PostgreSQL 18.7; this server has some of
// them. Every row it prints must equal the reference's row for that name, in
// the reference's order, and it must print every setting of its table except
// its own pqlite.* ones.
func TestGoldenShowAll(t *testing.T) {
	got, want := replay(t, "guc", "show_all")
	gotRest, gotTables := splitTables(got)
	wantRest, wantTables := splitTables(want)
	if gotRest != wantRest {
		t.Fatalf("statements and messages differ:\n%s", firstDiff(gotRest, wantRest))
	}
	if len(gotTables) != 2 || len(wantTables) != 2 {
		t.Fatalf("tables: got %d, want %d, both want 2", len(gotTables), len(wantTables))
	}
	listed := 0
	for _, d := range builtins {
		if d.fl&fNoShowAll == 0 && !strings.HasPrefix(d.name, "pqlite.") {
			listed++
		}
	}
	for n := range gotTables {
		ref := map[string][3]string{}
		for _, r := range wantTables[n] {
			ref[r[0]] = r
		}
		var rows int
		prev := ""
		for _, r := range gotTables[n] {
			if r[0] == "foo.placeholder" {
				t.Errorf("table %d lists the placeholder", n)
			}
			if strings.HasPrefix(r[0], "pqlite.") {
				continue
			}
			rows++
			if lower(r[0]) <= prev {
				t.Errorf("table %d: %s is out of order after %s", n, r[0], prev)
			}
			prev = lower(r[0])
			if want, ok := ref[r[0]]; !ok || want != r {
				t.Errorf("table %d: row %q differs from the reference %q", n, r, want)
			}
		}
		if rows != listed {
			t.Errorf("table %d lists %d settings, want %d", n, rows, listed)
		}
	}
}

var showAllHeader = regexp.MustCompile(`^ +name +\| +setting +\| +description +$`)

// splitTables cuts the SHOW ALL tables out of psql output: it returns the
// rest with a marker where each table was, and the tables' rows.
func splitTables(out string) (rest string, tables [][][3]string) {
	var b strings.Builder
	lines := strings.Split(out, "\n")
	for i := 0; i < len(lines); i++ {
		if !showAllHeader.MatchString(lines[i]) {
			b.WriteString(lines[i] + "\n")
			continue
		}
		var rows [][3]string
		for i += 2; !strings.HasPrefix(lines[i], "("); i++ {
			f := strings.SplitN(lines[i], "|", 3)
			rows = append(rows, [3]string{strings.TrimSpace(f[0]), strings.TrimSpace(f[1]), strings.TrimSpace(f[2])})
		}
		tables = append(tables, rows)
		b.WriteString("<table>\n")
	}
	return b.String(), tables
}
