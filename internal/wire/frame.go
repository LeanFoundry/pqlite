package wire

import (
	"bufio"
	"io"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/jackc/pgx/v5/pgproto3"
)

// frameReader is the only reader pgproto3 sees. pgproto3 reads ahead into its
// own buffer, so it gets either a startup packet already read (pre) or at most
// remain bytes of the message whose 5-byte header the connection has read and
// checked: it can neither pass the end of the message nor read a body the
// connection has refused.
type frameReader struct {
	br     *bufio.Reader
	pre    []byte
	remain int
}

func (f *frameReader) Read(p []byte) (int, error) {
	if len(f.pre) > 0 {
		n := copy(p, f.pre)
		f.pre = f.pre[n:]
		return n, nil
	}
	if f.remain == 0 {
		return 0, io.EOF
	}
	if len(p) > f.remain {
		p = p[:f.remain]
	}
	n, err := f.br.Read(p)
	f.remain -= n
	return n, err
}

// errorFrame is an ErrorResponse built from a pgerr.Error. Go strings may
// contain NUL, which would end a field early and corrupt the frame, so each
// NUL is replaced by U+FFFD.
type errorFrame struct{ *pgerr.Error }

func (errorFrame) Backend() {}

func (errorFrame) Decode([]byte) error { panic("wire: errorFrame is encode-only") }

func (e errorFrame) Encode(dst []byte) ([]byte, error) {
	dst = append(dst, 'E', 0, 0, 0, 0)
	start := len(dst)
	for _, f := range e.Fields() {
		dst = append(dst, f.Code)
		dst = append(dst, strings.ReplaceAll(f.Value, "\x00", "�")...)
		dst = append(dst, 0)
	}
	dst = append(dst, 0)
	n := len(dst) - start + 4
	dst[start-4], dst[start-3], dst[start-2], dst[start-1] = byte(n>>24), byte(n>>16), byte(n>>8), byte(n)
	return dst, nil
}

// noticeFrame is a NoticeResponse: the fields of an ErrorResponse under type N.
type noticeFrame struct{ *pgerr.Error }

func (noticeFrame) Backend() {}

func (noticeFrame) Decode([]byte) error { panic("wire: noticeFrame is encode-only") }

func (n noticeFrame) Encode(dst []byte) ([]byte, error) {
	start := len(dst)
	dst, err := errorFrame{n.Error}.Encode(dst)
	dst[start] = 'N'
	return dst, err
}

var (
	_ pgproto3.BackendMessage = errorFrame{}
	_ pgproto3.BackendMessage = noticeFrame{}
)
