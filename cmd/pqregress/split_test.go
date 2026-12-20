package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestSplitCases(t *testing.T) {
	// want entries are "line:N:anchor lines joined by |"
	cases := []struct {
		name, sql string
		want      []string
	}{
		{"simple", "select 1;\n\nselect 2\n;\n", []string{"1:1:select 1;", "3:1:select 2|;"}},
		{"comments lead", "-- c\n\n/* x */\nselect 1; -- t\n", []string{"4:1:select 1; -- t"}},
		{"semicolon in quotes", "select 'a;b', \"c;d\", E'e\\';f';\n", []string{"1:1:select 'a;b', \"c;d\", E'e\\';f';"}},
		{"doubled quote", "select 'it''s; ok';\n", []string{"1:1:select 'it''s; ok';"}},
		{"backslash in plain string", "select 'a\\';\n", []string{"1:1:select 'a\\';"}},
		{"dollar quote", "do $x$ begin; $y$ ; $x$;\nselect $$;$$;\n", []string{"1:1:do $x$ begin; $y$ ; $x$;", "2:1:select $$;$$;"}},
		{"multiline dollar quote keeps blank lines", "select $$a\n\nb;$$;\n", []string{"1:1:select $$a||b;$$;"}},
		{"nested comment", "select /* a /* b; */ c; */ 1;\nselect /* x\n;\n*/ 2;\n", []string{"1:1:select /* a /* b; */ c; */ 1;", "2:1:select /* x|;|*/ 2;"}},
		{"parens", "select (1;\n2);\n", []string{"1:1:select (1;|2);"}},
		{"begin atomic", "create function f() returns int\nbegin atomic\n  select 1;\n  select case when true then 1 end;\nend;\nselect 2;\n",
			[]string{"1:1:create function f() returns int|begin atomic|  select 1;|  select case when true then 1 end;|end;", "6:1:select 2;"}},
		{"begin outside function", "begin;\nselect 1;\nend;\n", []string{"1:1:begin;", "2:1:select 1;", "3:1:end;"}},
		{"two statements on a line", "select 1; select 2;\nselect 3; select 4\n from t;\n", []string{"1:2:select 1; select 2;", "2:1:select 3; select 4", "3:1: from t;"}},
		{"backslash semicolon", "select 1 \\; select 2;\nselect 3;\n", []string{"1:1:select 1 \\; select 2;", "2:1:select 3;"}},
		{"gset", "select 1 as x \\gset\n\\echo :x\nselect :'x';\n", []string{"1:1:select 1 as x \\gset", "2:1:\\echo :x", "3:1:select :'x';"}},
		{"variable quotes", "copy t to :'f' csv;\nselect :\"v\", 'a'::text;\n", []string{"1:1:copy t to :'f' csv;", "2:1:select :\"v\", 'a'::text;"}},
		{"if", "\\if :x\n  select 1;\n\\else\n  select 2;\n\\endif\n", []string{"1:1:\\if :x", "2:1:  select 1;", "3:1:\\else", "4:1:  select 2;", "5:1:\\endif"}},
		{"backslash args are not lexed", "\\echo it's; \"\nselect 1;\n", []string{"1:1:\\echo it's; \"", "2:1:select 1;"}},
		{"copy data", "copy t from stdin;\n1\n\n-- x;\n\\.\nselect 1;\n", []string{"1:1:copy t from stdin;", "6:1:select 1;"}},
		{"copy data with a column list", "COPY t(a, b) FROM STDIN (format csv);\nselect;\n\\.\nselect 2;\n", []string{"1:1:COPY t(a, b) FROM STDIN (format csv);", "4:1:select 2;"}},
		{"copy to stdout has no data", "copy t to stdout;\nselect 1;\n", []string{"1:1:copy t to stdout;", "2:1:select 1;"}},
		{"copy data ends only on a bare terminator", "copy t from stdin;\nfoo\\.\n\\.foo\n\\.\nselect 1;\n", []string{"1:1:copy t from stdin;", "5:1:select 1;"}},
		{"backslash copy", "\\copy t from stdin csv\n1\n\\.\n\\copy t to stdout\nselect 1;\n", []string{"1:1:\\copy t from stdin csv", "4:1:\\copy t to stdout", "5:1:select 1;"}},
		{"unterminated last statement", "select 1;\nselect 2\n", []string{"1:1:select 1;", "2:1:select 2"}},
		{"trailing comment only", "select 1;\n-- end\n", []string{"1:1:select 1;"}},
		{"whitespace line is echoed inside a statement", "select 1\n  \n\n;\n", []string{"1:1:select 1|  |;"}},
		{"standard_conforming_strings off", "set standard_conforming_strings = off;\nselect 'a\\';\n';\nreset standard_conforming_strings;\nselect 'b\\';\n",
			[]string{"1:1:set standard_conforming_strings = off;", "2:1:select 'a\\';|';", "4:1:reset standard_conforming_strings;", "5:1:select 'b\\';"}},
		{"explain and order by", "EXPLAIN (costs off) select 1;\nselect a from t order by a;\n", []string{"1:1:EXPLAIN (costs off) select 1;", "2:1:select a from t order by a;"}},
		{"lexer state survives a statement end", "select 1; select $$\na; b\n$$;\nselect 2;\n", []string{"1:1:select 1; select $$", "2:1:a; b|$$;", "4:1:select 2;"}},
		{"comment opened after a statement end", "select 1; /* c\n;\n*/ select 2;\n", []string{"1:1:select 1; /* c", "3:1:*/ select 2;"}},
		{"begin atomic with if", "create function silly(int) returns int\nbegin atomic select $1;\n\\if false\nend\n\\endif\n;\nend;\nselect 2;\n",
			[]string{"1:1:create function silly(int) returns int|begin atomic select $1;|\\if false", "4:1:end|\\endif", "6:1:;|end;", "8:1:select 2;"}},
		{"copy after a backslash semicolon", "select 1 \\;\ncopy t from stdin \\;\nselect 2;\n1\n\\.\nselect 3;\n", []string{"1:1:select 1 \\;|copy t from stdin \\;|select 2;", "6:1:select 3;"}},
		{"copy after a statement ended by a backslash command", "copy t from stdin \\g\n1\n\\.\nselect 3;\n", []string{"1:1:copy t from stdin \\g", "4:1:select 3;"}},
		{"set echo is case sensitive", "\\set echo none\nselect 1;\n\\set ECHO none\nselect 2;\n\\set ECHO all\nselect 3;\n",
			[]string{"1:1:\\set echo none", "2:1:select 1;", "3:1:\\set ECHO none", "6:1:select 3;"}},
		{"last standard_conforming_strings wins", "set standard_conforming_strings = off; set standard_conforming_strings = on;\nselect 'a\\';\n", []string{"1:2:set standard_conforming_strings = off; set standard_conforming_strings = on;", "2:1:select 'a\\';"}},
		{"standard_conforming_strings only from a statement", "select 'set standard_conforming_strings = off'; -- reset all\nselect 'a\\';\n", []string{"1:1:select 'set standard_conforming_strings = off'; -- reset all", "2:1:select 'a\\';"}},
		{"standard_conforming_strings to default", "set standard_conforming_strings to off;\nset local standard_conforming_strings to default;\nselect 'a\\';\n", []string{"1:1:set standard_conforming_strings to off;", "2:1:set local standard_conforming_strings to default;", "3:1:select 'a\\';"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			for _, s := range Split([]byte(c.sql)) {
				got = append(got, fmt.Sprintf("%d:%d:%s", s.Line, s.N, strings.Join(s.Anchor, "|")))
			}
			if c.want != nil && !slices.Equal(got, c.want) {
				t.Errorf("got  %q\nwant %q", got, c.want)
			}
		})
	}
	st := Split([]byte("EXPLAIN (costs off) select 1;\nselect a from t order by a;\nselect sum(a) over (order by a) from t;\nselect 'order by';\n"))
	for i, want := range [][2]bool{{true, false}, {false, true}, {false, false}, {false, false}} {
		if st[i].Explain != want[0] || st[i].Ordered != want[1] {
			t.Errorf("stmt %d: Explain=%v Ordered=%v, want %v", i, st[i].Explain, st[i].Ordered, want)
		}
	}
	if h := Split([]byte("select 1;"))[0].Hash; !regexp.MustCompile(`^[0-9a-f]{12}$`).MatchString(h) {
		t.Errorf("hash %q is not 12 hex digits", h)
	}
}

