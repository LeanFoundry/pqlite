package stream

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"math/rand"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/internal/repl/wire"
	"github.com/LeanFoundry/pqlite/replication/engine"
)

// segmentSample is one entry of every kind of the log: a Raft command, an internal operation and a change of each
// engine.ChangeKind, at indexes first, first+1, ...
func segmentSample(t *testing.T, first uint64) []segmentEntry {
	t.Helper()
	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	changes := []engine.Change{
		{Kind: engine.NoChange},
		{Kind: engine.Changeset, Data: []byte("changeset bytes")},
		{Kind: engine.Statements, Stmts: []engine.Statement{{SQL: "INSERT INTO t VALUES (?, ?, ?, ?, ?)", Args: []any{int64(1), 2.5, "three", []byte{4}, nil}}}},
		{Kind: engine.Segments, Segs: []engine.Segment{{Changeset: []byte("cs"), DDL: "CREATE TABLE u (a)", Args: []any{"x"}}}, Extra: []byte("notify")},
	}
	var data [][]byte
	var kinds []byte
	data, kinds = append(data, wire.EncodeCommand(at, []byte("command"))), append(kinds, wire.KindCommand)
	data, kinds = append(data, wire.EncodeInternal(at, []byte(`{"op":"x"}`))), append(kinds, wire.KindInternal)
	for _, c := range changes {
		b, err := wire.EncodeChange(at, "pg", c)
		if err != nil {
			t.Fatal(err)
		}
		data, kinds = append(data, b), append(kinds, wire.KindChange)
	}
	var out []segmentEntry
	for i, d := range data {
		out = append(out, segmentEntry{Index: first + uint64(i), At: at.Add(time.Duration(i) * time.Second), Kind: kinds[i], Data: d})
	}
	return out
}

func sampleHeader(entries []segmentEntry) segmentHeader {
	return segmentHeader{ClusterID: "cluster-1", Database: "pg", First: entries[0].Index, Last: entries[len(entries)-1].Index}
}

// A segment decodes to what was encoded: the header, every entry's index, time, kind and bytes, and the bytes decode
// as the log entries they were.
func TestSegmentRoundTrip(t *testing.T) {
	entries := segmentSample(t, 41)
	h := sampleHeader(entries)
	enc, err := encodeSegment(h, entries)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeSegment(enc)
	if err != nil {
		t.Fatal(err)
	}
	if got.segmentHeader != h || len(got.Entries) != len(entries) {
		t.Fatalf("header %+v with %d entries, want %+v with %d", got.segmentHeader, len(got.Entries), h, len(entries))
	}
	for i, e := range got.Entries {
		w := entries[i]
		if e.Index != w.Index || !e.At.Equal(w.At) || e.Kind != w.Kind || !bytes.Equal(e.Data, w.Data) {
			t.Fatalf("entry %d: %+v, want %+v", i, e, w)
		}
		d, err := wire.Decode(e.Data)
		if err != nil || d.Kind != e.Kind {
			t.Fatalf("entry %d does not decode as a log entry of kind %d: %+v, %v", i, e.Kind, d, err)
		}
	}
	d, err := wire.Decode(got.Entries[5].Data)
	if err != nil || d.Change.Kind != engine.Segments || !reflect.DeepEqual(d.Change.Segs[0].Args, []any{"x"}) {
		t.Fatalf("the Segments change came back as %+v, %v", d.Change, err)
	}
	if _, err := encodeSegment(segmentHeader{First: 1, Last: 9}, entries); err == nil {
		t.Fatal("a header that does not match the entries was encoded")
	}
	gap := append([]segmentEntry{}, entries...)
	gap[2].Index++
	if _, err := encodeSegment(sampleHeader(gap), gap); err == nil {
		t.Fatal("entries with a gap were encoded")
	}
}

// reseal fixes the SHA-256 trailer of raw after a change to the bytes before it, so that only the field under test
// fails.
func reseal(raw []byte) []byte {
	sum := sha256.Sum256(raw[:len(raw)-sha256.Size])
	copy(raw[len(raw)-sha256.Size:], sum[:])
	return raw
}

