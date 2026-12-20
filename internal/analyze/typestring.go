package analyze

import (
	"context"
	"errors"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// ParseTypeString is parseTypeString (parse_type.c:785): the type and typmod that a string such as
// "numeric(5,2)" or "int4[]" names. The errors carry no position in a statement, but a syntax error has
// the position in str, with the CONTEXT that pts_error_callback gives it. With soft set, the errors that
// parseTypeString reports through its escontext give ok false and no error: an empty or SETOF type
// name (typeStringToTypeName, parse_type.c:738), and a type that does not exist, is a shell or is in a
// schema that does not exist (LookupTypeName with missing_ok). A syntax error and a bad modifier stay
// errors.
func (a *Analyzer) ParseTypeString(ctx context.Context, str string, soft bool) (oid uint32, typmod int32, ok bool, err error) {
	invalid := func() (uint32, int32, bool, error) {
		if soft {
			return 0, 0, false, nil
		}
		return 0, 0, false, pgerr.New(pgerr.SyntaxError, "invalid type name \"%s\"", str)
	}
	if strings.Trim(str, " \t\n\r\f\v") == "" {
		return invalid()
	}
	tn, err := parser.ParseTypeName(str)
	if err != nil {
		var pe *parser.Error
		if !errors.As(err, &pe) {
			return 0, 0, false, err
		}
		e := pgerr.New(pe.Code, "%s", pe.Message)
		e.Position = pe.Pos
		e.Where = "invalid type name \"" + str + "\""
		return 0, 0, false, e
	}
	if tn.Setof {
		return invalid()
	}
	oid, typmod, err = a.state(ctx, "", nil, ExprKindSelectTarget).typenameType(tn)
	var pe *pgerr.Error
	if soft && errors.As(err, &pe) && (pe.Code == pgerr.UndefinedObject || pe.Code == pgerr.InvalidSchemaName) {
		return 0, 0, false, nil
	}
	return oid, typmod, err == nil, err
}
