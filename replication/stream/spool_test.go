package stream

import (
	"bytes"
	"io"
	"os"
	"testing"
)

// A spool reads back what was written, twice, on both sides of its limit, and leaves no file in its directory.
func TestSpool(t *testing.T) {
	for _, n := range []int{0, 99, 100, 101, 1000} {
		dir := t.TempDir()
		s := &spool{dir: dir, limit: 100}
		want := bytes.Repeat([]byte("0123456789"), 100)[:n]
		for b := want; len(b) > 0; {
			k := min(33, len(b))
			if _, err := s.Write(b[:k]); err != nil {
				t.Fatal(err)
			}
			b = b[k:]
		}
		if (s.file != nil) != (n > 100) || s.size != int64(n) {
			t.Fatalf("%d bytes: in a file %v, size %d", n, s.file != nil, s.size)
		}
		for range 2 {
			if got, err := io.ReadAll(s.reader()); err != nil || !bytes.Equal(got, want) {
				t.Fatalf("%d bytes: read %d, %v", n, len(got), err)
			}
		}
		if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
			t.Fatalf("%d bytes: %d files left, %v", n, len(left), err)
		}
		s.close()
	}
}
