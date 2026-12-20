package pgnum

import "strings"

// Key returns the sort key of v: bytes whose memcmp order is the order of Cmp, and equal for
// values that differ only in display scale.
//
// Byte 0 is the class: 00 -Infinity, 01 negative, 02 zero, 03 positive, 04 Infinity, 05 NaN. A
// finite non-zero value continues with its weight as a big-endian uint16 biased by 0x8000, then
// each digit (leading and trailing zero digits removed) as a big-endian uint16 of digit+1. For a
// negative value every byte after the class is inverted and FF FF is appended: the +1 keeps a
// digit from equalling the terminator, so -1 sorts above -1.0001.
func (v Var) Key() []byte {
	switch v.sign {
	case signNInf:
		return []byte{0x00}
	case signPInf:
		return []byte{0x04}
	case signNaN:
		return []byte{0x05}
	}
	d := v.digits
	w := v.weight
	for len(d) > 0 && d[0] == 0 {
		d = d[1:]
		w--
	}
	for len(d) > 0 && d[len(d)-1] == 0 {
		d = d[:len(d)-1]
	}
	if len(d) == 0 {
		return []byte{0x02}
	}
	neg := v.sign == signNeg
	b := make([]byte, 1, 3+2*len(d)+2)
	b[0] = 0x03
	if neg {
		b[0] = 0x01
	}
	wb := uint16(w + 0x8000)
	b = append(b, byte(wb>>8), byte(wb))
	for _, x := range d {
		y := uint16(x) + 1
		b = append(b, byte(y>>8), byte(y))
	}
	if neg {
		for i := 1; i < len(b); i++ {
			b[i] = ^b[i]
		}
		b = append(b, 0xFF, 0xFF)
	}
	return b
}

// CompareText is Cmp of the numbers that the strings a and b spell, for SQLite's PGNUM collation on a numeric column. A
// string that does not parse, which a column never holds, compares as bytes and after every number.
func CompareText(a, b string) int {
	va, ea := Parse(a)
	vb, eb := Parse(b)
	switch {
	case ea == nil && eb == nil:
		return Cmp(va, vb)
	case ea == nil:
		return -1
	case eb == nil:
		return 1
	}
	return strings.Compare(a, b)
}
