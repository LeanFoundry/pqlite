package harness

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"
)

// TestHelperProcess is the child of startHelper, not a test. It touches
// HELPER_MB megabytes, prints "ready", then waits HELPER_HOLD.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("HARNESS_HELPER") != "1" {
		t.Skip("child process of the watchdog tests")
	}
	var mb int
	hold, _ := time.ParseDuration(os.Getenv("HELPER_HOLD"))
	if _, err := fmt.Sscan(os.Getenv("HELPER_MB"), &mb); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, mb<<20)
	for i := range buf {
		buf[i] = 1
	}
	os.Stdout.WriteString("ready\n")
	time.Sleep(hold)
	if buf[len(buf)-1] != 1 {
		t.Fatal("unreachable")
	}
}

// startHelper starts a child that holds mb megabytes of touched memory for
// hold, and returns once the memory is resident.
func startHelper(t *testing.T, mb string, hold string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(), "HARNESS_HELPER=1", "HELPER_MB="+mb, "HELPER_HOLD="+hold, "GOMEMLIMIT=256MiB")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "ready\n" {
		t.Fatalf("helper did not report ready: %q %v", line, err)
	}
	return cmd
}

func TestWatchdogKillsAboveLimit(t *testing.T) {
	cmd := startHelper(t, "64", "30s")
	killed := make(chan int64, 1)
	w := StartWatchdog(cmd.Process.Pid, 32<<20, 20*time.Millisecond, func(rss int64) {
		cmd.Process.Kill()
		killed <- rss
	})
	defer w.Stop()
	select {
	case rss := <-killed:
		if rss <= 32<<20 {
			t.Errorf("onExceed called with RSS %d, not above the limit", rss)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watchdog did not fire")
	}
	if got := w.Exceeded(); got <= 32<<20 {
		t.Errorf("Exceeded() = %d, want above the limit", got)
	}
	if w.Peak() < w.Exceeded() {
		t.Errorf("Peak() %d < Exceeded() %d", w.Peak(), w.Exceeded())
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("child still running after the watchdog fired")
	}
}

func TestWatchdogQuietBelowLimit(t *testing.T) {
	cmd := startHelper(t, "16", "30s")
	called := make(chan int64, 1)
	w := StartWatchdog(cmd.Process.Pid, 512<<20, 20*time.Millisecond, func(rss int64) { called <- rss })
	time.Sleep(300 * time.Millisecond)
	w.Stop()
	select {
	case rss := <-called:
		t.Fatalf("onExceed called with RSS %d below the limit", rss)
	default:
	}
	if w.Exceeded() != 0 {
		t.Errorf("Exceeded() = %d, want 0", w.Exceeded())
	}
	if w.Peak() < 16<<20 {
		t.Errorf("Peak() = %d, want at least the 16 MB the child touched", w.Peak())
	}
}

func TestWatchdogStopsWhenProcessExits(t *testing.T) {
	cmd := startHelper(t, "1", "0s")
	cmd.Wait()
	w := StartWatchdog(cmd.Process.Pid, 1<<20, 20*time.Millisecond, func(int64) {
		t.Error("onExceed called for an exited process")
	})
	stopped := make(chan struct{})
	go func() { w.Stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return")
	}
}
