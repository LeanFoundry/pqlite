package session

import (
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/gucval"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	omni "github.com/LeanFoundry/pqlite/third_party/omni/parser"
)

// lower folds ASCII letters to lower case, as PostgreSQL does to names in a
// UTF-8 database.
func lower(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if b[j] >= 'A' && b[j] <= 'Z' {
					b[j] += 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

// clipName cuts s to the 63 bytes of a name, not inside a character.
func clipName(s string) string {
	const maxName = 63
	if len(s) <= maxName {
		return s
	}
	n := maxName
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// parseBool is parse_bool: a prefix of true, false, yes or no, on, off (at
// least "of"), or exactly 1 or 0, in any case.
func parseBool(s string) (bool, bool) {
	prefix := func(word string, min int) bool {
		return len(s) >= min && len(s) <= len(word) && strings.EqualFold(s, word[:len(s)])
	}
	switch {
	case prefix("true", 1), prefix("yes", 1), strings.EqualFold(s, "on"), s == "1":
		return true, true
	case prefix("false", 1), prefix("no", 1), prefix("off", 2), s == "0":
		return false, true
	}
	return false, false
}

func invalidValue(name, in, hint string) *pgerr.Error {
	e := pgerr.New("22023", `invalid value for parameter "%s": "%s"`, name, in)
	e.Hint = hint
	return e
}

// withUnitName is the "%d%s%s" of guc.c's range error: the number, a space and
// the unit if the setting has one.
func withUnitName(n, base string) string {
	if base == "" {
		return n
	}
	return n + " " + base
}

// parseValue checks in against the type, bounds and unit of a bool, int
// or enum setting and returns what is stored: "on" or "off", the number in the
// base unit, or the enum's name. A string setting's value is returned as is;
// its check function is the session's business.
func parseValue(v *gucVar, in string) (string, error) {
	d := v.def
	switch d.kind {
	case kBool:
		b, ok := parseBool(in)
		if !ok {
			return "", pgerr.New("22023", `parameter "%s" requires a Boolean value`, v.name)
		}
		if b {
			return "on", nil
		}
		return "off", nil
	case kInt:
		n, hint, ok := gucval.ParseInt(in, d.unit)
		if !ok {
			return "", invalidValue(v.name, in, hint)
		}
		if n < d.min || n > d.max {
			return "", pgerr.New("22023", `%s is outside the valid range for parameter "%s" (%s .. %s)`,
				withUnitName(strconv.FormatInt(n, 10), d.unit), v.name,
				withUnitName(strconv.FormatInt(d.min, 10), d.unit), withUnitName(strconv.FormatInt(d.max, 10), d.unit))
		}
		return strconv.FormatInt(n, 10), nil
	case kEnum:
		key := lower(in)
		for _, a := range d.alias {
			if a[0] == key {
				return a[1], nil
			}
		}
		for _, e := range d.enum {
			if lower(e) == key {
				return e, nil
			}
		}
		return "", invalidValue(v.name, in, "Available values: "+strings.Join(d.enum, ", ")+".")
	}
	return in, nil
}

// showValue prints a stored value as SHOW does; units is false for
// ParameterStatus.
func showValue(v *gucVar, stored string, units bool) string {
	if v.def.kind == kInt {
		n, _ := strconv.ParseInt(stored, 10, 64)
		return gucval.FormatInt(n, v.def.unit, units)
	}
	return stored
}

// quoteIdentifier is quote_identifier: s as it must be written in a list of
// names, in double quotes unless it is a lower-case name that is no keyword
// but an unreserved one.
func quoteIdentifier(s string) string {
	safe := s != "" && (s[0] >= 'a' && s[0] <= 'z' || s[0] == '_')
	for i := 1; safe && i < len(s); i++ {
		safe = s[i] >= 'a' && s[i] <= 'z' || s[i] >= '0' && s[i] <= '9' || s[i] == '_'
	}
	if safe {
		if k := omni.LookupKeyword(s); k == nil || k.Category == omni.UnreservedKeyword {
			return s
		}
	}
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}
