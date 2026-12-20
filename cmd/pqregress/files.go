package main

import (
	"bufio"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
)

// reasons are the failure reason codes; the runner assigns EXPLAIN and UNTRIAGED only.
var reasons = []string{"EXPLAIN", "CASCADE", "LATER", "NOT_PLANNED", "BUG", "UNTRIAGED"}

type schedEntry struct {
	Name  string
	Group int // 1-based index of the "test:" line
}

// readSchedule returns the tests of a parallel_schedule in order.
func readSchedule(path string) ([]schedEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var res []schedEntry
	g := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		rest, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), "test:")
		if !ok {
			continue
		}
		g++
		for _, n := range strings.Fields(rest) {
			res = append(res, schedEntry{n, g})
		}
	}
	return res, sc.Err()
}

// readTSV returns the rows of a tab-separated file after checking its header.
// A missing file is an empty table when optional is set.
func readTSV(path string, header []string, optional bool) ([][]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if optional && os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if want := strings.Join(header, "\t"); lines[0] != want {
		return nil, fmt.Errorf("%s: header is %q, want %q", path, lines[0], want)
	}
	var rows [][]string
	for i, l := range lines[1:] {
		cols := strings.Split(l, "\t")
		if len(cols) != len(header) {
			return nil, fmt.Errorf("%s:%d: %d columns, want %d", path, i+2, len(cols), len(header))
		}
		rows = append(rows, cols)
	}
	return rows, nil
}

