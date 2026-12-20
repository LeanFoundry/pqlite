package pgjsonpath

import (
	"bufio"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// TestRegexCases: the patterns of testdata/regex_cases.jsonl, which PostgreSQL 18.7 accepts or refuses with the
// text of pg_regerror, as `select '$ ? (@ like_regex "<pattern>")'::jsonpath` answers.
func TestRegexCases(t *testing.T) {
	f, err := os.Open("testdata/regex_cases.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		var c struct{ Pattern, Result string }
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		n++
		if strings.HasPrefix(c.Pattern, "(?b)") || strings.HasPrefix(c.Pattern, "(?e)") {
			continue // the basic and extended syntaxes are not read: the rest of the pattern is accepted as it is
		}
		_, err := TranslateRegex(c.Pattern, 0)
		switch pe, _ := err.(*pgerr.Error); {
		case c.Result == "" && err != nil:
			t.Errorf("%q: %v, but PostgreSQL accepts it", c.Pattern, err)
		case c.Result != "" && err == nil:
			t.Errorf("%q: accepted, but PostgreSQL says %q", c.Pattern, c.Result)
		case c.Result != "" && pe.Message != "invalid regular expression: "+c.Result:
			t.Errorf("%q: %q, want %q", c.Pattern, pe.Message, c.Result)
		case pe != nil && (pe.Code != pgerr.InvalidRegularExpression || !pe.Soft()):
			t.Errorf("%q: code %s soft %v", c.Pattern, pe.Code, pe.Soft())
		}
	}
	if n < 300 {
		t.Errorf("only %d cases", n)
	}
}

// TestRegexTranslation: what the Go form matches. Each case is an input and whether the pattern matches it by the
// rules of PostgreSQL's regular expressions with the flags (jspConvertRegexFlags).
func TestRegexTranslation(t *testing.T) {
	for _, c := range []struct {
		pattern string
		flags   uint32
		in      string
		want    bool
	}{
		{`a.c`, 0, "abc", true},
		{`a.c`, 0, "a\nc", false}, // dot does not match a newline unless the s flag says so
		{`a.c`, RegexDotall, "a\nc", true},
		{`a[^b]c`, 0, "a\nc", false},
		{`a[^b]c`, RegexDotall, "a\nc", true},
		{`^b`, 0, "a\nb", false},
		{`^b`, RegexMline, "a\nb", true},
		{`a$`, 0, "a\nb", false},
		{`a$`, RegexMline, "a\nb", true},
		{`a$`, 0, "a\n", false},
		{`ABC`, RegexIcase, "abc", true},
		{`ABC`, 0, "abc", false},
		{`a.c*`, RegexQuote, "a.c*", true},
		{`a.c*`, RegexQuote, "abcc", false},
		{`\d+`, 0, "x12", true},
		{`^\d+$`, 0, "12a", false},
		{`\w+@\w+`, 0, "me@host", true},
		{`\bfoo`, 0, "\bfoo", true}, // \b is a backspace in AREs
		{`\yfoo\y`, 0, "a foo b", true},
		{`\yfoo\y`, 0, "afoob", false},
		{`\Aa\Z`, 0, "a", true},
		{`a{2,3}`, 0, "aaaa", true},
		{`^a{2,3}$`, 0, "aaaa", false},
		{`a+?b`, 0, "aab", true},
		{`[[:alpha:]]+`, 0, "12", false},
		{`[a-c[:digit:]]+`, 0, "z5", true},
		{`[[.hyphen.]]`, 0, "-", true},
		{`[\d\-x]`, 0, "-", true},
		{`\x41`, 0, "A", true},
		{`\u0042`, 0, "B", true},
		{`\101`, 0, "A", true},
		{`\cA`, 0, "\x01", true},
		{`(?i)abc`, 0, "ABC", true},
		{`(?s)a.c`, 0, "a\nc", true},
		{`(?n)a.c`, RegexDotall, "a\nc", false},
		{`(?c)abc`, RegexIcase, "ABC", false},
		{`(?q)a.c`, 0, "a.c", true},
		{`(?q)a.c`, 0, "abc", false},
		{`***=a.c`, 0, "abc", false},
		{`***:a.c`, 0, "abc", true},
		{`(?#note)ab`, 0, "ab", true},
		{`(?x) a b # note`, 0, "ab", true},
		{`é+`, 0, "éé", true},
		{`a{0}b`, 0, "b", true},
		// the i flag folds ASCII letters only, as the C locale does in PostgreSQL
		{`é`, RegexIcase, "É", false},
		{`É`, RegexIcase, "é", false},
		{`é`, RegexIcase, "é", true},
		{`k`, RegexIcase, "K", false}, // KELVIN SIGN
		{`s`, RegexIcase, "ſ", false},
		{`ω`, RegexIcase, "Ω", false},
		{`ǆ`, RegexIcase, "ǅ", false},
		{`(?i)é`, 0, "É", false},
		{`k`, RegexIcase, "K", true},
		{`[a-c]+`, RegexIcase, "ABC", true},
		{`[A-C]+`, RegexIcase, "abc", true},
		{`[^a]`, RegexIcase, "A", false},
		{`[^a]`, RegexIcase, "b", true},
		{`[^a]`, RegexIcase, "é", true},
		{`[é]`, RegexIcase, "É", false},
		{`[[:lower:]]`, RegexIcase, "A", true},
		{`[[:upper:]]`, RegexIcase, "a", true},
		{`[[:lower:]]`, 0, "A", false},
		{`[x-é]`, RegexIcase, "X", true},
		{`\x41`, RegexIcase, "a", true},
		{`a.c`, RegexQuote | RegexIcase, "A.C", true},
		{`(?i)ab|cd`, 0, "CD", true},
		{`[[:cntrl:]]`, 0, "", true},
		{`[[:cntrl:]]`, 0, "", true},
		{`[[:cntrl:]]`, 0, "", true},
		{`[[:cntrl:]]`, 0, " ", false},
		{`[[:cntrl:]]`, 0, "a", false},
		{`[^[:cntrl:]]`, 0, "", false},
	} {
		tr, err := TranslateRegex(c.pattern, c.flags)
		if err != nil || tr.Unsupported != "" {
			t.Errorf("%q: %v unsupported %q", c.pattern, err, tr.Unsupported)
			continue
		}
		re, err := regexp.Compile(tr.Go)
		if err != nil {
			t.Errorf("%q: Go form %q does not compile: %v", c.pattern, tr.Go, err)
			continue
		}
		if got := re.MatchString(c.in); got != c.want {
			t.Errorf("%q flags %d on %q: matches %v, want %v (Go form %q)", c.pattern, c.flags, c.in, got, c.want, tr.Go)
		}
	}
}

// TestRegexUnsupported: what valid input the Go library cannot run is named.
func TestRegexUnsupported(t *testing.T) {
	for pattern, want := range map[string]string{
		`(a)\1`:        "back reference",
		`a(?=b)`:       "lookaround",
		`(?<!a)b`:      "lookaround",
		`\mfoo`:        `word boundary \m`,
		`[[:<:]]foo`:   "word boundary [[:<:]]",
		`(?b)a`:        "embedded option b",
		`\U7ffffffe`:   "a character that is not Unicode",
		`[\U00110000]`: "a character that is not Unicode",
	} {
		tr, err := TranslateRegex(pattern, 0)
		if err != nil || tr.Unsupported != want {
			t.Errorf("%q: %v, unsupported %q, want %q", pattern, err, tr.Unsupported, want)
		}
	}
	if tr, err := TranslateRegex(`a.b`, 0); err != nil || tr.Unsupported != "" {
		t.Errorf("a.b: %v unsupported %q", err, tr.Unsupported)
	}
}

// TestRegexTooComplex: PostgreSQL stops building the automaton at REG_MAX_COMPILE_SPACE, which the estimate of the
// copies that a repetition makes approximates (the thresholds were measured on 18.7: (a{255}){170} passes and
// (a{255}){171} fails).
func TestRegexTooComplex(t *testing.T) {
	const msg = "invalid regular expression: regular expression is too complex"
	for _, c := range []struct {
		pattern string
		fail    bool
	}{
		{`(a{255}){255}`, true},
		{`((a{100}){100}){100}`, true},
		{`(a{255}b{255}){255}`, true},
		{strings.Repeat(`[a-z]{1,255}`, 200), true},
		{`(a{255}){170}`, false},
		{`(a{255}){171}`, true},
		{`(ab{255}){85}`, false},
		{`((ab){255}){85}`, false},
		{`((ab){255}){86}`, true},
		{`(a{200}){217}`, false},
		{`(a{200}){218}`, true},
		{`(a{255}){5}`, false},
		{`(a*){255}`, false},
		// what no counted repetition multiplies is not limited: PostgreSQL's limit is 500,000 states and arcs
		{strings.Repeat("a", 44000), false},
		{"^(" + strings.Repeat("word|", 4999) + "word)$", false},
		{strings.Repeat("[a-z]|", 60000) + "x", false},
		{strings.Repeat("(a|b)", 20000), false},
		{`(` + strings.Repeat("a", 44000) + `)`, false},
		{`(` + strings.Repeat("a", 44000) + `){2}`, true},
		{`(` + strings.Repeat("a", 21000) + `){2}`, false},
		{`(` + strings.Repeat("a", 21000) + `){3}`, true},
		{`(a+){255}`, false},
	} {
		_, err := TranslateRegex(c.pattern, 0)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if c.fail != (got == msg) || (!c.fail && got != "") {
			t.Errorf("%.40s: %q, want error %v", c.pattern, got, c.fail)
		}
	}
	// PostgreSQL builds the copies after it has read the pattern: a syntax error after them is the one it reports
	const pre = "invalid regular expression: "
	for pattern, want := range map[string]string{
		`(a{255}){255}(`:      pre + "parentheses () not balanced",
		`(?:a{255}){255})`:    pre + "parentheses () not balanced",
		`(a{255}){255}[`:      pre + "brackets [] not balanced",
		`(a{255}){255}a{2,1}`: pre + "invalid repetition count(s)",
		`(a{255}){255}(a)\1`:  msg,
	} {
		if _, err := TranslateRegex(pattern, 0); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %s", pattern, err, want)
		}
	}
}

