package pgjsonb

import (
	"encoding/binary"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgnum"
)

// MaxKey is the longest sort key of a jsonb value: SQLite's limit on the length of a value (SQLITE_LIMIT_LENGTH),
// which a key longer than it could not be returned in. It is the limit of an array key as well.
const MaxKey = 8 << 20

// The tags of a key. A scalar tag is below a container tag, as in PostgreSQL's type order (jbvNull < jbvString <
// jbvNumeric < jbvBool < jbvArray < jbvObject, jsonb.h:229), and an array is below an object.
const (
	keyNull   = 0x00
	keyString = 0x01
	keyNumber = 0x02
	keyBool   = 0x03
	keyArray  = 0x10
	keyObject = 0x11
)

// Key is the order-preserving key of v: comparing two keys bytewise gives the order of compareJsonbContainers
// (jsonb_util.c:253), and equal keys are the values that it finds equal. It is the sequence of tokens that
// the iterator of that function gives. A container is its tag, the number of its members as a big-endian
// uint32, for an array a byte that is 0 for a raw scalar and 1 for an array, and then its members; an object
// has each key as a string token before its value. The count comes before the flag, as PostgreSQL lets
// nElems decide before rawScalar does: a top-level [] is below null. A document that is a scalar is a raw
// scalar, an array of one element. A string is 0x01, its bytes and 0x00, which a jsonb string cannot hold;
// a number is 0x02, the pgnum key with each 0x00 written as 0x00 0xFF, and 0x00 0x00; a boolean is 0x03 and
// 0 or 1. A key that passes MaxKey is 54000.
func Key(v *Value) ([]byte, error) {
	k := &keyer{}
	if v.Kind == KindArray || v.Kind == KindObject {
		k.value(v)
	} else {
		k.b = append(k.b, keyArray, 0, 0, 0, 1, 0)
		k.value(v)
	}
	if k.err != nil {
		return nil, k.err
	}
	if len(k.b) > MaxKey {
		return nil, pgerr.New(pgerr.ProgramLimitExceeded, "jsonb value is too large to compare or sort: its sort key passes %d bytes", MaxKey)
	}
	return k.b, nil
}

// KeyOf is Key of the stored text s of a jsonb value.
func KeyOf(s string) ([]byte, error) {
	v := Decode(s)
	if v == nil {
		return nil, pgerr.New(pgerr.InternalError, "pgjsonb: stored jsonb %q is not JSON", s)
	}
	return Key(v)
}

type keyer struct {
	b   []byte
	err error
}

func (k *keyer) str(s string) {
	k.b = append(append(append(k.b, keyString), s...), 0)
}

// value appends the tokens of v. It stops once the key passes MaxKey, which Key reports.
func (k *keyer) value(v *Value) {
	if k.err != nil || len(k.b) > MaxKey {
		return
	}
	switch v.Kind {
	case KindString:
		k.str(v.Str)
	case KindNumber:
		n, err := pgnum.Parse(v.Num)
		if err != nil {
			k.err = pgerr.New(pgerr.InternalError, "pgjsonb: %q is not a number", v.Num)
			return
		}
		k.b = append(k.b, keyNumber)
		for _, c := range n.Key() {
			if c == 0 {
				k.b = append(k.b, 0, 0xFF)
			} else {
				k.b = append(k.b, c)
			}
		}
		k.b = append(k.b, 0, 0)
	case KindBool:
		k.b = append(k.b, keyBool, 0)
		if v.Bool {
			k.b[len(k.b)-1] = 1
		}
	case KindArray:
		k.b = binary.BigEndian.AppendUint32(append(k.b, keyArray), uint32(len(v.Elems)))
		k.b = append(k.b, 1)
		for _, e := range v.Elems {
			k.value(e)
		}
	case KindObject:
		k.b = binary.BigEndian.AppendUint32(append(k.b, keyObject), uint32(len(v.Pairs)))
		for _, p := range v.Pairs {
			k.str(p.Key)
			k.value(p.Val)
		}
	default:
		k.b = append(k.b, keyNull)
	}
}
