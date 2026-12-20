package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	user     = "postgres"
	database = "regression"
	dbFile   = "pqlite.db" // the database file in a data directory
)

var verdictNames = map[Verdict]string{Exact: "exact", Unordered: "unordered", Fail: "fail", Missing: "missing"}

// runner holds the options of one invocation and runs tests against one server on one run directory.
type runner struct {
	run, test       string // --run, --test
	lo, hi          int    // --group
	check, update   bool
	timeout, budget time.Duration
	deadline        time.Time // the group budget ends here

	root, pgDir, setupFile string // pgDir is tests/regress/pg18
	runDir, bin, psql      string
	external               bool // bin is PQREGRESS_SERVER_BIN, not built here
	sched                  []schedEntry
	deps                   map[string][]string

	srv        *server
	rows       map[string]sumRow
	lastChunks [][]string // the rows of T.chunks.tsv of the test scored last
}

func (r *runner) summaryPath() string { return filepath.Join(r.runDir, "summary.tsv") }
func (r *runner) dataDir() string     { return filepath.Join(r.runDir, "data") }

func (r *runner) startServer() error {
	s, err := startServer(r.bin, r.dataDir(), filepath.Join(r.runDir, "server.log"))
	if err != nil {
		return err
	}
	r.srv = s
	return nil
}

// restartServer replaces a dead or abandoned server on the same data directory.
func (r *runner) restartServer() error {
	r.srv.stop()
	return r.startServer()
}

// env is pg_regress's environment for the psql of one test.
func (r *runner) env(test string) []string {
	var env []string
	oldOpts := ""
	for _, e := range os.Environ() {
		switch {
		case strings.HasPrefix(e, "PGOPTIONS="):
			oldOpts = strings.TrimPrefix(e, "PGOPTIONS=")
		case strings.HasPrefix(e, "PG"), strings.HasPrefix(e, "LC_ALL="), strings.HasPrefix(e, "LANGUAGE="), strings.HasPrefix(e, "LC_MESSAGES="):
		default:
			env = append(env, e)
		}
	}
	return append(env,
		"PGHOST=127.0.0.1", fmt.Sprintf("PGPORT=%d", r.srv.port), "PGUSER="+user,
		"PGAPPNAME=pg_regress/"+test,
		"PGTZ=America/Los_Angeles", "PGDATESTYLE=Postgres, MDY",
		"PGOPTIONS="+oldOpts+" -c intervalstyle=postgres_verbose",
		"LC_MESSAGES=C",
		"PQLITE_PSQL_MERGE_STDERR=1",
		"PG_ABS_SRCDIR="+r.pgDir, "PG_ABS_BUILDDIR="+r.runDir,
		"PG_LIBDIR=/pqlite", "PG_DLSUFFIX=.so")
}

// runPsql runs sql/T.sql into results/T.out and returns the status: ok, error,
// timeout, crashed or watchdog, and the peak RSS of the server in KB. It restarts the server unless
// the status is ok or error.
func (r *runner) runPsql(test string, d time.Duration) (string, int64, error) {
	in, err := os.Open(filepath.Join(r.pgDir, "sql", test+".sql"))
	if err != nil {
		return "", 0, err
	}
	defer in.Close()
	out, err := os.Create(filepath.Join(r.runDir, "results", test+".out"))
	if err != nil {
		return "", 0, err
	}
	defer out.Close()
	cmd := exec.Command(r.psql, "-X", "-a", "-q", "-d", database, "-v", "HIDE_TABLEAM=on", "-v", "HIDE_TOAST_COMPRESSION=on")
	cmd.Env = r.env(test)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		return "", 0, err
	}
	var waitErr error
	done := make(chan struct{})
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()
	timer := time.NewTimer(d)
	defer timer.Stop()
	status := "ok"
	// psql in the container is PID 1 and ignores SIGTERM, so interrupt it.
	select {
	case <-done:
		if waitErr != nil {
			status = "error"
		}
	case <-timer.C:
		stopProcess(cmd.Process, syscall.SIGINT, done)
		status = "timeout"
	case <-r.srv.exited:
		stopProcess(cmd.Process, syscall.SIGINT, done)
	}
	rss := r.srv.hwmKB()
	if !r.srv.alive() {
		status = "crashed"
		if r.srv.wd.Exceeded() != 0 {
			status = "watchdog"
		}
	}
	if status != "ok" && status != "error" {
		// The server is dead or the client connection is lost: start clean on the same data.
		if err := r.restartServer(); err != nil {
			return status, rss, fmt.Errorf("restarting the server after %s in %s: %w", status, test, err)
		}
	}
	return status, rss, nil
}

// runTest runs one test and scores it. skipped is set when no group budget was left to run it.
func (r *runner) runTest(test string) (row sumRow, skipped bool, err error) {
	row = sumRow{Test: test, Status: "timeout"}
	start := time.Now()
	resPath := filepath.Join(r.runDir, "results", test+".out")
	os.Remove(resPath)
	d := min(r.timeout, time.Until(r.deadline))
	skipped = d <= 0
	if !skipped {
		// A server that died between tests must not be blamed on this one.
		if !r.srv.alive() {
			if err := r.restartServer(); err != nil {
				return row, false, fmt.Errorf("restarting the dead server before %s: %w", test, err)
			}
		}
		status, rss, err := r.runPsql(test, d)
		if err != nil {
			return row, false, err
		}
		row.Status, row.RSSKB = status, rss
	}
	row.Seconds = time.Since(start).Seconds()
	return row, skipped, r.score(&row)
}

