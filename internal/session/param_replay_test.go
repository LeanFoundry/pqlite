package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// parameterize replaces the string and number literals of sql by $1, $2 and so on and returns their values as text, the
// way a driver sends them. A minus sign after "(" or "," belongs to its number. A word, a quoted name or a $n is left
// alone, and so is a digit that is part of one.
func parameterize(sql string) (string, []any) {
	var out strings.Builder
	var vals []any
	param := func(v string) {
		vals = append(vals, v)
		fmt.Fprintf(&out, "$%d", len(vals))
	}
	isWord := func(c byte) bool {
		return c == '_' || c == '$' || c == '.' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
	}
	afterOpen := func(s string) bool {
		s = strings.TrimRight(s, " ")
		return strings.HasSuffix(s, "(") || strings.HasSuffix(s, ",")
	}
	for i := 0; i < len(sql); {
		c := sql[i]
		switch {
		case c == '\'':
			j, lit := i+1, strings.Builder{}
			for ; j < len(sql); j++ {
				if sql[j] == '\'' {
					if j+1 < len(sql) && sql[j+1] == '\'' {
						lit.WriteByte('\'')
						j++
						continue
					}
					break
				}
				lit.WriteByte(sql[j])
			}
			param(lit.String())
			i = j + 1
		case c == '"':
			j := strings.IndexByte(sql[i+1:], '"') + i + 2
			out.WriteString(sql[i:j])
			i = j
		case c >= '0' && c <= '9' && (i == 0 || !isWord(sql[i-1])), c == '-' && i+1 < len(sql) && sql[i+1] >= '0' && sql[i+1] <= '9' && afterOpen(sql[:i]):
			j := i + 1
			for j < len(sql) && sql[j] >= '0' && sql[j] <= '9' {
				j++
			}
			if j < len(sql) && isWord(sql[j]) {
				out.WriteString(sql[i:j])
				i = j
				continue
			}
			param(sql[i:j])
			i = j
		case isWord(c):
			j := i
			for j < len(sql) && isWord(sql[j]) {
				j++
			}
			out.WriteString(sql[i:j])
			i = j
		default:
			out.WriteByte(c)
			i++
		}
	}
	return out.String(), vals
}

func TestParameterize(t *testing.T) {
	for _, c := range []struct {
		sql, want string
		vals      []any
	}{
		{"INSERT INTO t VALUES (1, 'it''s', -3)", "INSERT INTO t VALUES ($1, $2, $3)", []any{"1", "it's", "-3"}},
		{`SELECT "a1", t1.c2 - 9, $1 FROM t1 WHERE b = 'x'`, `SELECT "a1", t1.c2 - $1, $1 FROM t1 WHERE b = $2`, []any{"9", "x"}},
	} {
		got, vals := parameterize(c.sql)
		if got != c.want || fmt.Sprint(vals) != fmt.Sprint(c.vals) {
			t.Errorf("%s:\n got %s %v\nwant %s %v", c.sql, got, vals, c.want, c.vals)
		}
	}
}

// runExtended runs sql as Parse, Bind and Execute of the unnamed statement and portal with its literals as parameters,
// then Sync. A failure of Parse or Bind is reported as a failure of the test: the statement is meant to get to Execute.
func runExtended(t *testing.T, s *Session, sql string) error {
	t.Helper()
	ctx := context.Background()
	text, vals := parameterize(sql)
	defer func() {
		if err := s.Sync(ctx); err != nil {
			t.Errorf("%s: Sync: %v", sql, err)
		}
	}()
	if err := parse(s, "", text); err != nil {
		t.Fatalf("Parse %q: %v", text, err)
	}
	if err := bindTo(s, "", "", vals...); err != nil {
		t.Fatalf("Bind %q %q: %v", text, vals, err)
	}
	_, err := execPortal(s, "")
	return err
}

// asPgError is the error that the client gets for err, whether the statement or the replay made it.
func asPgError(err error) *pgerr.Error {
	var pe *pgerr.Error
	if errors.As(err, &pe) {
		return pe
	}
	return sqlitex.MapError(err)
}

