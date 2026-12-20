package pgnum

// The corpus generator: deterministic operand pairs for the operators of testdata/corpus. The
// recorder (record_test.go, tag pgrecord) runs every pair on the reference server and stores the
// operands with the result text, so a replay never needs the generator.

import (
	"math/rand/v2"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// corpusOps are the recorded operators; the index of an operator seeds its generator.
var corpusOps = []string{"add", "sub", "mul", "div", "mod", "power", "sqrt", "ln", "exp", "round", "trunc"}

const corpusRows = 10000

// operand classes; cOther marks an operand that is not drawn from the mixture.
const (
	cTypical = iota
	cLong
	cHuge
	cSmall
	cBoundary
	cSmallInt
	cSpecial
	cClasses
	cOther    = -1
	cZeroDiv  = 100 // forced zero divisor of div and mod
	cPowErr   = 101 // error case of power
	cPowSmall = 102 // base in [0.5, 2] with an integer exponent up to 2,000
)

type corpusRow struct {
	a, b   string // b is "-" for a one-operand operator
	ca, cb int
}

func opIndex(op string) int {
	for i, o := range corpusOps {
		if o == op {
			return i
		}
	}
	panic("unknown corpus operator " + op)
}

// genPairs returns the corpusRows operand pairs of an operator.
func genPairs(op string) [][2]string {
	rows := genRows(op)
	out := make([][2]string, len(rows))
	for i, r := range rows {
		out[i] = [2]string{r.a, r.b}
	}
	return out
}

func genRows(op string) []corpusRow {
	rng := rand.New(rand.NewPCG(0x3101, uint64(opIndex(op))))
	rows := make([]corpusRow, corpusRows)
	for i := range rows {
		rows[i] = genRow(rng, op)
	}
	return rows
}

func genRow(rng *rand.Rand, op string) corpusRow {
	switch op {
	case "add", "sub", "mul":
		a, ca := genOperand(rng)
		b, cb := genOperand(rng)
		return corpusRow{a, b, ca, cb}
	case "div", "mod":
		a, ca := genOperand(rng)
		b, cb := genOperand(rng)
		if rng.IntN(100) < 3 {
			b, cb = pick(rng, "0", "0.00", "0.0000"), cZeroDiv
		}
		return corpusRow{a, b, ca, cb}
	case "power":
		return genPower(rng)
	case "sqrt":
		a, ca := genOperand(rng)
		if rng.IntN(100) < 5 {
			// negative or special
			if rng.IntN(2) == 0 {
				return corpusRow{pick(rng, "NaN", "-Infinity", "-1", "-0.5", "-4"), "-", cOther, cOther}
			}
			return corpusRow{"-" + genTypical(rng), "-", cOther, cOther}
		}
		switch {
		case a == "-Infinity":
			a = "Infinity"
		case strings.HasPrefix(a, "-"):
			a = a[1:]
		}
		return corpusRow{a, "-", ca, cOther}
	case "ln":
		var a string
		switch r := rng.IntN(100); {
		case r < 85:
			a = scaled(rng, 1+rng.IntN(30), rng.IntN(601)-300)
		case r < 95:
			k := 1 + rng.IntN(60)
			if rng.IntN(2) == 0 {
				a = "1." + zeros(k-1) + "1"
			} else {
				a = "0." + strings.Repeat("9", k)
			}
		default:
			a = pick(rng, "0", "-1", "-0.5", "0.00", "NaN", "Infinity", "-Infinity", "-"+genTypical(rng))
		}
		return corpusRow{a, "-", cOther, cOther}
	case "exp":
		var a string
		switch r := rng.IntN(100); {
		case r < 70:
			a = genDecimal(rng, 50, 30)
		case r < 90:
			a = genDecimal(rng, 6000, 10)
		case r < 95:
			if rng.IntN(2) == 0 {
				a = withSign(rng, strconv.Itoa(6001+rng.IntN(1000000))+"."+genAnyDigits(rng, 1+rng.IntN(5)))
			} else {
				a = withSign(rng, genDigits(rng, 7+rng.IntN(30)))
			}
		default:
			a = pick(rng, "NaN", "Infinity", "-Infinity", "0", "0.00")
		}
		return corpusRow{a, "-", cOther, cOther}
	default: // round, trunc
		a, ca := genOperand(rng)
		var s int
		switch r := rng.IntN(100); {
		case r < 80:
			s = rng.IntN(41) - 10
		case r < 95:
			s = rng.IntN(3401) - 1200
		default:
			s = []int{2147483647, -2147483647, -2147483648, 16383, -16383, 16384, -16384}[rng.IntN(7)]
		}
		return corpusRow{a, strconv.Itoa(s), ca, cOther}
	}
}

// genPower: the base has at most 40 digits and |a| below 1e30 (that is 30 integer digits).
func genPower(rng *rand.Rand) corpusRow {
	if rng.IntN(100) < 10 {
		var a, b string
		switch rng.IntN(4) {
		case 0:
			a, b = pick(rng, "0", "0.00", "0.0"), "-"+strconv.Itoa(1+rng.IntN(5))
		case 1:
			a, b = "-"+strconv.Itoa(1+rng.IntN(9))+pick(rng, ".5", "", ".25"), pick(rng, "0.5", "1.5", "-0.5", "2.25", "0.1")
		case 2:
			a, b = pick(rng, "NaN", "Infinity", "-Infinity"), genTypical(rng)
			if rng.IntN(2) == 0 {
				a, b = b, a
			}
		default:
			a, b = pick(rng, "0", "NaN", "Infinity", "-Infinity", "-1", "1", "2"), pick(rng, "0", "NaN", "Infinity", "-Infinity", "-1", "1", "0.5")
		}
		return corpusRow{a, b, cPowErr, cPowErr}
	}
	r := rng.IntN(100)
	if r >= 90 {
		// integer exponent up to 2,000, base in [0.5, 2]
		a := strconv.FormatFloat(0.5+rng.Float64()*1.5, 'f', 1+rng.IntN(20), 64)
		return corpusRow{a, strconv.Itoa(rng.IntN(4001) - 2000), cPowSmall, cOther}
	}
	var a string
	for {
		var c int
		a, c = genOperand(rng)
		if c != cSpecial && strings.Count(a, ".") < 2 && countDigits(a) <= 40 && intDigits(a) <= 30 {
			break
		}
	}
	var b string
	switch {
	case r < 50:
		b = strconv.Itoa(rng.IntN(129) - 64)
		if rng.IntN(5) == 0 {
			b += "." + zeros(1+rng.IntN(3))
		}
	default:
		b = withSign(rng, strconv.Itoa(rng.IntN(20))+"."+genAnyDigits(rng, 1+rng.IntN(6)))
	}
	return corpusRow{a, b, cOther, cOther}
}

// genOperand draws from the mixture: typical 45%, long 18%, huge 2%, small 10%, boundary 12%,
// small integers 8%, special 5%. Signs are random.
func genOperand(rng *rand.Rand) (string, int) {
	var s string
	var c int
	switch r := rng.IntN(100); {
	case r < 45:
		s, c = genTypical(rng), cTypical
	case r < 63:
		s, c = placePoint(genDigits(rng, 19+rng.IntN(102)), rng.IntN(61)), cLong
	case r < 65:
		s, c = placePoint(genDigits(rng, 121+rng.IntN(1080)), rng.IntN(601)), cHuge
	case r < 75:
		s, c = "0."+zeros(1+rng.IntN(40))+genDigits(rng, 1+rng.IntN(20)), cSmall
	case r < 87:
		s, c = genBoundary(rng), cBoundary
	case r < 95:
		s, c = pick(rng, "0", "1", "2", "10", "100"), cSmallInt
		if s == "0" {
			return s, c
		}
	default:
		return pick(rng, "NaN", "Infinity", "-Infinity", "0", "0.00"), cSpecial
	}
	return withSign(rng, s), c
}

func genTypical(rng *rand.Rand) string {
	return placePoint(genDigits(rng, 1+rng.IntN(18)), rng.IntN(11))
}

func genBoundary(rng *rand.Rand) string {
	nines := func(n int) string { return strings.Repeat("9", n) }
	switch rng.IntN(5) {
	case 0: // runs of 9999
		i, j := rng.IntN(6), rng.IntN(6)
		if i == 0 && j == 0 {
			i = 1
		}
		s := "0"
		if i > 0 {
			s = strings.Repeat("9999", i)
		}
		if j > 0 {
			s += "." + strings.Repeat("9999", j)
		}
		return s
	case 1: // one unit around 10^(4k)
		k := 4 * (1 + rng.IntN(10))
		switch rng.IntN(6) {
		case 0:
			return "1" + zeros(k)
		case 1:
			return nines(k)
		case 2:
			return "0." + zeros(k-1) + "1"
		case 3:
			return "1." + zeros(k-1) + "1"
		case 4:
			return "0." + nines(k)
		default:
			return "1" + zeros(k) + "." + zeros(k-1) + "1"
		}
	case 2: // a half at the rounding digit
		return genDigits(rng, 1+rng.IntN(8)) + "." + genAnyDigits(rng, rng.IntN(12)) + "5"
	case 3: // trailing zeros: a larger display scale
		s := genTypical(rng)
		if !strings.Contains(s, ".") {
			s += "."
		}
		return s + zeros(1+rng.IntN(12))
	default: // interior zero groups
		s := "1" + strings.Repeat("0000", 1+rng.IntN(4)) + "0001"
		if rng.IntN(2) == 0 {
			s += "." + strings.Repeat("0000", rng.IntN(3)) + "0001"
		}
		return s
	}
}

// genDecimal: integer part in [0, maxInt], up to maxDec decimals, random sign.
func genDecimal(rng *rand.Rand, maxInt, maxDec int) string {
	s := strconv.Itoa(rng.IntN(maxInt + 1))
	if n := rng.IntN(maxDec + 1); n > 0 {
		s += "." + genAnyDigits(rng, n)
	}
	return withSign(rng, s)
}

// scaled: n significant digits times 10^e, written without an exponent.
func scaled(rng *rand.Rand, n, e int) string {
	d := genDigits(rng, n)
	switch {
	case e < 0:
		return "0." + zeros(-e-1) + d
	case e >= len(d)-1:
		return d + zeros(e-(len(d)-1))
	default:
		return d[:e+1] + "." + d[e+1:]
	}
}

// placePoint puts scale digits after the decimal point of d.
func placePoint(d string, scale int) string {
	switch {
	case scale == 0:
		return d
	case scale >= len(d):
		return "0." + zeros(scale-len(d)) + d
	default:
		return d[:len(d)-scale] + "." + d[len(d)-scale:]
	}
}

func genDigits(rng *rand.Rand, n int) string {
	b := make([]byte, n)
	b[0] = byte('1' + rng.IntN(9))
	for i := 1; i < n; i++ {
		b[i] = byte('0' + rng.IntN(10))
	}
	return string(b)
}

func genAnyDigits(rng *rand.Rand, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte('0' + rng.IntN(10))
	}
	return string(b)
}

