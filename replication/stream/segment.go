package stream

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"
	"math"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"
)

// A segment is one object of the S3 stream: the change log rows first..last of a database, in order. It is zstd
// compressed as a whole. The bytes inside are
//
//	"SQRS" | u8 version | str cluster id | str database | u64 first | u64 last
//	per entry: u64 index | i64 commit time (unix nanoseconds) | u8 kind | u32 length | u32 CRC-32C | change
//	[32]byte SHA-256 of everything before it
//
// where a str is a uvarint length and the bytes, numbers are big endian, and a change is the bytes of the log row,
// which the Raft log carries as the data of an entry (internal/wire). The kind is that entry's kind. The indexes run
// from first to last without a gap.
const (
	segmentMagic   = "SQRS"
	segmentVersion = 1
	// segmentMaxWindow bounds the memory that decompressing a segment takes: the compressor's window is 8 MiB.
	segmentMaxWindow = 64 << 20
)

var crcTable = crc32.MakeTable(crc32.Castagnoli)

// errSegment is wrapped by every error about the bytes of a segment.
var errSegment = errors.New("stream: s3 stream segment")

// segmentHeader is what a segment says of itself.
type segmentHeader struct {
	ClusterID string
	Database  string
	First     uint64
	Last      uint64
}

// segmentEntry is one change of a segment.
type segmentEntry struct {
	Index uint64
	At    time.Time
	Kind  byte
	Data  []byte
}

// zstdEncoders are the compressors: each holds a window of 8 MiB, so an upload takes one that an earlier one left, and
// the collector frees those that no one uses.
var zstdEncoders = sync.Pool{New: func() any {
	// Concurrency 1: by default there is one encoder per CPU, and each keeps a window.
	e, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithLowerEncoderMem(true))
	if err != nil {
		panic(err) // only an invalid option fails
	}
	return e
}}

// segmentWriter writes the bytes inside a segment to w, one entry at a time.
type segmentWriter struct {
	w          io.Writer // the segment and its sum
	out        io.Writer
	sum        hash.Hash
	next, last uint64
}

// newSegmentWriter writes the header h; the entries h.First..h.Last must follow.
func newSegmentWriter(out io.Writer, h segmentHeader) (*segmentWriter, error) {
	if h.First == 0 || h.First > h.Last {
		return nil, fmt.Errorf("%w: the header has the range %d..%d", errSegment, h.First, h.Last)
	}
	w := &segmentWriter{out: out, sum: sha256.New(), next: h.First, last: h.Last}
	w.w = io.MultiWriter(out, w.sum)
	b := append([]byte(segmentMagic), segmentVersion)
	b = binary.AppendUvarint(b, uint64(len(h.ClusterID)))
	b = append(b, h.ClusterID...)
	b = binary.AppendUvarint(b, uint64(len(h.Database)))
	b = append(b, h.Database...)
	b = binary.BigEndian.AppendUint64(b, h.First)
	b = binary.BigEndian.AppendUint64(b, h.Last)
	_, err := w.w.Write(b)
	return w, err
}

// add writes the next entry. It does not keep e.Data.
func (w *segmentWriter) add(e segmentEntry) error {
	if e.Index != w.next || e.Index > w.last {
		return fmt.Errorf("%w: entry %d where %d is next, up to %d", errSegment, e.Index, w.next, w.last)
	}
	if uint64(len(e.Data)) > 1<<32-1 {
		return fmt.Errorf("%w: entry %d is %d bytes", errSegment, e.Index, len(e.Data))
	}
	w.next++
	b := make([]byte, 0, 25)
	b = binary.BigEndian.AppendUint64(b, e.Index)
	b = binary.BigEndian.AppendUint64(b, uint64(e.At.UnixNano()))
	b = append(b, e.Kind)
	b = binary.BigEndian.AppendUint32(b, uint32(len(e.Data)))
	b = binary.BigEndian.AppendUint32(b, crc32.Checksum(e.Data, crcTable))
	if _, err := w.w.Write(b); err != nil {
		return err
	}
	_, err := w.w.Write(e.Data)
	return err
}

// close writes the trailer, once every entry of the header's range is in.
func (w *segmentWriter) close() error {
	if w.next != w.last+1 {
		return fmt.Errorf("%w: the entries end at %d, the header says %d", errSegment, w.next-1, w.last)
	}
	_, err := w.out.Write(w.sum.Sum(nil))
	return err
}

// segmentReader reads the bytes inside a segment, one entry at a time, and keeps the first error.
type segmentReader struct {
	segmentHeader
	r    *bufio.Reader
	sum  hash.Hash
	next uint64 // the index that the next entry must have
	err  error
}

