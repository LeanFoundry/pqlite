package harness

import (
	"net"
	"os"
	"strconv"
	"testing"
)

func TestFreePort(t *testing.T) {
	port, err := FreePort()
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatalf("listen on returned port %d: %v", port, err)
	}
	l.Close()
}

func TestReadRSSAndHWM(t *testing.T) {
	rss, err := ReadRSS(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if rss <= 0 || rss >= 1<<30 {
		t.Fatalf("RSS %d outside (0, 1 GiB)", rss)
	}
	hwm, err := ReadHWM(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if hwm < rss {
		t.Fatalf("HWM %d < RSS %d", hwm, rss)
	}
}

func TestReadMissingPID(t *testing.T) {
	// Linux pid_max is at most 1<<22, so this PID cannot exist.
	const pid = 1 << 30
	if _, err := ReadRSS(pid); err == nil {
		t.Error("ReadRSS: want error for missing PID")
	}
	if _, err := ReadHWM(pid); err == nil {
		t.Error("ReadHWM: want error for missing PID")
	}
}
