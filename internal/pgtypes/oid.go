package pgtypes

import (
	"encoding/binary"
	"math"
	"strconv"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

func init() {
	for _, c := range []struct {
		oid  uint32
		name string
	}{
		{pgoid.OIDOID, "oid"}, {pgoid.XIDOID, "xid"}, {pgoid.CIDOID, "cid"},
	} {
		register(oidType(c.oid, c.name, func(s string, _ int32, _ *Env) (Datum, error) {
			v, _, err := strtoul32(s, c.name, false)
			return int64(v), err
		}))
	}
	// The reg* types read a number, or "-" for 0 except regoper and regoperator; a name is for the
	// catalog (NameLookup) and the output of a non-zero value is the number.
	for _, c := range regTypes {
		t := oidType(c.oid, c.name, func(s string, _ int32, _ *Env) (Datum, error) {
			if c.dash && s == "-" {
				return int64(0), nil
			}
			if s != "" && s[0] >= '0' && s[0] <= '9' && allDigits(s) {
				v, _, err := strtoul32(s, "oid", false)
				return int64(v), err
			}
			return nil, &NameLookup{Type: c.oid, Text: s}
		})
		if c.dash {
			numOut := t.out
			t.out = func(d Datum, e *Env) (string, error) {
				if d == int64(0) {
					return "-", nil
				}
				return numOut(d, e)
			}
		}
		register(t)
	}
}

// regTypes lists the reg* types.
var regTypes = []struct {
	oid  uint32
	name string
	dash bool // "-" is 0, and 0 prints as "-"; otherwise 0 prints as "0"
}{
	{pgoid.REGPROCOID, "regproc", true}, {pgoid.REGPROCEDUREOID, "regprocedure", true},
	{pgoid.REGOPEROID, "regoper", false}, {pgoid.REGOPERATOROID, "regoperator", false},
	{pgoid.REGCLASSOID, "regclass", true}, {pgoid.REGTYPEOID, "regtype", true},
	{pgoid.REGNAMESPACEOID, "regnamespace", true}, {pgoid.REGROLEOID, "regrole", true},
	{pgoid.REGCOLLATIONOID, "regcollation", true}, {pgoid.REGCONFIGOID, "regconfig", true},
	{pgoid.REGDICTIONARYOID, "regdictionary", true},
}

// IsReg says that oid is one of the reg* types: regproc, regprocedure, regoper, regoperator, regclass,
// regtype, regnamespace, regrole, regcollation, regconfig and regdictionary. They store an OID and print
// it as a number, which a caller with the catalog can replace by the object's name.
func IsReg(oid uint32) bool {
	for _, r := range regTypes {
		if r.oid == oid {
			return true
		}
	}
	return false
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// oidType is a type stored as an unsigned 32-bit number in an INTEGER.
func oidType(oid uint32, name string, in func(string, int32, *Env) (Datum, error)) *typ {
	return &typ{
		oid: oid, name: name, storage: "INTEGER", cmp: Native, in: in,
		out: func(d Datum, _ *Env) (string, error) {
			v, err := intDatum(name, d, 0, math.MaxUint32)
			return strconv.FormatInt(v, 10), err
		},
		recv: func(m *msgBuf, _ int32, _ *Env) (Datum, error) {
			v, err := m.u32()
			return int64(v), err
		},
		send: func(d Datum, _ *Env) ([]byte, error) {
			v, err := intDatum(name, d, 0, math.MaxUint32)
			return binary.BigEndian.AppendUint32(nil, uint32(v)), err
		},
	}
}

// strtoul32 is uint32in_subr (numutils.c): strtoul with base 0, so "0x1f" is hexadecimal and "017"
// is octal, then a range check that also takes a minus sign (-1 is 4294967295). With wantRest the
// text after the number is returned and not checked, as oidvectorin needs.
func strtoul32(s, typ string, wantRest bool) (uint32, string, error) {
	p := 0
	for p < len(s) && isSpace(s[p]) {
		p++
	}
	neg := false
	if p < len(s) && (s[p] == '-' || s[p] == '+') {
		neg = s[p] == '-'
		p++
	}
	base := uint64(10)
	if p < len(s) && s[p] == '0' {
		base = 8
		if p+2 < len(s) && (s[p+1] == 'x' || s[p+1] == 'X') {
			if _, ok := digitVal(s[p+2], 16); ok {
				base = 16
				p += 2
			}
		}
	}
	first := p
	var v uint64
	overflow := false
	for p < len(s) {
		d, ok := digitVal(s[p], base)
		if !ok {
			break
		}
		if v > (math.MaxUint64-d)/base {
			overflow = true
		}
		v = v*base + d
		p++
	}
	if p == first {
		return 0, "", invalidSyntax(typ, s)
	}
	if overflow {
		return 0, "", outOfRange(typ, s)
	}
	rest := s[p:]
	if !wantRest {
		for p < len(s) && isSpace(s[p]) {
			p++
		}
		if p < len(s) {
			return 0, "", invalidSyntax(typ, s)
		}
		rest = ""
	}
	if neg {
		v = -v
	}
	r := uint32(v)
	if v != uint64(r) && v != uint64(int64(int32(r))) {
		return 0, "", outOfRange(typ, s)
	}
	return r, rest, nil
}