// TestRegexGoLimits: a pattern that the Go library cannot compile, though PostgreSQL accepts it, is named.
func TestRegexGoLimits(t *testing.T) {
	for _, pattern := range []string{`(a{255}){5}`, `(?:a{255}){4}`, `(((a{10}){10}){10}){10}`} {
		tr, err := TranslateRegex(pattern, 0)
		if err != nil || tr.Unsupported == "" {
			t.Errorf("%q: %v, unsupported %q", pattern, err, tr.Unsupported)
		}
		if _, err := regexp.Compile(tr.Go); err == nil {
			t.Errorf("%q: Go compiles %q after all", pattern, tr.Go)
		}
	}
	for _, pattern := range []string{`a{255}`, `(a{10}){10}`, `(a{30}){30}`, `[a-z]{1,255}`} {
		tr, err := TranslateRegex(pattern, 0)
		if err != nil || tr.Unsupported != "" {
			t.Errorf("%q: %v, unsupported %q", pattern, err, tr.Unsupported)
		}
	}
}

// TestLikeRegexFlags: the "x" flag is refused unless "q" is there (jspConvertRegexFlags), and the other flags are checked first.
func TestLikeRegexFlags(t *testing.T) {
	for in, want := range map[string]string{
		`$ ? (@ like_regex "a" flag "x")`:  `XQuery "x" flag (expanded regular expressions) is not implemented`,
		`$ ? (@ like_regex "a" flag "qx")`: "",
		`$ ? (@ like_regex "(" flag "q")`:  "",
		`$ ? (@ like_regex "(" flag "x")`:  `XQuery "x" flag (expanded regular expressions) is not implemented`,
		`$ ? (@ like_regex "(" flag "ix")`: `XQuery "x" flag (expanded regular expressions) is not implemented`,
	} {
		_, err := Parse(in)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}
