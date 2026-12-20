// Package spool keeps the rows that a suspended portal has not sent yet (D5, D6). A spool holds encoded rows,
// as DataRow carries them, in memory up to Window bytes if its budget grants them, and in one file in the spool
// directory beyond that. Nothing of a spool stays in the Go heap besides the window and one record.
package spool

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"sync/atomic"
	"syscall"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// Window is the memory that a spool may hold, and the size of the budget that it asks for.
const Window = 256 << 10

// stride is the number of rows between the entries of the index of SeekRow at first.
const stride = 32

// opens counts the times that a spool opened its file for reading.
var opens atomic.Int64

// Opens is the number of times that any spool opened its file for reading; tests use it to bound the opens of a read.
func Opens() int64 { return opens.Load() }

// minIndex is the number of entries of the index that need no budget.
const minIndex = 16

// indexEntry is the memory that an entry of the index takes, which the budget holds.
const indexEntry = 8

// ioBuffer is the size of the buffer between a spool and its file.
const ioBuffer = 32 << 10

// Budget is what a spool reserves its window from.
type Budget interface {
	Reserve(n int64) bool // false when n does not fit: nothing is reserved
	Release(n int64)
}

// Clear removes the spool directory and everything in it: the files that a server that stopped suddenly left. It is
// for the start of a server, which holds the data directory alone.
func Clear(dir string) error { return os.RemoveAll(dir) }

// Spool is a queue of rows: Append them all, Rewind, then read them with Next. A record on disk is its length, a
// column count and per column a length (-1 for NULL) and the bytes; in memory it is the same.
type Spool struct {
	dir    string
	budget Budget

	started  bool  // the first Append has decided between memory and file
	reserved int64 // what the memory holds of the budget: the window while rows are appended, then the size of the rows
	mem      []byte
	name     string   // the file, once the spool has spilled; "" for a spool in memory
	wf       *os.File // the file while rows are appended
	w        *bufio.Writer
	size     int64   // bytes appended
	rows     int64   // rows appended
	index    []int64 // where every stride-th row starts, for SeekRow
	indexRes int64   // what the index holds of the budget
	step     int64   // the number of rows between the entries of the index
	err      error   // the first write error

	off  int64    // bytes read: where Next continues
	row  int64    // the number of the row that Next returns
	rf   *os.File // the file while rows are read; closed by Suspend
	r    *bufio.Reader
	buf  []byte // the record that Next returned from the file
	vals [][]byte
}

// New returns an empty spool whose file, if it needs one, is in dir, which it makes. No file is made before a row
// needs it.
func New(dir string, budget Budget) *Spool { return &Spool{dir: dir, budget: budget} }

// Append adds a row; values are copied and nil is NULL. It must not follow Rewind.
func (s *Spool) Append(values [][]byte) error {
	if s.err != nil {
		return s.err
	}
	if !s.started {
		s.started = true
		if s.budget.Reserve(Window) {
			s.reserved = Window
			s.mem = make([]byte, 0, Window) // the buffer never grows beyond what is reserved
		} else if s.err = s.spill(); s.err != nil {
			return s.err
		}
	}
	if s.step == 0 {
		s.step = stride
	}
	if s.rows%s.step == 0 {
		if len(s.index) == cap(s.index) {
			s.growIndex()
		}
		s.index = append(s.index, s.size)
	}
	s.rows++
	body := 4
	for _, v := range values {
		body += 4 + len(v)
	}
	if s.name == "" && len(s.mem)+4+body > Window {
		if s.err = s.spill(); s.err != nil {
			return s.err
		}
	}
	var n [4]byte
	put := func(p []byte) {
		s.size += int64(len(p))
		if s.name == "" {
			s.mem = append(s.mem, p...)
		} else if s.err == nil {
			if _, err := s.w.Write(p); err != nil {
				s.err = fail(err)
			}
		}
	}
	putInt := func(v int) {
		binary.LittleEndian.PutUint32(n[:], uint32(v))
		put(n[:])
	}
	putInt(body)
	putInt(len(values))
	for _, v := range values {
		if v == nil {
			putInt(-1)
			continue
		}
		putInt(len(v))
		put(v)
	}
	return s.err
}

// growIndex makes room for an entry of the index. The first entries are free; after them the index doubles while the budget
// grants the memory, and when it does not, the index keeps every second entry and the rows between its entries double, so that
// it never grows and SeekRow reads over more rows.
func (s *Spool) growIndex() {
	if cap(s.index) < minIndex {
		s.index = append(make([]int64, 0, minIndex), s.index...)
		return
	}
	if add := int64(cap(s.index)) * indexEntry; s.budget.Reserve(add) {
		s.indexRes += add
		s.index = append(make([]int64, 0, 2*cap(s.index)), s.index...)
		return
	}
	n := 0
	for i := 0; i < len(s.index); i += 2 {
		s.index[n] = s.index[i]
		n++
	}
	s.index, s.step = s.index[:n], 2*s.step
}

// spill moves the spool to a file, which holds what the memory held, and gives the window back to the budget.
func (s *Spool) spill() error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fail(err)
	}
	f, err := os.CreateTemp(s.dir, "s*")
	if err != nil {
		return fail(err)
	}
	s.wf, s.name = f, f.Name()
	s.w = bufio.NewWriterSize(f, ioBuffer)
	if _, err := s.w.Write(s.mem); err != nil {
		return fail(err)
	}
	s.mem = nil
	s.budget.Release(s.reserved)
	s.reserved = 0
	return nil
}

