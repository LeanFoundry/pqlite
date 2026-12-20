package pgfunc

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// bytea is a []byte Datum.

func init() {
	// byteaeq, byteane, bytealt, byteale, byteagt, byteage (varlena.c:3925-4049): memcmp, then the length.
	registerOrder([6]int32{pgoid.F_BYTEAEQ, pgoid.F_BYTEANE, pgoid.F_BYTEALT, pgoid.F_BYTEALE, pgoid.F_BYTEAGT, pgoid.F_BYTEAGE}, byteaOrder)
	// byteaoctetlen, varlena.c:3032: octet_length(bytea) and length(bytea).
	for _, oid := range []int32{pgoid.F_OCTET_LENGTH_BYTEA, pgoid.F_LENGTH_BYTEA} {
		Register(oid, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
			a, err := argBytes(args, 0)
			return int64(len(a)), err
		})
	}
	Register(pgoid.F_MD5_BYTEA, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) { // md5_bytea, cryptohashfuncs.c:59
		a, err := argBytes(args, 0)
		return md5Hex(a), err
	})
	// sha224_bytea, sha256_bytea, sha384_bytea and sha512_bytea, cryptohashfuncs.c:68-130: the digest as bytea.
	for oid, sum := range map[int32]func([]byte) []byte{
		pgoid.F_SHA224: func(b []byte) []byte { s := sha256.Sum224(b); return s[:] },
		pgoid.F_SHA256: func(b []byte) []byte { s := sha256.Sum256(b); return s[:] },
		pgoid.F_SHA384: func(b []byte) []byte { s := sha512.Sum384(b); return s[:] },
		pgoid.F_SHA512: func(b []byte) []byte { s := sha512.Sum512(b); return s[:] },
	} {
		Register(oid, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
			a, err := argBytes(args, 0)
			if err != nil {
				return nil, err
			}
			return sum(a), nil
		})
	}
	Register(pgoid.F_BYTEA_INT4, send(pgoid.INT4OID))                                        // int4_bytea, varlena.c:4228: int4send
	Register(pgoid.F_INT4_BYTEA, func(_ *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) { // bytea_int4, varlena.c:4171
		a, err := argBytes(args, 0)
		if err != nil {
			return nil, err
		}
		if len(a) > 4 {
			return nil, errInt4Range()
		}
		var v uint32
		for _, c := range a {
			v = v<<8 | uint32(c)
		}
		return int64(int32(v)), nil
	})
}

// md5Hex is the digest of b as 32 lowercase hex digits.
func md5Hex(b []byte) string {
	sum := md5.Sum(b)
	return hex.EncodeToString(sum[:])
}

// byteaOrder is the three-way comparison of two byteas: memcmp, then the length.
func byteaOrder(args []pgtypes.Datum) (int, error) {
	a, err := argBytes(args, 0)
	if err != nil {
		return 0, err
	}
	b, err := argBytes(args, 1)
	if err != nil {
		return 0, err
	}
	return bytes.Compare(a, b), nil
}

// argBytes returns args[i] as a []byte; any other Go type is a caller's bug.
func argBytes(args []pgtypes.Datum, i int) ([]byte, error) {
	v, ok := args[i].([]byte)
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, "pgfunc: argument %d is %T, not bytes", i+1, args[i])
	}
	return v, nil
}
