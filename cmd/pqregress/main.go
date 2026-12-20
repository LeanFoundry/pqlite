// Command pqregress runs the vendored PostgreSQL regression files through psql
// against a pqlite_regress build and scores every file and every chunk.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// refusal is a baseline check or update that refuses: exit status 1.
type refusal string

func (e refusal) Error() string { return string(e) }

func main() {
	err := run(os.Args[1:])
	var ref refusal
	switch {
	case err == nil:
	case errors.As(err, &ref):
		fmt.Fprintln(os.Stderr, "pqregress:", err)
		os.Exit(1)
	default:
		fmt.Fprintln(os.Stderr, "pqregress:", err)
		os.Exit(2)
	}
}

func run(args []string) error {
	r := &runner{rows: map[string]sumRow{}}
	start := time.Now()
	fs := flag.NewFlagSet("pqregress", flag.ContinueOnError)
	group := fs.String("group", "", "schedule group `A` or `A-B` to run in this process (group 1 is test_setup and starts the run over)")
	fs.StringVar(&r.run, "run", "first", "name of the run directory under tests/results/regress")
	fs.StringVar(&r.test, "test", "", "run one `test` and its dependencies from the test_setup snapshot")
	fs.BoolVar(&r.check, "check-baseline", false, "compare the run with tests/regress/baseline.tsv")
	fs.BoolVar(&r.update, "update-baseline", false, "write the baseline from a complete run; refuses if a test falls")
	fs.DurationVar(&r.timeout, "timeout", 120*time.Second, "time limit of one test")
	fs.DurationVar(&r.budget, "group-budget", 9*time.Minute, "time limit of all tests in this process, builds and server start included")
	if err := fs.Parse(args); err != nil {
		return err
	}
	r.deadline = start.Add(r.budget)
	if *group == "" && r.test == "" && !r.check && !r.update {
		return errors.New("nothing to do: pass --group, --test, --check-baseline or --update-baseline")
	}
	if *group != "" && r.test != "" {
		return errors.New("--group and --test exclude each other")
	}
	var err error
	if r.root, err = repoRoot(); err != nil {
		return err
	}
	r.pgDir = filepath.Join(r.root, "tests", "regress", "pg18")
	r.setupFile = filepath.Join(r.pgDir, "sql", "test_setup.sql")
	r.bin, r.external = serverBin(r.root, os.Getenv("PQREGRESS_SERVER_BIN"))
	if r.external {
		readyTimeout = externalReadyTimeout
	}
	r.psql = filepath.Join(r.root, "tests", "bin", "psql")
	if r.sched, err = readSchedule(filepath.Join(r.pgDir, "parallel_schedule")); err != nil {
		return err
	}
	if r.deps, err = readDeps(filepath.Join(r.root, "tests", "regress", "deps.tsv")); err != nil {
		return err
	}
	if r.test != "" {
		r.run = "test"
	}
	r.runDir = filepath.Join(r.root, "tests", "results", "regress", r.run)

	switch {
	case *group != "":
		if r.lo, r.hi, err = parseGroups(*group, r.sched[len(r.sched)-1].Group); err != nil {
			return err
		}
		err = r.runGroups()
	case r.test != "":
		err = r.runOne()
	}
	if err != nil {
		return err
	}
	if r.check || r.update {
		return r.baselineCommand()
	}
	return nil
}

func parseGroups(s string, max int) (lo, hi int, err error) {
	a, b, two := strings.Cut(s, "-")
	if lo, err = strconv.Atoi(a); err != nil {
		return 0, 0, fmt.Errorf("--group %q: want A or A-B", s)
	}
	hi = lo
	if two {
		if hi, err = strconv.Atoi(b); err != nil {
			return 0, 0, fmt.Errorf("--group %q: want A or A-B", s)
		}
	}
	if lo < 1 || hi < lo || hi > max {
		return 0, 0, fmt.Errorf("--group %q: groups run from 1 to %d", s, max)
	}
	return lo, hi, nil
}

// repoRoot returns pqlite's root: the nearest directory above the working directory that holds cmd/pqregress. Inside
// sqlraft, go.mod is further up.
func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "cmd", "pqregress")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("cmd/pqregress not found above the working directory")
		}
		dir = parent
	}
}

// serverBin is the server binary and whether it is an external one: PQREGRESS_SERVER_BIN, if set, names a
// program that takes the commands of pqlite (initdb and serve) and replaces the build of cmd/pqlite.
func serverBin(root, env string) (bin string, external bool) {
	if env != "" {
		return env, true
	}
	return filepath.Join(root, "tests", "results", "regress", "bin", "pqlite"), false
}

// build builds the server binary, unless an external one is given.
func (r *runner) build() error {
	if r.external {
		fmt.Println("using", r.bin)
		return nil
	}
	fmt.Println("building", r.bin)
	return buildBinary(r.root, r.bin)
}