// TestParameterizedConstraintErrors: a selection of the failing statements of the replay tests (insert_replay_test.go, update_replay_test.go
// and onconflict_test.go) with their literals sent as parameters give the client the same error as with literals, every field
// of it, and leave the same rows and sequence values (WP2.9 Part I). A session that runs the statements as simple queries is the
// reference, so the cases need no expected text of their own, except that each must fail.
func TestParameterizedConstraintErrors(t *testing.T) {
	for _, g := range []struct {
		name  string
		setup []string
		sqls  []string
		after []string // queries whose rows must agree
	}{
		{name: "insert forms",
			setup: []string{
				"CREATE TABLE rf_t (a integer PRIMARY KEY, b text NOT NULL, c integer CHECK (c > 0) DEFAULT 1)",
				"CREATE TABLE rf_src (a integer, b text, c integer)",
				"INSERT INTO rf_src VALUES (10, 'x', 1), (11, NULL, 1), (12, 'z', 1)",
				"CREATE TABLE rf_d (a integer NOT NULL, b integer CHECK (b > 0) DEFAULT -1)",
				"INSERT INTO rf_t VALUES (1, 'one', 1)",
			},
			sqls: []string{
				"INSERT INTO rf_t VALUES (2, NULL, 1)",
				"INSERT INTO rf_t (a, b) VALUES (2, 'x'), (3, NULL)",
				"INSERT INTO rf_t VALUES (1, 'dup', 1)",
				"INSERT INTO rf_t VALUES (5, 'p', 1), (5, 'q', 1)",
				"INSERT INTO rf_t SELECT a, b, c FROM rf_src WHERE c = 1",
				"INSERT INTO rf_t SELECT a - 9, b || '!', c - 1 FROM rf_src",
				"INSERT INTO rf_d (a) VALUES (1)",
				"INSERT INTO rf_t SELECT a, b, c FROM rf_t WHERE a > 0",
				"INSERT INTO rf_t SELECT a + 1, b, c FROM rf_t WHERE a > 0 UNION ALL SELECT a + 1, NULL, 1 FROM rf_t",
				"INSERT INTO rf_t VALUES (3, 'a', 1), (4, 'b', 0) RETURNING a, b",
			},
			after: []string{"SELECT a, b, c FROM rf_t ORDER BY a"}},
		{name: "serial draws",
			setup: []string{
				"CREATE TABLE rk_t (id serial PRIMARY KEY, n integer CHECK (n > 0))",
				"CREATE TABLE rs_t (id serial, n integer CHECK (n > 0))",
				"CREATE TABLE rs_src (n integer)",
				"INSERT INTO rs_src VALUES (1), (2), (0), (4), (5), (6)",
				"CREATE TABLE rv_t (id serial, n integer CHECK (n > 0))",
			},
			sqls: []string{
				"INSERT INTO rk_t (n) VALUES (1), (2), (-3)",
				"INSERT INTO rs_t (n) SELECT n FROM rs_src WHERE n < 100",
				"INSERT INTO rv_t VALUES (DEFAULT, 5), (DEFAULT, -1), (DEFAULT, 6), (DEFAULT, 7)",
			},
			after: []string{"SELECT (SELECT count(*) FROM rk_t) + (SELECT count(*) FROM rs_t) + (SELECT count(*) FROM rv_t)",
				"SELECT currval('rk_t_id_seq'), currval('rs_t_id_seq'), currval('rv_t_id_seq')",
				"SELECT nextval('rk_t_id_seq'), nextval('rs_t_id_seq'), nextval('rv_t_id_seq')",
				"SELECT last_value, is_called FROM rk_t_id_seq"}},
		{name: "foreign keys deferred in the statement",
			setup: []string{"CREATE TABLE rd_t (id integer PRIMARY KEY, parent integer REFERENCES rd_t, u integer UNIQUE)"},
			sqls:  []string{"INSERT INTO rd_t VALUES (1, 2, 1), (2, NULL, 2), (3, NULL, 2)"},
			after: []string{"SELECT count(*) FROM rd_t"}},
		{name: "update and delete",
			setup: []string{
				"CREATE TABLE ur_t (a integer PRIMARY KEY, b text NOT NULL, c integer CHECK (c > 0))",
				"INSERT INTO ur_t VALUES (1, 'x', 1), (2, 'y', 2)",
				"CREATE TABLE uf_t (a integer PRIMARY KEY, b integer)",
				"CREATE TABLE uf_s (a integer, n integer)",
				"INSERT INTO uf_t VALUES (1, 0), (2, 0), (3, 0)",
				"INSERT INTO uf_s VALUES (2, 20), (3, 30)",
				"CREATE TABLE dr_p (a integer PRIMARY KEY)",
				"CREATE TABLE dr_c (a integer REFERENCES dr_p ON DELETE RESTRICT ON UPDATE RESTRICT)",
				"INSERT INTO dr_p VALUES (1), (2)",
				"INSERT INTO dr_c VALUES (1)",
				"CREATE TABLE dn_p (a integer PRIMARY KEY, b integer, c integer, UNIQUE (b, c))",
				"CREATE TABLE dn_c (x integer REFERENCES dn_p, y integer, z integer, FOREIGN KEY (y, z) REFERENCES dn_p (b, c))",
				"INSERT INTO dn_p VALUES (1, 10, 100), (2, 20, 200), (3, 30, 300)",
				"INSERT INTO dn_c VALUES (1, 10, 100), (2, NULL, 999)",
				"CREATE TABLE cf_p (a integer PRIMARY KEY, b integer, c integer, UNIQUE (b, c))",
				"CREATE TABLE cf_c (x integer REFERENCES cf_p, y integer, z integer, FOREIGN KEY (y, z) REFERENCES cf_p (b, c))",
				"INSERT INTO cf_p VALUES (1, 10, 100), (2, 20, 200)",
				"INSERT INTO cf_c VALUES (1, 10, 100), (NULL, NULL, NULL), (2, NULL, 999)",
				"CREATE TABLE cf_k (x integer REFERENCES cf_p, n integer NOT NULL)",
				"CREATE TABLE sr_t (id integer PRIMARY KEY, parent integer REFERENCES sr_t, u integer UNIQUE)",
				"INSERT INTO sr_t VALUES (2, 1, 2), (1, NULL, 1)",
				"CREATE TABLE ck_x (id integer PRIMARY KEY, parent integer REFERENCES ck_x)",
				"INSERT INTO ck_x VALUES (1, 2), (2, NULL)",
			},
			sqls: []string{
				"UPDATE ur_t SET a = 1",
				"UPDATE ur_t SET b = NULL WHERE a = 2",
				"UPDATE ur_t SET c = c - 1",
				"UPDATE uf_t SET a = uf_s.n - 19 FROM uf_s WHERE uf_t.a = uf_s.a",
				"UPDATE uf_t SET a = (SELECT max(a) FROM uf_t) WHERE a < 3",
				"DELETE FROM dr_p WHERE a = 1",
				"UPDATE dr_p SET a = 3 WHERE a = 1",
				"DELETE FROM dn_p WHERE a = 1",
				"UPDATE dn_p SET b = 11 WHERE a = 1",
				"DELETE FROM dn_p WHERE a < 3",
				"INSERT INTO cf_c VALUES (9, NULL, NULL)",
				"INSERT INTO cf_c VALUES (1, 10, 999)",
				"INSERT INTO cf_c VALUES (1, NULL, NULL), (8, NULL, NULL), (9, NULL, NULL)",
				"UPDATE cf_c SET x = 7 WHERE x = 1",
				"INSERT INTO cf_k VALUES (9, 1), (1, NULL)",
				"INSERT INTO sr_t VALUES (4, 5, 4), (5, 3, 5)",
				"UPDATE ck_x SET id = id + 10",
				"UPDATE ck_x SET parent = 7 WHERE id = 1",
			},
			after: []string{"SELECT a, b, c FROM ur_t ORDER BY a", "SELECT a FROM uf_t ORDER BY a", "SELECT a FROM dn_p ORDER BY a",
				"SELECT count(*) FROM cf_c", "SELECT id FROM sr_t ORDER BY id", "SELECT id, parent FROM ck_x ORDER BY id"}},
		{name: "on conflict",
			setup: []string{
				"CREATE TABLE oc_u (a integer PRIMARY KEY, d integer UNIQUE, n integer NOT NULL DEFAULT 0)",
				"INSERT INTO oc_u VALUES (1, 10, 1)",
				"CREATE TABLE oc_s (a integer PRIMARY KEY, b text)",
				"INSERT INTO oc_s VALUES (1, 'one')",
				"CREATE TABLE ocu_p5 (a integer PRIMARY KEY, b integer, c integer)",
				"INSERT INTO ocu_p5 VALUES (1, -1, 0)",
				"ALTER TABLE ocu_p5 ADD CONSTRAINT ocu_p5_ck CHECK (b > 0) NOT VALID",
				"CREATE TABLE ocu_r1 (id integer PRIMARY KEY, email text UNIQUE, bal integer CHECK (bal >= 0))",
				"INSERT INTO ocu_r1 VALUES (1, 'a@x', 3)",
				"CREATE TABLE ocu_p3 (a integer PRIMARY KEY, d integer UNIQUE)",
				"INSERT INTO ocu_p3 VALUES (1, 1), (2, 2)",
				"CREATE TABLE ocu_nn (a integer PRIMARY KEY, n integer NOT NULL)",
				"INSERT INTO ocu_nn VALUES (1, 1)",
				"CREATE TABLE ocu_p11 (id integer PRIMARY KEY, v integer)",
				"CREATE TABLE ocu_p11c (pid integer REFERENCES ocu_p11)",
				"INSERT INTO ocu_p11 VALUES (1, 0)",
				"INSERT INTO ocu_p11c VALUES (1)",
				"CREATE TABLE ocu_r3p (id integer PRIMARY KEY)",
				"CREATE TABLE ocu_r3 (id integer PRIMARY KEY, pid integer REFERENCES ocu_r3p (id))",
				"INSERT INTO ocu_r3p VALUES (1)",
				"INSERT INTO ocu_r3 VALUES (1, 1), (2, 1), (3, 1)",
			},
			sqls: []string{
				"INSERT INTO oc_u VALUES (4, 10) ON CONFLICT (a) DO NOTHING",
				"INSERT INTO oc_u VALUES (4, 10) ON CONFLICT (a) DO UPDATE SET n = 5",
				"INSERT INTO oc_u VALUES (1, 11, NULL) ON CONFLICT (a) DO NOTHING",
				"INSERT INTO oc_u VALUES (1, 11, NULL) ON CONFLICT DO NOTHING",
				"INSERT INTO oc_s VALUES (8, 'a'), (8, 'b') ON CONFLICT (a) DO UPDATE SET b = excluded.b",
				"INSERT INTO oc_s VALUES (1, 'x'), (1, 'y') ON CONFLICT (a) DO UPDATE SET b = excluded.b",
				"INSERT INTO ocu_p5 VALUES (1, 5, 0) ON CONFLICT (a) DO UPDATE SET c = 2",
				"INSERT INTO ocu_r1 VALUES (1, 'a@x', 5) ON CONFLICT (id) DO UPDATE SET bal = ocu_r1.bal - excluded.bal",
				"INSERT INTO ocu_p3 VALUES (1, 5) ON CONFLICT (a) DO UPDATE SET d = 2",
				"INSERT INTO ocu_p3 VALUES (1, 5) ON CONFLICT (a) DO UPDATE SET a = 2",
				"INSERT INTO ocu_nn VALUES (1, 2) ON CONFLICT (a) DO UPDATE SET n = NULL",
				"INSERT INTO ocu_p11 VALUES (1, 5) ON CONFLICT (id) DO UPDATE SET id = 6",
				"INSERT INTO ocu_r3 VALUES (3, 1), (4, 98) ON CONFLICT (id) DO UPDATE SET pid = 99",
				"INSERT INTO ocu_r3 VALUES (3, 1), (4, 98) ON CONFLICT (id) DO UPDATE SET pid = ocu_r3.pid",
				// The parameters of the SET list and the WHERE, which the replay binds in its Apply and in Updated.
				"INSERT INTO ocu_nn VALUES (1, 2) ON CONFLICT (a) DO UPDATE SET n = nullif(excluded.n, 2) WHERE ocu_nn.n > 0 AND ocu_nn.n < 7",
				"INSERT INTO ocu_r1 VALUES (1, 'a@x', 5) ON CONFLICT (id) DO UPDATE SET bal = ocu_r1.bal - 5 WHERE ocu_r1.email = 'a@x'",
			},
			after: []string{"SELECT a, b FROM oc_s ORDER BY a", "SELECT a, d, n FROM oc_u ORDER BY a", "SELECT a, b, c FROM ocu_p5",
				"SELECT id, bal FROM ocu_r1", "SELECT a, d FROM ocu_p3 ORDER BY a", "SELECT a, n FROM ocu_nn",
				"SELECT id FROM ocu_p11", "SELECT id, pid FROM ocu_r3 ORDER BY id"}},
	} {
		t.Run(g.name, func(t *testing.T) {
			lit, ext := open(t, nil), open(t, nil)
			for _, sql := range g.setup {
				mustRun(t, lit, sql)
				mustRun(t, ext, sql)
			}
			for _, sql := range g.sqls {
				_, err := run(lit, sql)
				if err == nil {
					t.Errorf("%s: no error with literals", sql)
					continue
				}
				if got, want := asPgError(runExtended(t, ext, sql)), asPgError(err); fmt.Sprintf("%+v", *got) != fmt.Sprintf("%+v", *want) {
					t.Errorf("%s:\n with parameters %+v\n  with literals %+v", sql, *got, *want)
				}
				if rows, rows2 := fmt.Sprint(mustRun(t, lit, g.after[0]).sets[0].rows), fmt.Sprint(mustRun(t, ext, g.after[0]).sets[0].rows); rows != rows2 {
					t.Errorf("%s: after the error %s with parameters, %s with literals", g.after[0], rows2, rows)
				}
			}
			for _, sql := range g.after {
				if got, want := fmt.Sprint(mustRun(t, ext, sql).sets[0].rows), fmt.Sprint(mustRun(t, lit, sql).sets[0].rows); got != want {
					t.Errorf("%s: %s with parameters, %s with literals", sql, got, want)
				}
			}
		})
	}
}

