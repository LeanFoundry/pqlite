package stream

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"math/rand"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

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

// segment is a decoded segment.
type segment struct {
	segmentHeader
	Entries []segmentEntry
}

// marshalSegment is the bytes inside a segment.
func marshalSegment(h segmentHeader, entries []segmentEntry) ([]byte, error) {
	var b bytes.Buffer
	w, err := newSegmentWriter(&b, h)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if err := w.add(e); err != nil {
			return nil, err
		}
	}
	err = w.close()
	return b.Bytes(), err
}

// compress compresses raw as writeSegment does.
func compress(raw []byte) []byte {
	var b bytes.Buffer
	enc := zstdEncoders.Get().(*zstd.Encoder)
	defer zstdEncoders.Put(enc)
	enc.Reset(&b)
	enc.Write(raw)
	enc.Close()
	return b.Bytes()
}

func encodeSegment(h segmentHeader, entries []segmentEntry) ([]byte, error) {
	raw, err := marshalSegment(h, entries)
	if err != nil {
		return nil, err
	}
	return compress(raw), nil
}

func decodeSegment(data []byte) (s segment, err error) {
	r, closeSegment, err := openSegment(bytes.NewReader(data))
	if err != nil {
		return s, err
	}
	defer closeSegment()
	return readAll(r)
}

func unmarshalSegment(raw []byte) (s segment, err error) {
	r, err := newSegmentReader(bytes.NewReader(raw))
	if err != nil {
		return s, err
	}
	return readAll(r)
}

func readAll(r *segmentReader) (segment, error) {
	s := segment{segmentHeader: r.segmentHeader}
	for {
		e, err := r.entry()
		if err == io.EOF {
			return s, nil
		}
		if err != nil {
			return segment{}, err
		}
		s.Entries = append(s.Entries, e)
	}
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
	// Segments that were compressed in one go, as before 2026-12-29, decode, and that code decodes the ones of today.
	raw, err := marshalSegment(h, entries)
	if err != nil {
		t.Fatal(err)
	}
	e, _ := zstd.NewWriter(nil)
	if old, err := decodeSegment(e.EncodeAll(raw, nil)); err != nil || !reflect.DeepEqual(old, got) {
		t.Fatalf("a segment compressed in one go: %+v, %v", old, err)
	}
	d2, _ := zstd.NewReader(nil)
	if b, err := d2.DecodeAll(enc, nil); err != nil || !bytes.Equal(b, raw) {
		t.Fatalf("decompressing in one go: %v", err)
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
		if _, err := decodeSegment(compress(bad)); !errors.Is(err, errSegment) {
			t.Errorf("%s: compressed: err %v, want an errSegment", name, err)
		}
	}
	enc := compress(raw)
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
	enc := compress(raw)
	for _, n := range []int{0, 1, len(enc) / 2, len(enc) - 1} {
		if _, err := decodeSegment(enc[:n]); !errors.Is(err, errSegment) {
			t.Fatalf("%d of %d compressed bytes: err %v", n, len(enc), err)
		}
	}
}

// A compressor holds little more than its window of 8 MiB: pqlite's memory limit leaves the Go heap 56 MiB by default.
// Without the lower memory option it holds 18 MiB. The test uses one compressor, as the pool makes another when the
// goroutine moves to another CPU, and runs in a process of its own.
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
	enc := zstdEncoders.Get().(*zstd.Encoder)
	for range 16 {
		enc.Reset(io.Discard)
		if _, err := enc.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := enc.Close(); err != nil {
			t.Fatal(err)
		}
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(enc)
	runtime.KeepAlive(data)
	if held := (int64(after.HeapAlloc) - int64(before.HeapAlloc)) >> 20; held > 16 {
		t.Fatalf("the compressor holds %d MiB after 16 segments, want at most 16", held)
	}
}