// runGroups runs schedule groups lo to hi on the run directory.
func (r *runner) runGroups() error {
	if r.lo > 1 {
		done, _ := os.ReadFile(filepath.Join(r.runDir, "done"))
		if strings.TrimSpace(string(done)) != strconv.Itoa(r.lo-1) {
			return fmt.Errorf("group %d needs group %d done in run %s: run `go run ./cmd/pqregress --run %s --group %d` first", r.lo, r.lo-1, r.run, r.run, r.lo-1)
		}
	}
	if err := r.build(); err != nil {
		return err
	}
	if r.lo == 1 {
		if err := os.RemoveAll(r.runDir); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Join(r.runDir, "results"), 0o755); err != nil {
			return err
		}
		if err := initdb(r.bin, r.dataDir()); err != nil {
			return err
		}
	} else {
		var err error
		if r.rows, err = readSummary(r.summaryPath()); err != nil {
			return err
		}
	}
	if err := r.startServer(); err != nil {
		return err
	}
	defer func() { r.srv.stop() }()
	for g := r.lo; g <= r.hi; g++ {
		var tests []string
		for _, e := range r.sched {
			if e.Group == g {
				tests = append(tests, e.Name)
			}
		}
		complete, err := r.runTests(tests)
		if err != nil {
			return err
		}
		if !complete {
			fmt.Printf("group %d: tests skipped for lack of group budget; done stays at %d\n", g, g-1)
			return nil
		}
		if g == 1 {
			if err := r.snapshot(g < r.hi); err != nil {
				return err
			}
		}
		if err := os.WriteFile(filepath.Join(r.runDir, "done"), []byte(strconv.Itoa(g)+"\n"), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// snapshot stops the server after group 1, saves the database and restarts the server if more groups follow.
func (r *runner) snapshot(restart bool) error {
	if s := r.rows["test_setup"].Status; s != "ok" {
		return fmt.Errorf("test_setup ended with status %s: no snapshot", s)
	}
	r.srv.stop()
	name, err := snapshotName(r.bin, r.setupFile)
	if err != nil {
		return err
	}
	if err := writeSnapshot(r.root, r.dataDir(), name); err != nil {
		return err
	}
	fmt.Println("snapshot", name)
	if restart {
		return r.startServer()
	}
	return nil
}

// runOne runs one test and its dependencies on a copy of the test_setup snapshot.
func (r *runner) runOne() error {
	if r.test == "test_setup" {
		return errors.New("test_setup runs with --group 1")
	}
	if !slices.ContainsFunc(r.sched, func(e schedEntry) bool { return e.Name == r.test }) {
		return fmt.Errorf("%s is not a scheduled test", r.test)
	}
	if err := r.build(); err != nil {
		return err
	}
	name, err := snapshotName(r.bin, r.setupFile)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(r.runDir); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(r.runDir, "results"), 0o755); err != nil {
		return err
	}
	if err := restoreSnapshot(r.root, r.dataDir(), name); err != nil {
		return err
	}
	if err := r.startServer(); err != nil {
		return err
	}
	defer func() { r.srv.stop() }()
	if _, err := r.runTests(append(depClosure(r.sched, r.deps, r.test), r.test)); err != nil {
		return err
	}
	if d, err := os.ReadFile(filepath.Join(r.runDir, r.test+".diff")); err == nil {
		fmt.Printf("\n%s", d)
	}
	for _, c := range r.lastChunks {
		if c[3] == "fail" || c[3] == "missing" {
			fmt.Println(strings.Join(c, "\t"))
		}
	}
	return nil
}

// baselineCommand checks the run against the baseline, or writes the baseline from it.
func (r *runner) baselineCommand() error {
	path := filepath.Join(r.root, "tests", "regress", "baseline.tsv")
	base, err := readBaseline(path)
	if err != nil {
		return err
	}
	rows, err := readSummary(r.summaryPath())
	if err != nil {
		return err
	}
	if r.update {
		next, err := baselineFrom(r.sched, rows)
		if err != nil {
			return refusal("update refused: " + err.Error())
		}
		// Tests that left the schedule drop out of the baseline.
		if bad := ratchet(inSchedule(base, r.sched), rows, true); len(bad) > 0 {
			return refusal("update refused, tests fall:\n" + strings.Join(bad, "\n"))
		}
		if err := writeBaseline(path, next); err != nil {
			return err
		}
		fmt.Printf("baseline written: %d tests\n", len(next))
		return nil
	}
	if bad := ratchet(base, rows, false); len(bad) > 0 {
		return refusal("baseline check failed:\n" + strings.Join(bad, "\n"))
	}
	fmt.Printf("baseline ok: %d tests\n", len(base))
	return nil
}
