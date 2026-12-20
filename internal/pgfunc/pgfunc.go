// Package pgfunc implements the built-in functions of PostgreSQL that pqlite evaluates in Go, by
// pg_proc OID: for constant folding in analyze, and for SQLite through the pgi and pgv callbacks.
// Arguments and results are Datums in the stored form of their types (package pgtypes).
package pgfunc

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// Func is the Go implementation of one function. A strict function (see Register) is never called
// with a nil argument; a nil result is SQL NULL.
type Func func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error)

// SessionInfo is what the session functions read and write. CurrentSetting and SetConfig are the
// methods of session.Session; User is the session user and Database the database name
// (current_database). CurrentSchema is PG's current_schema: the namespace where objects are created
// (SearchPath.Creation, fetch_search_path(false), namespace.c:4843), not found when none exists.
// The session resolves it when the callback first needs it, for the search_path of that moment, and
// returns the error of a catalog read that fails. NextVal, CurrVal, LastVal and SetVal are nextval,
// currval, lastval and setval of the sequence whose OID is oid (sequence.c:635, :878, :909, :957):
// the session owns the values that a sequence caches and the rows that it writes. TextRegClass is
// text_regclass (regproc.c:1774): the OID of the relation that a text names, found in the catalog and
// search path of the statement. MyTempSchema is pg_my_temp_schema (namespace.c:5100): the OID of
// the session's temp schema, 0 if it has none. IsOtherTempSchema is pg_is_other_temp_schema
// (namespace.c:5106): whether oid is the temp schema of another session. BinaryCoercible is
// IsBinaryCoercible (parse_coerce.c:3033) on the catalog of the statement. ParseTypeString is
// parseTypeString (parse_type.c:785) on that catalog, and RegNameValid whether the input function of
// the reg* type typ finds what the name text names, false for the errors that it reports softly.
// CurrentSchemas is current_schemas (name.c:294). CatalogClass is the OID of the relation that
// pg_catalog has under a name, 0 for none; Description and SharedDescription are the rows of
// pg_description and pg_shdescription, for any catalog if classoid is 0. SerialSequence is
// pg_get_serial_sequence (ruleutils.c:2858). RegIn is the input function of a reg* type for a name, ok
// false for a soft error if soft is set, and RegOut the name that its output function prints for oid, ok
// false where it prints the number. ObjectVisible is the XxxIsVisibleExt function of namespace.c (:925 on) for
// the object oid of the catalog table, on the search path as it is now; found is false if there is no such
// object. RoleName is the name of the role oid in pg_authid, found false if
// there is none.
type SessionInfo interface {
	CurrentSetting(name string, missingOK bool) (value string, found bool, err error)
	SetConfig(name string, value *string, local bool) (string, error)
	User() string
	Database() string
	CurrentSchema() (name string, found bool, err error)
	CurrentSchemas(includeImplicit bool) ([]string, error)
	NextVal(oid uint32) (int64, error)
	CurrVal(oid uint32) (int64, error)
	LastVal() (int64, error)
	SetVal(oid uint32, value int64, called bool) (int64, error)
	TextRegClass(text string) (uint32, error)
	MyTempSchema() (uint32, error)
	IsOtherTempSchema(oid uint32) (bool, error)
	BinaryCoercible(src, target uint32) (bool, error)
	FormatType(oid uint32, typmod int32, typmodGiven bool) (string, error)
	ParseTypeString(text string) (oid uint32, typmod int32, err error)
	RegNameValid(typ uint32, text string) (bool, error)
	DomainConstrained(oid uint32) (bool, error)
	TypeSchemaName(oid uint32) (schema, name string, err error)
	CatalogClass(name string) (uint32, error)
	Description(objoid, classoid uint32, subid int32) (string, bool, error)
	SharedDescription(objoid, classoid uint32) (string, bool, error)
	SerialSequence(table, column string) (string, bool, error)
	RegIn(typ uint32, text string, soft bool) (oid uint32, ok bool, err error)
	RegOut(typ, oid uint32) (name string, ok bool, err error)
	ObjectVisible(table string, oid uint32) (visible, found bool, err error)
	RoleName(oid uint32) (name string, found bool, err error)
	// InRecovery is pg_is_in_recovery; Promote is pg_promote, whose caller has checked InRecovery and the wait.
	InRecovery() bool
	Promote(wait bool, waitSeconds int) (bool, error)
}

