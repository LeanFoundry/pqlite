package copy

import (
	"reflect"
	"testing"
)

// fieldStrings shows the fields as strings, with NULL as "<NULL>" (no test value is that).
func fieldStrings(fs []Field) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = string(f.Val)
		if f.Null {
			out[i] = "<NULL>"
		}
	}
	return out
}

func TestSplit(t *testing.T) {
	text := &Options{Delim: '\t', Null: `\N`}
	for _, c := range []struct {
		name string
		o    *Options
		in   string
		want []string
	}{
		{"one field", text, "abc", []string{"abc"}},
		{"empty line", text, "", []string{""}},
		{"empty fields", text, "\t\t", []string{"", "", ""}},
		{"fields", text, "a\tb c\td", []string{"a", "b c", "d"}},
		{"null", text, `a` + "\t" + `\N` + "\t" + `b`, []string{"a", "<NULL>", "b"}},
		{"null alone", text, `\N`, []string{"<NULL>"}},
		{"escaped backslash and N is not null", text, `\\N`, []string{`\N`}},
		{"null marker with more text", text, `\Nx`, []string{"Nx"}},
		{"backslash at the end is dropped", text, `a\`, []string{"a"}},
		{"backslash at the end does not count for the null marker", text, `\N\`, []string{"<NULL>"}},
		{"backslash alone", text, `\`, []string{""}},
		{"custom null", &Options{Delim: '\t', Null: "NA"}, "NA\tNAN\tna", []string{"<NULL>", "NAN", "na"}},
		{"empty null marker", &Options{Delim: '\t', Null: ""}, "\ta\t", []string{"<NULL>", "a", "<NULL>"}},
		{"empty null marker, empty line", &Options{Delim: '\t', Null: ""}, "", []string{"<NULL>"}},
		{"custom delimiter", &Options{Delim: '|', Null: `\N`}, "a|b\tc|", []string{"a", "b\tc", ""}},
		{"escaped delimiter", text, "a\\\tb\tc", []string{"a\tb", "c"}},
		{"escaped custom delimiter", &Options{Delim: '|', Null: `\N`}, `a\|b|c`, []string{"a|b", "c"}},
		{"control delimiter", &Options{Delim: 1, Null: `\N`}, "a\x01b", []string{"a", "b"}},

		{"backspace", text, `\b`, []string{"\b"}},
		{"form feed", text, `\f`, []string{"\f"}},
		{"newline", text, `\n`, []string{"\n"}},
		{"carriage return", text, `\r`, []string{"\r"}},
		{"tab", text, `\t`, []string{"\t"}},
		{"vertical tab", text, `\v`, []string{"\v"}},
		{"other character", text, `\q\.\"\ `, []string{`q."` + " "}},
		{"octal 3 digits", text, `\101`, []string{"A"}},
		{"octal 2 digits", text, `\12x`, []string{"\nx"}},
		{"octal 1 digit", text, `\7`, []string{"\a"}},
		{"octal stops at 3 digits", text, `\1234`, []string{"S4"}},
		{"octal stops at a non-octal digit", text, `\18`, []string{"\x018"}},
		{"hex 2 digits", text, `\x41`, []string{"A"}},
		{"hex 1 digit", text, `\x4g`, []string{"\x04g"}},
		{"hex upper case", text, `\x4A\x4a`, []string{"JJ"}},
		{"hex three digits", text, `\x414`, []string{"A4"}},
		{"hex without digit", text, `\xg`, []string{"xg"}},
		{"hex at the end", text, `\x`, []string{"x"}},
		{"octal makes a character", text, `\303\251`, []string{"é"}},
		{"hex makes a character", text, `\xc3\xa9`, []string{"é"}},
		{"escape of a multibyte character", text, `\é`, []string{"é"}},
		{"escaped tab does not split", text, `a\` + "\t" + `b`, []string{"a\tb"}},
	} {
		got, err := NewSplitter(c.o).Split([]byte(c.in))
		if err != nil {
			t.Errorf("%s: %q: %v", c.name, c.in, err)
		} else if g := fieldStrings(got); !reflect.DeepEqual(g, c.want) {
			t.Errorf("%s: %q\n got %q\nwant %q", c.name, c.in, g, c.want)
		}
	}
}

// TestSplitInvalid: a byte 0 or a byte of 0x80 and above that an escape makes must be valid UTF8 in
// the field; the same bytes written out are checked when the line is read.
func TestSplitInvalid(t *testing.T) {
	o := &Options{Delim: '\t', Null: `\N`}
	for _, c := range []struct{ in, msg string }{
		{`\0`, badUTF8 + "0x00"},
		{`\000`, badUTF8 + "0x00"},
		{`\x00`, badUTF8 + "0x00"},
		{`a\377`, badUTF8 + "0xff"},
		{`\777`, badUTF8 + "0xff"},
		{`\xff`, badUTF8 + "0xff"},
		{`\303`, badUTF8 + "0xc3"},
		{`\303x`, badUTF8 + "0xc3 0x78"},
		{`ok` + "\t" + `\x80`, badUTF8 + "0x80"},
		{`\xe6\x97`, badUTF8 + "0xe6 0x97"},
	} {
		_, err := NewSplitter(o).Split([]byte(c.in))
		wantError(t, c.in, err, "22021", c.msg)
	}
	// A field that is the null marker is not checked, whatever it would de-escape to.
	got, err := NewSplitter(&Options{Delim: '\t', Null: `\377`}).Split([]byte(`\377`))
	if err != nil || !got[0].Null {
		t.Errorf("null marker: %v, %v", got, err)
	}
}

// TestSplitReuse: the Splitter reuses its buffers and the fields of a call are not changed by it.
func TestSplitReuse(t *testing.T) {
	s := NewSplitter(&Options{Delim: '\t', Null: `\N`})
	for _, in := range []string{"aaaa\tbbbb\tcccc", "x", `\N` + "\t" + `\\` + "\t" + `\x41`, "", "a\tb\tc\td\te"} {
		got, err := s.Split([]byte(in))
		want, _ := NewSplitter(&Options{Delim: '\t', Null: `\N`}).Split([]byte(in))
		if err != nil || !reflect.DeepEqual(fieldStrings(got), fieldStrings(want)) {
			t.Errorf("%q: got %q, %v; want %q", in, fieldStrings(got), err, fieldStrings(want))
		}
	}
}

// TestCheckExtraMissing: a line with too many fields is the error before any conversion; one with too
// few is the error only after the fields it has were converted, so the caller sees a bad value of an
// earlier column first.
func TestCheckExtraMissing(t *testing.T) {
	cols := []string{"a", "b", "c"}
	for _, c := range []struct {
		n              int
		extra, missing string
	}{
		{3, "", ""},
		{4, "extra data after last expected column", ""},
		{9, "extra data after last expected column", ""},
		{2, "", `missing data for column "c"`},
		{1, "", `missing data for column "b"`},
		{0, "", `missing data for column "a"`},
	} {
		for _, k := range []struct {
			name string
			err  error
			want string
		}{{"CheckExtra", CheckExtra(c.n, len(cols)), c.extra}, {"CheckMissing", CheckMissing(c.n, cols), c.missing}} {
			if k.want == "" {
				if k.err != nil {
					t.Errorf("%d fields: %s: %v", c.n, k.name, k.err)
				}
				continue
			}
			wantError(t, k.name, k.err, "22P04", k.want)
		}
	}
	// A table without columns has no extra data check (attr_count > 0).
	if err := CheckExtra(3, 0); err != nil {
		t.Errorf("no columns: %v", err)
	}
}

func TestCheckHeader(t *testing.T) {
	o := &Options{Delim: '\t', Null: "NULL"}
	cols := []string{"a", "bb"}
	s := NewSplitter(o)
	for _, c := range []struct{ line, msg string }{
		{"a\tbb", ""},
		{"a", "wrong number of fields in header line: got 1, expected 2"},
		{"", "wrong number of fields in header line: got 1, expected 2"},
		{"a\tbb\tc", "wrong number of fields in header line: got 3, expected 2"},
		{"x\tbb", `column name mismatch in header line field 1: got "x", expected "a"`},
		{"a\tBB", `column name mismatch in header line field 2: got "BB", expected "bb"`},
		{"a\tNULL", `column name mismatch in header line field 2: got null value ("NULL"), expected "bb"`},
		{"a\t", `column name mismatch in header line field 2: got "", expected "bb"`},
		{`a` + "\t" + `\142\142`, ""},
	} {
		fs, err := s.Split([]byte(c.line))
		if err != nil {
			t.Fatal(err)
		}
		err = o.CheckHeader(fs, cols)
		if c.msg == "" {
			if err != nil {
				t.Errorf("%q: %v", c.line, err)
			}
			continue
		}
		wantError(t, c.line, err, "22P04", c.msg)
	}
}