// One flipped bit fails the decode wherever it is: in the compressed object, in the header, in an entry's change
// (the CRC-32C), in an entry's length, and in the trailer.
func TestSegmentRejectsFlippedBit(t *testing.T) {
	entries := segmentSample(t, 1)
	h := sampleHeader(entries)
	raw, err := marshalSegment(h, entries)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unmarshalSegment(raw); err != nil {
		t.Fatal(err)
	}
	firstEntry := len(segmentMagic) + 1 + 1 + len(h.ClusterID) + 1 + len(h.Database) + 16
	cases := map[string]struct {
		at     int
		resign bool // the SHA-256 is made right again, so a check of the field itself has to catch it
	}{
		"magic":          {0, true},
		"header first":   {firstEntry - 9, true},
		"header cluster": {len(segmentMagic) + 2, false},
		"entry index":    {firstEntry + 1, true},
		"entry length":   {firstEntry + 8 + 8 + 1 + 3, true},
		"entry crc":      {firstEntry + 8 + 8 + 1 + 4, true},
		"entry change":   {firstEntry + 8 + 8 + 1 + 4 + 4 + 3, true},
		"trailer":        {len(raw) - 1, false},
	}
	for name, c := range cases {
		bad := bytes.Clone(raw)
		bad[c.at] ^= 1
		if c.resign {
			reseal(bad)
		}
		if _, err := unmarshalSegment(bad); !errors.Is(err, errSegment) {
			t.Errorf("%s: flipped bit at %d: err %v, want an errSegment", name, c.at, err)
		}
		// The same bytes, compressed, fail too.
		if _, err := decodeSegment(zstdEncoder().EncodeAll(bad, nil)); !errors.Is(err, errSegment) {
			t.Errorf("%s: compressed: err %v, want an errSegment", name, err)
		}
	}
	enc := zstdEncoder().EncodeAll(raw, nil)
	for _, at := range []int{0, len(enc) / 2, len(enc) - 1} {
		bad := bytes.Clone(enc)
		bad[at] ^= 1
		if _, err := decodeSegment(bad); !errors.Is(err, errSegment) {
			t.Errorf("flipped bit at %d of the compressed object: err %v, want an errSegment", at, err)
		}
	}
}

// A segment cut short fails at every length, in the compressed object and in the bytes inside it.
func TestSegmentRejectsTruncated(t *testing.T) {
	entries := segmentSample(t, 7)
	raw, err := marshalSegment(sampleHeader(entries), entries)
	if err != nil {
		t.Fatal(err)
	}
	for n := 0; n < len(raw); n++ {
		if _, err := unmarshalSegment(raw[:n]); err == nil {
			t.Fatalf("%d of %d bytes decode", n, len(raw))
		}
	}
	// A cut that keeps a right trailer: the entries stop early, and the header's last index says so.
	cut := bytes.Clone(raw[:len(raw)-sha256.Size-10])
	cut = append(cut, make([]byte, sha256.Size)...)
	if _, err := unmarshalSegment(reseal(cut)); !errors.Is(err, errSegment) {
		t.Fatalf("entries cut in the middle of one with a right SHA-256: %v", err)
	}
	enc := zstdEncoder().EncodeAll(raw, nil)
	for _, n := range []int{0, 1, len(enc) / 2, len(enc) - 1} {
		if _, err := decodeSegment(enc[:n]); !errors.Is(err, errSegment) {
			t.Fatalf("%d of %d compressed bytes: err %v", n, len(enc), err)
		}
	}
}

// The compressor keeps one encoder and not one per CPU: each holds a window of 8 MiB, and pqlite's memory limit leaves
// the Go heap 56 MiB by default, so eight of them make the collector run all the time. The test runs in a process of
// its own.
func TestSegmentEncoderMemory(t *testing.T) {
	if inPQLiteChild(t) {
		return
	}
	runtime.GOMAXPROCS(8)
	data := make([]byte, 2<<20)
	rand.New(rand.NewSource(1)).Read(data)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for i := range uint64(16) {
		if _, err := encodeSegment(segmentHeader{First: i + 1, Last: i + 1}, []segmentEntry{{Index: i + 1, Data: data}}); err != nil {
			t.Fatal(err)
		}
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	if held := (int64(after.HeapAlloc) - int64(before.HeapAlloc)) >> 20; held > 16 {
		t.Fatalf("the compressor holds %d MiB after 16 segments, want at most 16", held)
	}
}
