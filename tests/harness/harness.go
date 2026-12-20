// Package harness holds helpers shared by the QA suites under tests/.
package harness

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
)

// FreePort returns a TCP port on 127.0.0.1 that was free when the call ran.
func FreePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// ReadRSS returns the resident set size of pid in bytes.
func ReadRSS(pid int) (int64, error) { return readStatusKB(pid, "VmRSS") }

// ReadAnon returns the anonymous resident memory of pid in bytes: RSS without the file-backed pages
// of the binary, which the kernel keeps or drops on its own.
func ReadAnon(pid int) (int64, error) { return readStatusKB(pid, "RssAnon") }

// ReadHWM returns the peak resident set size of pid in bytes.
func ReadHWM(pid int) (int64, error) { return readStatusKB(pid, "VmHWM") }

func readStatusKB(pid int, field string) (int64, error) {
	f, err := os.Open("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		rest, ok := strings.CutPrefix(sc.Text(), field+":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) != 2 || fields[1] != "kB" {
			return 0, fmt.Errorf("pid %d: unexpected %s line %q", pid, field, sc.Text())
		}
		kb, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("pid %d: %s: %w", pid, field, err)
		}
		return kb << 10, nil
	}
	if err := sc.Err(); err != nil {
		return 0, err
	}
	return 0, fmt.Errorf("pid %d: no %s in status", pid, field)
}
