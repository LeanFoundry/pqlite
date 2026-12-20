package session

import "testing"

func TestParseBool(t *testing.T) {
	for in, want := range map[string]bool{
		"t": true, "tr": true, "TRUE": true, "True": true, "y": true, "yes": true, "YE": true, "on": true, "ON": true, "1": true,
		"f": false, "fa": false, "False": false, "n": false, "NO": false, "of": false, "off": false, "OFF": false, "0": false,
	} {
		if got, ok := parseBool(in); !ok || got != want {
			t.Errorf("parseBool(%q) = %v, %v; want %v, true", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "o", "onn", "offf", "truee", "yess", "nope", "2", "10", "00", " on", "on ", "maybe"} {
		if got, ok := parseBool(in); ok {
			t.Errorf("parseBool(%q) = %v, true; want it refused", in, got)
		}
	}
}

func TestQuoteIdentifier(t *testing.T) {
	for in, want := range map[string]string{
		"a": "a", "a_b1": "a_b1", "B c": `"B c"`, "": `""`, "a,b": `"a,b"`, "1a": `"1a"`,
		`a"b`: `"a""b"`, "$user": `"$user"`, "Public": `"Public"`, "select": `"select"`, "public": "public",
	} {
		if got := quoteIdentifier(in); got != want {
			t.Errorf("quoteIdentifier(%q) = %q, want %q", in, got, want)
		}
	}
}
