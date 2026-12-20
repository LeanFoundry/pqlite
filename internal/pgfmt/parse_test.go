package pgfmt

import (
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// render writes a node list as one token per node: the keyword name in angle brackets with its suffixes
// (fm, tm before and th, TH, sp after), or the kind of a literal and its character.
func render(nodes []FormatNode) string {
	var parts []string
	for _, n := range nodes {
		switch n.Type {
		case NODE_TYPE_END:
			parts = append(parts, "END")
		case NODE_TYPE_ACTION:
			var sb strings.Builder
			sb.WriteByte('<')
			if S_FM(n.Suffix) {
				sb.WriteString("FM:")
			}
			if S_TM(n.Suffix) {
				sb.WriteString("TM:")
			}
			sb.WriteString(n.Key.Name)
			if S_TH(n.Suffix) {
				sb.WriteString(":TH")
			}
			if S_th(n.Suffix) {
				sb.WriteString(":th")
			}
			if S_SP(n.Suffix) {
				sb.WriteString(":SP")
			}
			sb.WriteByte('>')
			parts = append(parts, sb.String())
		case NODE_TYPE_CHAR:
			parts = append(parts, "c("+n.Character+")")
		case NODE_TYPE_SEPARATOR:
			parts = append(parts, "s("+n.Character+")")
		case NODE_TYPE_SPACE:
			parts = append(parts, "_("+n.Character+")")
		}
	}
	return strings.Join(parts, " ")
}

func TestParseFormatDCH(t *testing.T) {
	for _, c := range []struct{ format, want string }{
		{"", "END"},
		{"YYYY-MM-DD", "<YYYY> s(-) <MM> s(-) <DD> END"},
		{"yyyy", "<yyyy> END"},
		{"HH24:MI:SS", "<HH24> s(:) <MI> s(:) <SS> END"},
		{"hh12 HH", "<hh12> _( ) <HH> END"},
		{"DDDD", "<DDD> <D> END"},
		{"ddd dd d", "<ddd> _( ) <dd> _( ) <d> END"},
		{"DAY Day day DY Dy dy", "<DAY> _( ) <Day> _( ) <day> _( ) <DY> _( ) <Dy> _( ) <dy> END"},
		{"dY", "<d> <Y> END"},
		{"MONTH Month month MON Mon mon", "<MONTH> _( ) <Month> _( ) <month> _( ) <MON> _( ) <Mon> _( ) <mon> END"},
		{"MoNTH", "c(M) c(o) c(N) c(T) c(H) END"},
		{"Y,YYY", "<Y,YYY> END"},
		{"Y,YYYY", "<Y,YYY> <Y> END"},
		{"SSSSSS", "<SSSSS> c(S) END"},
		{"SSSS ss", "<SSSS> _( ) <ss> END"},
		{"A.M. a.m. AM pm", "<A.M.> _( ) <a.m.> _( ) <AM> _( ) <pm> END"},
		{"FMDD", "<FM:DD> END"},
		{"fmDD", "<FM:DD> END"},
		{"DDTH", "<DD:TH> END"},
		{"FMDDth", "<FM:DD:th> END"},
		{"TMMonth", "<TM:Month> END"},
		{"tmday", "<TM:day> END"},
		{"DDSP", "<DD:SP> END"},
		{"DDSPTH", "<DD:SP> c(T) c(H) END"}, // one postfix only
		{"MMTH", "<MM:TH> END"},
		{"FM", "END"},
		{"FMx", "c(x) END"},
		{"TH", "c(T) c(H) END"},
		{"FX", "<FX> END"},
		{"FXYYYY", "<FX> <YYYY> END"},
		{"FF1 ff6 FF7", "<FF1> _( ) <ff6> _( ) c(F) c(F) c(7) END"},
		{"TZ tz TZH TZM OF", "<TZ> _( ) <tz> _( ) <TZH> _( ) <TZM> _( ) <OF> END"},
		{"IYYY IYY IY I IW IDDD ID", "<IYYY> _( ) <IYY> _( ) <IY> _( ) <I> _( ) <IW> _( ) <IDDD> _( ) <ID> END"},
		{"X!", "c(X) s(!) END"},
		{"\t\n", "_(\t) _(\n) END"},
		{"x-b", "c(x) s(-) c(b) END"},
		{`"Year:" YYYY`, "c(Y) c(e) c(a) c(r) c(:) _( ) <YYYY> END"},
		{`"HH24 DD Day"`, "c(H) c(H) c(2) c(4) c( ) c(D) c(D) c( ) c(D) c(a) c(y) END"},
		{`\"YYYY\"`, `s(") <YYYY> s(") END`},
		{`"a \"quoted\" word"`, `c(a) c( ) c(") c(q) c(u) c(o) c(t) c(e) c(d) c(") c( ) c(w) c(o) c(r) c(d) END`},
		{`"unterminated YYYY`, "c(u) c(n) c(t) c(e) c(r) c(m) c(i) c(n) c(a) c(t) c(e) c(d) c( ) c(Y) c(Y) c(Y) c(Y) END"},
		{`\ MM`, `s(\) _( ) <MM> END`},
		{`\`, `s(\) END`},
		{`YYYY"`, "<YYYY> END"},
		{`"a\`, `c(a) c(\) END`},
		{"YYYY年MM月DD日", "<YYYY> c(年) <MM> c(月) <DD> c(日) END"},
		{`"時刻" HH24時`, "c(時) c(刻) _( ) <HH24> c(時) END"},
		{"\xff\xfe", "c(\xff) c(\xfe) END"},
	} {
		got, err := parse_format(c.format, DCH_keywords, DCH_suff, DCH_index, DCH_FLAG, nil)
		if err != nil {
			t.Errorf("%q: %v", c.format, err)
			continue
		}
		if r := render(got); r != c.want {
			t.Errorf("%q:\n got %s\nwant %s", c.format, r, c.want)
		}
	}
}

func TestParseFormatNUM(t *testing.T) {
	for _, c := range []struct {
		format, want string
		desc         NUMDesc
	}{
		{"999", "<9> <9> <9> END", NUMDesc{Pre: 3}},
		{"999.99", "<9> <9> <9> <.> <9> <9> END", NUMDesc{Pre: 3, Post: 2, Flag: NUM_F_DECIMAL}},
		{"99999D99", "<9> <9> <9> <9> <9> <D> <9> <9> END", NUMDesc{Pre: 5, Post: 2, Flag: NUM_F_DECIMAL | NUM_F_LDECIMAL, NeedLocale: true}},
		{"FM9990.0", "<FM> <9> <9> <9> <0> <.> <0> END", NUMDesc{Pre: 4, Post: 1, Flag: NUM_F_FILLMODE | NUM_F_ZERO | NUM_F_DECIMAL, ZeroStart: 4, ZeroEnd: 5}},
		{"0099", "<0> <0> <9> <9> END", NUMDesc{Pre: 4, Flag: NUM_F_ZERO, ZeroStart: 1, ZeroEnd: 2}},
		{"9,999", "<9> <,> <9> <9> <9> END", NUMDesc{Pre: 4}},
		{"9G999", "<9> <G> <9> <9> <9> END", NUMDesc{Pre: 4, NeedLocale: true}},
		{"S9999", "<S> <9> <9> <9> <9> END", NUMDesc{Pre: 4, Lsign: NUM_LSIGN_PRE, NeedLocale: true, Flag: NUM_F_LSIGN}},
		{"9999S", "<9> <9> <9> <9> <S> END", NUMDesc{Pre: 4, Lsign: NUM_LSIGN_PRE, PreLsignNum: 4, NeedLocale: true, Flag: NUM_F_LSIGN}},
		{"99.99S", "<9> <9> <.> <9> <9> <S> END", NUMDesc{Pre: 2, Post: 2, Lsign: NUM_LSIGN_POST, NeedLocale: true, Flag: NUM_F_LSIGN | NUM_F_DECIMAL}},
		{"99MI", "<9> <9> <MI> END", NUMDesc{Pre: 2, Flag: NUM_F_MINUS}},
		{"99.9MI", "<9> <9> <.> <9> <MI> END", NUMDesc{Pre: 2, Post: 1, Flag: NUM_F_MINUS | NUM_F_MINUS_POST | NUM_F_DECIMAL}},
		{"PL99.9", "<PL> <9> <9> <.> <9> END", NUMDesc{Pre: 2, Post: 1, Flag: NUM_F_PLUS | NUM_F_DECIMAL}},
		{"99.9PL", "<9> <9> <.> <9> <PL> END", NUMDesc{Pre: 2, Post: 1, Flag: NUM_F_PLUS | NUM_F_PLUS_POST | NUM_F_DECIMAL}},
		{"SG99", "<SG> <9> <9> END", NUMDesc{Pre: 2, Flag: NUM_F_MINUS | NUM_F_PLUS}},
		{"99PR", "<9> <9> <PR> END", NUMDesc{Pre: 2, Flag: NUM_F_BRACKET}},
		{"99V99", "<9> <9> <V> <9> <9> END", NUMDesc{Pre: 2, Multi: 2, Flag: NUM_F_MULTI}},
		{"B999", "<B> <9> <9> <9> END", NUMDesc{Pre: 3, Flag: NUM_F_BLANK}},
		{"9B9", "<9> <B> <9> END", NUMDesc{Pre: 2}},
		{"RN", "<RN> END", NUMDesc{Flag: NUM_F_ROMAN}},
		{"FMrn", "<FM> <rn> END", NUMDesc{Flag: NUM_F_ROMAN | NUM_F_FILLMODE}},
		{"9RN", "<9> <RN> END", NUMDesc{Pre: 1, Flag: NUM_F_ROMAN}},
		{"99th", "<9> <9> <th> END", NUMDesc{Pre: 2}},
		{"9.99EEEE", "<9> <.> <9> <9> <EEEE> END", NUMDesc{Pre: 1, Post: 2, Flag: NUM_F_DECIMAL | NUM_F_EEEE}},
		{"9eeee", "<9> <eeee> END", NUMDesc{Pre: 1, Flag: NUM_F_EEEE}},
		{"9,9EEEE", "<9> <,> <9> <EEEE> END", NUMDesc{Pre: 2, Flag: NUM_F_EEEE}},
		{"L999", "<L> <9> <9> <9> END", NUMDesc{Pre: 3, NeedLocale: true}},
		{"fm99 pl", "<fm> <9> <9> _( ) <pl> END", NUMDesc{Pre: 2, Flag: NUM_F_FILLMODE | NUM_F_PLUS}},
		{`"text"999`, "c(t) c(e) c(x) c(t) <9> <9> <9> END", NUMDesc{Pre: 3}},
		{`"9" .99 "0"`, "c(9) _( ) <.> <9> <9> _( ) c(0) END", NUMDesc{Post: 2, Flag: NUM_F_DECIMAL}},
		{"9 9", "<9> _( ) <9> END", NUMDesc{Pre: 2}},
		{"9-9x", "<9> c(-) <9> c(x) END", NUMDesc{Pre: 2}},
		{"FM9年", "<FM> <9> c(年) END", NUMDesc{Pre: 1, Flag: NUM_F_FILLMODE}},
		{"9TH", "<9> <TH> END", NUMDesc{Pre: 1}},
	} {
		var num NUMDesc
		got, err := parse_format(c.format, NUM_keywords, nil, NUM_index, NUM_FLAG, &num)
		if err != nil {
			t.Errorf("%q: %v", c.format, err)
			continue
		}
		if r := render(got); r != c.want {
			t.Errorf("%q:\n got %s\nwant %s", c.format, r, c.want)
		}
		if num != c.desc {
			t.Errorf("%q: NUMDesc\n got %+v\nwant %+v", c.format, num, c.desc)
		}
	}
}

// The texts are those of formatting.c and of num_tochar.out and errors_sqlstate.out (golden types/formatting).
func TestNUMDescPrepareErrors(t *testing.T) {
	for _, c := range []struct{ format, msg, detail string }{
		{"9EEEE9", `"EEEE" must be the last pattern used`, ""},
		{"9PR9", `"9" must be ahead of "PR"`, ""},
		{"9PR0", `"0" must be ahead of "PR"`, ""},
		{"9.9.9", "multiple decimal points", ""},
		{"9V9.9", `cannot use "V" and decimal point together`, ""},
		{"9.9V9", `cannot use "V" and decimal point together`, ""},
		{"S9S", `cannot use "S" twice`, ""},
		{"PL9S", `cannot use "S" and "PL"/"MI"/"SG"/"PR" together`, ""},
		{"S9MI", `cannot use "S" and "MI" together`, ""},
		{"S9PL", `cannot use "S" and "PL" together`, ""},
		{"S9SG", `cannot use "S" and "SG" together`, ""},
		{"S9PR", `cannot use "PR" and "S"/"PL"/"MI"/"SG" together`, ""},
		{"RNRN", `cannot use "RN" twice`, ""},
		{"9EEEEEEEE", `cannot use "EEEE" twice`, ""},
		{"S9EEEE", `"EEEE" is incompatible with other formats`, `"EEEE" may only be used together with digit and decimal point patterns.`},
		{"SRN", `"RN" is incompatible with other formats`, `"RN" may only be used together with "FM".`},
		{"RN9.", `"RN" is incompatible with other formats`, `"RN" may only be used together with "FM".`},
	} {
		var num NUMDesc
		_, err := parse_format(c.format, NUM_keywords, nil, NUM_index, NUM_FLAG, &num)
		pe, ok := err.(*pgerr.Error)
		if !ok {
			t.Errorf("%q: error %v, want %q", c.format, err, c.msg)
			continue
		}
		if pe.Code != pgerr.SyntaxError || pe.Message != c.msg || pe.Detail != c.detail {
			t.Errorf("%q: got %s %q %q, want 42601 %q %q", c.format, pe.Code, pe.Message, pe.Detail, c.msg, c.detail)
		}
	}
}

func TestKeywordIndex(t *testing.T) {
	for _, c := range []struct {
		idx  *[KeyWord_INDEX_SIZE]int
		kw   []KeyWord
		char byte
		want string // the name of the keyword the index points at; "" for -1
	}{
		{DCH_index, DCH_keywords, 'A', "A.D."}, {DCH_index, DCH_keywords, 'B', "B.C."},
		{DCH_index, DCH_keywords, 'D', "DAY"}, {DCH_index, DCH_keywords, 'H', "HH24"},
		{DCH_index, DCH_keywords, 'M', "MI"}, {DCH_index, DCH_keywords, 'S', "SSSSS"},
		{DCH_index, DCH_keywords, 'Y', "Y,YYY"}, {DCH_index, DCH_keywords, 'a', "a.d."},
		{DCH_index, DCH_keywords, 'c', "cc"}, {DCH_index, DCH_keywords, 'y', "y,yyy"},
		{DCH_index, DCH_keywords, 'E', ""}, {DCH_index, DCH_keywords, '0', ""},
		{DCH_index, DCH_keywords, ' ', ""}, {DCH_index, DCH_keywords, 'z', ""},
		{NUM_index, NUM_keywords, ',', ","}, {NUM_index, NUM_keywords, '.', "."},
		{NUM_index, NUM_keywords, '0', "0"}, {NUM_index, NUM_keywords, '9', "9"},
		{NUM_index, NUM_keywords, 'E', "EEEE"}, {NUM_index, NUM_keywords, 'S', "SG"},
		{NUM_index, NUM_keywords, 's', "sg"}, {NUM_index, NUM_keywords, 'T', "TH"},
		{NUM_index, NUM_keywords, 'A', ""}, {NUM_index, NUM_keywords, '8', ""},
	} {
		poz := c.idx[c.char-' ']
		got := ""
		if poz >= 0 {
			got = c.kw[poz].Name
		}
		if got != c.want {
			t.Errorf("index of %q: %q, want %q", c.char, got, c.want)
		}
	}
	// The table positions are the values of the C enums: the first and last keyword of each table.
	if DCH_keywords[DCH_y].Name != "y" || DCH_keywords[DCH_A_D].Name != "A.D." || DCH_keywords[DCH_SSSSS].Name != "SSSSS" ||
		NUM_keywords[NUM_v].Name != "v" || NUM_keywords[NUM_th].Name != "th" || len(DCH_keywords) != DCH_y+1 || len(NUM_keywords) != NUM_v+1 {
		t.Error("keyword positions differ from the enum values")
	}
}

func TestGetTh(t *testing.T) {
	for _, c := range []struct {
		num, upper, lower string
	}{
		{"1", "ST", "st"}, {"2", "ND", "nd"}, {"3", "RD", "rd"}, {"4", "TH", "th"}, {"0", "TH", "th"},
		{"11", "TH", "th"}, {"12", "TH", "th"}, {"13", "TH", "th"}, {"21", "ST", "st"}, {"22", "ND", "nd"},
		{"23", "RD", "rd"}, {"101", "ST", "st"}, {"111", "TH", "th"}, {"-3", "RD", "rd"},
	} {
		if got, err := get_th(c.num, TH_UPPER); err != nil || got != c.upper {
			t.Errorf("get_th(%q, upper) = %q, %v, want %q", c.num, got, err, c.upper)
		}
		if got, err := get_th(c.num, TH_LOWER); err != nil || got != c.lower {
			t.Errorf("get_th(%q, lower) = %q, %v, want %q", c.num, got, err, c.lower)
		}
	}
	if got, err := str_numth("22", TH_LOWER); err != nil || got != "22nd" {
		t.Errorf("str_numth = %q, %v", got, err)
	}
	for _, num := range []string{"ab", "1.", ""} {
		_, err := get_th(num, TH_UPPER)
		pe, ok := err.(*pgerr.Error)
		if !ok || pe.Code != pgerr.InvalidTextRepresentation || pe.Message != `"`+num+`" is not a number` {
			t.Errorf("get_th(%q): %v", num, err)
		}
	}
}

func TestAscCase(t *testing.T) {
	for _, c := range []struct{ in, lower, upper, initcap string }{
		{"hello wORLD-x1y", "hello world-x1y", "HELLO WORLD-X1Y", "Hello World-X1y"},
		{"Éa É", "Éa É", "ÉA É", "ÉA É"}, // non-ASCII bytes stay as they are and are not letters
		{"", "", "", ""},
		{"aBc", "abc", "ABC", "Abc"},
	} {
		if got := asc_tolower(c.in); got != c.lower {
			t.Errorf("asc_tolower(%q) = %q", c.in, got)
		}
		if got := asc_toupper(c.in); got != c.upper {
			t.Errorf("asc_toupper(%q) = %q", c.in, got)
		}
		if got := asc_initcap(c.in); got != c.initcap {
			t.Errorf("asc_initcap(%q) = %q, want %q", c.in, got, c.initcap)
		}
	}
	if got := fill_str('#', 3); got != "###" {
		t.Errorf("fill_str = %q", got)
	}
}
