package stream

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

// Every frame type survives a write and a read, and several frames read back one after the other from one stream.
// A frame that is too big, of a type that does not exist, cut short, with a bad version or with bytes after its
// body is an error, and a writer refuses what a reader would refuse.
func TestStreamFrames(t *testing.T) {
	t.Run("round trip", streamFramesRoundTrip)
	t.Run("rejected", streamFramesRejected)
}

func streamFramesRoundTrip(t *testing.T) {
	sum := [32]byte{1, 2, 3, 31: 9}
	frames := []streamFrame{
		&helloFrame{Version: streamVersion, StreamID: strings.Repeat("ab", 16), Applied: 1<<40 + 7},
		&helloFrame{Version: streamVersion},
		&ackFrame{Applied: 42},
		&startFrame{StreamID: "s", From: 9},
		&baseFrame{StreamID: "s", Index: 12, Size: 1 << 33, SHA256: sum, Reason: "stream_changed"},
		&chunkFrame{Data: bytes.Repeat([]byte{0xAB}, streamChunkSize)},
		&chunkFrame{Data: []byte{}},
		&changesFrame{Changes: []streamChange{{Idx: 5, Data: []byte("a")}, {Idx: 6, Data: []byte{}}, {Idx: 7, Data: bytes.Repeat([]byte{1}, 1000)}}},
		&changesFrame{Changes: []streamChange{{Idx: 8, Data: bytes.Repeat([]byte{2}, 5<<20)}}}, // one big change alone
		&keepaliveFrame{Applied: 77, UnixNanos: -5},
		&errorFrame{Code: "not_primary", Message: "this node is a replica"},
	}
	var buf bytes.Buffer
	for _, f := range frames {
		if err := writeStreamFrame(&buf, f); err != nil {
			t.Fatalf("write %T: %v", f, err)
		}
	}
	for _, want := range frames {
		got, err := readStreamFrame(&buf)
		if err != nil {
			t.Fatalf("read %T: %v", want, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("read back %#v, want %#v", got, want)
		}
	}
	if _, err := readStreamFrame(&buf); err != io.EOF {
		t.Fatalf("read at the end of the stream: %v, want io.EOF", err)
	}

	// The type bytes and layout are the protocol's: Ack is 'A', a u32 length of 8 and the index.
	buf.Reset()
	writeStreamFrame(&buf, &ackFrame{Applied: 258})
	if want := []byte{'A', 0, 0, 0, 8, 0, 0, 0, 0, 0, 0, 1, 2}; !bytes.Equal(buf.Bytes(), want) {
		t.Fatalf("Ack on the wire: % x, want % x", buf.Bytes(), want)
	}
}

func streamFramesRejected(t *testing.T) {
	header := func(typ byte, n uint32) []byte {
		return binary.BigEndian.AppendUint32([]byte{typ}, n)
	}
	read := func(b []byte) error {
		_, err := readStreamFrame(bytes.NewReader(b))
		return err
	}
	hello := func(version byte) []byte {
		p := []byte{version, 0}
		p = binary.BigEndian.AppendUint64(p, 3)
		return append(header('H', uint32(len(p))), p...)
	}

	if err := read(header('A', maxStreamFrame+1)); err == nil || !strings.Contains(err.Error(), "too big") {
		t.Errorf("oversize frame: %v, want too big", err)
	}
	if err := read(header('?', 0)); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Errorf("unknown type: %v, want unknown", err)
	}
	if err := read(hello(1)); err != nil {
		t.Errorf("good hello: %v", err)
	}
	if err := read(hello(2)); err == nil || !strings.Contains(err.Error(), "version 2") || !errors.Is(err, errStreamVersion) {
		t.Errorf("hello version 2: %v, want a version error", err)
	}
	var full bytes.Buffer
	writeStreamFrame(&full, &baseFrame{StreamID: "s", Index: 1, Size: 2, Reason: "new"})
	for _, cut := range []int{0, 3, 5, full.Len() - 1} {
		if err := read(full.Bytes()[:cut]); err == nil {
			t.Errorf("a base frame cut to %d bytes of %d reads without an error", cut, full.Len())
		}
	}
	// A body that ends before its fields do, however long the header says it is.
	if err := read(append(header('S', 3), 5, 'a', 'b')); err == nil || !strings.Contains(err.Error(), "truncated") {
		t.Errorf("start frame with a string that runs past its body: %v, want truncated", err)
	}
	if err := read(append(header('A', 9), make([]byte, 9)...)); err == nil || !strings.Contains(err.Error(), "trailing") {
		t.Errorf("ack frame with a byte left: %v, want trailing", err)
	}
	// More than 256 changes, and more than 4 MiB in more than one change.
	var many changesFrame
	for i := 0; i < maxStreamChanges+1; i++ {
		many.Changes = append(many.Changes, streamChange{Idx: uint64(i + 1)})
	}
	var out bytes.Buffer
	if err := writeStreamFrame(&out, &many); err == nil {
		t.Error("a Changes frame of 257 changes is written")
	}
	big := &changesFrame{Changes: []streamChange{{Idx: 1, Data: make([]byte, 3<<20)}, {Idx: 2, Data: make([]byte, 2<<20)}}}
	if err := writeStreamFrame(&out, big); err == nil {
		t.Error("a Changes frame of 5 MiB in two changes is written")
	}
	if err := writeStreamFrame(&out, &chunkFrame{Data: make([]byte, streamChunkSize+1)}); err == nil {
		t.Error("a chunk over 1 MiB is written")
	}
	if err := writeStreamFrame(&out, &helloFrame{Version: 2}); err == nil {
		t.Error("a hello of version 2 is written")
	}
	if out.Len() != 0 {
		t.Errorf("a refused frame wrote %d bytes", out.Len())
	}
	// A Changes frame on the wire that breaks the limits is refused as well.
	p := binary.AppendUvarint(nil, 2)
	for i, n := range []int{3 << 20, 2 << 20} {
		p = binary.BigEndian.AppendUint64(p, uint64(i+1))
		p = binary.AppendUvarint(p, uint64(n))
		p = append(p, make([]byte, n)...)
	}
	if err := read(append(header('X', uint32(len(p))), p...)); err == nil || !strings.Contains(err.Error(), "too many bytes") {
		t.Errorf("Changes of two changes over 4 MiB: %v, want too many bytes", err)
	}
}

// A payload cut at any byte is truncated, whatever the frame type: no field reads past the end of its body.
func TestStreamFrameTruncatedPayload(t *testing.T) {
	frames := []streamFrame{
		&helloFrame{Version: streamVersion, StreamID: "stream", Applied: 3},
		&ackFrame{Applied: 4},
		&startFrame{StreamID: "stream", From: 5},
		&baseFrame{StreamID: "stream", Index: 6, Size: 7, Reason: "new"},
		&changesFrame{Changes: []streamChange{{Idx: 1, Data: []byte("abc")}, {Idx: 2, Data: []byte("de")}}},
		&keepaliveFrame{Applied: 8, UnixNanos: 9},
		&errorFrame{Code: "c", Message: "m"},
	}
	for _, f := range frames {
		payload, err := f.appendPayload(nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := decodeStreamFrame(f.frameType(), payload); err != nil {
			t.Fatalf("%T: %v", f, err)
		}
		for cut := 0; cut < len(payload); cut++ {
			if _, err := decodeStreamFrame(f.frameType(), payload[:cut]); !errors.Is(err, errStreamTruncated) {
				t.Errorf("%T cut to %d of %d bytes: %v, want errStreamTruncated", f, cut, len(payload), err)
			}
		}
	}
}
