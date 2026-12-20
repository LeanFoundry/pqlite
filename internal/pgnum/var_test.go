package pgnum

import (
	"encoding/hex"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestParseFormatRoundTrip: numeric_out(numeric_in(s)) is s for canonical text, and parsing the
// output of a parsed value gives the same value, so the display scale survives.
func TestParseFormatRoundTrip(t *testing.T) {
	for _, s := range []string{"0", "0.0", "0.00", "1", "-1", "1.5", "1.50", "-0.0001", "10000", "10000.0001",
		"9999.9999", "0.00009999", "1000000000000", "123456789012345678901234567890.123456789012345678901234567890",
		"NaN", "Infinity", "-Infinity", "-0.000000000000000000000000001", "100", "99999999999999999999"} {
		v, err := Parse(s)
		if err != nil {
			t.Errorf("Parse(%q): %v", s, err)
			continue
		}
		if got := v.String(); got != s {
			t.Errorf("Parse(%q).String() = %q", s, got)
		}
	}

	rng := rand.New(rand.NewPCG(7, 11))
	for i := 0; i < 5000; i++ {
		s := randomNumeric(rng)
		v, err := Parse(s)
		if err != nil {
			t.Fatalf("Parse(%q): %v", s, err)
		}
		out := v.String()
		if out != s {
			t.Fatalf("Parse(%q).String() = %q", s, out)
		}
		back, err := Parse(out)
		if err != nil || Cmp(v, back) != 0 || back.dscale != v.dscale || back.weight != v.weight || len(back.digits) != len(v.digits) {
			t.Fatalf("Parse(%q) = %+v, then %+v, %v", out, v, back, err)
		}
	}
}

// randomNumeric returns canonical numeric_out text: no leading zeros, no negative zero.
func randomNumeric(rng *rand.Rand) string {
	digits := func(n int) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = byte('0' + rng.IntN(10))
		}
		return string(b)
	}
	if rng.IntN(20) == 0 {
		return [...]string{"NaN", "Infinity", "-Infinity"}[rng.IntN(3)]
	}
	var intPart string
	if n := rng.IntN(30); n > 0 {
		intPart = strings.TrimLeft(digits(n), "0")
	}
	frac := digits(rng.IntN(40))
	if rng.IntN(4) == 0 {
		frac = strings.Repeat("0", rng.IntN(8))
	}
	if intPart == "" {
		intPart = "0"
	}
	s := intPart
	if frac != "" {
		s += "." + frac
	}
	if rng.IntN(2) == 0 && strings.Trim(s, "0.") != "" {
		s = "-" + s
	}
	return s
}

func TestParseErrors(t *testing.T) {
	for _, tt := range []struct{ in, code, msg string }{
		{"", "22P02", `invalid input syntax for type numeric: ""`},
		{"1e", "22P02", `invalid input syntax for type numeric: "1e"`},
		{"  1 2", "22P02", `invalid input syntax for type numeric: "  1 2"`},
		{"1e131072", "22003", "value overflows numeric format"},
		{"1e-16384", "22003", "value overflows numeric format"},
		{"0." + strings.Repeat("0", 16383) + "1", "22003", "value overflows numeric format"},
	} {
		_, err := Parse(tt.in)
		if got, want := errText(err), tt.code+": "+tt.msg; got != want {
			t.Errorf("Parse(%.30q) error %q, want %q", tt.in, got, want)
		}
	}
	// The limits: 131,072 digits before the point and a scale of 16,383 are the largest values.
	if v, err := Parse(strings.Repeat("9", 131072)); err != nil || len(v.String()) != 131072 {
		t.Errorf("131072 digits: %v", err)
	}
	if _, err := Parse(strings.Repeat("9", 131073)); err == nil {
		t.Error("131073 digits parsed")
	}
	if v, err := Parse("0." + strings.Repeat("0", 16382) + "1"); err != nil || v.dscale != 16383 {
		t.Errorf("scale 16383: %v", err)
	}
}

