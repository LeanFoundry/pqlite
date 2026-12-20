package wire

import (
	"bufio"
	"bytes"
	"io"
	"testing"
)

// pgproto3 reads ahead into its own buffer; the frame reader must stop it at
// the end of the message whose size the connection has already checked.
func TestFrameReaderStopsAtFrame(t *testing.T) {
	br := bufio.NewReader(bytes.NewReader([]byte("firstsecond")))
	fr := &frameReader{br: br, remain: 5}
	got, err := io.ReadAll(fr)
	if err != nil || string(got) != "first" {
		t.Fatalf("ReadAll = %q, %v; want first", got, err)
	}
	fr.remain = 6
	got, err = io.ReadAll(fr)
	if err != nil || string(got) != "second" {
		t.Fatalf("second ReadAll = %q, %v", got, err)
	}
}

func TestFrameReaderServesPacketFirst(t *testing.T) {
	br := bufio.NewReader(bytes.NewReader([]byte("later")))
	fr := &frameReader{br: br, pre: []byte("packet")}
	buf := make([]byte, 64)
	n, _ := fr.Read(buf)
	if string(buf[:n]) != "packet" {
		t.Fatalf("Read = %q", buf[:n])
	}
	if _, err := fr.Read(buf); err != io.EOF {
		t.Fatalf("Read past the packet: %v, want EOF", err)
	}
}