// openSegment reads the header of the compressed segment in r. The caller closes the reader.
func openSegment(r io.Reader) (*segmentReader, func(), error) {
	zr, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true), zstd.WithDecoderMaxWindow(segmentMaxWindow))
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", errSegment, err)
	}
	sr, err := newSegmentReader(zr)
	if err != nil {
		zr.Close()
		return nil, nil, err
	}
	return sr, zr.Close, nil
}

// newSegmentReader is openSegment after the decompression.
func newSegmentReader(raw io.Reader) (*segmentReader, error) {
	r := &segmentReader{r: bufio.NewReader(raw), sum: sha256.New()}
	magic, v := r.take(uint64(len(segmentMagic))), r.take(1)
	if r.err == nil && string(magic) != segmentMagic {
		return nil, fmt.Errorf("%w: bad magic", errSegment)
	}
	if r.err == nil && v[0] != segmentVersion {
		return nil, fmt.Errorf("%w: version %d is not supported", errSegment, v[0])
	}
	r.ClusterID, r.Database = r.str(), r.str()
	r.First, r.Last = r.u64(), r.u64()
	if r.err == nil && (r.First == 0 || r.First > r.Last) {
		r.err = fmt.Errorf("%w: the header has the range %d..%d", errSegment, r.First, r.Last)
	}
	r.next = r.First
	return r, r.err
}

// entry returns the next entry, whose CRC-32C and index are right, and io.EOF after the last one once the SHA-256 of
// the segment is right too: an entry's other fields are only sure then.
func (r *segmentReader) entry() (segmentEntry, error) {
	if r.err != nil {
		return segmentEntry{}, r.err
	}
	if r.next > r.Last {
		r.err = r.trailer()
		return segmentEntry{}, r.err
	}
	var e segmentEntry
	e.Index = r.u64()
	e.At = time.Unix(0, int64(r.u64())).UTC()
	if k := r.take(1); r.err == nil {
		e.Kind = k[0]
	}
	n, sum := r.u32(), r.u32()
	if r.err == nil && e.Index != r.next {
		r.err = fmt.Errorf("%w: entry %d where %d is next", errSegment, e.Index, r.next)
	}
	e.Data = r.take(uint64(n))
	if r.err == nil && crc32.Checksum(e.Data, crcTable) != sum {
		r.err = fmt.Errorf("%w: entry %d fails its CRC-32C", errSegment, e.Index)
	}
	r.next++
	return e, r.err
}

// trailer checks the SHA-256 and that nothing follows it, and returns io.EOF when both are right.
func (r *segmentReader) trailer() error {
	want := r.sum.Sum(nil)
	if got := r.take(sha256.Size); r.err != nil {
		return r.err
	} else if !bytes.Equal(got, want) {
		return fmt.Errorf("%w: the SHA-256 does not match", errSegment)
	}
	if _, err := r.r.ReadByte(); err == nil {
		return fmt.Errorf("%w: bytes follow the entries", errSegment)
	} else if err != io.EOF {
		return fmt.Errorf("%w: %w", errSegment, err)
	}
	return io.EOF
}

// segmentTakeAtOnce is the most bytes that take allocates on the word of a length field, which may be damaged.
const segmentTakeAtOnce = 16 << 20

func (r *segmentReader) take(n uint64) []byte {
	if r.err != nil {
		return nil
	}
	var out []byte
	var err error
	if n <= segmentTakeAtOnce {
		out = make([]byte, n)
		_, err = io.ReadFull(r.r, out)
	} else {
		var b bytes.Buffer
		_, err = io.CopyN(&b, r.r, int64(min(n, math.MaxInt64)))
		out = b.Bytes()
	}
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		r.err = fmt.Errorf("%w: truncated", errSegment)
		return nil
	}
	if err != nil {
		r.err = fmt.Errorf("%w: %w", errSegment, err)
		return nil
	}
	r.sum.Write(out)
	return out
}

func (r *segmentReader) u64() uint64 {
	if b := r.take(8); r.err == nil {
		return binary.BigEndian.Uint64(b)
	}
	return 0
}

func (r *segmentReader) u32() uint32 {
	if b := r.take(4); r.err == nil {
		return binary.BigEndian.Uint32(b)
	}
	return 0
}

func (r *segmentReader) str() string {
	var n uint64
	for shift := 0; ; shift += 7 {
		b := r.take(1)
		if r.err == nil && shift > 56 {
			r.err = fmt.Errorf("%w: a length is too long", errSegment)
		}
		if r.err != nil {
			return ""
		}
		n |= uint64(b[0]&0x7f) << shift
		if b[0] < 0x80 {
			return string(r.take(n))
		}
	}
}
