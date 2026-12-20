package session

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// values makes the parameters of a Bind: a string is a text value, nil is NULL.
func values(vals ...any) [][]byte {
	out := make([][]byte, len(vals))
	for i, v := range vals {
		if v != nil {
			out[i] = []byte(v.(string))
		}
	}
	return out
}

func bindTo(s *Session, portal, stmt string, vals ...any) error {
	return s.Bind(context.Background(), portal, stmt, nil, values(vals...), nil)
}

func mustBind(t *testing.T, s *Session, portal, stmt string, vals ...any) {
	t.Helper()
	if err := bindTo(s, portal, stmt, vals...); err != nil {
		t.Fatalf("Bind %q %q %q: %v", portal, stmt, vals, err)
	}
}

// execPortal runs Execute with no row limit and returns what it sent.
func execPortal(s *Session, portal string) (*capture, error) {
	c := &capture{}
	suspended, err := s.Execute(context.Background(), portal, 0, c)
	if err == nil && suspended {
		return c, fmt.Errorf("Execute of %q suspended", portal)
	}
	return c, err
}

func mustExec(t *testing.T, s *Session, portal string) *capture {
	t.Helper()
	c, err := execPortal(s, portal)
	if err != nil {
		t.Fatalf("Execute %q: %v", portal, err)
	}
	return c
}

func mustSync(t *testing.T, s *Session) {
	t.Helper()
	if err := s.Sync(context.Background()); err != nil {
		t.Fatalf("Sync: %v", err)
	}
}

// rowsAndTag flattens the rows of the only result set (NULL shows as "<null>") and the command tag.
func rowsAndTag(t *testing.T, c *capture) ([]string, string) {
	t.Helper()
	if len(c.tags) != 1 {
		t.Fatalf("%d command tags, want 1: %v", len(c.tags), c.tags)
	}
	var out []string
	for _, rs := range c.sets {
		for i, r := range rs.rows {
			r = slices.Clone(r)
			for j, null := range rs.nils[i] {
				if null {
					r[j] = "<null>"
				}
			}
			out = append(out, strings.Join(r, "|"))
		}
	}
	return out, c.tags[0]
}

func TestBindExecuteText(t *testing.T) {
	s := open(t, nil)
	mustParse(t, s, "add", "SELECT $1::int4 + 1 AS r")
	mustParse(t, s, "twice", "SELECT $1::text || $1::text AS r")
	mustParse(t, s, "two", "SELECT $1::int4 AS a, $2::text AS b")
	for _, c := range []struct {
		name, stmt string
		vals       []any
		want       string
	}{
		{"int4 parameter", "add", []any{"41"}, "42"},
		{"NULL parameter", "add", []any{nil}, "<null>"},
		{"a parameter used twice", "twice", []any{"ab"}, "abab"},
		{"the empty string is not NULL", "twice", []any{""}, ""},
		{"two parameters", "two", []any{"7", nil}, "7|<null>"},
		{"multibyte text", "twice", []any{"é日"}, "é日é日"},
	} {
		t.Run(c.name, func(t *testing.T) {
			mustBind(t, s, "", c.stmt, c.vals...)
			rows, tag := rowsAndTag(t, mustExec(t, s, ""))
			if !slices.Equal(rows, []string{c.want}) || tag != "SELECT 1" {
				t.Errorf("rows %q, tag %q, want [%q], SELECT 1", rows, tag, c.want)
			}
		})
	}
	// DescribePortal: the columns of the statement.
	mustBind(t, s, "p", "two", "1", "x")
	cols, rows, err := s.DescribePortal(context.Background(), "p")
	if err != nil || !rows || len(cols) != 2 || string(cols[0].Name) != "a" || cols[0].DataTypeOID != 23 || cols[1].DataTypeOID != 25 || cols[0].Format != 0 {
		t.Errorf("DescribePortal = %v, %v, %v", cols, rows, err)
	}
	mustParse(t, s, "none", "SELECT 1 WHERE false")
	mustBind(t, s, "", "none")
	if rows, tag := rowsAndTag(t, mustExec(t, s, "")); len(rows) != 0 || tag != "SELECT 0" {
		t.Errorf("no rows: %q, %q", rows, tag)
	}
}

