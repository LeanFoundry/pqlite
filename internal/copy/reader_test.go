package copy

import (
	"fmt"
	"io"
	"math/rand"
	"reflect"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// result is what a Reader gave for an input: the lines, the error that ended them (empty for the end
// of the input) and the line number at the end.
type result struct {
	Lines  []string
	Err    string
	LineNo uint64
}

func (r result) String() string { return fmt.Sprintf("%q err %q line %d", r.Lines, r.Err, r.LineNo) }

// readChunks feeds the chunks to a Reader, reads all the lines it can after each, closes it and reads
// the rest.
func readChunks(chunks ...string) result {
	var rd Reader
	var res result
	drain := func() bool {
		for {
			line, err := rd.Next()
			switch err {
			case nil:
				res.Lines = append(res.Lines, string(line))
			case ErrNeedData:
				return false
			case io.EOF:
				return true
			default:
				res.Err = err.Error()
				if pe, ok := err.(*pgerr.Error); ok && pe.Hint != "" {
					res.Err += " / " + pe.Hint
				}
				return true
			}
		}
	}
	for _, c := range chunks {
		rd.Write([]byte(c))
		if drain() {
			res.LineNo = rd.LineNo()
			return res
		}
	}
	rd.Close()
	drain()
	res.LineNo = rd.LineNo()
	return res
}

const (
	hintCR   = `literal carriage return found in data / Use "\r" to represent carriage return.`
	hintNL   = `literal newline found in data / Use "\n" to represent newline.`
	notAlone = "end-of-copy marker is not alone on its line"
	style    = "end-of-copy marker does not match previous newline style"
	badUTF8  = `invalid byte sequence for encoding "UTF8": `
)

var readerCases = []struct {
	name, in string
	want     result
}{
	{"empty", "", result{nil, "", 1}},
	{"one empty line", "\n", result{[]string{""}, "", 2}},
	{"lines", "a\nb\n", result{[]string{"a", "b"}, "", 3}},
	{"no line end at the end", "a\nb", result{[]string{"a", "b"}, "", 2}},
	{"crnl", "a\r\nb\r\n", result{[]string{"a", "b"}, "", 3}},
	{"cr", "a\rb\r", result{[]string{"a", "b"}, "", 3}},
	{"cr alone at the end of the first line", "a\r", result{[]string{"a"}, "", 2}},
	{"carriage return in a newline file", "a\nb\rc\n", result{[]string{"a"}, hintCR, 2}},
	{"newline in a crnl file", "a\r\nb\nc\r\n", result{[]string{"a"}, hintNL, 2}},
	{"newline in a cr file", "a\rb\nc\r", result{[]string{"a"}, hintNL, 2}},
	{"lone cr in a crnl file", "a\r\nb\rc\r\n", result{[]string{"a"}, hintCR, 2}},
	{"lone cr at the end of a crnl file", "a\r\nb\r", result{[]string{"a"}, hintCR, 2}},
	{"marker", "a\n\\.\nb\n", result{[]string{"a"}, "", 2}},
	{"marker first", "\\.\n", result{nil, "", 1}},
	{"marker crnl", "a\r\n\\.\r\nb\r\n", result{[]string{"a"}, "", 2}},
	{"marker cr", "a\r\\.\rb\r", result{[]string{"a"}, "", 2}},
	{"marker crnl first", "\\.\r\n", result{nil, "", 1}},
	{"marker cr first", "\\.\rx", result{nil, "", 1}},
	{"marker nl then garbage", "\\.\n\xff\x00", result{nil, "", 1}},
	{"marker without a line end", "a\n\\.", result{[]string{"a"}, notAlone, 2}},
	{"marker with a text after it", "a\n\\.x\n", result{[]string{"a"}, notAlone, 2}},
	{"marker after data", "a\nb\\.\n", result{[]string{"a"}, notAlone, 2}},
	{"marker after a backslash pair", "a\n\\\\\\.\n", result{[]string{"a"}, notAlone, 2}},
	{"marker with crnl in a nl file", "a\n\\.\r\n", result{[]string{"a"}, style, 2}},
	{"marker with nl in a crnl file", "a\r\n\\.\n", result{[]string{"a"}, style, 2}},
	{"marker with a cr in a crnl file", "a\r\n\\.\r", result{[]string{"a"}, notAlone, 2}},
	{"marker with nl in a cr file", "a\r\\.\n", result{[]string{"a"}, style, 2}},
	{"marker with x after the cr in crnl", "a\r\n\\.x", result{[]string{"a"}, notAlone, 2}},
	{"escaped backslash and dot", "a\n\\\\.\n", result{[]string{"a", "\\\\."}, "", 3}},
	{"backslash before the newline", "a\\\nb\nc\n", result{[]string{"a\\\nb", "c"}, "", 3}},
	{"backslash at the end", "a\n\\", result{[]string{"a", "\\"}, "", 2}},
	{"backslash then cr in a nl file", "a\nb\\\rc\n", result{[]string{"a", "b\\\rc"}, "", 3}},
	{"multibyte", "é\n日本\n", result{[]string{"é", "日本"}, "", 3}},
	{"invalid byte", "a\nb\xff\nc\n", result{[]string{"a"}, badUTF8 + "0xff", 2}},
	{"invalid after the marker", "a\n\\.\n\xff", result{[]string{"a"}, "", 2}},
	{"cut character at the end", "a\n\xe6\x97", result{[]string{"a"}, badUTF8 + "0xe6 0x97", 2}},
	{"cut character then marker", "a\n\xe6\x97\\.\n", result{[]string{"a"}, badUTF8 + "0xe6 0x97 0x5c", 2}},
	{"byte 0", "a\x00b\n", result{nil, badUTF8 + "0x00", 1}},
	{"overlong", "\xc0\x80\n", result{nil, badUTF8 + "0xc0 0x80", 1}},
	{"surrogate", "\xed\xa0\x80\n", result{nil, badUTF8 + "0xed 0xa0 0x80", 1}},
	{"crnl first line then lf only data", "a\r\n\r\n", result{[]string{"a", ""}, "", 3}},
	{"empty lines", "\n\n\n", result{[]string{"", "", ""}, "", 4}},
}

func TestReader(t *testing.T) {
	for _, c := range readerCases {
		if got := readChunks(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %q\n got %v\nwant %v", c.name, c.in, got, c.want)
		}
	}
}

// TestReaderSplitAtEveryByte feeds each input in two pieces split at every offset, and one byte at a
// time: the lines, the error and the line number are those of the input in one piece.
func TestReaderSplitAtEveryByte(t *testing.T) {
	check := func(in string) {
		t.Helper()
		want := readChunks(in)
		var one []string
		for i := range len(in) {
			one = append(one, in[i:i+1])
			if got := readChunks(in[:i], in[i:]); !reflect.DeepEqual(got, want) {
				t.Fatalf("%q split at %d\n got %v\nwant %v", in, i, got, want)
			}
		}
		if got := readChunks(one...); !reflect.DeepEqual(got, want) {
			t.Fatalf("%q byte by byte\n got %v\nwant %v", in, got, want)
		}
	}
	for _, c := range readerCases {
		check(c.in)
	}
	// Random inputs from the characters that matter to the scan.
	alphabet := []string{"a", "\n", "\r", "\\", ".", "é", "\xff", "\xe6", "\x97", "\x00", " "}
	rng := rand.New(rand.NewSource(1))
	for range 3000 {
		var b strings.Builder
		for range rng.Intn(14) {
			b.WriteString(alphabet[rng.Intn(len(alphabet))])
		}
		check(b.String())
		// Random pieces.
		in := b.String()
		want := readChunks(in)
		var pieces []string
		for rest := in; rest != ""; {
			n := 1 + rng.Intn(len(rest))
			pieces = append(pieces, rest[:n])
			rest = rest[n:]
		}
		if got := readChunks(pieces...); !reflect.DeepEqual(got, want) {
			t.Fatalf("%q in pieces %q\n got %v\nwant %v", in, pieces, got, want)
		}
	}
}

func TestReaderNeedData(t *testing.T) {
	var r Reader
	r.Write([]byte("ab"))
	if _, err := r.Next(); err != ErrNeedData {
		t.Fatalf("a line without its end: %v", err)
	}
	if r.Buffered() != 2 {
		t.Errorf("Buffered = %d, want 2", r.Buffered())
	}
	r.Write([]byte("c\r"))
	if _, err := r.Next(); err != ErrNeedData {
		t.Fatalf("a cr at the end of the data may be the start of a crnl: %v", err)
	}
	r.Write([]byte("\nd"))
	if line, err := r.Next(); err != nil || string(line) != "abc" {
		t.Fatalf("got %q, %v", line, err)
	}
	if _, err := r.Next(); err != ErrNeedData {
		t.Fatal(err)
	}
	r.Close()
	if line, err := r.Next(); err != nil || string(line) != "d" {
		t.Fatalf("got %q, %v", line, err)
	}
	if _, err := r.Next(); err != io.EOF {
		t.Fatalf("got %v, want io.EOF", err)
	}
	r.Write([]byte("more\n"))
	if _, err := r.Next(); err != io.EOF {
		t.Fatalf("data after the end: %v", err)
	}
}

// TestReaderErrorIsSticky: after an error the same error comes back, and the line number stays.
func TestReaderErrorIsSticky(t *testing.T) {
	var r Reader
	r.Write([]byte("a\nb\rc\n"))
	r.Close()
	if _, err := r.Next(); err != nil {
		t.Fatal(err)
	}
	_, err1 := r.Next()
	_, err2 := r.Next()
	if err1 == nil || err1 != err2 || r.LineNo() != 2 {
		t.Fatalf("%v, %v, line %d", err1, err2, r.LineNo())
	}
	pe := err1.(*pgerr.Error)
	if pe.Code != pgerr.BadCopyFileFormat {
		t.Errorf("code %s", pe.Code)
	}
}

// TestReaderNextLine: the header line is read even at the end of the input.
func TestReaderNextLine(t *testing.T) {
	for _, c := range []struct {
		in   string
		line string
		done bool
	}{
		{"", "", true},
		{"a\n", "a", false},
		{"a", "a", true},
		{"\\.\n", "", true},
	} {
		var r Reader
		r.Write([]byte(c.in))
		r.Close()
		line, done, err := r.NextLine()
		if err != nil || string(line) != c.line || done != c.done {
			t.Errorf("%q: got %q, %v, %v; want %q, %v", c.in, line, done, err, c.line, c.done)
		}
	}
}

// TestReaderLongLine: a line of a few MB in pieces of 7 bytes.
func TestReaderLongLine(t *testing.T) {
	line := strings.Repeat("0123456789abcdef", 1<<17)
	var r Reader
	for i := 0; i < len(line); i += 7 {
		r.Write([]byte(line[i:min(i+7, len(line))]))
		if _, err := r.Next(); err != ErrNeedData {
			t.Fatal(err)
		}
	}
	r.Write([]byte("\n"))
	got, err := r.Next()
	if err != nil || string(got) != line {
		t.Fatalf("got %d bytes, %v", len(got), err)
	}
	if cap(got) != len(got) {
		t.Errorf("the line has capacity %d, want %d: an append must not write into the buffer", cap(got), len(got))
	}
	if r.Held() < len(line) {
		t.Errorf("Held = %d for a line of %d", r.Held(), len(line))
	}
	// The next Write gives the memory back.
	r.Write([]byte("x\n"))
	if r.Held() > 4096 {
		t.Errorf("Held = %d after the long line", r.Held())
	}
	if next, err := r.Next(); err != nil || string(next) != "x" {
		t.Errorf("got %q, %v", next, err)
	}
}