func TestInt64(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want int64
		ok   bool
	}{
		{"0", 0, true}, {"0.5", 1, true}, {"-0.5", -1, true}, {"0.49", 0, true}, {"2.5", 3, true}, {"-2.5", -3, true},
		{"9223372036854775807", 9223372036854775807, true}, {"9223372036854775807.4", 9223372036854775807, true},
		{"9223372036854775807.5", 0, false}, {"9223372036854775808", 0, false},
		{"-9223372036854775808", -9223372036854775808, true}, {"-9223372036854775808.4", -9223372036854775808, true},
		{"-9223372036854775808.5", 0, false}, {"-9223372036854775809", 0, false},
		{"10000000000", 10000000000, true}, {"1e100", 0, false}, {"NaN", 0, false}, {"Infinity", 0, false},
	} {
		v, err := Parse(tt.in)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := v.Int64(); got != tt.want || ok != tt.ok {
			t.Errorf("Int64(%s) = %d, %v; want %d, %v", tt.in, got, ok, tt.want, tt.ok)
		}
		if tt.ok {
			if back := FromInt64(tt.want); back.String() != strconv.FormatInt(tt.want, 10) {
				t.Errorf("FromInt64(%d) = %s", tt.want, back)
			}
		}
	}
}

func mustParse(t *testing.T, s string) Var {
	t.Helper()
	v, err := Parse(s)
	if err != nil {
		t.Fatalf("Parse(%q): %v", s, err)
	}
	return v
}

// TestSpecialValues: the NaN and infinity rules of numeric_add, numeric_sub and numeric_round,
// and the order of cmp_numerics.
func TestSpecialValues(t *testing.T) {
	for _, tt := range []struct{ a, b, add, sub string }{
		{"NaN", "1", "NaN", "NaN"},
		{"Infinity", "Infinity", "Infinity", "NaN"},
		{"Infinity", "-Infinity", "NaN", "Infinity"},
		{"-Infinity", "-Infinity", "-Infinity", "NaN"},
		{"-Infinity", "Infinity", "NaN", "-Infinity"},
		{"1", "Infinity", "Infinity", "-Infinity"},
		{"1", "-Infinity", "-Infinity", "Infinity"},
		{"-Infinity", "1.5", "-Infinity", "-Infinity"},
		{"1.50", "-1.5", "0.00", "3.00"},
		{"0.1", "0.2", "0.3", "-0.1"},
	} {
		a, b := mustParse(t, tt.a), mustParse(t, tt.b)
		if r, err := Add(a, b); err != nil || r.String() != tt.add {
			t.Errorf("%s + %s = %v, %v; want %s", tt.a, tt.b, r, err, tt.add)
		}
		if r, err := Sub(a, b); err != nil || r.String() != tt.sub {
			t.Errorf("%s - %s = %v, %v; want %s", tt.a, tt.b, r, err, tt.sub)
		}
	}
	ordered := []string{"-Infinity", "-1.5", "0", "1.5", "Infinity", "NaN"}
	for i, a := range ordered {
		for j, b := range ordered {
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if got := Cmp(mustParse(t, a), mustParse(t, b)); got != want {
				t.Errorf("Cmp(%s, %s) = %d, want %d", a, b, got, want)
			}
		}
	}
	for _, s := range []string{"NaN", "Infinity", "-Infinity"} {
		if r, err := Round(mustParse(t, s), 2); err != nil || r.String() != s {
			t.Errorf("Round(%s, 2) = %v, %v", s, r, err)
		}
		if r, err := Trunc(mustParse(t, s), -2); err != nil || r.String() != s {
			t.Errorf("Trunc(%s, -2) = %v, %v", s, r, err)
		}
	}
	// The sum of two values just below the limit overflows the stored weight.
	big := mustParse(t, strings.Repeat("9", 131072))
	if _, err := Add(big, mustParse(t, "1")); errText(err) != "22003: value overflows numeric format" {
		t.Errorf("max + 1: %v", err)
	}
}

// TestRoundTrunc: a negative scale rounds before the decimal point and the result has display
// scale 0; a carry out of the first digit adds a digit.
func TestRoundTrunc(t *testing.T) {
	for _, tt := range []struct {
		in           string
		scale        int32
		round, trunc string
	}{
		{"1.5", 0, "2", "1"}, {"-1.5", 0, "-2", "-1"}, {"2.49", 1, "2.5", "2.4"}, {"0.5", -1, "0", "0"},
		{"15", -1, "20", "10"}, {"9999.9999", 2, "10000.00", "9999.99"}, {"99995", -1, "100000", "99990"},
		{"0.00009999", 4, "0.0001", "0.0000"}, {"123.456", 5, "123.45600", "123.45600"},
		{"0.9", 0, "1", "0"}, {"-0.4", 0, "0", "0"}, {"5", -2147483648, "0", "0"},
	} {
		v := mustParse(t, tt.in)
		if r, err := Round(v, tt.scale); err != nil || r.String() != tt.round {
			t.Errorf("Round(%s, %d) = %v, %v; want %s", tt.in, tt.scale, r, err, tt.round)
		}
		if r, err := Trunc(v, tt.scale); err != nil || r.String() != tt.trunc {
			t.Errorf("Trunc(%s, %d) = %v, %v; want %s", tt.in, tt.scale, r, err, tt.trunc)
		}
		if v.String() != tt.in {
			t.Errorf("Round or Trunc changed its argument: %s became %s", tt.in, v)
		}
	}
}