func withSign(rng *rand.Rand, s string) string {
	if rng.IntN(2) == 0 {
		return "-" + s
	}
	return s
}

func zeros(n int) string { return strings.Repeat("0", n) }

func pick(rng *rand.Rand, v ...string) string { return v[rng.IntN(len(v))] }

func countDigits(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			n++
		}
	}
	return n
}

// intDigits counts the digits before the decimal point (a lone 0 counts as none).
func intDigits(s string) int {
	s = strings.TrimPrefix(s, "-")
	ip, _, _ := strings.Cut(s, ".")
	if ip == "0" {
		return 0
	}
	return len(ip)
}

var operandText = regexp.MustCompile(`^(NaN|-?Infinity|-?(0|[1-9][0-9]*)(\.[0-9]+)?)$`)

func TestCorpusGenerator(t *testing.T) {
	if len(corpusOps) != 11 {
		t.Fatalf("%d operators, want 11", len(corpusOps))
	}
	for _, op := range corpusOps {
		a, b := genRows(op), genRows(op)
		if len(a) != corpusRows {
			t.Fatalf("%s: %d rows, want %d", op, len(a), corpusRows)
		}
		for i := range a {
			if a[i] != b[i] {
				t.Fatalf("%s: row %d differs between two calls: %+v and %+v", op, i, a[i], b[i])
			}
		}
		pairs := genPairs(op)
		if len(pairs) != corpusRows {
			t.Fatalf("%s: genPairs gave %d pairs", op, len(pairs))
		}
		two := op == "round" || op == "trunc"
		oneOperand := op == "sqrt" || op == "ln" || op == "exp"
		for i, r := range a {
			if pairs[i] != [2]string{r.a, r.b} {
				t.Fatalf("%s: genPairs row %d differs from genRows", op, i)
			}
			if !operandText.MatchString(r.a) {
				t.Fatalf("%s: row %d: malformed operand %q", op, i, r.a)
			}
			switch {
			case oneOperand:
				if r.b != "-" {
					t.Fatalf("%s: row %d: second operand %q, want -", op, i, r.b)
				}
			case two:
				if n, err := strconv.ParseInt(r.b, 10, 32); err != nil {
					t.Fatalf("%s: row %d: scale %q is not an int4: %v", op, i, r.b, err)
				} else if n == 0 && r.b != "0" {
					t.Fatalf("%s: row %d: scale %q", op, i, r.b)
				}
			case !operandText.MatchString(r.b) && op != "exp":
				t.Fatalf("%s: row %d: malformed operand %q", op, i, r.b)
			}
		}
	}

	// operand classes of the plain mixture: the share of each class within one point and a half
	for _, op := range []string{"add", "sub", "mul"} {
		var n [cClasses]int
		for _, r := range genRows(op) {
			n[r.ca]++
			n[r.cb]++
		}
		for c, want := range []int{45, 18, 2, 10, 12, 8, 5} {
			got := float64(n[c]) / float64(2*corpusRows) * 100
			if got < float64(want)-1.5 || got > float64(want)+1.5 {
				t.Errorf("%s: class %d is %.2f%% of the operands, want %d%%", op, c, got, want)
			}
		}
	}

	// operator specific shapes
	for _, op := range []string{"div", "mod"} {
		z := 0
		for _, r := range genRows(op) {
			if r.cb == cZeroDiv {
				z++
			}
		}
		if z < 230 || z > 370 {
			t.Errorf("%s: %d forced zero divisors, want about 300", op, z)
		}
	}
	errRows := 0
	for _, r := range genRows("power") {
		if r.ca == cPowErr {
			errRows++
			continue
		}
		if f, _ := strconv.ParseFloat(r.a, 64); r.ca == cPowSmall && (f < 0.5 || f > 2) {
			t.Errorf("power: base %q is outside [0.5, 2]", r.a)
		}
		if r.ca == cOther && countDigits(r.a) > 40 {
			t.Errorf("power: base %q has more than 40 digits", r.a)
		}
		if intDigits(r.a) > 30 {
			t.Errorf("power: base %q is not below 1e30", r.a)
		}
	}
	if errRows < 800 || errRows > 1200 {
		t.Errorf("power: %d error rows, want about 1,000", errRows)
	}
	neg := 0
	for _, r := range genRows("sqrt") {
		if strings.HasPrefix(r.a, "-") {
			neg++
		}
	}
	if neg > 550 {
		t.Errorf("sqrt: %d negative operands, want at most 5%%", neg)
	}
	small := 0
	for _, r := range genRows("exp") {
		if f, err := strconv.ParseFloat(r.a, 64); err == nil && f >= -50 && f <= 50 {
			small++
		}
	}
	if small < 6600 || small > 7800 {
		t.Errorf("exp: %d operands within 50, want about 70%%", small)
	}
}
