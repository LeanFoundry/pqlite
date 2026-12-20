// Package gucval parses and prints the integer values of settings as guc.c does: parse_int with its
// units and convert_int_from_base_unit, over C's strtol and strtod. The server settings (package
// session) and the options of utility statements that PostgreSQL parses with parse_int (package ddl)
// share it.
package gucval

import (
	"math"
	"slices"
	"strconv"
	"strings"
)

// IsSpace is C's isspace.
func IsSpace(c byte) bool { return c == ' ' || (c >= '\t' && c <= '\r') }

// Strtol is C's strtol with base 0 on 64-bit longs: end is the index after the
// number, 0 if there are no digits; erange reports an overflow.
func Strtol(s string) (val int64, end int, erange bool) {
	i := 0
	for i < len(s) && IsSpace(s[i]) {
		i++
	}
	neg := false
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		neg = s[i] == '-'
		i++
	}
	base := uint64(10)
	if i < len(s) && s[i] == '0' {
		base = 8
		if i+2 < len(s) && s[i+1]|0x20 == 'x' && digit(s[i+2]) < 16 {
			base = 16
			i += 2
		}
	}
	start := i
	var acc uint64
	for ; i < len(s) && uint64(digit(s[i])) < base; i++ {
		d := uint64(digit(s[i]))
		if acc > (math.MaxUint64-d)/base {
			erange = true
		}
		acc = acc*base + d
	}
	if i == start {
		return 0, 0, false
	}
	switch {
	case neg && acc > 1<<63, !neg && acc > math.MaxInt64:
		erange = true
	}
	if erange {
		if neg {
			return math.MinInt64, i, true
		}
		return math.MaxInt64, i, true
	}
	if neg {
		return -int64(acc), i, false
	}
	return int64(acc), i, false
}

func digit(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c|0x20 >= 'a' && c|0x20 <= 'f':
		return int(c|0x20-'a') + 10
	}
	return 99
}

// Strtod is C's strtod for decimal and inf/nan input; end is the index after
// the number, 0 if there is none; erange reports an overflow.
func Strtod(s string) (val float64, end int, erange bool) {
	i := 0
	for i < len(s) && IsSpace(s[i]) {
		i++
	}
	start := i
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	rest := s[i:]
	for _, word := range []string{"infinity", "inf", "nan"} {
		if len(rest) >= len(word) && strings.EqualFold(rest[:len(word)], word) {
			f, _ := strconv.ParseFloat(s[start:i]+word, 64)
			return f, i + len(word), false
		}
	}
	digits := 0
	for ; i < len(s) && s[i] >= '0' && s[i] <= '9'; i++ {
		digits++
	}
	if i < len(s) && s[i] == '.' {
		i++
		for ; i < len(s) && s[i] >= '0' && s[i] <= '9'; i++ {
			digits++
		}
	}
	if digits == 0 {
		return 0, 0, false
	}
	if i < len(s) && s[i]|0x20 == 'e' {
		j := i + 1
		if j < len(s) && (s[j] == '+' || s[j] == '-') {
			j++
		}
		if j < len(s) && s[j] >= '0' && s[j] <= '9' {
			for ; j < len(s) && s[j] >= '0' && s[j] <= '9'; j++ {
			}
			i = j
		}
	}
	f, err := strconv.ParseFloat(s[start:i], 64)
	return f, i, err != nil
}

// unit is one row of guc.c's unit conversion tables: mult base units make one
// of it, or, when negative, one base unit makes -mult of it.
type unit struct {
	name string
	mult float64
}

var (
	kbUnits = []unit{{"TB", 1 << 30}, {"GB", 1 << 20}, {"MB", 1 << 10}, {"kB", 1}, {"B", -1024}}
	msUnits = []unit{{"d", 86400000}, {"h", 3600000}, {"min", 60000}, {"s", 1000}, {"ms", 1}, {"us", -1000}}
	sUnits  = []unit{{"d", 86400}, {"h", 3600}, {"min", 60}, {"s", 1}, {"ms", -1000}, {"us", -1000000}}
)

// unitsOf lists the units that can follow a number of a setting with the base
// unit, the largest first.
func unitsOf(base string) []unit {
	switch base {
	case "kB":
		return kbUnits
	case "ms":
		return msUnits
	case "s":
		return sUnits
	}
	return nil
}

const (
	timeUnitsHint   = `Valid units for this parameter are "us", "ms", "s", "min", "h", and "d".`
	memoryUnitsHint = `Valid units for this parameter are "B", "kB", "MB", "GB", and "TB".`
)

// toBase is convert_to_base_unit: v of the named unit in base units. A
// fraction is first rounded to a whole number of the next smaller unit.
func toBase(v float64, name, base string) (float64, bool) {
	tab := unitsOf(base)
	i := slices.IndexFunc(tab, func(u unit) bool { return u.name == name })
	if i < 0 {
		return 0, false
	}
	m := tab[i].mult
	if m < 0 {
		v /= -m
	} else {
		v *= m
	}
	if i+1 < len(tab) {
		if n := tab[i+1].mult; n < 0 {
			v = math.RoundToEven(v*-n) / -n
		} else {
			v = math.RoundToEven(v/n) * n
		}
	}
	return v, true
}

// withUnit handles the text after a number: nothing, or a unit of the
// setting's kind, with white space around it.
func withUnit(v float64, rest, base string) (float64, string, bool) {
	trim := func(s string) string {
		for s != "" && IsSpace(s[0]) {
			s = s[1:]
		}
		return s
	}
	rest = trim(rest)
	if rest == "" {
		return v, "", true
	}
	if base == "" {
		return 0, "", false
	}
	n := 0
	for n < len(rest) && n < 3 && !IsSpace(rest[n]) {
		n++
	}
	if trim(rest[n:]) == "" {
		if f, ok := toBase(v, rest[:n], base); ok {
			return f, "", true
		}
	}
	if base == "ms" || base == "s" {
		return 0, timeUnitsHint, false
	}
	return 0, memoryUnitsHint, false
}

// ParseInt is parse_int: the value of in in the base unit, or a hint for the
// error message.
func ParseInt(in, base string) (int64, string, bool) {
	val, end, erange := Strtol(in)
	f := float64(val)
	if end < len(in) && (in[end] == '.' || in[end] == 'e' || in[end] == 'E') || erange {
		d, e, er := Strtod(in)
		if er || e == 0 {
			return 0, "", false
		}
		f, end = d, e
	} else if end == 0 {
		return 0, "", false
	}
	f, hint, ok := withUnit(f, in[end:], base)
	if !ok {
		return 0, hint, false
	}
	f = math.RoundToEven(f)
	if f > math.MaxInt32 || f < math.MinInt32 {
		return 0, "Value exceeds integer range.", false
	}
	return int64(f), "", true
}

// FormatInt prints v as SHOW does: with useUnits, a positive value of a
// setting with a unit gets the largest unit that divides it.
func FormatInt(v int64, base string, useUnits bool) string {
	if useUnits && v > 0 {
		for _, u := range unitsOf(base) {
			if u.mult > 0 && v%int64(u.mult) == 0 {
				return strconv.FormatInt(v/int64(u.mult), 10) + u.name
			}
		}
	}
	return strconv.FormatInt(v, 10)
}
