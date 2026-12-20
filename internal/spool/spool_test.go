package spool

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// budget is a Budget with a limit that records what it holds.
type budget struct {
	limit, used int64
}

func (b *budget) Reserve(n int64) bool {
	if b.used+n > b.limit {
		return false
	}
	b.used += n
	return true
}

func (b *budget) Release(n int64) { b.used -= n }

func files(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

func mustAppend(t *testing.T, s *Spool, vals ...[]byte) {
	t.Helper()
	if err := s.Append(vals); err != nil {
		t.Fatalf("Append: %v", err)
	}
}

func mustRewind(t *testing.T, s *Spool) {
	t.Helper()
	if err := s.Rewind(); err != nil {
		t.Fatalf("Rewind: %v", err)
	}
}

// want checks that Next returns vals; a nil value is NULL.
func want(t *testing.T, s *Spool, vals ...[]byte) {
	t.Helper()
	got, ok, err := s.Next()
	if err != nil || !ok {
		t.Fatalf("Next = %q, %v, %v; want %q", got, ok, err, vals)
	}
	if len(got) != len(vals) {
		t.Fatalf("Next = %q, want %q", got, vals)
	}
	for i := range vals {
		if (got[i] == nil) != (vals[i] == nil) || !bytes.Equal(got[i], vals[i]) {
			t.Fatalf("column %d = %q (nil %v), want %q (nil %v)", i, got[i], got[i] == nil, vals[i], vals[i] == nil)
		}
	}
}

func wantEnd(t *testing.T, s *Spool) {
	t.Helper()
	if got, ok, err := s.Next(); ok || err != nil {
		t.Fatalf("Next = %q, %v, %v; want the end", got, ok, err)
	}
}

func TestMemoryOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	b := &budget{limit: 1 << 20}
	s := New(dir, b)
	mustAppend(t, s, []byte("a"), nil, []byte{})
	mustAppend(t, s)
	mustAppend(t, s, []byte("日本"))
	mustRewind(t, s)
	want(t, s, []byte("a"), nil, []byte{})
	want(t, s)
	want(t, s, []byte("日本"))
	wantEnd(t, s)
	if n := files(t, dir); len(n) != 0 {
		t.Errorf("files %v for a small spool, want none", n)
	}
	if b.used != int64(s.size) || s.size != 47 || cap(s.mem) != len(s.mem) {
		t.Errorf("after Rewind the budget holds %d, size %d, cap %d len %d: want the 47 bytes of the rows and nothing more", b.used, s.size, cap(s.mem), len(s.mem))
	}
	s.Close()
	if b.used != 0 {
		t.Errorf("budget holds %d after Close, want 0", b.used)
	}
}

// The window is reserved while rows are appended and cut to the size of the rows at Rewind; it never grows beyond it.
func TestWindowShrinksAtRewind(t *testing.T) {
	b := &budget{limit: 1 << 20}
	s := New(filepath.Join(t.TempDir(), "spool"), b)
	defer s.Close()
	mustAppend(t, s, []byte("a"))
	if b.used != Window || cap(s.mem) != Window {
		t.Errorf("before Rewind the budget holds %d and the buffer is %d, want the window %d", b.used, cap(s.mem), Window)
	}
	for len(s.mem) < Window-100 {
		mustAppend(t, s, bytes.Repeat([]byte("z"), 99))
		if cap(s.mem) != Window {
			t.Fatalf("the buffer grew to %d", cap(s.mem))
		}
	}
	mustRewind(t, s)
	if b.used != int64(len(s.mem))+s.indexRes || cap(s.mem) != len(s.mem) {
		t.Errorf("after Rewind the budget holds %d, the buffer %d/%d and the index %d", b.used, len(s.mem), cap(s.mem), s.indexRes)
	}
	want(t, s, []byte("a"))
}

func TestSpillAtWindow(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	b := &budget{limit: 1 << 20}
	s := New(dir, b)
	defer s.Close()
	val := bytes.Repeat([]byte("x"), 1000)
	n := 0
	for ; len(files(t, dir)) == 0; n++ {
		if n > 1000 {
			t.Fatal("no file after 1000 KB")
		}
		mustAppend(t, s, val)
	}
	if n*(len(val)+12) <= Window {
		t.Errorf("spilled after %d rows of %d bytes, before the window of %d", n, len(val), Window)
	}
	if b.used != 0 {
		t.Errorf("budget holds %d after the spill, want 0", b.used)
	}
	mustAppend(t, s, []byte("last"), nil)
	mustRewind(t, s)
	for i := 0; i < n; i++ {
		want(t, s, val)
	}
	want(t, s, []byte("last"), nil)
	wantEnd(t, s)
}