func TestBindErrors(t *testing.T) {
	s := open(t, nil)
	ctx := context.Background()
	mustRun(t, s, "CREATE TABLE ext_be_t (a integer)")
	mustParse(t, s, "i", "SELECT $1::int4")
	mustParse(t, s, "two", "SELECT $1::text, $2::text")
	mustParse(t, s, "none", "SELECT 1")
	mustParse(t, s, "reg", "SELECT $1::regclass")
	mustParse(t, s, "b", "SELECT $1::bool, $2::int4")
	mustParse(t, s, "y", "SELECT $1::bytea")
	mustParse(t, s, "i2", "SELECT $1::int2")
	base := s.retain.used
	mustBind(t, s, "taken", "none")
	bad := func(portal, stmt string, pformats []int16, params [][]byte, rformats []int16) error {
		return s.Bind(ctx, portal, stmt, pformats, params, rformats)
	}
	for _, c := range []struct {
		name      string
		err       func() error
		code, msg string
		where     string
	}{
		{"missing statement", func() error { return bindTo(s, "", "nope") }, "26000", `prepared statement "nope" does not exist`, ""},
		{"missing unnamed statement", func() error { return bindTo(s, "", "") }, "26000", "unnamed prepared statement does not exist", ""},
		{"existing portal", func() error { return bindTo(s, "taken", "none") }, "42P03", `cursor "taken" already exists`, ""},
		{"too few parameters", func() error { return bindTo(s, "", "two", "a") }, "08P01", `bind message supplies 1 parameters, but prepared statement "two" requires 2`, ""},
		{"too many parameters", func() error { return bindTo(s, "", "none", "a") }, "08P01", `bind message supplies 1 parameters, but prepared statement "none" requires 0`, ""},
		{"too many parameter formats", func() error { return bad("", "two", []int16{0, 0, 0}, values("a", "b"), nil) }, "08P01", "bind message has 3 parameter formats but 2 parameters", ""},
		{"too many result formats", func() error { return bad("", "two", nil, values("a", "b"), []int16{0, 0, 0}) }, "08P01", "bind message has 3 result formats but query has 2 columns", ""},
		{"unsupported parameter format", func() error { return bad("", "two", []int16{2}, values("a", "b"), nil) }, "22023", "unsupported format code: 2", "unnamed portal parameter $1"},
		{"unsupported parameter format of a NULL", func() error { return bad("", "two", []int16{0, 2}, values("a", nil), nil) }, "22023", "unsupported format code: 2", "unnamed portal parameter $2"},
		{"bad int4", func() error { return bindTo(s, "", "i", "abc") }, "22P02", `invalid input syntax for type integer: "abc"`, "unnamed portal parameter $1 = '...'"},
		{"empty int4", func() error { return bindTo(s, "", "i", "") }, "22P02", `invalid input syntax for type integer: ""`, "unnamed portal parameter $1 = ''"},
		{"bad int4 in a named portal", func() error { return bindTo(s, "pp", "i", "12x") }, "22P02", `invalid input syntax for type integer: "12x"`, `portal "pp" parameter $1 = '...'`},
		{"second parameter is bad", func() error { return bindTo(s, "", "b", "t", "xx") }, "22P02", `invalid input syntax for type integer: "xx"`, "unnamed portal parameter $2 = '...'"},
		{"quote in a bad bool", func() error { return bindTo(s, "", "b", "it's", "1") }, "22P02", `invalid input syntax for type boolean: "it's"`, "unnamed portal parameter $1 = '...'"},
		{"bad bytea", func() error { return bindTo(s, "", "y", `\xzz`) }, "22023", `invalid hexadecimal digit: "z"`, "unnamed portal parameter $1 = '...'"},
		{"int2 out of range", func() error { return bindTo(s, "", "i2", "32768") }, "22003", `value "32768" is out of range for type smallint`, "unnamed portal parameter $1 = '...'"},
		{"unknown relation", func() error { return bindTo(s, "", "reg", "ext_be_nope") }, "42P01", `relation "ext_be_nope" does not exist`, "unnamed portal parameter $1 = '...'"},
		{"invalid UTF-8 value", func() error { return bindTo(s, "", "i", "a\xffb") }, "22021", `invalid byte sequence for encoding "UTF8": 0xff`, "unnamed portal parameter $1"},
		{"invalid UTF-8 value of a named portal", func() error { return bindTo(s, "pp", "i", "\xe6\x97") }, "22021", `invalid byte sequence for encoding "UTF8": 0xe6 0x97`, `portal "pp" parameter $1`},
		{"invalid UTF-8 portal name", func() error { return bindTo(s, "\xff", "none") }, "22021", `invalid byte sequence for encoding "UTF8": 0xff`, ""},
		{"invalid UTF-8 statement name", func() error { return bindTo(s, "", "\xff") }, "22021", `invalid byte sequence for encoding "UTF8": 0xff`, ""},
		{"names are checked before the lookup", func() error { return bindTo(s, "\xff", "nope") }, "22021", `invalid byte sequence for encoding "UTF8": 0xff`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			pe := wantErr(t, c.err(), c.code, c.msg)
			if pe.Where != c.where {
				t.Errorf("CONTEXT %q, want %q", pe.Where, c.where)
			}
			if s.TxStatus() != 'I' {
				t.Errorf("status %c after the error, want I: the implicit transaction is rolled back", s.TxStatus())
			}
			if s.retain.used != base || len(s.portals) != 0 || s.unnamedPortal != nil {
				t.Errorf("budget used %d, %d portals after the failed Bind, want %d, 0: the error ended every portal", s.retain.used, len(s.portals), base)
			}
			mustBind(t, s, "taken", "none") // the next case needs it again
		})
	}
}

