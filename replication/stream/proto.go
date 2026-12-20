package stream

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/LeanFoundry/pqlite/internal/repl/wire"
)

// errStreamVersion is wrapped by the error of a hello that is not of streamVersion.
var errStreamVersion = errors.New("stream: bad version")

// The stream protocol is what a replica and its primary say on peerlink.ChanStream, after the link's handshake
// has authenticated them. A frame is
//
//	u8 type | u32 length, big endian | payload, at most maxStreamFrame bytes
//
// and a string in a payload is a uvarint length and the bytes. The replica speaks first:
//
//	H Hello    (replica to primary) u8 version, str stream id ("" asks for a copy), u64 applied index
//	A Ack      (replica to primary) u64 applied index; at least every 100 ms while it changes, and after each batch
//	S Start    (primary to replica) str stream id, u64 from: changes follow from from+1
//	B Base     (primary to replica) str stream id, u64 index N, u64 size, [32]byte SHA-256, str reason: Chunk frames
//	           with the database file follow, then changes from N+1; reason is new, stream_changed, pruned or ahead
//	C Chunk    (primary to replica) up to streamChunkSize bytes of the file
//	X Changes  (primary to replica) uvarint count, then per change u64 index, uvarint length, the change as a Raft
//	           entry encodes it; at most maxStreamChanges changes or maxStreamBatch bytes, a single bigger change alone
//	K Keepalive(primary to replica) u64 the primary's applied index, i64 its unix time in nanoseconds; each second
//	           while there is nothing else to say
//	E Error    (primary to replica) str code (not_primary, version, replication_off), str message; the primary then
//	           closes the stream
const (
	streamVersion    = 1
	maxStreamFrame   = 1 << 30
	streamChunkSize  = 1 << 20
	maxStreamChanges = 256
	maxStreamBatch   = 4 << 20
)

// The frame types.
const (
	frameHello     byte = 'H'
	frameAck       byte = 'A'
	frameStart     byte = 'S'
	frameBase      byte = 'B'
	frameChunk     byte = 'C'
	frameChanges   byte = 'X'
	frameKeepalive byte = 'K'
	frameError     byte = 'E'
)

// streamFrame is one frame: its type byte and its payload.
type streamFrame interface {
	frameType() byte
	appendPayload(b []byte) ([]byte, error)
}

type helloFrame struct {
	Version  byte
	StreamID string
	Applied  uint64
}

type ackFrame struct{ Applied uint64 }

type startFrame struct {
	StreamID string
	From     uint64
}

type baseFrame struct {
	StreamID string
	Index    uint64
	Size     uint64
	SHA256   [32]byte
	Reason   string
}

type chunkFrame struct{ Data []byte }

// streamChange is a change of the log: its index and the bytes that _pqlite_changes holds.
type streamChange struct {
	Idx  uint64
	Data []byte
}

type changesFrame struct{ Changes []streamChange }

type keepaliveFrame struct {
	Applied   uint64
	UnixNanos int64
}

type errorFrame struct{ Code, Message string }

func (*helloFrame) frameType() byte     { return frameHello }
func (*ackFrame) frameType() byte       { return frameAck }
func (*startFrame) frameType() byte     { return frameStart }
func (*baseFrame) frameType() byte      { return frameBase }
func (*chunkFrame) frameType() byte     { return frameChunk }
func (*changesFrame) frameType() byte   { return frameChanges }
func (*keepaliveFrame) frameType() byte { return frameKeepalive }
func (*errorFrame) frameType() byte     { return frameError }

func appendStreamString(b []byte, s string) []byte {
	return append(binary.AppendUvarint(b, uint64(len(s))), s...)
}

func (f *helloFrame) appendPayload(b []byte) ([]byte, error) {
	if f.Version != streamVersion {
		return nil, fmt.Errorf("stream: hello of version %d, want %d", f.Version, streamVersion)
	}
	b = append(b, f.Version)
	b = appendStreamString(b, f.StreamID)
	return binary.BigEndian.AppendUint64(b, f.Applied), nil
}

func (f *ackFrame) appendPayload(b []byte) ([]byte, error) {
	return binary.BigEndian.AppendUint64(b, f.Applied), nil
}

func (f *startFrame) appendPayload(b []byte) ([]byte, error) {
	b = appendStreamString(b, f.StreamID)
	return binary.BigEndian.AppendUint64(b, f.From), nil
}

func (f *baseFrame) appendPayload(b []byte) ([]byte, error) {
	b = appendStreamString(b, f.StreamID)
	b = binary.BigEndian.AppendUint64(b, f.Index)
	b = binary.BigEndian.AppendUint64(b, f.Size)
	b = append(b, f.SHA256[:]...)
	return appendStreamString(b, f.Reason), nil
}

func (f *chunkFrame) appendPayload(b []byte) ([]byte, error) {
	if len(f.Data) > streamChunkSize {
		return nil, fmt.Errorf("stream: chunk of %d bytes, at most %d", len(f.Data), streamChunkSize)
	}
	return append(b, f.Data...), nil
}

