package stream

import (
	"bytes"
	"io"
	"os"
)

// spoolMemory is how many bytes of a segment stay in memory for a pqlite.memory_limit of limit bytes: 4 MiB for the
// default of 128MB. A spool puts a larger segment in a file.
func spoolMemory(limit int64) int64 { return limit / 32 }

// spool holds what is written to it, in memory up to limit bytes and in a file in dir from there on. The file has no
// name once it is open, so that nothing is left of it after a stop.
type spool struct {
	dir   string
	limit int64
	size  int64
	buf   bytes.Buffer
	file  *os.File
}

func (s *spool) Write(p []byte) (int, error) {
	if s.file == nil && s.size+int64(len(p)) > s.limit {
		f, err := os.CreateTemp(s.dir, "segment-*")
		if err != nil {
			return 0, err
		}
		s.file = f
		if err := os.Remove(f.Name()); err != nil {
			return 0, err
		}
		if _, err := f.Write(s.buf.Bytes()); err != nil {
			return 0, err
		}
		s.buf = bytes.Buffer{}
	}
	var n int
	var err error
	if s.file != nil {
		n, err = s.file.Write(p)
	} else {
		n, err = s.buf.Write(p)
	}
	s.size += int64(n)
	return n, err
}

// reader reads what was written, from its start. Nothing may be written any more.
func (s *spool) reader() io.ReadSeeker {
	if s.file != nil {
		return io.NewSectionReader(s.file, 0, s.size)
	}
	return bytes.NewReader(s.buf.Bytes())
}

func (s *spool) close() {
	if s.file != nil {
		s.file.Close()
	}
}