func TestBudgetRefused(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	b := &budget{limit: Window - 1}
	s := New(dir, b)
	mustAppend(t, s, []byte("a"), nil)
	if n := files(t, dir); len(n) != 1 {
		t.Fatalf("files %v, want one at once", n)
	}
	if b.used != 0 {
		t.Errorf("budget holds %d, want 0", b.used)
	}
	mustRewind(t, s)
	want(t, s, []byte("a"), nil)
	wantEnd(t, s)
	s.Close()
	if n := files(t, dir); len(n) != 0 {
		t.Errorf("files %v after Close", n)
	}
}

func TestSuspendContinuesAtTheSameRow(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit int64
	}{{"memory", 1 << 20}, {"file", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			s := New(filepath.Join(t.TempDir(), "spool"), &budget{limit: tc.limit})
			defer s.Close()
			for i := 0; i < 100; i++ {
				mustAppend(t, s, []byte(fmt.Sprint("row", i)), nil)
			}
			mustRewind(t, s)
			for i := 0; i < 40; i++ {
				want(t, s, []byte(fmt.Sprint("row", i)), nil)
			}
			s.Suspend()
			s.Suspend() // twice is the same
			for i := 40; i < 100; i++ {
				want(t, s, []byte(fmt.Sprint("row", i)), nil)
				if i%7 == 0 {
					s.Suspend()
				}
			}
			wantEnd(t, s)
		})
	}
}

func TestCloseRemovesTheFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	s := New(dir, &budget{})
	mustAppend(t, s, []byte("a"))
	mustRewind(t, s)
	want(t, s, []byte("a")) // the file is open for reading
	if n := files(t, dir); len(n) != 1 {
		t.Fatalf("files %v, want one", n)
	}
	s.Close()
	s.Close()
	if n := files(t, dir); len(n) != 0 {
		t.Errorf("files %v after Close", n)
	}
}

func TestEmpty(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	b := &budget{limit: 1 << 20}
	s := New(dir, b)
	mustRewind(t, s)
	wantEnd(t, s)
	s.Close()
	if b.used != 0 || len(files(t, dir)) != 0 {
		t.Errorf("an empty spool holds %d and files %v", b.used, files(t, dir))
	}
}

func TestLargeValueInMemoryWindowGoesToFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	s := New(dir, &budget{limit: 1 << 20})
	defer s.Close()
	big := bytes.Repeat([]byte("y"), 3*Window)
	mustAppend(t, s, []byte("small"))
	mustAppend(t, s, big)
	mustAppend(t, s, []byte("after"))
	mustRewind(t, s)
	want(t, s, []byte("small"))
	want(t, s, big)
	want(t, s, []byte("after"))
	wantEnd(t, s)
}

func TestClear(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	if err := Clear(dir); err != nil { // no directory yet
		t.Fatal(err)
	}
	s := New(dir, &budget{})
	mustAppend(t, s, []byte("a"))
	New(dir, &budget{}).Append([][]byte{[]byte("b")})
	if n := files(t, dir); len(n) != 2 {
		t.Fatalf("files %v, want two", n)
	}
	if err := Clear(dir); err != nil {
		t.Fatal(err)
	}
	if n := files(t, dir); len(n) != 0 {
		t.Errorf("files %v after Clear", n)
	}
}

func TestNoSpaceIs53100(t *testing.T) {
	for _, e := range []error{syscall.ENOSPC, syscall.EDQUOT} {
		err := fail(&os.PathError{Op: "write", Path: "x", Err: e})
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != pgerr.DiskFull {
			t.Errorf("fail(%v) = %v, want 53100", e, err)
		}
	}
	if err := fail(syscall.EIO); errors.As(err, new(*pgerr.Error)) {
		t.Errorf("fail(EIO) = %v, want a plain error", err)
	}
}

