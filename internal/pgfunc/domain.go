package pgfunc

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// domainFail is helper -58, the errors of domain_check_input (domains.c:166): 23502 for a NULL that a NOT NULL domain refuses
// (kind 0), 23514 for a value that a CHECK of the domain gives false for (kind 1). The statement that emits it tests the value; this
// only words the error, with the domain as format_type_be writes it. The value is not read: it is an argument so that the call is
// not one of constants, which SQLite may evaluate before the CASE that leads to it.
func domainFail(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) != 4 {
		return nil, badArgs(HelperDomainFail, "a kind, the domain, the constraint and the value")
	}
	kind, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	oid, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	name, err := argStr(args, 2)
	if err != nil {
		return nil, err
	}
	dom, err := c.Session.FormatType(uint32(oid), -1, false)
	if err != nil {
		return nil, err
	}
	schema, typ, err := c.Session.TypeSchemaName(uint32(oid))
	if err != nil {
		return nil, err
	}
	if kind == 0 {
		pe := pgerr.New(pgerr.NotNullViolation, "domain %s does not allow null values", dom)
		pe.Schema, pe.DataType = schema, typ
		return nil, pe
	}
	pe := pgerr.New(pgerr.CheckViolation, `value for domain %s violates check constraint "%s"`, dom, name)
	pe.Schema, pe.DataType, pe.Constraint = schema, typ, name
	return nil, pe
}
