package copy

import (
	"errors"
	"io"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// ErrNeedData is what Reader.Next returns when the line it is reading goes on in data that has not
// arrived yet: call Write (or Close) and Next again.
var ErrNeedData = errors.New("copy: need more data")

// The kinds of line end (CopyFromState.eol_type). The first line fixes it.
const (
	eolUnknown = iota
	eolNL
	eolCR
	eolCRNL
)

// bufKeep is the capacity above which a Reader gives its buffer back once the data it holds is small.
const bufKeep = 1 << 20

// Reader cuts the data of COPY FROM in text format into lines (CopyReadLine and CopyReadLineText,
// copyfromparse.c:1100-1525). It is fed byte chunks of any size, CopyData payloads or pieces of a file,
// and gives the same lines whatever the chunks are.
//
// It verifies the input as UTF8 as PostgreSQL does (CopyConvertBuf, 395-470): only when the scan needs
// bytes beyond those it has verified, so a bad byte after the end marker is never reported.
type Reader struct {
	buf      []byte
	start    int // where the line being read starts in buf
	pos      int // where the scan goes on (input_buf_ptr)
	verified int // bytes of buf that are valid UTF8 (input_buf_len)
	eof      bool
	done     bool // the end marker or the end of the input has been read
	eol      int
	lineno   uint64
	counted  bool // lineno includes the line being read
	err      error
}

// Write adds data to the input. It copies p. Data after the end marker is dropped.
func (r *Reader) Write(p []byte) {
	if r.done || r.eof || r.err != nil {
		return
	}
	if r.start > 0 {
		n := copy(r.buf, r.buf[r.start:])
		r.buf = r.buf[:n]
		r.pos -= r.start
		r.verified -= r.start
		r.start = 0
		if cap(r.buf) > bufKeep && n+len(p) <= bufKeep {
			// A long line has been read and what is left is small: give the memory back.
			r.buf = append(make([]byte, 0, n+len(p)), r.buf...)
		}
	}
	r.buf = append(r.buf, p...)
}

// Close says that no more data comes: CopyDone, or the end of the file.
func (r *Reader) Close() { r.eof = true }

// Buffered is the number of bytes of input the Reader holds unread.
func (r *Reader) Buffered() int { return len(r.buf) - r.start }

// Held is the memory the Reader's buffer takes, in bytes: its capacity, which is more than Buffered after a
// line has been read and before the next Write, and which is given back (down to what the next Write
// needs) by the first Write after a line of more than 1 MiB.
func (r *Reader) Held() int { return cap(r.buf) }

// LineNo is the number of the line that Next has returned or failed on last (cur_lineno). A failed
// scan counts its line, as PostgreSQL does.
func (r *Reader) LineNo() uint64 { return r.lineno }

// Next returns the next line without its line end. The line is valid until the next Write or Next.
// It returns io.EOF once the input has ended or the end marker \. has been read, ErrNeedData if the
// line is not complete and more data may come, and otherwise a *pgerr.Error, which it then returns for
// every later call.
func (r *Reader) Next() ([]byte, error) {
	line, done, err := r.NextLine()
	if err != nil {
		return nil, err
	}
	if done && len(line) == 0 {
		return nil, io.EOF
	}
	return line, nil
}

// NextLine is Next for the header line, which PostgreSQL reads and checks even at the end of the
// input (NextCopyFromRawFieldsInternal, copyfromparse.c:780-833). done is true when the input ended with
// this line: the line is then empty at the end of the input or after the marker, or the last line of
// an input that has no line end after it.
func (r *Reader) NextLine() (line []byte, done bool, err error) {
	if r.err != nil {
		return nil, false, r.err
	}
	if r.done {
		return nil, true, nil
	}
	if !r.counted {
		r.lineno++
		r.counted = true
	}
	line, done, err = r.scan()
	if err != nil {
		if err != ErrNeedData {
			r.err = err
		}
		return nil, false, err
	}
	r.counted = false
	r.done = done
	return line, done, nil
}

// scan is the loop of CopyReadLineText for text format. Where PostgreSQL asks for more data, it
// returns ErrNeedData with pos at the character that it has to read again.
func (r *Reader) scan() (line []byte, done bool, err error) {
	p := r.pos
	marker := false
	for {
		if p >= r.verified {
			hit, err := r.fill(p)
			if err != nil {
				r.pos = p
				return nil, false, err
			}
			if hit {
				done = true
				break
			}
		}
		prev := p
		c := r.buf[p]
		p++
		switch c {
		case '\r':
			if r.eol == eolUnknown || r.eol == eolCRNL {
				if err := r.need(p, prev); err != nil {
					return nil, false, err
				}
				if r.at(p) == '\n' {
					p++
					r.eol = eolCRNL
				} else {
					if r.eol == eolCRNL {
						return nil, false, errCarriageReturn()
					}
					r.eol = eolCR
				}
			} else if r.eol == eolNL {
				return nil, false, errCarriageReturn()
			}
		case '\n':
			if r.eol == eolCR || r.eol == eolCRNL {
				return nil, false, errNewline()
			}
			r.eol = eolNL
		case '\\':
			if err := r.need(p, prev); err != nil {
				return nil, false, err
			}
			if p >= r.verified {
				// A backslash just before the end of the input is data.
				done = true
				break
			}
			if r.buf[p] != '.' {
				// Anything after a backslash is special, so skip it too: \\. is not the marker.
				p++
				continue
			}
			p++
			if r.eol == eolCRNL {
				if err := r.need(p, prev); err != nil {
					return nil, false, err
				}
				c2 := r.at(p)
				p++
				if c2 == '\n' {
					return nil, false, errMarkerStyle()
				} else if c2 != '\r' {
					return nil, false, errMarkerNotAlone()
				}
			}
			if err := r.need(p, prev); err != nil {
				return nil, false, err
			}
			c2 := r.at(p)
			p++
			if c2 != '\r' && c2 != '\n' {
				return nil, false, errMarkerNotAlone()
			}
			if (r.eol == eolNL && c2 != '\n') || (r.eol == eolCRNL && c2 != '\n') || (r.eol == eolCR && c2 != '\r') {
				return nil, false, errMarkerStyle()
			}
			if prev > r.start {
				return nil, false, errMarkerNotAlone()
			}
			marker, done = true, true
		default:
			continue
		}
		break
	}
	if marker {
		r.start, r.pos = p, p
		return nil, true, nil
	}
	end := p
	if !done {
		end--
		if r.eol == eolCRNL {
			end--
		}
	}
	line = r.buf[r.start:end:end]
	r.start, r.pos = p, p
	return line, done, nil
}

// need makes byte p readable for the scan of the character at prev. At the end of the input it
// succeeds and the byte reads as 0 (at). Otherwise the scan goes back to prev.
func (r *Reader) need(p, prev int) error {
	if _, err := r.fill(p); err != nil {
		r.pos = prev
		return err
	}
	return nil
}

// at is the byte at i, or 0 past the end of the input (the pad that PostgreSQL keeps after input_buf).
func (r *Reader) at(i int) byte {
	if i < r.verified {
		return r.buf[i]
	}
	return 0
}

// fill makes byte i readable, verifying more input if it has to (CopyLoadInputBuf). hit is true if the
// input ends before i. The error is ErrNeedData if more may come, or the invalid byte sequence.
func (r *Reader) fill(i int) (hit bool, err error) {
	for i >= r.verified {
		tail := r.buf[r.verified:]
		if n := validPrefix(tail); n > 0 {
			r.verified += n
			continue
		}
		if len(tail) == 0 {
			if r.eof {
				return true, nil
			}
			return false, ErrNeedData
		}
		// The next character is invalid, or cut off by the end of the data. PostgreSQL waits for
		// four bytes (the longest character) before it decides, and so does this: the error names
		// the bytes of the character, which has to be the same whatever the chunks are.
		if len(tail) < utf8.UTFMax && !r.eof {
			return false, ErrNeedData
		}
		if err := pgtypes.VerifyUTF8(string(tail[:min(len(tail), 4)])); err != nil {
			return false, err
		}
		return false, pgerr.New(pgerr.CharacterNotInRepertoire, "invalid byte sequence for encoding \"UTF8\"")
	}
	return false, nil
}

// validPrefix is the length of the longest prefix of b that is valid UTF8 as PostgreSQL has it: a
// byte 0 is not valid.
func validPrefix(b []byte) int {
	i := 0
	for i < len(b) {
		if c := b[i]; c < utf8.RuneSelf {
			if c == 0 {
				break
			}
			i++
			continue
		}
		r, size := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && size <= 1 {
			break
		}
		i += size
	}
	return i
}

func errCarriageReturn() error {
	e := pgerr.New(pgerr.BadCopyFileFormat, "literal carriage return found in data")
	e.Hint = "Use \"\\r\" to represent carriage return."
	return e
}

func errNewline() error {
	e := pgerr.New(pgerr.BadCopyFileFormat, "literal newline found in data")
	e.Hint = "Use \"\\n\" to represent newline."
	return e
}

func errMarkerStyle() error {
	return pgerr.New(pgerr.BadCopyFileFormat, "end-of-copy marker does not match previous newline style")
}

func errMarkerNotAlone() error {
	return pgerr.New(pgerr.BadCopyFileFormat, "end-of-copy marker is not alone on its line")
}
