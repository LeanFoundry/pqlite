package stream

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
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
	// segmentMaxDecoded bounds the memory that decoding one segment takes: the change log is capped at 1 GiB by default.
	segmentMaxDecoded = 4 << 30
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

// segment is a decoded segment.
type segment struct {
	segmentHeader
	Entries []segmentEntry
}

var (
	zstdEncoder = sync.OnceValue(func() *zstd.Encoder {
		// One encoder: by default there is one per CPU, and each keeps a window of 8 MiB.
		e, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
		if err != nil {
			panic(err) // only an invalid option fails
		}
		return e
	})
	zstdDecoder = sync.OnceValue(func() *zstd.Decoder {
		d, err := zstd.NewReader(nil, zstd.WithDecoderMaxMemory(segmentMaxDecoded))
		if err != nil {
			panic(err)
		}
		return d
	})
)

// encodeSegment returns the compressed segment that holds entries, which must have the consecutive indexes
// h.First..h.Last.
func encodeSegment(h segmentHeader, entries []segmentEntry) ([]byte, error) {
	raw, err := marshalSegment(h, entries)
	if err != nil {
		return nil, err
	}
	return zstdEncoder().EncodeAll(raw, nil), nil
}

// marshalSegment is encodeSegment before the compression.
func marshalSegment(h segmentHeader, entries []segmentEntry) ([]byte, error) {
	if len(entries) == 0 || h.First == 0 || h.First != entries[0].Index || h.Last != entries[len(entries)-1].Index {
		return nil, fmt.Errorf("%w: the header %d..%d does not match its %d entries", errSegment, h.First, h.Last, len(entries))
	}
	size := 64 + len(h.ClusterID) + len(h.Database)
	for _, e := range entries {
		size += 21 + len(e.Data)
	}
	b := make([]byte, 0, size)
	b = append(b, segmentMagic...)
	b = append(b, segmentVersion)
	b = binary.AppendUvarint(b, uint64(len(h.ClusterID)))
	b = append(b, h.ClusterID...)
	b = binary.AppendUvarint(b, uint64(len(h.Database)))
	b = append(b, h.Database...)
	b = binary.BigEndian.AppendUint64(b, h.First)
	b = binary.BigEndian.AppendUint64(b, h.Last)
	for i, e := range entries {
		if e.Index != h.First+uint64(i) {
			return nil, fmt.Errorf("%w: entry %d where %d is next", errSegment, e.Index, h.First+uint64(i))
		}
		if uint64(len(e.Data)) > 1<<32-1 {
			return nil, fmt.Errorf("%w: entry %d is %d bytes", errSegment, e.Index, len(e.Data))
		}
		b = binary.BigEndian.AppendUint64(b, e.Index)
		b = binary.BigEndian.AppendUint64(b, uint64(e.At.UnixNano()))
		b = append(b, e.Kind)
		b = binary.BigEndian.AppendUint32(b, uint32(len(e.Data)))
		b = binary.BigEndian.AppendUint32(b, crc32.Checksum(e.Data, crcTable))
		b = append(b, e.Data...)
	}
	sum := sha256.Sum256(b)
	return append(b, sum[:]...), nil
}

// decodeSegment decompresses and checks a segment: the SHA-256, every CRC-32C, and the indexes.
func decodeSegment(data []byte) (segment, error) {
	raw, err := zstdDecoder().DecodeAll(data, nil)
	if err != nil {
		return segment{}, fmt.Errorf("%w: %v", errSegment, err)
	}
	return unmarshalSegment(raw)
}

// unmarshalSegment is decodeSegment after the decompression.
func unmarshalSegment(raw []byte) (segment, error) {
	if len(raw) < len(segmentMagic)+1+sha256.Size {
		return segment{}, fmt.Errorf("%w: %d bytes is too short", errSegment, len(raw))
	}
	body, trailer := raw[:len(raw)-sha256.Size], raw[len(raw)-sha256.Size:]
	if sum := sha256.Sum256(body); !bytes.Equal(sum[:], trailer) {
		return segment{}, fmt.Errorf("%w: the SHA-256 does not match", errSegment)
	}
	r := &segmentReader{b: body}
	if string(r.take(len(segmentMagic))) != segmentMagic {
		return segment{}, fmt.Errorf("%w: bad magic", errSegment)
	}
	if v := r.take(1); len(v) == 1 && v[0] != segmentVersion {
		return segment{}, fmt.Errorf("%w: version %d is not supported", errSegment, v[0])
	}
	var s segment
	s.ClusterID, s.Database = r.str(), r.str()
	s.First, s.Last = r.u64(), r.u64()
	for len(r.b) > 0 && r.err == nil {
		var e segmentEntry
		e.Index = r.u64()
		e.At = time.Unix(0, int64(r.u64())).UTC()
		if k := r.take(1); len(k) == 1 {
			e.Kind = k[0]
		}
		n, sum := r.u32(), r.u32()
		e.Data = r.take(int(n))
		if r.err == nil && crc32.Checksum(e.Data, crcTable) != sum {
			return segment{}, fmt.Errorf("%w: entry %d fails its CRC-32C", errSegment, e.Index)
		}
		if r.err == nil && e.Index != s.First+uint64(len(s.Entries)) {
			return segment{}, fmt.Errorf("%w: entry %d where %d is next", errSegment, e.Index, s.First+uint64(len(s.Entries)))
		}
		s.Entries = append(s.Entries, e)
	}
	if r.err != nil {
		return segment{}, r.err
	}
	if len(s.Entries) == 0 || s.Entries[len(s.Entries)-1].Index != s.Last {
		return segment{}, fmt.Errorf("%w: the entries do not end at %d", errSegment, s.Last)
	}
	return s, nil
}

// segmentReader reads the fields of a segment, and keeps the first error.
type segmentReader struct {
	b   []byte
	err error
}

func (r *segmentReader) take(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || n > len(r.b) {
		r.err = fmt.Errorf("%w: truncated", errSegment)
		return nil
	}
	out := r.b[:n:n]
	r.b = r.b[n:]
	return out
}

func (r *segmentReader) u64() uint64 {
	if b := r.take(8); b != nil {
		return binary.BigEndian.Uint64(b)
	}
	return 0
}

func (r *segmentReader) u32() uint32 {
	if b := r.take(4); b != nil {
		return binary.BigEndian.Uint32(b)
	}
	return 0
}

func (r *segmentReader) str() string {
	if r.err != nil {
		return ""
	}
	n, k := binary.Uvarint(r.b)
	if k <= 0 || n > uint64(len(r.b)-k) {
		r.err = fmt.Errorf("%w: truncated", errSegment)
		return ""
	}
	r.b = r.b[k:]
	return string(r.take(int(n)))
}