// variants lists the expected files of a test: T.out, then T_0.out to T_9.out that exist.
func (r *runner) variants(test string) []string {
	names := []string{test + ".out"}
	for i := 0; i < 10; i++ {
		n := fmt.Sprintf("%s_%d.out", test, i)
		if _, err := os.Stat(filepath.Join(r.pgDir, "expected", n)); err == nil {
			names = append(names, n)
		}
	}
	return names
}

// score fills the verdict fields of row from results/T.out and writes T.chunks.tsv and T.diff.
func (r *runner) score(row *sumRow) error {
	test := row.Test
	sql, err := os.ReadFile(filepath.Join(r.pgDir, "sql", test+".sql"))
	if err != nil {
		return err
	}
	stmts := Split(sql)
	got, readErr := os.ReadFile(filepath.Join(r.runDir, "results", test+".out"))
	ran := readErr == nil // no output file: the test was skipped for lack of budget
	gotChunks := Align(stmts, got)
	row.Chunks = len(stmts)

	best := make([]Verdict, len(stmts))
	bestPass := -1
	if !ran {
		row.Expected = test + ".out"
		for i := range best {
			best[i] = Missing
		}
		bestPass = len(stmts) + 1
	}
	for _, v := range r.variants(test) {
		if !ran {
			break
		}
		want, err := os.ReadFile(filepath.Join(r.pgDir, "expected", v))
		if err != nil {
			return err
		}
		wantChunks := Align(stmts, want)
		verdicts := make([]Verdict, len(stmts))
		pass := 0
		for i, st := range stmts {
			verdicts[i] = Score(st, wantChunks[i], gotChunks[i])
			if verdicts[i] == Exact || verdicts[i] == Unordered {
				pass++
			}
		}
		if bytes.Equal(want, got) && !row.M1 {
			row.M1, row.Expected, best, bestPass = true, v, verdicts, len(stmts)+1
		}
		if pass > bestPass {
			row.Expected, best, bestPass = v, verdicts, pass
		}
	}
	row.Passed = 0
	triage, err := readTriage(filepath.Join(r.root, "tests", "regress", "triage", test+".tsv"))
	if err != nil {
		return err
	}
	var chunks [][]string
	for i, st := range stmts {
		v := best[i]
		reason := ""
		if v == Exact || v == Unordered {
			row.Passed++
		} else {
			reason = triage[fmt.Sprintf("%d %s", i+1, st.Hash)]
			switch {
			case st.Explain:
				reason = "EXPLAIN"
			case reason == "":
				reason = "UNTRIAGED"
			}
			for k, n := range reasons {
				if n == reason {
					row.Reasons[k]++
				}
			}
		}
		anchor := []rune(strings.ReplaceAll(strings.Join(st.Anchor, " "), "\t", " "))
		chunks = append(chunks, []string{fmt.Sprint(i + 1), fmt.Sprint(st.Line), st.Hash, verdictNames[v], reason, yesNo(st.Explain), string(anchor[:min(60, len(anchor))])})
	}
	r.lastChunks = chunks
	err = writeTSV(filepath.Join(r.runDir, test+".chunks.tsv"), []string{"chunk", "line", "hash", "verdict", "reason", "explain", "anchor60"}, chunks)
	if err != nil {
		return err
	}
	diffPath := filepath.Join(r.runDir, test+".diff")
	os.Remove(diffPath)
	if row.M1 || !ran {
		return nil
	}
	rel := func(p string) string { s, _ := filepath.Rel(r.root, p); return s }
	cmd := exec.Command("diff", "-U3", rel(filepath.Join(r.pgDir, "expected", row.Expected)), rel(filepath.Join(r.runDir, "results", test+".out")))
	cmd.Dir = r.root
	d, err := cmd.Output() // exit status 1 means the files differ
	if ee, ok := err.(*exec.ExitError); err != nil && !(ok && ee.ExitCode() == 1) {
		return fmt.Errorf("diff %s: %w", test, err)
	}
	return os.WriteFile(diffPath, d, 0o644)
}

// runTests runs the tests in order and updates summary.tsv after each. complete is
// false if a test was skipped for lack of group budget.
func (r *runner) runTests(tests []string) (complete bool, err error) {
	complete = true
	for _, t := range tests {
		row, skipped, err := r.runTest(t)
		if err != nil {
			return false, err
		}
		complete = complete && !skipped
		r.rows[t] = row
		if err := writeSummary(r.summaryPath(), r.sched, r.rows); err != nil {
			return false, err
		}
		fmt.Printf("%-28s %-8s m1=%-3s %5d/%-5d %7.1fs rss=%dMB\n", t, row.Status, yesNo(row.M1), row.Passed, row.Chunks, row.Seconds, row.RSSKB>>10)
	}
	return complete, nil
}