// Ctx is the state of the statement that calls a function. Mem is the memory that the statement may
// reserve for data that grows with its rows (F15). Upsert is set by StartUpsert.
type Ctx struct {
	Env     *pgtypes.Env
	Session SessionInfo
	Mem     *Accountant
	// Upsert is the state of the INSERT ... ON CONFLICT DO UPDATE that the statement is, nil for any other.
	Upsert *UpsertState
	// Cancel reports the error of a cancel or of the statement timeout that is pending, nil if none; a
	// function that waits polls it (CHECK_FOR_INTERRUPTS). Nil means there is nothing to poll.
	Cancel func() error
	// Sink receives the notices and warnings that functions raise (see Notice); nil drops them.
	Sink func(*pgerr.Error)
	// User dispatches user-defined functions (e.g. LANGUAGE sql) by pg_proc OID. Nil when no session is active.
	User func(oid uint32, args []pgtypes.Datum) (pgtypes.Datum, error)
	// UserSet runs the user-defined function oid as a row source and gives each row to row: the rows of a function
	// that returns a set, or the one row of any other. Wrote says that the function changed the data of a table.
	UserSet func(oid uint32, args []pgtypes.Datum, row func([]pgtypes.Datum) error) (wrote bool, err error)
	// JsonStatus is what the last call of helper -69 left for helper -70 to read: 0 for a value, 1 for an error and 2
	// for an empty result, when the behavior for it is an expression that the rewriter evaluates itself.
	JsonStatus int64
}

// Notice sends a notice or warning of a function (ereport(WARNING, ...) in a function) to the client, in the order
// of the statement's output: before the rows that follow it.
func (c *Ctx) Notice(e *pgerr.Error) {
	if c.Sink != nil {
		c.Sink(e)
	}
}

type entry struct {
	oid    int32
	strict bool
	f      Func
}

// registry holds every function, sorted by OID. Each family file adds its functions in init; no
// map is built (plan, section 4).
var registry []entry

// Register adds a strict function: the dispatcher returns NULL, without calling f, when an argument
// is NULL, as ExecInterpExpr does for EEOP_FUNCEXPR_STRICT (execExprInterp.c:942). Register by the
// OID of pg_proc, never by C name: one C function can stand behind several OIDs. A test compares the
// flag with pg_proc.proisstrict.
func Register(procOID int32, f Func) { register(procOID, true, f) }

// RegisterNonStrict adds a function that is called with NULL arguments.
func RegisterNonStrict(procOID int32, f Func) { register(procOID, false, f) }

func register(oid int32, strict bool, f Func) {
	i, found := slices.BinarySearchFunc(registry, oid, func(e entry, oid int32) int { return cmp.Compare(e.oid, oid) })
	if found {
		panic(fmt.Sprintf("pgfunc: function %d registered twice", oid))
	}
	registry = slices.Insert(registry, i, entry{oid, strict, f})
}

// Lookup returns the function with the given pg_proc OID, and whether it is strict.
func Lookup(procOID int32) (f Func, strict, ok bool) {
	i, found := slices.BinarySearchFunc(registry, procOID, func(e entry, oid int32) int { return cmp.Compare(e.oid, oid) })
	if !found {
		return nil, false, false
	}
	return registry[i].f, registry[i].strict, true
}

// Call is analyze.CallFunc: it runs the function with OID procOID. ok is false when there is no
// Go implementation. A strict function with a nil argument gives nil without being called
// (execExprInterp.c:951). collation is not used: every collation of pqlite orders bytewise.
func (c *Ctx) Call(procOID, collation uint32, args []pgtypes.Datum) (pgtypes.Datum, bool, error) {
	f, strict, ok := Lookup(int32(procOID))
	if !ok {
		if f, strict, ok = lookupBound(procOID); !ok {
			return nil, false, nil
		}
	}
	if strict && slices.Contains(args, nil) {
		return nil, true, nil
	}
	d, err := f(c, args)
	return d, true, err
}
