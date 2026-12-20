package pgfunc

import (
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgfmt"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// to_char of a number and to_number, from formatting.c of PostgreSQL 18.7. A text argument is a string, an
// int4 and an int8 an int64, a numeric its text. The formatting is in package pgfmt.

func init() {
	for _, r := range []struct {
		oid int32
		f   Func
	}{
		{pgoid.F_TO_CHAR_NUMERIC_TEXT, numericToChar}, // numeric_to_char, formatting.c:6522
		{pgoid.F_TO_CHAR_INT4_TEXT, int4ToChar},       // int4_to_char, formatting.c:6650
		{pgoid.F_TO_CHAR_INT8_TEXT, int8ToChar},       // int8_to_char, formatting.c:6746
		{pgoid.F_TO_CHAR_FLOAT4_TEXT, float4ToChar},   // float4_to_char, formatting.c:6858
		{pgoid.F_TO_CHAR_FLOAT8_TEXT, float8ToChar},   // float8_to_char, formatting.c:6971
		{pgoid.F_TO_NUMBER, numericToNumber},          // numeric_to_number, formatting.c:6463
	} {
		Register(r.oid, r.f)
	}
}

func numericToNumber(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	value, err := argStr(args, 0)
	if err != nil {
		return nil, err
	}
	format, err := argStr(args, 1)
	if err != nil {
		return nil, err
	}
	v, null, err := pgfmt.NumericToNumber(value, format, currencySymbol(c))
	if err != nil || null {
		return nil, err
	}
	return v.String(), nil
}

func numericToChar(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	v, err := argNum(args, 0)
	if err != nil {
		return nil, err
	}
	format, err := argStr(args, 1)
	if err != nil {
		return nil, err
	}
	return pgfmt.NumericToChar(v, format, currencySymbol(c))
}

func float4ToChar(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	v, err := argFloat(args, 0)
	if err != nil {
		return nil, err
	}
	format, err := argStr(args, 1)
	if err != nil {
		return nil, err
	}
	return pgfmt.Float4ToChar(float32(v), format, currencySymbol(c))
}

func float8ToChar(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	v, err := argFloat(args, 0)
	if err != nil {
		return nil, err
	}
	format, err := argStr(args, 1)
	if err != nil {
		return nil, err
	}
	return pgfmt.Float8ToChar(v, format, currencySymbol(c))
}

func int4ToChar(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	v, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	format, err := argStr(args, 1)
	if err != nil {
		return nil, err
	}
	return pgfmt.Int4ToChar(int32(v), format, currencySymbol(c))
}

func int8ToChar(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	v, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	format, err := argStr(args, 1)
	if err != nil {
		return nil, err
	}
	return pgfmt.Int8ToChar(v, format, currencySymbol(c))
}

// currencySymbol is localeconv()->currency_symbol of the session's lc_monetary: "$" for the en_US locales pqlite
// accepts, "" for C.
func currencySymbol(c *Ctx) string {
	if c == nil || c.Session == nil {
		return ""
	}
	if v, _, err := c.Session.CurrentSetting("lc_monetary", false); err == nil && strings.HasPrefix(v, "en_US") {
		return "$"
	}
	return ""
}
