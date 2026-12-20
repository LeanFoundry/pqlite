package pgfmt

import (
	"bytes"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// get_th is formatting.c:1566: ST, ND, RD or TH (or the lower-case forms) for the number in num. typ is TH_UPPER
// or TH_LOWER.
func get_th(num string, typ int) (string, error) {
	n := len(num)
	var last byte
	if n > 0 {
		last = num[n-1]
	}
	if last < '0' || last > '9' {
		return "", pgerr.New(pgerr.InvalidTextRepresentation, `"%s" is not a number`, num)
	}

	// All "teens" (<x>1[0-9]) get 'TH/th', while <x>[02-9][123] still get 'ST/st', 'ND/nd', 'RD/rd',
	// respectively
	if n > 1 && num[n-2] == '1' {
		last = 0
	}

	i := 3
	switch last {
	case '1':
		i = 0
	case '2':
		i = 1
	case '3':
		i = 2
	}
	if typ == TH_UPPER {
		return numTH[i], nil
	}
	return numth[i], nil
}

// str_numth is formatting.c:1611: num with its ordinal postfix.
func str_numth(num string, typ int) (string, error) {
	th, err := get_th(num, typ)
	if err != nil {
		return "", err
	}
	return num + th, nil
}

// pg_ascii_tolower and pg_ascii_toupper (port.h).
func pgAsciiTolower(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

func pgAsciiToupper(c byte) byte {
	if c >= 'a' && c <= 'z' {
		return c - ('a' - 'A')
	}
	return c
}

// asc_tolower is formatting.c:1901: ASCII-only lower.
func asc_tolower(s string) string {
	b := []byte(s)
	for i, c := range b {
		b[i] = pgAsciiTolower(c)
	}
	return string(b)
}

// asc_toupper is formatting.c:1925: ASCII-only upper.
func asc_toupper(s string) string {
	b := []byte(s)
	for i, c := range b {
		b[i] = pgAsciiToupper(c)
	}
	return string(b)
}

// asc_initcap is formatting.c:1949: ASCII-only initcap.
func asc_initcap(s string) string {
	b := []byte(s)
	wasalnum := false
	for i, c := range b {
		if wasalnum {
			c = pgAsciiTolower(c)
		} else {
			c = pgAsciiToupper(c)
		}
		b[i] = c
		// we don't trust isalnum() here
		wasalnum = (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
	}
	return string(b)
}

// fill_str is formatting.c:4990: n copies of the character c.
func fill_str(c byte, n int) string {
	return string(bytes.Repeat([]byte{c}, n))
}
