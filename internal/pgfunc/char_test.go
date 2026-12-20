package pgfunc_test

import (
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// "char" is a string of one byte, "" for the byte 0; name is a string. A case marked "golden" is a
// row of tests/golden/types/text/io.out.

func TestCharCompare(t *testing.T) {
	char := [6]int32{pgoid.F_CHAREQ, pgoid.F_CHARNE, pgoid.F_CHARLT, pgoid.F_CHARLE, pgoid.F_CHARGT, pgoid.F_CHARGE}
	var cases []fcase
	for _, c := range []struct {
		a, b string
		sign int
	}{
		{"a", "a", 0},
		{"a", "B", 1},    // golden: 'a'::"char" < 'B'::"char" is f
		{"\xff", "a", 1}, // golden: E'\\377'::"char" > 'a'::"char" is t: unsigned bytes (char.c:163)
		{"", "a", -1},    // the byte 0 sorts first
		{"", "", 0},
	} {
		cases = append(cases, three(char, c.a, c.b, c.sign)...)
	}
	cases = append(cases, fcase{pgoid.F_CHAREQ, args(nil, "a"), nil, ""})
	runCases(t, cases)
}

func TestNameCompare(t *testing.T) {
	name := [6]int32{pgoid.F_NAMEEQ, pgoid.F_NAMENE, pgoid.F_NAMELT, pgoid.F_NAMELE, pgoid.F_NAMEGT, pgoid.F_NAMEGE}
	var cases []fcase
	for _, c := range []struct {
		a, b string
		sign int
	}{
		{"abc", "abc", 0},
		{"a", "B", 1}, // golden: 'a'::name < 'B'::name is f
		{"ab", "abc", -1},
		{"", "a", -1},
		{"é", "z", 1},
		{"a ", "a", 1}, // a name keeps its blanks
	} {
		cases = append(cases, three(name, c.a, c.b, c.sign)...)
	}
	cases = append(cases, fcase{pgoid.F_NAMEEQ, args("a", nil), nil, ""})
	runCases(t, cases)
}