func TestTypmod(t *testing.T) {
	typmod := func(p, s int) int32 {
		tm, err := MakeTypmod(p, s)
		if err != nil {
			t.Fatal(err)
		}
		return tm
	}
	if tm := typmod(10, 2); tm != 655366 || TypmodPrecision(tm) != 10 || TypmodScale(tm) != 2 {
		t.Errorf("typmod(10,2) = %d", tm)
	}
	if tm := typmod(3, -2); tm != 198658 || TypmodPrecision(tm) != 3 || TypmodScale(tm) != -2 {
		t.Errorf("typmod(3,-2) = %d, scale %d", tm, TypmodScale(tm))
	}
	for _, tt := range []struct {
		p, s int
		msg  string
	}{
		{0, 0, "NUMERIC precision 0 must be between 1 and 1000"},
		{1001, 0, "NUMERIC precision 1001 must be between 1 and 1000"},
		{5, -1001, "NUMERIC scale -1001 must be between -1000 and 1000"},
		{5, 1001, "NUMERIC scale 1001 must be between -1000 and 1000"},
	} {
		if _, err := MakeTypmod(tt.p, tt.s); errText(err) != "22023: "+tt.msg {
			t.Errorf("MakeTypmod(%d, %d): %v", tt.p, tt.s, err)
		}
	}
	for _, tt := range []struct {
		in       string
		p, s     int
		out, det string
	}{
		{"1.555", 10, 2, "1.56", ""},
		{"100000000", 10, 2, "", "A field with precision 10, scale 2 must round to an absolute value less than 10^8."},
		{"0.9999", 3, 3, "", "A field with precision 3, scale 3 must round to an absolute value less than 1."},
		{"Infinity", 5, 2, "", "A field with precision 5, scale 2 cannot hold an infinite value."},
		{"NaN", 5, 2, "NaN", ""},
		{"0.0", 1, 0, "0", ""},
	} {
		v, err := ParseTypmod(tt.in, typmod(tt.p, tt.s))
		if tt.det == "" {
			if err != nil || v.String() != tt.out {
				t.Errorf("%s as (%d,%d) = %v, %v; want %s", tt.in, tt.p, tt.s, v, err, tt.out)
			}
			continue
		}
		pe, _ := err.(*pgerr.Error)
		if pe == nil || pe.Code != "22003" || pe.Message != "numeric field overflow" || pe.Detail != tt.det {
			t.Errorf("%s as (%d,%d): %#v, want detail %q", tt.in, tt.p, tt.s, err, tt.det)
		}
	}
}

// TestWire: AppendWire and FromWire are inverse for stored values.
func TestWire(t *testing.T) {
	for _, s := range []string{"0", "0.00", "1.5", "-12345.6789", "10000000000000000", "NaN", "Infinity", "-Infinity"} {
		v := mustParse(t, s)
		b := v.AppendWire(nil)
		n := int(b[0])<<8 | int(b[1])
		digits := make([]int16, n)
		for i := range digits {
			digits[i] = int16(int(b[8+2*i])<<8 | int(b[9+2*i]))
		}
		back := FromWire(int(int16(int(b[2])<<8|int(b[3]))), uint16(b[4])<<8|uint16(b[5]), int(b[6])<<8|int(b[7]), digits)
		back, err := ApplyTypmod(back, -1)
		if err != nil || back.String() != s {
			t.Errorf("wire round trip of %s = %v, %v (%x)", s, back, err, b)
		}
	}
}

// TestFromInt64Wire: an int64 converts to stored form, so 10000 is sent as ndigits 1.
func TestFromInt64Wire(t *testing.T) {
	for _, tt := range []struct {
		n    int64
		want string
	}{
		{0, "0000000000000000"},
		{10000, "00010001000000000001"},
		{-10000, "00010001400000000001"},
		{12345, "0002000100000000" + "0001" + "0929"},
		{-9223372036854775808, "0005000440000000039a0d2c0170156516b0"},
	} {
		if got := hex.EncodeToString(FromInt64(tt.n).AppendWire(nil)); got != tt.want {
			t.Errorf("FromInt64(%d) sends %s, want %s", tt.n, got, tt.want)
		}
	}
}