// A result format count is checked only for a statement that returns rows (R10); a code that is not 0 or 1 is
// accepted by Bind and fails when the first value is sent in it.
func TestBindResultFormats(t *testing.T) {
	s := open(t, nil)
	ctx := context.Background()
	mustParse(t, s, "q", "SELECT $1::text AS a, $2::text AS b")
	mustParse(t, s, "set", "SET application_name = 'x'")
	mustParse(t, s, "none", "SELECT 1 WHERE false")
	mustParse(t, s, "one", "SELECT 1 AS one")
	if err := s.Bind(ctx, "", "set", nil, nil, []int16{0, 0, 0}); err != nil {
		t.Errorf("result formats of a statement without rows: %v", err)
	}
	if err := s.Bind(ctx, "", "q", nil, values("a", "b"), []int16{0}); err != nil {
		t.Errorf("one result format: %v", err)
	}
	if err := s.Bind(ctx, "", "q", nil, values("a", "b"), []int16{0, 0}); err != nil {
		t.Errorf("a format per column: %v", err)
	}
	// Describe shows the codes as they were sent.
	if err := s.Bind(ctx, "p", "q", nil, values("a", "b"), []int16{7}); err != nil {
		t.Fatalf("unknown result format: %v", err)
	}
	cols, _, err := s.DescribePortal(ctx, "p")
	if err != nil || cols[0].Format != 7 || cols[1].Format != 7 {
		t.Errorf("Describe P: %v, %v", cols, err)
	}
	_, err = execPortal(s, "p")
	wantErr(t, err, "22023", "unsupported format code: 7")
	// The first row fails whatever its values are (printtup_prepare_info, printtup.c:250): NULLs have no
	// exemption, and a statement with no row sends no error.
	if err := s.Bind(ctx, "n", "q", nil, values(nil, nil), []int16{7}); err != nil {
		t.Fatal(err)
	}
	_, err = execPortal(s, "n")
	wantErr(t, err, "22023", "unsupported format code: 7")
	mustParse(t, s, "vals", "SELECT x FROM (VALUES (NULL::text), ('a')) v(x)")
	if err := s.Bind(ctx, "v", "vals", nil, nil, []int16{7}); err != nil {
		t.Fatal(err)
	}
	c := &capture{}
	_, err = s.Execute(ctx, "v", 0, c)
	wantErr(t, err, "22023", "unsupported format code: 7")
	if len(c.sets) != 0 && len(c.sets[0].rows) != 0 {
		t.Errorf("rows sent before the error: %v", c.sets[0].rows)
	}
	if err := s.Bind(ctx, "m", "none", nil, nil, []int16{7}); err != nil {
		t.Fatal(err)
	}
	if rows, tag := rowsAndTag(t, mustExec(t, s, "m")); len(rows) != 0 || tag != "SELECT 0" {
		t.Errorf("no rows in an unknown format: %q, %q", rows, tag)
	}
	// Mixed formats: the check is per column.
	if err := s.Bind(ctx, "k", "q", nil, values(nil, "x"), []int16{0, 9}); err != nil {
		t.Fatal(err)
	}
	_, err = execPortal(s, "k")
	wantErr(t, err, "22023", "unsupported format code: 9")
}

