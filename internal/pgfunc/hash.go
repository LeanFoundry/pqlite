package pgfunc

import (
	"math/bits"

	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// hash_bytes and hash_bytes_extended of src/common/hashfn.c (Bob Jenkins' lookup3), in the form PostgreSQL
// runs on a little-endian machine, which is the same for aligned and unaligned keys.

func hashMix(a, b, c uint32) (uint32, uint32, uint32) {
	a -= c
	a ^= bits.RotateLeft32(c, 4)
	c += b
	b -= a
	b ^= bits.RotateLeft32(a, 6)
	a += c
	c -= b
	c ^= bits.RotateLeft32(b, 8)
	b += a
	a -= c
	a ^= bits.RotateLeft32(c, 16)
	c += b
	b -= a
	b ^= bits.RotateLeft32(a, 19)
	a += c
	c -= b
	c ^= bits.RotateLeft32(b, 4)
	b += a
	return a, b, c
}

func hashFinal(a, b, c uint32) (uint32, uint32, uint32) {
	c ^= b
	c -= bits.RotateLeft32(b, 14)
	a ^= c
	a -= bits.RotateLeft32(c, 11)
	b ^= a
	b -= bits.RotateLeft32(a, 25)
	c ^= b
	c -= bits.RotateLeft32(b, 16)
	a ^= c
	a -= bits.RotateLeft32(c, 4)
	b ^= a
	b -= bits.RotateLeft32(a, 14)
	c ^= b
	c -= bits.RotateLeft32(b, 24)
	return a, b, c
}

func le32(k string) uint32 {
	return uint32(k[0]) | uint32(k[1])<<8 | uint32(k[2])<<16 | uint32(k[3])<<24
}

// hashBytesExtended is hash_bytes_extended (hashfn.c:372); hash_bytes is the same with seed 0 and keeps c only.
func hashBytesExtended(k string, seed uint64) (b, c uint32) {
	n := uint32(len(k))
	a := 0x9e3779b9 + n + 3923095
	b, c = a, a
	if seed != 0 {
		a += uint32(seed >> 32)
		b += uint32(seed)
		a, b, c = hashMix(a, b, c)
	}
	for len(k) >= 12 {
		a += le32(k)
		b += le32(k[4:])
		c += le32(k[8:])
		a, b, c = hashMix(a, b, c)
		k = k[12:]
	}
	// The last 11 bytes; the lowest byte of c is reserved for the length.
	if len(k) > 8 {
		for i := len(k) - 1; i >= 8; i-- {
			c += uint32(k[i]) << (8 * (i - 7))
		}
	}
	if len(k) > 4 {
		for i := min(len(k), 8) - 1; i >= 4; i-- {
			b += uint32(k[i]) << (8 * (i - 4))
		}
	}
	for i := min(len(k), 4) - 1; i >= 0; i-- {
		a += uint32(k[i]) << (8 * i)
	}
	_, b, c = hashFinal(a, b, c)
	return b, c
}

func init() {
	Register(pgoid.F_HASHTEXT, strFunc(func(s string) (pgtypes.Datum, error) { // hashtext, hashfunc.c:270
		_, c := hashBytesExtended(s, 0)
		return int64(int32(c)), nil
	}))
	Register(pgoid.F_HASHTEXTEXTENDED, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) { // hashtextextended, hashfunc.c:321
		s, err := argStr(args, 0)
		if err != nil {
			return nil, err
		}
		seed, err := argInt(args, 1)
		if err != nil {
			return nil, err
		}
		b, c := hashBytesExtended(s, uint64(seed))
		return int64(uint64(b)<<32 | uint64(c)), nil
	})
}
