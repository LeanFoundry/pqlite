package regress_test

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	pgTag    = "REL_18_7"
	pgCommit = "f5c41f6681c910b3f69951bf6fb97c6d74605d25"
	manifest = "MANIFEST.sha256"
)

// Tests run with the package directory (tests/regress) as working directory.
var (
	pg18Dir   = "pg18"
	vendorDir = filepath.Join("..", "..", "third_party", "postgres")
)

func TestParallelSchedule(t *testing.T) {
	names, group := scheduledTests(t)
	if len(names) != 235 {
		t.Errorf("got %d test names, want 235", len(names))
	}
	if groups := group[names[len(names)-1]]; groups != 29 {
		t.Errorf("got %d groups, want 29", groups)
	}
	for _, n := range names {
		for _, p := range []string{"sql/" + n + ".sql", "expected/" + n + ".out"} {
			if st, err := os.Stat(filepath.Join(pg18Dir, p)); err != nil || !st.Mode().IsRegular() {
				t.Errorf("missing %s for test %s", p, n)
			}
		}
	}
}

func TestVersionFile(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(vendorDir, "VERSION"))
	if err != nil {
		t.Fatal(err)
	}
	if want := pgTag + "\n" + pgCommit + "\n"; string(b) != want {
		t.Errorf("VERSION is %q, want %q", b, want)
	}
}

func TestManifests(t *testing.T) {
	for _, dir := range []string{pg18Dir, vendorDir} {
		checkManifest(t, dir)
	}
}

func checkManifest(t *testing.T, dir string) {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, manifest))
	if err != nil {
		t.Errorf("%s: %v", dir, err)
		return
	}
	defer f.Close()

	listed := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		sum, rel, ok := strings.Cut(line, "  ")
		if !ok {
			sum, rel, ok = strings.Cut(line, " *")
		}
		if !ok {
			t.Errorf("%s: malformed manifest line %q", dir, line)
			continue
		}
		listed[rel] = true
		got, err := fileSum(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			t.Errorf("%s: %v", dir, err)
			continue
		}
		if got != sum {
			t.Errorf("%s: checksum mismatch for %s", dir, rel)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}

	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == manifest {
			return nil
		}
		if !listed[rel] {
			t.Errorf("%s: %s is not in the manifest", dir, rel)
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
}

func fileSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func TestVendoredFiles(t *testing.T) {
	want := []string{
		"src/backend/catalog/system_functions.sql",
		"src/backend/catalog/system_views.sql",
		"src/backend/catalog/information_schema.sql",
		"src/backend/utils/errcodes.txt",
		"src/include/catalog/pg_proc.dat",
		"src/include/catalog/pg_type.dat",
		"src/include/catalog/pg_operator.dat",
		"src/include/catalog/pg_proc.h",
		"src/test/regress/regress.c",
		"COPYRIGHT",
	}
	for _, p := range want {
		if st, err := os.Stat(filepath.Join(vendorDir, filepath.FromSlash(p))); err != nil || !st.Mode().IsRegular() {
			t.Errorf("missing %s", p)
		}
	}
}

// scheduledTests returns the test names of parallel_schedule in order and
// the index of the schedule group each one runs in.
func scheduledTests(t *testing.T) (names []string, group map[string]int) {
	t.Helper()
	f, err := os.Open(filepath.Join(pg18Dir, "parallel_schedule"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	group = map[string]int{}
	g := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		rest, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), "test:")
		if !ok {
			continue
		}
		g++
		for _, n := range strings.Fields(rest) {
			if _, dup := group[n]; dup {
				t.Errorf("duplicate test name %q", n)
			}
			names = append(names, n)
			group[n] = g
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return names, group
}

// readTSV returns the rows of a tab-separated file after checking its header.
func readTSV(t *testing.T, name string, header []string) [][]string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if want := strings.Join(header, "\t"); lines[0] != want {
		t.Fatalf("%s: header is %q, want %q", name, lines[0], want)
	}
	var rows [][]string
	for i, l := range lines[1:] {
		cols := strings.Split(l, "\t")
		if len(cols) != len(header) {
			t.Errorf("%s:%d: %d columns, want %d", name, i+2, len(cols), len(header))
			continue
		}
		rows = append(rows, cols)
	}
	return rows
}

var (
	tierRe  = regexp.MustCompile(`^[ABX][1-9]$`)
	phaseRe = regexp.MustCompile(`^(P([0-9]|10)|not planned|deferred)$`)
)

func TestStatusFile(t *testing.T) {
	names, _ := scheduledTests(t)
	rows := readTSV(t, "status.tsv", []string{"test", "tier", "phase"})
	if len(rows) != len(names) {
		t.Errorf("status.tsv has %d rows, want %d", len(rows), len(names))
	}
	for i, r := range rows {
		if i < len(names) && r[0] != names[i] {
			t.Errorf("status.tsv row %d is %q, want %q (schedule order)", i+1, r[0], names[i])
		}
		if !tierRe.MatchString(r[1]) {
			t.Errorf("status.tsv: test %s has malformed tier %q", r[0], r[1])
		}
		if !phaseRe.MatchString(r[2]) {
			t.Errorf("status.tsv: test %s has malformed phase %q", r[0], r[2])
		}
	}
}

func TestBaselineFile(t *testing.T) {
	names, _ := scheduledTests(t)
	next := 0 // index in names after the previous row's test
	for _, r := range readTSV(t, "baseline.tsv", []string{"test", "chunks", "passed", "exact"}) {
		i := slices.Index(names[next:], r[0])
		if i < 0 {
			t.Errorf("baseline.tsv: test %q is not a scheduled test or is out of schedule order", r[0])
			continue
		}
		next += i + 1
		chunks, err1 := strconv.Atoi(r[1])
		passed, err2 := strconv.Atoi(r[2])
		if err1 != nil || err2 != nil || passed < 0 || passed > chunks {
			t.Errorf("baseline.tsv: test %s has chunks %q and passed %q, want 0 <= passed <= chunks", r[0], r[1], r[2])
		}
		if r[3] != "yes" && r[3] != "no" {
			t.Errorf("baseline.tsv: test %s has exact %q, want yes or no", r[0], r[3])
		}
	}
}

func TestDepsFile(t *testing.T) {
	_, group := scheduledTests(t)
	seen := map[string]bool{}
	for _, r := range readTSV(t, "deps.tsv", []string{"test", "needs"}) {
		g, ok := group[r[0]]
		if !ok {
			t.Errorf("deps.tsv: %s is not a scheduled test", r[0])
			continue
		}
		if seen[r[0]] {
			t.Errorf("deps.tsv: duplicate row for %s", r[0])
		}
		seen[r[0]] = true
		if r[1] == "" {
			t.Errorf("deps.tsv: %s has no dependencies", r[0])
			continue
		}
		for _, d := range strings.Split(r[1], ",") {
			dg, ok := group[d]
			switch {
			case !ok:
				t.Errorf("deps.tsv: %s needs %q, which is not a scheduled test", r[0], d)
			case d == "test_setup":
				t.Errorf("deps.tsv: %s lists test_setup, which every test needs implicitly", r[0])
			case dg >= g:
				t.Errorf("deps.tsv: %s (group %d) needs %s (group %d), which does not run in an earlier group", r[0], g, d, dg)
			}
		}
	}
}