func TestExecuteDML(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ext_dml_t (a integer PRIMARY KEY, b text)")
	mustParse(t, s, "ins", "INSERT INTO ext_dml_t VALUES ($1, $2)")
	mustParse(t, s, "insr", "INSERT INTO ext_dml_t VALUES ($1, $2), ($3, $4) RETURNING a, b")
	mustParse(t, s, "upd", "UPDATE ext_dml_t SET b = $2 WHERE a >= $1")
	mustParse(t, s, "updr", "UPDATE ext_dml_t SET b = b || $2 WHERE a = $1 RETURNING b")
	mustParse(t, s, "del", "DELETE FROM ext_dml_t WHERE a > $1")
	mustParse(t, s, "delr", "DELETE FROM ext_dml_t WHERE a = $1 RETURNING a")
	for _, c := range []struct {
		name, stmt string
		vals       []any
		rows       string // joined with ;
		tag        string
	}{
		{"insert", "ins", []any{"1", "one"}, "", "INSERT 0 1"},
		{"insert with NULL", "ins", []any{"2", nil}, "", "INSERT 0 1"},
		{"insert returning", "insr", []any{"3", "three", "4", "four"}, "3|three;4|four", "INSERT 0 2"},
		{"update two rows", "upd", []any{"3", "x"}, "", "UPDATE 2"},
		{"update returning", "updr", []any{"1", "!"}, "one!", "UPDATE 1"},
		{"update no row", "updr", []any{"99", "!"}, "", "UPDATE 0"},
		{"delete returning", "delr", []any{"4"}, "4", "DELETE 1"},
		{"delete", "del", []any{"1"}, "", "DELETE 2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			mustBind(t, s, "", c.stmt, c.vals...)
			rows, tag := rowsAndTag(t, mustExec(t, s, ""))
			if strings.Join(rows, ";") != c.rows || tag != c.tag {
				t.Errorf("rows %q, tag %q, want %q, %q", rows, tag, c.rows, c.tag)
			}
		})
	}
	mustSync(t, s)
	if got := rowsOf(t, s, "SELECT a, b FROM ext_dml_t ORDER BY a"); !slices.Equal(got, []string{"1|one!"}) {
		t.Errorf("table: %q", got)
	}
}

// A statement without rows ignores a result format and cannot run twice; one with rows returns no more after its
// first run, and says so with a tag of 0 rows (P7).
func TestExecuteTwice(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ext_twice_t (a integer PRIMARY KEY, b text)")
	mustParse(t, s, "sel", "SELECT a FROM ext_twice_t ORDER BY a")
	mustParse(t, s, "ins", "INSERT INTO ext_twice_t VALUES ($1, 'x')")
	mustParse(t, s, "insr", "INSERT INTO ext_twice_t VALUES ($1, 'y') RETURNING a")
	mustParse(t, s, "updr", "UPDATE ext_twice_t SET b = 'z' WHERE a = $1 RETURNING a")
	mustParse(t, s, "delr", "DELETE FROM ext_twice_t WHERE a = $1 RETURNING a")
	mustBind(t, s, "ins", "ins", "1")
	mustBind(t, s, "insr", "insr", "2")
	mustBind(t, s, "sel", "sel")
	mustBind(t, s, "updr", "updr", "2")
	mustBind(t, s, "delr", "delr", "2")
	mustExec(t, s, "ins")
	_, err := execPortal(s, "ins")
	wantErr(t, err, "55000", `portal "ins" cannot be run`)
	// The error ended the transaction and its portals.
	mustBind(t, s, "ins", "ins", "1")
	mustBind(t, s, "insr", "insr", "2")
	mustBind(t, s, "sel", "sel")
	mustBind(t, s, "updr", "updr", "2")
	mustBind(t, s, "delr", "delr", "2")
	for _, c := range []struct {
		portal, first, again string
	}{
		{"insr", "INSERT 0 1", "INSERT 0 0"},
		{"sel", "SELECT 1", "SELECT 0"},
		{"updr", "UPDATE 1", "UPDATE 0"},
		{"delr", "DELETE 1", "DELETE 0"},
	} {
		if _, tag := rowsAndTag(t, mustExec(t, s, c.portal)); tag != c.first {
			t.Errorf("%s: first tag %q, want %q", c.portal, tag, c.first)
		}
		rows, tag := rowsAndTag(t, mustExec(t, s, c.portal))
		if len(rows) != 0 || tag != c.again {
			t.Errorf("%s: second run %q, %q, want no rows and %q", c.portal, rows, tag, c.again)
		}
	}
	// The statement ran once: the row inserted by insr is gone again, and nothing was done twice.
	mustSync(t, s)
	if got := rowsOf(t, s, "SELECT count(*) FROM ext_twice_t"); got[0] != "0" {
		t.Errorf("%v rows left", got)
	}
}

