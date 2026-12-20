package pgfunc

import "github.com/LeanFoundry/pqlite/internal/pgoid"

// "char" is a string of one byte, "" for the byte 0.

func init() {
	// chareq, charne, charlt, charle, chargt, charge (char.c:127-172): the bytes compare as unsigned.
	registerOrder([6]int32{pgoid.F_CHAREQ, pgoid.F_CHARNE, pgoid.F_CHARLT, pgoid.F_CHARLE, pgoid.F_CHARGT, pgoid.F_CHARGE}, strOrder(false))
}