// checkBatch refuses a Changes frame with too many changes, or with too many bytes in more than one.
func (f *changesFrame) checkBatch() error {
	if len(f.Changes) > maxStreamChanges {
		return fmt.Errorf("stream: %d changes in one frame, at most %d", len(f.Changes), maxStreamChanges)
	}
	size := 0
	for _, c := range f.Changes {
		size += len(c.Data)
	}
	if len(f.Changes) > 1 && size > maxStreamBatch {
		return fmt.Errorf("stream: %d changes with too many bytes (%d) in one frame, at most %d", len(f.Changes), size, maxStreamBatch)
	}
	return nil
}

func (f *changesFrame) appendPayload(b []byte) ([]byte, error) {
	if err := f.checkBatch(); err != nil {
		return nil, err
	}
	b = binary.AppendUvarint(b, uint64(len(f.Changes)))
	for _, c := range f.Changes {
		b = binary.BigEndian.AppendUint64(b, c.Idx)
		b = binary.AppendUvarint(b, uint64(len(c.Data)))
		b = append(b, c.Data...)
	}
	return b, nil
}

func (f *keepaliveFrame) appendPayload(b []byte) ([]byte, error) {
	b = binary.BigEndian.AppendUint64(b, f.Applied)
	return binary.BigEndian.AppendUint64(b, uint64(f.UnixNanos)), nil
}

func (f *errorFrame) appendPayload(b []byte) ([]byte, error) {
	return appendStreamString(appendStreamString(b, f.Code), f.Message), nil
}

// writeStreamFrame writes f to w as one write, or writes nothing and returns an error when the frame breaks a limit.
func writeStreamFrame(w io.Writer, f streamFrame) error {
	b, err := f.appendPayload([]byte{f.frameType(), 0, 0, 0, 0})
	if err != nil {
		return err
	}
	n := len(b) - 5
	if n > maxStreamFrame {
		return fmt.Errorf("stream: frame of %d bytes, at most %d", n, maxStreamFrame)
	}
	binary.BigEndian.PutUint32(b[1:5], uint32(n))
	_, err = w.Write(b)
	return err
}

// readStreamFrame reads one frame. It returns io.EOF at the end of the stream between frames, and an error for a
// frame that is cut short, too big, of an unknown type or of a bad version, or whose body is not what its type says.
func readStreamFrame(r io.Reader) (streamFrame, error) {
	var head [5]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return nil, err // io.EOF between frames, io.ErrUnexpectedEOF in the middle of a header
	}
	typ, n := head[0], binary.BigEndian.Uint32(head[1:5])
	switch typ {
	case frameHello, frameAck, frameStart, frameBase, frameChunk, frameChanges, frameKeepalive, frameError:
	default:
		return nil, fmt.Errorf("stream: unknown frame type %q", typ)
	}
	if n > maxStreamFrame {
		return nil, fmt.Errorf("stream: frame of %d bytes is too big, at most %d", n, maxStreamFrame)
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return decodeStreamFrame(typ, payload)
}

var errStreamTruncated = errors.New("stream: truncated frame")

// decodeStreamFrame parses the payload of a frame of type typ.
func decodeStreamFrame(typ byte, payload []byte) (streamFrame, error) {
	r := &wire.Reader{B: payload}
	str := func() string { return string(r.Take(r.Uvarint())) }
	var f streamFrame
	switch typ {
	case frameHello:
		h := &helloFrame{Version: r.Byte()}
		if r.Err == nil && h.Version != streamVersion {
			return nil, fmt.Errorf("%w: hello of version %d, want %d", errStreamVersion, h.Version, streamVersion)
		}
		h.StreamID, h.Applied = str(), r.U64()
		f = h
	case frameAck:
		f = &ackFrame{Applied: r.U64()}
	case frameStart:
		f = &startFrame{StreamID: str(), From: r.U64()}
	case frameBase:
		b := &baseFrame{StreamID: str(), Index: r.U64(), Size: r.U64()}
		copy(b.SHA256[:], r.Take(len(b.SHA256)))
		b.Reason = str()
		f = b
	case frameChunk:
		if len(payload) > streamChunkSize {
			return nil, fmt.Errorf("stream: chunk of %d bytes, at most %d", len(payload), streamChunkSize)
		}
		f = &chunkFrame{Data: r.Take(len(payload))}
	case frameChanges:
		c := &changesFrame{}
		n := r.Uvarint()
		if n > maxStreamChanges {
			return nil, fmt.Errorf("stream: %d changes in one frame, at most %d", n, maxStreamChanges)
		}
		for i := 0; i < n && r.Err == nil; i++ {
			idx := r.U64()
			c.Changes = append(c.Changes, streamChange{Idx: idx, Data: r.Take(r.Uvarint())})
		}
		if r.Err == nil {
			if err := c.checkBatch(); err != nil {
				return nil, err
			}
		}
		f = c
	case frameKeepalive:
		f = &keepaliveFrame{Applied: r.U64(), UnixNanos: int64(r.U64())}
	case frameError:
		f = &errorFrame{Code: str(), Message: str()}
	}
	if r.Err != nil {
		return nil, errStreamTruncated
	}
	if len(r.B) > 0 {
		return nil, fmt.Errorf("stream: %d trailing bytes in a frame of type %q", len(r.B), typ)
	}
	return f, nil
}