func TestEmptyQueryExtended(t *testing.T) {
	s := open(t, nil)
	for _, sql := range []string{"", " ", ";", "-- nothing\n"} {
		mustParse(t, s, "", sql)
		mustBind(t, s, "", "")
		cols, rows, err := s.DescribePortal(context.Background(), "")
		if err != nil || rows || len(cols) != 0 {
			t.Errorf("Describe P of %q: %v, %v, %v", sql, cols, rows, err)
		}
		c := mustExec(t, s, "")
		if c.empties != 1 || len(c.tags) != 0 || len(c.sets) != 0 {
			t.Errorf("Execute of %q: %d empty, tags %v", sql, c.empties, c.tags)
		}
		// The portal stays and answers again.
		if c := mustExec(t, s, ""); c.empties != 1 {
			t.Errorf("second Execute of %q: %d empty", sql, c.empties)
		}
	}
	mustSync(t, s)
	if s.TxStatus() != 'I' {
		t.Errorf("status %c", s.TxStatus())
	}
}

func TestRegclassParameter(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ext_reg_t (a integer)")
	mustParse(t, s, "r", "SELECT $1", 2205)
	for _, c := range []struct {
		in   any
		want string
	}{
		{"pg_class", "pg_class"}, {"ext_reg_t", "ext_reg_t"}, {"public.ext_reg_t", "ext_reg_t"},
		{`"ext_reg_t"`, "ext_reg_t"}, {nil, "<null>"},
	} {
		mustBind(t, s, "", "r", c.in)
		if rows, _ := rowsAndTag(t, mustExec(t, s, "")); !slices.Equal(rows, []string{c.want}) {
			t.Errorf("regclass %v: %q, want %q", c.in, rows, c.want)
		}
	}
	// A number is taken as it is; the rest of the names are looked up on a snapshot.
	mustBind(t, s, "", "r", "1259")
	if rows, _ := rowsAndTag(t, mustExec(t, s, "")); !slices.Equal(rows, []string{"pg_class"}) {
		t.Errorf("regclass 1259: %q", rows)
	}
	err := bindTo(s, "", "r", "ext_reg_nope")
	pe := wantErr(t, err, "42P01", `relation "ext_reg_nope" does not exist`)
	if pe.Where != "unnamed portal parameter $1 = '...'" {
		t.Errorf("CONTEXT %q", pe.Where)
	}
	// A table created in the transaction is visible to the name lookup of a later Bind.
	mustRun(t, s, "BEGIN")
	mustRun(t, s, "CREATE TABLE ext_reg_u (a integer)")
	mustBind(t, s, "", "r", "ext_reg_u")
	if rows, _ := rowsAndTag(t, mustExec(t, s, "")); !slices.Equal(rows, []string{"ext_reg_u"}) {
		t.Errorf("regclass of a table of the transaction: %q", rows)
	}
	mustRun(t, s, "ROLLBACK")
}

// Two sessions that execute one statement share one cache entry (R1): the plan is made by the first Execute
// and found by the second, under a key with the parameter types.
func TestPreparedSharesPlan(t *testing.T) {
	a, b := openShared(t)
	mustRun(t, a, "CREATE TABLE ext_share_t (a integer)")
	for _, s := range []*Session{a, b} {
		mustParse(t, s, "q", "SELECT a + $1 FROM ext_share_t WHERE a = $2")
		mustBind(t, s, "", "q", "1", "2")
		mustExec(t, s, "")
		mustSync(t, s)
	}
	if a.plans != b.plans || a.plans.Len() != 1 || a.plans.Hits() != 1 {
		t.Errorf("%d plans, %d hits, want 1, 1", a.plans.Len(), a.plans.Hits())
	}
	// Another binding of the same statement is the same plan.
	mustBind(t, a, "", "q", "5", "6")
	mustExec(t, a, "")
	mustSync(t, a)
	if a.plans.Len() != 1 || a.plans.Hits() != 2 {
		t.Errorf("%d plans, %d hits, want 1, 2", a.plans.Len(), a.plans.Hits())
	}
}

// The plan of a statement with parameters is under a key with their types, so a simple Query of the same
// text does not find it (R2): there it is 42P02.
func TestSimpleDoesNotHitExecutedPlan(t *testing.T) {
	s := open(t, nil)
	mustParse(t, s, "", "SELECT $1")
	mustBind(t, s, "", "", "x")
	mustExec(t, s, "")
	mustSync(t, s)
	if s.plans.Len() != 1 {
		t.Fatalf("%d plans after the Execute, want 1", s.plans.Len())
	}
	_, err := run(s, "SELECT $1")
	wantErr(t, err, "42P02", "there is no parameter $1")
	if s.plans.Len() != 1 || s.plans.Hits() != 0 {
		t.Errorf("%d plans, %d hits after the simple query", s.plans.Len(), s.plans.Hits())
	}
}

