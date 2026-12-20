package pgfunc

import "github.com/LeanFoundry/pqlite/internal/pgerr"

// Each error is made anew: the analyzer sets the position of a pgerr.Error that has none.

func errInt4Range() error { return pgerr.New(pgerr.NumericValueOutOfRange, "integer out of range") }
func errInt2Range() error { return pgerr.New(pgerr.NumericValueOutOfRange, "smallint out of range") }
func errInt8Range() error { return pgerr.New(pgerr.NumericValueOutOfRange, "bigint out of range") }
func errOidRange() error  { return pgerr.New(pgerr.NumericValueOutOfRange, "OID out of range") }
func errCharRange() error { return pgerr.New(pgerr.NumericValueOutOfRange, "\"char\" out of range") }
func errLikeEscape() error {
	return pgerr.New(pgerr.InvalidEscapeSequence, "LIKE pattern must not end with escape character")
}
func errDivByZero() error { return pgerr.New(pgerr.DivisionByZero, "division by zero") }
func errFloatOverflow() error {
	return pgerr.New(pgerr.NumericValueOutOfRange, "value out of range: overflow")
}
func errFloatUnderflow() error {
	return pgerr.New(pgerr.NumericValueOutOfRange, "value out of range: underflow")
}