func TestMillionRows(t *testing.T) {
	if testing.Short() {
		t.Skip("1,000,000 rows")
	}
	const rows = 1_000_000
	dir := filepath.Join(t.TempDir(), "spool")
	b := &budget{limit: 1 << 20}
	heap := func() uint64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	base := heap()
	peak := base
	sample := func() { peak = max(peak, heap()) }

	s := New(dir, b)
	defer s.Close()
	row := bytes.Repeat([]byte("r"), 100)
	for i := 0; i < rows; i++ {
		row[0], row[1], row[2], row[3] = byte(i), byte(i>>8), byte(i>>16), byte(i>>24)
		if err := s.Append([][]byte{row}); err != nil {
			t.Fatal(err)
		}
		if i%100_000 == 0 || i == 2000 { // 2,000 rows are in the memory window
			sample()
		}
	}
	if err := s.Rewind(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < rows; i++ {
		got, ok, err := s.Next()
		if err != nil || !ok || len(got) != 1 || len(got[0]) != 100 {
			t.Fatalf("row %d: %v, %v, %d columns", i, ok, err, len(got))
		}
		if v := int(got[0][0]) | int(got[0][1])<<8 | int(got[0][2])<<16 | int(got[0][3])<<24; v != i {
			t.Fatalf("row %d has the number %d", i, v)
		}
		if i%100_000 == 0 {
			sample()
			s.Suspend()
		}
	}
	wantEnd(t, s)
	sample()
	if grow := int64(peak) - int64(base); grow > 2<<20 {
		t.Errorf("heap grew %d bytes (base %d, peak %d), want under 2 MB", grow, base, peak)
	} else {
		t.Logf("heap growth %d bytes over 1,000,000 rows of 100 bytes", grow)
	}
}

// SeekRow puts the reading at any row, in memory and in a file, and Len counts the rows.
func TestSeekRow(t *testing.T) {
	for _, tc := range []struct {
		name string
		b    *budget
		pad  int
	}{{"memory", &budget{limit: 1 << 20}, 4}, {"file", &budget{limit: 0}, 4}, {"file spilled at the window", &budget{limit: 1 << 20}, 5000}} {
		t.Run(tc.name, func(t *testing.T) {
			s := New(filepath.Join(t.TempDir(), "spool"), tc.b)
			defer s.Close()
			const n = 200
			row := func(i int) []byte { return append([]byte(fmt.Sprint(i, ":")), bytes.Repeat([]byte("x"), tc.pad)...) }
			for i := 0; i < n; i++ {
				mustAppend(t, s, row(i))
			}
			if s.Len() != n {
				t.Fatalf("Len = %d, want %d", s.Len(), n)
			}
			mustRewind(t, s)
			for _, i := range []int{0, 1, 31, 32, 33, 199, 64, 5, 0, 130, n} {
				if err := s.SeekRow(int64(i)); err != nil {
					t.Fatalf("SeekRow(%d): %v", i, err)
				}
				if i == n {
					wantEnd(t, s)
					continue
				}
				want(t, s, row(i))
				if i+1 < n {
					want(t, s, row(i+1))
				}
			}
		})
	}
}

// Reading every row of a file by SeekRow and Next, forward or backward, opens the file once (a seek to the row that Next
// would return anyway costs nothing, and any other seek moves the open file).
func TestSeekRowOpensTheFileOnce(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "spool"), &budget{limit: 0})
	defer s.Close()
	const n = 5000
	for i := 0; i < n; i++ {
		mustAppend(t, s, []byte(fmt.Sprint(i)))
	}
	mustRewind(t, s)
	before := opens.Load()
	for i := 0; i < n; i++ {
		if err := s.SeekRow(int64(i)); err != nil {
			t.Fatal(err)
		}
		want(t, s, []byte(fmt.Sprint(i)))
	}
	for i := n - 1; i >= 0; i -= 7 {
		if err := s.SeekRow(int64(i)); err != nil {
			t.Fatal(err)
		}
		want(t, s, []byte(fmt.Sprint(i)))
	}
	if got := opens.Load() - before; got != 1 {
		t.Errorf("the file was opened %d times, want 1", got)
	}
}

// The index of SeekRow counts against the budget and Close gives it back; a budget that cannot hold it thins it, so that
// every row is still reached and the index stays small.
func TestSeekIndexIsBudgeted(t *testing.T) {
	b := &budget{limit: 1 << 20}
	s := New(filepath.Join(t.TempDir(), "spool"), b)
	for i := 0; i < 100000; i++ {
		mustAppend(t, s, []byte("x"))
	}
	if b.used < 100000/stride*indexEntry {
		t.Errorf("the budget holds %d bytes, want at least %d for the index", b.used, 100000/stride*indexEntry)
	}
	s.Close()
	if b.used != 0 {
		t.Errorf("the budget holds %d bytes after Close", b.used)
	}
	b = &budget{limit: 0}
	s = New(filepath.Join(t.TempDir(), "spool"), b)
	defer s.Close()
	const n = 100000
	for i := 0; i < n; i++ {
		mustAppend(t, s, []byte(fmt.Sprint(i)))
	}
	mustRewind(t, s)
	if b.used != 0 || cap(s.index) != minIndex {
		t.Errorf("budget %d, index of %d entries, want none and %d", b.used, cap(s.index), minIndex)
	}
	for _, i := range []int{n - 1, 0, 70000, 3, 99999, 31337} {
		if err := s.SeekRow(int64(i)); err != nil {
			t.Fatal(err)
		}
		want(t, s, []byte(fmt.Sprint(i)))
	}
}
