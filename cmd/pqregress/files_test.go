package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBaselineCheck(t *testing.T) {
	base := []baseRow{{"a", 10, 8, true}, {"b", 5, 2, false}, {"c", 3, 0, false}}
	run := func(a, b, c sumRow) map[string]sumRow {
		a.Test, b.Test, c.Test = "a", "b", "c"
		return map[string]sumRow{"a": a, "b": b, "c": c}
	}
	same := run(sumRow{Chunks: 10, Passed: 8, M1: true}, sumRow{Chunks: 5, Passed: 2}, sumRow{Chunks: 3})
	cases := []struct {
		name       string
		run        map[string]sumRow
		mayChange  bool
		wantSubstr []string
	}{
		{"unchanged", same, false, nil},
		{"rises", run(sumRow{Chunks: 10, Passed: 10, M1: true}, sumRow{Chunks: 5, Passed: 5, M1: true}, sumRow{Chunks: 3}), false, nil},
		{"passed falls", run(sumRow{Chunks: 10, Passed: 7, M1: true}, sumRow{Chunks: 5, Passed: 2}, sumRow{Chunks: 3}), false, []string{"a: 7 chunks pass, baseline has 8"}},
		{"exact lost", run(sumRow{Chunks: 10, Passed: 8}, sumRow{Chunks: 5, Passed: 2}, sumRow{Chunks: 3}), false, []string{"a: no longer matches exactly"}},
		{"chunks change refuses a check", run(sumRow{Chunks: 11, Passed: 8, M1: true}, sumRow{Chunks: 5, Passed: 2}, sumRow{Chunks: 3}), false, []string{"a: 11 chunks, baseline has 10"}},
		{"chunks change passes an update", run(sumRow{Chunks: 11, Passed: 8, M1: true}, sumRow{Chunks: 5, Passed: 2}, sumRow{Chunks: 3}), true, nil},
		{"update skips passed when chunks changed", run(sumRow{Chunks: 12, Passed: 1, M1: true}, sumRow{Chunks: 5, Passed: 2}, sumRow{Chunks: 3}), true, nil},
		{"update keeps exact when chunks changed", run(sumRow{Chunks: 12, Passed: 12}, sumRow{Chunks: 5, Passed: 2}, sumRow{Chunks: 3}), true, []string{"a: no longer matches exactly"}},
		{"update still ratchets passed with equal chunks", run(sumRow{Chunks: 10, Passed: 7, M1: true}, sumRow{Chunks: 5, Passed: 2}, sumRow{Chunks: 3}), true, []string{"a: 7 chunks pass, baseline has 8"}},
		{"test missing", map[string]sumRow{"a": same["a"], "b": same["b"]}, false, []string{"c: not in the run"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ratchet(base, c.run, c.mayChange)
			if len(got) != len(c.wantSubstr) {
				t.Fatalf("got %q, want %q", got, c.wantSubstr)
			}
			for i, w := range c.wantSubstr {
				if got[i] != w {
					t.Errorf("got %q, want %q", got[i], w)
				}
			}
		})
	}
}

func TestBaselineFrom(t *testing.T) {
	sched := []schedEntry{{"x", 1}, {"y", 2}}
	rows, err := baselineFrom(sched, map[string]sumRow{"y": {Test: "y", Chunks: 4, Passed: 3, M1: true}, "x": {Test: "x", Chunks: 2}})
	if err != nil || !slices.Equal(rows, []baseRow{{"x", 2, 0, false}, {"y", 4, 3, true}}) {
		t.Errorf("got %v, %v", rows, err)
	}
	if _, err := baselineFrom(sched, map[string]sumRow{"x": {Test: "x"}}); err == nil || !strings.Contains(err.Error(), "missing y") {
		t.Errorf("incomplete run: got %v", err)
	}
	path := filepath.Join(t.TempDir(), "baseline.tsv")
	if err := writeBaseline(path, rows); err != nil {
		t.Fatal(err)
	}
	if back, err := readBaseline(path); err != nil || !slices.Equal(back, rows) {
		t.Errorf("round trip: got %v, %v", back, err)
	}
}

func TestInSchedule(t *testing.T) {
	base := []baseRow{{"a", 1, 1, true}, {"gone", 2, 2, true}, {"b", 3, 0, false}}
	got := inSchedule(base, []schedEntry{{"a", 1}, {"b", 2}})
	if !slices.Equal(got, []baseRow{base[0], base[2]}) {
		t.Errorf("got %v", got)
	}
}

func TestSummaryRoundTrip(t *testing.T) {
	sched := []schedEntry{{"x", 1}, {"y", 2}}
	in := map[string]sumRow{
		"y": {Test: "y", Status: "timeout", Expected: "y_1.out", Chunks: 9, Passed: 3, Reasons: [6]int{1, 0, 0, 0, 0, 5}, RSSKB: 4096, Seconds: 1.5},
		"x": {Test: "x", Status: "ok", M1: true, Expected: "x.out", Chunks: 2, Passed: 2},
	}
	path := filepath.Join(t.TempDir(), "summary.tsv")
	if err := writeSummary(path, sched, in); err != nil {
		t.Fatal(err)
	}
	out, err := readSummary(path)
	if err != nil || out["x"] != in["x"] || out["y"] != in["y"] {
		t.Errorf("got %v, %v", out, err)
	}
}

func TestDepClosureAndGroups(t *testing.T) {
	sched := []schedEntry{{"test_setup", 1}, {"a", 2}, {"b", 2}, {"c", 3}, {"d", 3}}
	deps := map[string][]string{"d": {"c", "a"}, "c": {"b"}}
	if got := depClosure(sched, deps, "d"); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("closure of d: %v", got)
	}
	if got := depClosure(sched, deps, "a"); got != nil {
		t.Errorf("closure of a: %v", got)
	}
	for s, want := range map[string][2]int{"3": {3, 3}, "2-29": {2, 29}} {
		if lo, hi, err := parseGroups(s, 29); err != nil || [2]int{lo, hi} != want {
			t.Errorf("parseGroups(%q) = %d, %d, %v", s, lo, hi, err)
		}
	}
	for _, s := range []string{"0", "30", "5-3", "x", "1-y"} {
		if _, _, err := parseGroups(s, 29); err == nil {
			t.Errorf("parseGroups(%q) succeeded", s)
		}
	}
}

func TestServerBin(t *testing.T) {
	bin, ext := serverBin("/repo", "")
	if bin != filepath.Join("/repo", "tests", "results", "regress", "bin", "pqlite") || ext {
		t.Errorf("no env: %q, %v; want the built binary", bin, ext)
	}
	bin, ext = serverBin("/repo", "/x/stand-in")
	if bin != "/x/stand-in" || !ext {
		t.Errorf("env set: %q, %v; want /x/stand-in, external", bin, ext)
	}
	r := &runner{bin: bin, external: ext, root: "/nonexistent"}
	if err := r.build(); err != nil {
		t.Errorf("build with an external binary: %v", err)
	}
}

// repoRoot finds pqlite's own root, also inside sqlraft, whose go.mod is further up.
func TestRepoRoot(t *testing.T) {
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if root != want {
		t.Fatalf("repoRoot %s, want %s", root, want)
	}
}