// Len is the number of rows appended.
func (s *Spool) Len() int64 { return s.rows }

// SeekRow puts the reading at row i, counted from 0, which Next returns next; i equal to Len is the end. It follows
// Rewind. A row that Next would return anyway costs nothing, one a few rows ahead is read over, and any other moves the
// file, which stays open, to the row of the index before it and reads over the rows between.
func (s *Spool) SeekRow(i int64) error {
	if s.err != nil {
		return s.err
	}
	i = min(i, s.rows)
	if i == s.row {
		return nil
	}
	if i > s.row && i-s.row <= stride {
		for s.row < i {
			if _, _, err := s.Next(); err != nil {
				return err
			}
		}
		return nil
	}
	if i == s.rows {
		return s.position(s.size, i)
	}
	if err := s.position(s.index[i/s.step], i/s.step*s.step); err != nil {
		return err
	}
	for s.row < i {
		if _, _, err := s.Next(); err != nil {
			return err
		}
	}
	return nil
}

// position puts the reading at byte off, where row begins.
func (s *Spool) position(off, row int64) error {
	s.off, s.row = off, row
	if s.rf != nil {
		if _, err := s.rf.Seek(off, io.SeekStart); err != nil {
			return fail(err)
		}
		s.r.Reset(s.rf)
	}
	return nil
}

// Rewind ends the appending and puts the reading at the first row.
func (s *Spool) Rewind() error {
	if s.err != nil {
		return s.err
	}
	if s.wf != nil {
		err := s.w.Flush()
		if cerr := s.wf.Close(); err == nil {
			err = cerr
		}
		s.wf, s.w = nil, nil
		if err != nil {
			s.err = fail(err)
			return s.err
		}
	}
	if s.name == "" && s.reserved > 0 { // keep only the size of the rows
		s.mem = append(make([]byte, 0, len(s.mem)), s.mem...) // exactly its size
		s.budget.Release(s.reserved - int64(len(s.mem)))
		s.reserved = int64(len(s.mem))
	}
	s.Suspend()
	s.off, s.row = 0, 0
	return nil
}

// Next returns the next row, or false at the end. The row is valid until the next call.
func (s *Spool) Next() ([][]byte, bool, error) {
	if s.off >= s.size {
		return nil, false, nil
	}
	if cap(s.buf) > Window {
		s.buf = nil // the record of a large value goes with it
	}
	var body []byte
	if s.name == "" {
		n := binary.LittleEndian.Uint32(s.mem[s.off:])
		body = s.mem[s.off+4 : s.off+4+int64(n)]
	} else {
		if s.r == nil {
			f, err := os.Open(s.name)
			opens.Add(1)
			if err == nil {
				_, err = f.Seek(s.off, io.SeekStart)
			}
			if err != nil {
				if f != nil {
					f.Close()
				}
				return nil, false, fail(err)
			}
			s.rf, s.r = f, bufio.NewReaderSize(f, ioBuffer)
		}
		var hdr [4]byte
		if _, err := io.ReadFull(s.r, hdr[:]); err != nil {
			return nil, false, fail(err)
		}
		n := int(binary.LittleEndian.Uint32(hdr[:]))
		if cap(s.buf) < n {
			s.buf = make([]byte, n)
		}
		body = s.buf[:n]
		if _, err := io.ReadFull(s.r, body); err != nil {
			return nil, false, fail(err)
		}
	}
	s.off += 4 + int64(len(body))
	s.row++
	vals, err := s.decode(body)
	return vals, err == nil, err
}

// decode splits a record into its values, which point into body.
func (s *Spool) decode(body []byte) ([][]byte, error) {
	bad := fmt.Errorf("spool: the record of %d bytes is damaged", len(body))
	if len(body) < 4 {
		return nil, bad
	}
	cols := int(binary.LittleEndian.Uint32(body))
	vals := s.vals[:0]
	p := 4
	for i := 0; i < cols; i++ {
		if len(body)-p < 4 {
			return nil, bad
		}
		n := int(int32(binary.LittleEndian.Uint32(body[p:])))
		p += 4
		if n < 0 {
			vals = append(vals, nil)
			continue
		}
		if len(body)-p < n {
			return nil, bad
		}
		vals = append(vals, body[p:p+n:p+n])
		p += n
	}
	s.vals = vals
	return vals, nil
}

// Suspend closes the file, if it is open for reading, and keeps the place: Next opens it again. It frees the
// read buffers, so that a portal that waits for its next Execute holds neither.
func (s *Spool) Suspend() {
	if s.rf != nil {
		s.rf.Close()
	}
	s.rf, s.r, s.buf, s.vals = nil, nil, nil, nil
}

// Close removes the file and gives the budget back. A closed spool may be closed again.
func (s *Spool) Close() {
	s.Suspend()
	if s.wf != nil {
		s.wf.Close()
		s.wf, s.w = nil, nil
	}
	if s.name != "" {
		os.Remove(s.name)
	}
	s.budget.Release(s.reserved + s.indexRes)
	s.name, s.mem, s.reserved, s.started, s.size, s.off, s.row, s.rows, s.index, s.indexRes, s.step = "", nil, 0, true, 0, 0, 0, 0, nil, 0, 0
}

// fail is the error of a file operation that failed: 53100 when the disk is full or the quota is used.
func fail(err error) error {
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		return pgerr.New(pgerr.DiskFull, "could not write to the spool file: No space left on device")
	}
	return fmt.Errorf("spool: %w", err)
}