// A portal name is known by its first 63 bytes, like a statement name; the messages show the whole name, and the
// budget does not grow with the name.
func TestPortalNameIsTruncated(t *testing.T) {
	s := open(t, nil)
	prefix := strings.Repeat("p", 63)
	mustParse(t, s, "", "SELECT 1")
	mustBind(t, s, prefix+"a", "")
	wantErr(t, bindTo(s, prefix+"b", ""), "42P03", `cursor "`+prefix+`b" already exists`)
	mustBind(t, s, prefix+"a", "")
	big := prefix + strings.Repeat("q", 1<<20)
	wantErr(t, bindTo(s, big, ""), "42P03", `cursor "`+big+`" already exists`)
	mustBind(t, s, prefix+"a", "")
	if rows, _ := rowsAndTag(t, mustExec(t, s, prefix+"zzz")); !slices.Equal(rows, []string{"1"}) {
		t.Errorf("Execute under another tail: %q", rows)
	}
	_, err := execPortal(s, strings.Repeat("n", 70))
	wantErr(t, err, "34000", `portal "`+strings.Repeat("n", 70)+`" does not exist`)
	mustBind(t, s, prefix+"a", "")
	for name := range s.portals {
		if len(name) > 63 {
			t.Errorf("the portal is keyed by %d bytes", len(name))
		}
	}
	if err := s.ClosePortal(prefix + "other"); err != nil {
		t.Fatal(err)
	}
	if len(s.portals) != 0 {
		t.Errorf("%d portals after Close under another tail", len(s.portals))
	}
}

// Portals end with the implicit transaction, are replaced or dropped as PostgreSQL does, and hold their
// statement and values against the budget until they go.
func TestPortalLifecycle(t *testing.T) {
	s := open(t, nil)
	mustParse(t, s, "st", "SELECT $1::text")
	base := s.retain.used
	mustBind(t, s, "a", "st", strings.Repeat("x", 1000))
	if s.retain.used < base+1000 {
		t.Errorf("budget used %d with a portal of 1000 bytes, was %d", s.retain.used, base)
	}
	// Closing the statement leaves the portal working, and its budget with it.
	if err := s.CloseStatement("st"); err != nil {
		t.Fatal(err)
	}
	if s.retain.used < 1000 || len(s.retain.texts) != 1 {
		t.Errorf("closing the statement released what the portal holds: used %d, %d texts", s.retain.used, len(s.retain.texts))
	}
	if rows, _ := rowsAndTag(t, mustExec(t, s, "a")); len(rows) != 1 || len(rows[0]) != 1000 {
		t.Errorf("Execute after Close S: %d rows", len(rows))
	}
	if err := s.ClosePortal("a"); err != nil {
		t.Fatal(err)
	}
	if s.retain.used != 0 || len(s.retain.texts) != 0 {
		t.Errorf("after Close S and Close P: used %d, %d texts", s.retain.used, len(s.retain.texts))
	}
	if err := s.ClosePortal("a"); err != nil || s.ClosePortal("") != nil { // a missing one is not an error
		t.Errorf("Close of a missing portal: %v", err)
	}
	// Sync ends the implicit transaction and every portal in it.
	mustParse(t, s, "st", "SELECT $1::text")
	mustBind(t, s, "a", "st", "1")
	mustBind(t, s, "", "st", "2")
	mustSync(t, s)
	if len(s.portals) != 0 || s.unnamedPortal != nil {
		t.Errorf("portals after Sync: %d named, unnamed %v", len(s.portals), s.unnamedPortal)
	}
	_, err := execPortal(s, "a")
	wantErr(t, err, "34000", `portal "a" does not exist`)
	if got := s.stmts["st"].refs; got != 1 {
		t.Errorf("statement has %d references after its portals ended, want 1", got)
	}
	// The unnamed portal is replaced silently, and dropped by a simple Query.
	mustBind(t, s, "", "st", "1")
	mustBind(t, s, "", "st", "2")
	if rows, _ := rowsAndTag(t, mustExec(t, s, "")); rows[0] != "2" {
		t.Errorf("replaced unnamed portal: %q", rows)
	}
	mustRun(t, s, "SELECT 1")
	_, err = execPortal(s, "")
	wantErr(t, err, "34000", `portal "" does not exist`)
	if got := s.stmts["st"].refs; got != 1 {
		t.Errorf("statement has %d references after the simple query, want 1", got)
	}
	// A block keeps its portals across Sync; COMMIT drops them.
	mustRun(t, s, "BEGIN")
	mustBind(t, s, "a", "st", "1")
	mustSync(t, s)
	if rows, _ := rowsAndTag(t, mustExec(t, s, "a")); rows[0] != "1" {
		t.Errorf("portal in a block: %q", rows)
	}
	mustRun(t, s, "COMMIT")
	_, err = execPortal(s, "a")
	wantErr(t, err, "34000", `portal "a" does not exist`)
	// Close of the session drops the rest.
	mustBind(t, s, "b", "st", "1")
	mustBind(t, s, "", "st", "1")
	s.Close()
	if s.retain.used != 0 || len(s.retain.texts) != 0 || len(s.portals) != 0 || s.unnamedPortal != nil {
		t.Errorf("after Close: used %d, %d texts, %d portals, unnamed %v", s.retain.used, len(s.retain.texts), len(s.portals), s.unnamedPortal)
	}
}

