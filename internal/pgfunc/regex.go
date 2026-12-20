package pgfunc

import (
	"regexp"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// regexp.c: the operators ~, !~, ~* and !~* on text and on name, and the ILIKE operators of like.c. The name
// versions read their left argument up to its first byte 0 (strlen), which PostgreSQL does and text does not.

func init() {
	for _, f := range []struct {
		oid   int32
		name  bool // the left argument is a name
		icase bool
		not   bool
	}{
		{pgoid.F_NAMEREGEXEQ, true, false, false},   // nameregexeq, regexp.c:459
		{pgoid.F_NAMEREGEXNE, true, false, true},    // nameregexne, regexp.c:473
		{pgoid.F_TEXTREGEXEQ, false, false, false},  // textregexeq, regexp.c:487
		{pgoid.F_TEXTREGEXNE, false, false, true},   // textregexne, regexp.c:501
		{pgoid.F_NAMEICREGEXEQ, true, true, false},  // nameicregexeq, regexp.c:522
		{pgoid.F_NAMEICREGEXNE, true, true, true},   // nameicregexne, regexp.c:536
		{pgoid.F_TEXTICREGEXEQ, false, true, false}, // texticregexeq, regexp.c:550
		{pgoid.F_TEXTICREGEXNE, false, true, true},  // texticregexne, regexp.c:564
	} {
		Register(f.oid, strFunc2(func(s, pattern string) (pgtypes.Datum, error) {
			if f.name {
				s, _, _ = strings.Cut(s, "\x00")
			}
			m, err := regexMatch(s, pattern, f.icase)
			if err != nil {
				return nil, err
			}
			return boolDatum(m != f.not), nil
		}))
	}
	for _, f := range []struct {
		oid  int32
		name bool
		not  bool
	}{
		{pgoid.F_TEXTICLIKE, false, false}, // texticlike, like.c:402
		{pgoid.F_TEXTICNLIKE, false, true}, // texticnlike, like.c:414
		{pgoid.F_NAMEICLIKE, true, false},  // nameiclike, like.c:372
		{pgoid.F_NAMEICNLIKE, true, true},  // nameicnlike, like.c:387
	} {
		Register(f.oid, strFunc2(func(s, pattern string) (pgtypes.Datum, error) {
			if f.name {
				s, _, _ = strings.Cut(s, "\x00")
			}
			// Generic_Text_IC_like (like.c:177) lowers both sides with lower(), which changes ASCII letters only in the
			// C ctype, and matches as LIKE does.
			lower := asciiCase(false)
			ls, _ := lower(s)
			lp, _ := lower(pattern)
			m, err := matchText(ls.(string), lp.(string), 0)
			if err != nil {
				return nil, err
			}
			return boolDatum((m == likeTrue) != f.not), nil
		}))
	}
}

// regexMatch is RE_compile_and_execute (regexp.c:358): the pattern matches anywhere in s. PostgreSQL reads the pattern
// as an advanced regular expression (REG_ADVANCED), in which . also matches a newline and, with icase (REG_ICASE), case
// does not matter. Go's regexp syntax differs from ARE on back-references, bracket word boundaries and
// leftmost-longest matching (plan D13), folds the case of all Unicode letters where PostgreSQL in a C ctype folds
// ASCII only, and its error texts are its own.
func regexMatch(s, pattern string, icase bool) (bool, error) {
	flags := "(?s)"
	if icase {
		flags = "(?is)"
	}
	re, err := regexp.Compile(flags + pattern)
	if err != nil {
		return false, pgerr.New(pgerr.InvalidRegularExpression, "invalid regular expression: %s", strings.Replace(err.Error(), flags, "", 1))
	}
	return re.MatchString(s), nil
}