func writeTSV(path string, header []string, rows [][]string) error {
	var sb strings.Builder
	sb.WriteString(strings.Join(header, "\t") + "\n")
	for _, r := range rows {
		sb.WriteString(strings.Join(r, "\t") + "\n")
	}
	if err := os.WriteFile(path+".tmp", []byte(sb.String()), 0o644); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// readDeps returns the needs of each test in deps.tsv.
func readDeps(path string) (map[string][]string, error) {
	rows, err := readTSV(path, []string{"test", "needs"}, false)
	if err != nil {
		return nil, err
	}
	deps := map[string][]string{}
	for _, r := range rows {
		deps[r[0]] = strings.Split(r[1], ",")
	}
	return deps, nil
}

// depClosure returns the tests name needs, directly or not, in schedule order.
func depClosure(sched []schedEntry, deps map[string][]string, name string) []string {
	seen := map[string]bool{}
	var walk func(string)
	walk = func(n string) {
		for _, d := range deps[n] {
			if !seen[d] {
				seen[d] = true
				walk(d)
			}
		}
	}
	walk(name)
	var res []string
	for _, e := range sched {
		if seen[e.Name] && e.Name != "test_setup" {
			res = append(res, e.Name)
		}
	}
	return res
}

type baseRow struct {
	Test   string
	Chunks int
	Passed int
	Exact  bool
}

var baselineHeader = []string{"test", "chunks", "passed", "exact"}

func readBaseline(path string) ([]baseRow, error) {
	rows, err := readTSV(path, baselineHeader, false)
	if err != nil {
		return nil, err
	}
	var res []baseRow
	for _, r := range rows {
		c, err1 := strconv.Atoi(r[1])
		p, err2 := strconv.Atoi(r[2])
		if err1 != nil || err2 != nil || (r[3] != "yes" && r[3] != "no") {
			return nil, fmt.Errorf("%s: malformed row %q", path, strings.Join(r, "\t"))
		}
		res = append(res, baseRow{r[0], c, p, r[3] == "yes"})
	}
	return res, nil
}

func writeBaseline(path string, rows []baseRow) error {
	var out [][]string
	for _, r := range rows {
		out = append(out, []string{r.Test, strconv.Itoa(r.Chunks), strconv.Itoa(r.Passed), yesNo(r.Exact)})
	}
	return writeTSV(path, baselineHeader, out)
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// sumRow is a row of summary.tsv.
type sumRow struct {
	Test     string
	Status   string // ok, timeout, crashed, watchdog or error
	M1       bool
	Expected string
	Chunks   int
	Passed   int
	Reasons  [6]int // failing chunks per entry of reasons
	RSSKB    int64
	Seconds  float64
}

// summaryHeader: rss_kb is the server's VmHWM since its last start (a crash or timeout restarts it), not per test.
var summaryHeader = append(append([]string{"test", "status", "m1", "expected", "chunks", "passed"}, reasons...), "rss_kb", "seconds")

func (r sumRow) fields() []string {
	f := []string{r.Test, r.Status, yesNo(r.M1), r.Expected, strconv.Itoa(r.Chunks), strconv.Itoa(r.Passed)}
	for _, n := range r.Reasons {
		f = append(f, strconv.Itoa(n))
	}
	return append(f, strconv.FormatInt(r.RSSKB, 10), strconv.FormatFloat(r.Seconds, 'f', 1, 64))
}

func readSummary(path string) (map[string]sumRow, error) {
	rows, err := readTSV(path, summaryHeader, true)
	if err != nil {
		return nil, err
	}
	res := map[string]sumRow{}
	for _, f := range rows {
		r := sumRow{Test: f[0], Status: f[1], M1: f[2] == "yes", Expected: f[3]}
		var first error
		keep := func(e error) {
			if first == nil {
				first = e
			}
		}
		var e error
		r.Chunks, e = strconv.Atoi(f[4])
		keep(e)
		r.Passed, e = strconv.Atoi(f[5])
		keep(e)
		for i := range r.Reasons {
			r.Reasons[i], e = strconv.Atoi(f[6+i])
			keep(e)
		}
		r.RSSKB, e = strconv.ParseInt(f[12], 10, 64)
		keep(e)
		r.Seconds, e = strconv.ParseFloat(f[13], 64)
		keep(e)
		if first != nil {
			return nil, fmt.Errorf("%s: malformed row for %s: %v", path, f[0], first)
		}
		res[r.Test] = r
	}
	return res, nil
}

// writeSummary writes the rows of run in schedule order.
func writeSummary(path string, sched []schedEntry, run map[string]sumRow) error {
	var rows [][]string
	for _, e := range sched {
		if r, ok := run[e.Name]; ok {
			rows = append(rows, r.fields())
		}
	}
	return writeTSV(path, summaryHeader, rows)
}

// ratchet compares a run with the baseline and returns one line per
// regression: a test missing from the run, fewer passed chunks, a lost exact
// match and, unless chunksMayChange, another chunk count. With chunksMayChange
// a test whose chunk count changed skips the passed comparison but keeps exact.
func ratchet(base []baseRow, run map[string]sumRow, chunksMayChange bool) []string {
	var bad []string
	for _, b := range base {
		r, ok := run[b.Test]
		switch {
		case !ok:
			bad = append(bad, b.Test+": not in the run")
			continue
		case r.Chunks != b.Chunks && !chunksMayChange:
			bad = append(bad, fmt.Sprintf("%s: %d chunks, baseline has %d", b.Test, r.Chunks, b.Chunks))
		}
		if r.Passed < b.Passed && !(chunksMayChange && r.Chunks != b.Chunks) {
			bad = append(bad, fmt.Sprintf("%s: %d chunks pass, baseline has %d", b.Test, r.Passed, b.Passed))
		}
		if b.Exact && !r.M1 {
			bad = append(bad, b.Test+": no longer matches exactly")
		}
	}
	return bad
}

// inSchedule returns the rows of base whose test is in the schedule.
func inSchedule(base []baseRow, sched []schedEntry) []baseRow {
	var res []baseRow
	for _, b := range base {
		if slices.ContainsFunc(sched, func(e schedEntry) bool { return e.Name == b.Test }) {
			res = append(res, b)
		}
	}
	return res
}

// baselineFrom returns the baseline rows of a complete run, in schedule order.
func baselineFrom(sched []schedEntry, run map[string]sumRow) ([]baseRow, error) {
	var rows []baseRow
	var missing []string
	for _, e := range sched {
		r, ok := run[e.Name]
		if !ok {
			missing = append(missing, e.Name)
			continue
		}
		rows = append(rows, baseRow{e.Name, r.Chunks, r.Passed, r.M1})
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("the run has %d of %d tests; missing %s", len(rows), len(sched), strings.Join(missing[:min(len(missing), 5)], ", "))
	}
	return rows, nil
}

// readTriage returns the reasons recorded for the failing chunks of a test,
// keyed by "chunk hash". A missing file records none.
func readTriage(path string) (map[string]string, error) {
	rows, err := readTSV(path, []string{"chunk", "hash", "reason"}, true)
	if err != nil {
		return nil, err
	}
	res := map[string]string{}
	for _, r := range rows {
		if !slices.Contains(reasons, r[2]) {
			return nil, fmt.Errorf("%s: unknown reason %q", path, r[2])
		}
		res[r[0]+" "+r[1]] = r[2]
	}
	return res, nil
}