// An error ends the implicit transaction: what the group did before it is undone, and a block is only marked
// failed, so that Execute and Bind are refused until it ends.
func TestExecuteErrorEndsTx(t *testing.T) {
	s := open(t, nil)
	mustRun(t, s, "CREATE TABLE ext_err_t (a integer PRIMARY KEY)")
	mustParse(t, s, "ins", "INSERT INTO ext_err_t VALUES ($1)")
	mustParse(t, s, "div", "SELECT 1 / $1::int4")
	mustBind(t, s, "", "ins", "1")
	mustExec(t, s, "")
	mustBind(t, s, "d", "div", "0")
	_, err := execPortal(s, "d")
	wantErr(t, err, "22012", "division by zero")
	if s.TxStatus() != 'I' || len(s.portals) != 0 {
		t.Errorf("status %c, %d portals after the error", s.TxStatus(), len(s.portals))
	}
	mustSync(t, s)
	if got := rowsOf(t, s, "SELECT count(*) FROM ext_err_t"); got[0] != "0" {
		t.Errorf("the INSERT before the error stayed: %v", got)
	}
	// Without an error, Sync commits and the rows are there.
	mustBind(t, s, "", "ins", "1")
	mustExec(t, s, "")
	mustSync(t, s)
	if got := rowsOf(t, s, "SELECT count(*) FROM ext_err_t"); got[0] != "1" {
		t.Errorf("the INSERT after Sync: %v", got)
	}
	// A constraint error in an INSERT: PostgreSQL's message, and the transaction is over.
	mustBind(t, s, "", "ins", "1")
	_, err = execPortal(s, "")
	if pe := sqlitex.MapError(err); pe.Code != "23505" {
		t.Errorf("duplicate key: %s %q", pe.Code, pe.Message)
	}
	mustSync(t, s)
	// In a block the portal stays, and everything but the end of the block is refused.
	mustRun(t, s, "BEGIN")
	mustBind(t, s, "d", "div", "0")
	mustBind(t, s, "ok", "div", "1")
	_, err = execPortal(s, "d")
	wantErr(t, err, "22012", "division by zero")
	if s.TxStatus() != 'E' {
		t.Fatalf("status %c, want E", s.TxStatus())
	}
	_, err = execPortal(s, "ok")
	wantErr(t, err, "25P02", "current transaction is aborted, commands ignored until end of transaction block")
	wantErr(t, bindTo(s, "", "div", "1"), "25P02", "current transaction is aborted, commands ignored until end of transaction block")
	_, _, err = s.DescribePortal(context.Background(), "ok")
	wantErr(t, err, "25P02", "current transaction is aborted, commands ignored until end of transaction block")
	mustRun(t, s, "ROLLBACK")
}

// Values of a portal take the budget of the handler: two sessions that each bind 6 MB fit in 16 MB (R5).
func TestRetainLargeBindValues(t *testing.T) {
	a, b := openShared(t)
	big := strings.Repeat("x", 6<<20)
	for _, s := range []*Session{a, b} {
		mustParse(t, s, "q", "SELECT length($1::text)")
		mustBind(t, s, "p", "q", big)
	}
	if a.retain.used < 12<<20 || a.retain.used > 13<<20 {
		t.Errorf("budget used %d with two portals of 6 MB", a.retain.used)
	}
	for _, s := range []*Session{a, b} {
		if rows, _ := rowsAndTag(t, mustExec(t, s, "p")); !slices.Equal(rows, []string{fmt.Sprint(len(big))}) {
			t.Errorf("Execute: %q", rows)
		}
	}
	mustSync(t, a)
	mustSync(t, b)
	a.Close()
	b.Close()
	if a.retain.used != 0 {
		t.Errorf("budget used %d after both sessions closed", a.retain.used)
	}
}

