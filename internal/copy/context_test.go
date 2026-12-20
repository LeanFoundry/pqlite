package copy

import (
	"strings"
	"testing"
)

func TestClip(t *testing.T) {
	a100 := strings.Repeat("a", 100)
	for _, c := range []struct{ in, want string }{
		{"", ""},
		{"abc", "abc"},
		{a100, a100},
		{a100 + "b", a100 + "..."},
		{strings.Repeat("a", 500), a100 + "..."},
		// 99 bytes and a 2-byte character: 101 bytes, cut before the character.
		{strings.Repeat("a", 99) + "é", strings.Repeat("a", 99) + "..."},
		// 98 bytes and a 2-byte character: 100 bytes, shown whole.
		{strings.Repeat("a", 98) + "é", strings.Repeat("a", 98) + "é"},
		{strings.Repeat("a", 98) + "éx", strings.Repeat("a", 98) + "é..."},
		{strings.Repeat("日", 34), strings.Repeat("日", 33) + "..."},
		// A C string ends at the byte 0.
		{"ab\x00cd", "ab"},
		{a100 + "b\x00", a100 + "..."},
		{"a\x00" + a100 + "bc", "a"},
	} {
		if got := Clip([]byte(c.in)); got != c.want {
			t.Errorf("%q: got %q, want %q", c.in, got, c.want)
		}
	}
}

func TestContexts(t *testing.T) {
	if got := ColumnContext("t", 3, "a", []byte("xy"), false); got != `COPY t, line 3, column a: "xy"` {
		t.Errorf("got %q", got)
	}
	if got := ColumnContext("t", 3, "a", nil, true); got != `COPY t, line 3, column a: null input` {
		t.Errorf("got %q", got)
	}
	if got := ColumnContext("t", 12, "col", []byte(strings.Repeat("z", 101)), false); got != `COPY t, line 12, column col: "`+strings.Repeat("z", 100)+`..."` {
		t.Errorf("got %q", got)
	}
	if got := LineContext("t", 7, []byte("1\t2")); got != "COPY t, line 7: \"1\t2\"" {
		t.Errorf("got %q", got)
	}
	if got := LineNumberContext("t", 1<<40); got != "COPY t, line 1099511627776" {
		t.Errorf("got %q", got)
	}
}