func TestAlignBasics(t *testing.T) {
	stmts := Split([]byte("-- one\nselect 1;\n\n-- two\nselect 2;\nselect 3;\n"))
	out := "-- one\nselect 1;\n a \n---\n 1\n(1 row)\n\n-- two\nselect 2;\nERROR:  boom\n"
	got := Align(stmts, []byte(out))
	if len(got) != 3 || !got[0].Found || !got[1].Found || got[2].Found {
		t.Fatalf("found flags wrong: %+v", got)
	}
	if want := []string{" a ", "---", " 1", "(1 row)", ""}; !slices.Equal(got[0].Out, want) {
		t.Errorf("chunk 0 out %q, want %q", got[0].Out, want)
	}
	if want := []string{"ERROR:  boom"}; !slices.Equal(got[1].Out, want) {
		t.Errorf("chunk 1 out %q, want %q", got[1].Out, want)
	}
}

func TestAlignEdgeCases(t *testing.T) {
	stmts := Split([]byte("select 1;\nselect 2;\nselect 3;\n"))
	found := func(cs []Chunk) string {
		var b strings.Builder
		for _, c := range cs {
			b.WriteString(map[bool]string{true: "y", false: "n"}[c.Found])
		}
		return b.String()
	}
	t.Run("chunk missing in the middle", func(t *testing.T) {
		got := Align(stmts, []byte("select 1;\nx\nselect 3;\ny\n"))
		if f := found(got); f != "yny" || !slices.Equal(got[0].Out, []string{"x"}) || !slices.Equal(got[2].Out, []string{"y"}) {
			t.Errorf("found %s, out %q %q", f, got[0].Out, got[2].Out)
		}
	})
	t.Run("truncated output", func(t *testing.T) {
		got := Align(stmts, []byte("select 1;\nx\nselect 2;"))
		if f := found(got); f != "yyn" || !slices.Equal(got[0].Out, []string{"x"}) || len(got[1].Out) != 0 {
			t.Errorf("found %s, out %q %q", f, got[0].Out, got[1].Out)
		}
	})
	t.Run("empty output", func(t *testing.T) {
		if f := found(Align(stmts, nil)); f != "nnn" {
			t.Errorf("found %s", f)
		}
	})
	t.Run("anchor text inside earlier output", func(t *testing.T) {
		// The first match wins; the same script gives the same split of the
		// output in the expected and the actual file, so scores stay comparable.
		st := Split([]byte("\\qecho select 2;\nselect 2;\nselect 3;\n"))
		got := Align(st, []byte("\\qecho select 2;\nselect 2;\nselect 2;\n ?column? \nselect 3;\n"))
		if f := found(got); f != "yyy" || !slices.Equal(got[0].Out, []string(nil)) || !slices.Equal(got[1].Out, []string{"select 2;", " ?column? "}) {
			t.Errorf("found %s, out %q %q", f, got[0].Out, got[1].Out)
		}
	})
	t.Run("echo -n suffix match only after echo -n", func(t *testing.T) {
		st := Split([]byte("\\echo -n a\nselect 1;\n"))
		if f := found(Align(st, []byte("\\echo -n a\nax\nselect 1;\n"))); f != "yy" {
			t.Errorf("found %s", f)
		}
		got := Align(st, []byte("\\echo -n a\nxselect 1;\n"))
		if f := found(got); f != "yy" || !slices.Equal(got[0].Out, []string{"x"}) {
			t.Errorf("after echo -n: found %s out %q", f, got[0].Out)
		}
		st = Split([]byte("\\echo a\nselect 1;\n"))
		if f := found(Align(st, []byte("\\echo a\nxselect 1;\n"))); f != "yn" {
			t.Errorf("after echo: found %s", f)
		}
	})
}

