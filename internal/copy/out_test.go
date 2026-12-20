package copy

import (
	"io"
	"math/rand"
	"reflect"
	"testing"
)

func TestAppendField(t *testing.T) {
	o := &Options{Delim: '\t', Null: `\N`}
	pipe := &Options{Delim: '|', Null: `\N`}
	ctl := &Options{Delim: 1, Null: `\N`}
	for _, c := range []struct {
		o        *Options
		in, want string
	}{
		{o, "", ""},
		{o, "abc é", "abc é"},
		{o, "a\bb\fc\nd\re\tf\vg", `a\bb\fc\nd\re\tf\vg`},
		{o, `a\b`, `a\\b`},
		{o, `\N`, `\\N`},
		{o, `\.`, `\\.`},
		{o, "\x01\x02\x1f\x7f", "\x01\x02\x1f\x7f"},
		{o, "|", "|"},
		{pipe, "a|b\tc", `a\|b\tc`},
		{pipe, `\|`, `\\\|`},
		{ctl, "a\x01b\x02", "a\\\x01b\x02"},
		{ctl, "\x01", "\\\x01"},
		{o, "a\x00b", "a"},
		{o, "\x00", ""},
	} {
		if got := string(c.o.AppendField(nil, []byte(c.in))); got != c.want {
			t.Errorf("delimiter %q: %q: got %q, want %q", c.o.Delim, c.in, got, c.want)
		}
	}
	// It appends.
	if got := string(o.AppendField([]byte("x"), []byte("a\tb"))); got != `xa\tb` {
		t.Errorf("got %q", got)
	}
}

func TestAppendRow(t *testing.T) {
	o := &Options{Delim: '\t', Null: `\N`}
	for _, c := range []struct {
		o    *Options
		row  [][]byte
		want string
	}{
		{o, [][]byte{[]byte("a"), nil, []byte("")}, "a\t\\N\t\n"},
		{o, [][]byte{nil}, "\\N\n"},
		{o, [][]byte{[]byte("a\nb")}, "a\\nb\n"},
		{o, nil, "\n"},
		{&Options{Delim: ',', Null: "NULL"}, [][]byte{nil, []byte("x,y"), []byte(`\N`)}, "NULL,x\\,y,\\\\N\n"},
		{&Options{Delim: ',', Null: ""}, [][]byte{nil, []byte("")}, ",\n"},
	} {
		if got := string(c.o.AppendRow(nil, c.row)); got != c.want {
			t.Errorf("%q: got %q, want %q", c.row, got, c.want)
		}
	}
}

func TestAppendHeader(t *testing.T) {
	o := &Options{Delim: '\t', Null: `\N`}
	if got := string(o.AppendHeader(nil, []string{"a", "b\tc", `d\e`, "é"})); got != "a\tb\\tc\td\\\\e\té\n" {
		t.Errorf("got %q", got)
	}
}

// TestRoundTrip writes random rows with AppendRow and reads them back with the Reader and the
// Splitter, for several delimiters and null markers, in chunks of random sizes. Values have the bytes
// that need escaping: line ends, backslash, dot, the delimiter and the null marker.
func TestRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	pieces := []string{"a", "é", "\n", "\r", "\t", "\\", ".", "N", "|", ",", "\b", "\f", "\v", "\x01", "NA", "\\N", "\\.", "0", "x", " ", "日"}
	total := 0
	defer func() {
		if total < 1000 {
			t.Errorf("only %d rows were round-tripped", total)
		}
	}()
	for _, o := range []*Options{
		{Delim: '\t', Null: `\N`},
		{Delim: '|', Null: "NA"},
		{Delim: ',', Null: ""},
		{Delim: 1, Null: `\N`},
		{Delim: ' ', Null: "N"},
	} {
		for range 300 {
			ncol := 1 + rng.Intn(4)
			var rows [][][]byte
			var data []byte
			for range rng.Intn(6) {
				row := make([][]byte, ncol)
				for i := range row {
					if rng.Intn(5) == 0 {
						continue // NULL
					}
					v := []byte{}
					for range rng.Intn(6) {
						v = append(v, pieces[rng.Intn(len(pieces))]...)
					}
					if string(v) == o.Null {
						// COPY TO does not tell a value that is the null marker from NULL.
						v = append(v, 'z')
					}
					row[i] = v
				}
				rows = append(rows, row)
				data = o.AppendRow(data, row)
			}
			if rng.Intn(2) == 0 {
				data = append(data, "\\.\n"...)
			}
			var r Reader
			sp := NewSplitter(o)
			var got [][][]byte
			for off, ended := 0, false; !ended; {
				n := min(1+rng.Intn(8), len(data)-off)
				r.Write(data[off : off+n])
				if off += n; off == len(data) {
					r.Close()
				}
				for !ended {
					line, err := r.Next()
					if err == ErrNeedData {
						break
					}
					if err == io.EOF {
						ended = true
						break
					}
					if err != nil {
						t.Fatalf("%+v: %v", o, err)
					}
					fs, err := sp.Split(line)
					if err != nil {
						t.Fatal(err)
					}
					row := make([][]byte, len(fs))
					for i, f := range fs {
						if !f.Null {
							row[i] = append([]byte{}, f.Val...)
						}
					}
					got = append(got, row)
				}
			}
			total += len(rows)
			if !reflect.DeepEqual(got, rows) && !(len(got) == 0 && len(rows) == 0) {
				t.Fatalf("%+v\n got %q\nwant %q", o, got, rows)
			}
		}
	}
}
