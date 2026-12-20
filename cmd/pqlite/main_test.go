package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestMain lets the test binary run as the program: with PQLITE_TEST_MAIN set it runs main().
func TestMain(m *testing.M) {
	if os.Getenv("PQLITE_TEST_MAIN") != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

// main passes the arguments, its version variable (0.0.0-dev without -ldflags) and the exit code of cli.Main on.
func TestMainRunsCLI(t *testing.T) {
	run := func(args ...string) (string, int) {
		cmd := exec.Command(os.Args[0], args...)
		cmd.Env = append(os.Environ(), "PQLITE_TEST_MAIN=1")
		out, err := cmd.Output()
		if ee, ok := err.(*exec.ExitError); ok {
			return string(out), ee.ExitCode()
		}
		if err != nil {
			t.Fatal(err)
		}
		return string(out), 0
	}
	if out, code := run("version"); code != 0 || !strings.HasPrefix(out, "pqlite 0.0.0-dev (PostgreSQL 18.7 compatible)") {
		t.Errorf("version: exit %d, stdout %q", code, out)
	}
	if _, code := run("bogus"); code != 2 {
		t.Errorf("bogus: exit %d, want 2", code)
	}
}