// The pg18 directory is relative to this package: tests run in cmd/pqregress.
const pg18 = "../../tests/regress/pg18"

func scheduled(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(pg18, "parallel_schedule"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, l := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(l), "test:"); ok {
			names = append(names, strings.Fields(rest)...)
		}
	}
	return names
}

var quitRe = regexp.MustCompile(`^\s*\\q(uit)?\b`)

func TestSplitAlignsAll235(t *testing.T) {
	names := scheduled(t)
	if len(names) != 235 {
		t.Fatalf("schedule has %d tests, want 235", len(names))
	}
	var chunks, stmts, explain, variants, bad int
	for _, name := range names {
		sql, err := os.ReadFile(filepath.Join(pg18, "sql", name+".sql"))
		if err != nil {
			t.Fatal(err)
		}
		split := Split(sql)
		chunks += len(split)
		for _, s := range split {
			if !strings.HasPrefix(strings.TrimSpace(s.Anchor[0]), `\`) { // SQL statements, not bare psql commands
				stmts += s.N
			}
			if s.Explain {
				explain++
			}
		}
		files, _ := filepath.Glob(filepath.Join(pg18, "expected", name+"_[0-9].out"))
		files = append(files, filepath.Join(pg18, "expected", name+".out"))
		for _, f := range files {
			out, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			variants++
			quit := false // a \quit chunk was found; a missing chunk after it is expected
			for i, c := range Align(split, out) {
				if !c.Found {
					if !quit {
						bad++
						t.Errorf("%s: chunk %d (line %d) not found: %q", filepath.Base(f), i+1, split[i].Line, strings.Join(split[i].Anchor, "\n"))
					}
					break
				}
				quit = quitRe.MatchString(split[i].Anchor[0])
			}
			if name == "copy" && f == filepath.Join(pg18, "expected", "copy.out") { // U1: psql -a echoes no COPY data
				checked := false
				for i, s := range split {
					if s.Anchor[0] == "copy copytest3 from stdin csv header;" {
						checked = true
						if c := Align(split, out)[i]; !c.Found || len(c.Out) != 0 {
							t.Errorf("copy.out: output after %q is %q, want none", s.Anchor[0], c.Out)
						}
					}
				}
				if !checked {
					t.Error("copy.sql has no copytest3 chunk")
				}
			}
		}
	}
	t.Logf("tests=%d variants=%d chunks=%d statements=%d explain=%d failing variants=%d", len(names), variants, chunks, stmts, explain, bad)
	within := func(what string, got, want int) {
		if d := got - want; d*100 > want*3 || -d*100 > want*3 {
			t.Errorf("%s = %d, want within 3%% of %d", what, got, want)
		}
	}
	within("statements", stmts, 51100)
	within("explain", explain, 2195)
}

func TestScoreVerdicts(t *testing.T) {
	found := func(lines ...string) Chunk { return Chunk{Found: true, Out: lines} }
	table := []string{" a ", "---", " 1", " 2", "(2 rows)", ""}
	rows := []string{" a ", "---", " 2", " 1", "(2 rows)", ""}
	otherHeader := []string{" b ", "---", " 2", " 1", "(2 rows)", ""}
	oneRow := []string{" a ", "---", " 1", "(1 row)", ""}
	order := Stmt{Ordered: true}
	for _, c := range []struct {
		name      string
		st        Stmt
		want, got Chunk
		verdict   Verdict
	}{
		{"equal", Stmt{}, found(table...), found(table...), Exact},
		{"equal empty", Stmt{}, found(), found(), Exact},
		{"both missing", Stmt{}, Chunk{}, Chunk{}, Exact},
		{"got missing", Stmt{}, found(table...), Chunk{}, Missing},
		{"want missing", Stmt{}, Chunk{}, found(table...), Missing},
		{"reordered rows", Stmt{}, found(table...), found(rows...), Unordered},
		{"reordered rows with ORDER BY", order, found(table...), found(rows...), Fail},
		{"other header", Stmt{}, found(table...), found(otherHeader...), Fail},
		{"other rows", Stmt{}, found(table...), found(oneRow...), Fail},
		{"error text differs", Stmt{}, found("ERROR:  a"), found("ERROR:  b"), Fail},
		{"no separator", Stmt{}, found("x", "y"), found("y", "x"), Fail},
		{"empty against rows", Stmt{}, found(), found(table...), Fail},
		{"separator on another line", Stmt{}, found("note", " a ", "---", " 1"), found(" a ", "---", " 1"), Fail},
		{"explain is not reordered", Stmt{Explain: true}, found(table...), found(rows...), Fail},
		{"backslash d is not reordered", Stmt{Anchor: []string{`\dt`}}, found(table...), found(rows...), Fail},
		{"multi-line rows sort as one", Stmt{}, found(" a ", "---", " x+", " y", " z", "(2 rows)"), found(" a ", "---", " z", " x+", " y", "(2 rows)"), Unordered},
		{"multi-line rows are not split", Stmt{}, found(" a ", "---", " x+", " y", " z", "(2 rows)"), found(" a ", "---", " y", " x+", " z", "(2 rows)"), Fail},
		{"composite separator", Stmt{}, found("a | b", "--+--", "1 | 2", "3 | 4"), found("a | b", "--+--", "3 | 4", "1 | 2"), Unordered},
	} {
		if got := Score(c.st, c.want, c.got); got != c.verdict {
			t.Errorf("%s: verdict %d, want %d", c.name, got, c.verdict)
		}
	}
}