// replayExtended runs the lines of tests/golden/extended/name.sql that end in \bind ... \g as Parse, Bind and Execute,
// and the others as simple queries, and renders the answers as psql prints them, for comparison with the .out file.
func replayExtended(t *testing.T, name string) (got, want string) {
	t.Helper()
	dir := filepath.Join("..", "..", "tests", "golden", "extended")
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
	for _, line := range strings.Split(strings.TrimSuffix(string(sql), "\n"), "\n") {
		b.WriteString(line + "\n")
		query, args, bound := strings.Cut(line, ` \bind `)
		if !bound {
			if !strings.HasPrefix(line, "--") {
				b.WriteString(psqlOutput(t, s, line, false))
			}
			continue
		}
		fields := strings.Fields(strings.TrimSuffix(args, ` \g`))
		vals := make([]any, len(fields))
		for i, f := range fields {
			vals[i] = f
		}
		c := &capture{}
		ctx := context.Background()
		err := parse(s, "", query)
		if err == nil {
			err = bindTo(s, "", "", vals...)
		}
		if err == nil {
			_, err = s.Execute(ctx, "", 0, c)
		}
		if serr := s.Sync(ctx); serr != nil {
			t.Fatalf("%s: Sync: %v", line, serr)
		}
		sets := c.sets
		if err != nil && len(sets) > 0 && !sets[len(sets)-1].complete {
			sets = sets[:len(sets)-1]
		}
		for _, rs := range sets {
			b.WriteString(psqlTable(rs))
		}
		if err != nil {
			b.WriteString(psqlError(t, asPgError(err), query, false))
		}
	}
	return b.String(), string(out)
}

// TestGoldenExtendedDML: tests/golden/extended/dml as the session answers it, the \bind lines as Parse, Bind and Execute.
func TestGoldenExtendedDML(t *testing.T) {
	if got, want := replayExtended(t, "dml"); got != want {
		t.Fatalf("output differs from tests/golden/extended/dml.out at:\n%s", firstDiff(got, want))
	}
}