// A Simple query that fails in parsing ends the implicit transaction that Parse and Bind began, with its portal:
// the status is idle again and the next query runs.
func TestSimpleErrorEndsExtendedTx(t *testing.T) {
	s := open(t, nil)
	mustParse(t, s, "q", "SELECT $1::text")
	base := s.retain.used
	for _, sql := range []string{"SELEC 1", "SELECT '\xff'"} {
		if err := bindTo(s, "p", "q", "x"); err != nil {
			t.Fatal(err)
		}
		if _, err := run(s, sql); err == nil {
			t.Fatalf("no error for %q", sql)
		}
		if s.TxStatus() != 'I' || s.unnamedPortal != nil || len(s.portals) != 0 || s.retain.used != base {
			t.Errorf("%q: status %c, %d portals, budget %d, want I, 0, %d", sql, s.TxStatus(), len(s.portals), s.retain.used, base)
		}
		if got := rowsOf(t, s, "SELECT 1"); got[0] != "1" {
			t.Errorf("SELECT 1 after %q: %v", sql, got)
		}
	}
}

// A value that does not convert is reported at once, also when the budget has no room for the portal.
func TestBindInvalidValueWithFullBudget(t *testing.T) {
	s := openWith(t, Config{Settings: map[string]string{"pqlite.recv_timeout": "100ms"}}, nil)
	mustParse(t, s, "q", "SELECT $1::int4")
	s.retain.limit = s.retain.used // nothing fits
	start := time.Now()
	pe := wantErr(t, bindTo(s, "", "q", "abc"), "22P02", `invalid input syntax for type integer: "abc"`)
	if pe.Where != "unnamed portal parameter $1 = '...'" {
		t.Errorf("CONTEXT %q", pe.Where)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("the error took %v, it waited for the budget", d)
	}
	wantErr(t, bindTo(s, "", "q", "1"), "53200", "out of memory")
}

// A Bind whose values do not fit waits for other sessions to release budget, at most recv_timeout, then 53200
// (R5).
func TestBindWaitsForBudget(t *testing.T) {
	const size = portalBytes + valueBytes + 1000 // what a portal of one value of 1000 bytes reserves
	s := openWith(t, Config{Settings: map[string]string{"pqlite.recv_timeout": "300ms"}}, nil)
	mustParse(t, s, "q", "SELECT $1::text")
	base := s.retain.used
	s.retain.limit = base + size + 500 // a second portal does not fit
	mustBind(t, s, "one", "q", strings.Repeat("x", 1000))
	start := time.Now()
	wantErr(t, bindTo(s, "two", "q", strings.Repeat("y", 1000)), "53200", "out of memory")
	if d := time.Since(start); d < 250*time.Millisecond || d > 5*time.Second {
		t.Errorf("the Bind waited %v, want about 300 ms", d)
	}
	if s.retain.used != base {
		t.Errorf("budget used %d after the failed Bind, want %d: the error ended the first portal", s.retain.used, base)
	}

	// Another session that gives its portal back while the Bind waits lets it through.
	a, b := openShared(t)
	mustParse(t, a, "q", "SELECT $1::text")
	mustParse(t, b, "q", "SELECT $1::text")
	a.retain.limit = a.retain.used + size + 500
	mustBind(t, a, "one", "q", strings.Repeat("x", 1000))
	go func() {
		time.Sleep(50 * time.Millisecond)
		a.ClosePortal("one")
	}()
	start = time.Now()
	if err := bindTo(b, "two", "q", strings.Repeat("y", 1000)); err != nil {
		t.Errorf("Bind that waited for a release: %v", err)
	}
	if d := time.Since(start); d < 40*time.Millisecond || d > 2*time.Second {
		t.Errorf("the Bind waited %v, want about 50 ms", d)
	}
}

// The connection asks the session for the text that it logs with an error, so
// a statement that DEALLOCATE drops leaves none behind.
func TestStatementAndPortalText(t *testing.T) {
	s := open(t, nil)
	mustParse(t, s, "st", "SELECT 1")
	mustBind(t, s, "po", "st")
	for _, c := range []struct{ got, want string }{
		{s.StatementText("st"), "SELECT 1"},
		{s.PortalText("po"), "SELECT 1"},
		{s.StatementText("none"), ""},
		{s.PortalText("none"), ""},
	} {
		if c.got != c.want {
			t.Errorf("text %q, want %q", c.got, c.want)
		}
	}
	mustRun(t, s, "DEALLOCATE st")
	if got := s.StatementText("st"); got != "" {
		t.Errorf("StatementText after DEALLOCATE = %q, want none", got)
	}
}
