package pgfunc

import (
	"bytes"
	"cmp"
	"errors"
	"runtime"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The session functions, and the helpers of helpers.go other than the range checks.

func init() {
	// current_setting(text) and current_setting(text, bool), show_config_by_name and
	// show_config_by_name_missing_ok (guc_funcs.c:807, :825).
	Register(pgoid.F_CURRENT_SETTING_TEXT, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		name, err := argStr(args, 0)
		if err != nil {
			return nil, err
		}
		v, _, err := c.Session.CurrentSetting(name, false)
		if err != nil {
			return nil, err
		}
		return v, nil
	})
	Register(pgoid.F_CURRENT_SETTING_TEXT_BOOL, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		name, err := argStr(args, 0)
		if err != nil {
			return nil, err
		}
		missingOK, err := argInt(args, 1)
		if err != nil {
			return nil, err
		}
		v, found, err := c.Session.CurrentSetting(name, missingOK != 0)
		if err != nil || !found {
			return nil, err
		}
		return v, nil
	})
	RegisterNonStrict(pgoid.F_SET_CONFIG, setConfig)   // set_config_by_name, guc_funcs.c:332
	RegisterNonStrict(pgoid.F_FORMAT_TYPE, formatType) // format_type, format_type.c:60
	// pg_input_is_valid, misc.c:696.
	Register(pgoid.F_PG_INPUT_IS_VALID, pgInputIsValid)
	Register(pgoid.F_PG_INPUT_ERROR_INFO, pgInputErrorInfo) // misc.c:716
	// pg_my_temp_schema, namespace.c:5100.
	Register(pgoid.F_PG_MY_TEMP_SCHEMA, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		oid, err := c.Session.MyTempSchema()
		return int64(oid), err
	})
	// pg_is_other_temp_schema, namespace.c:5106.
	Register(pgoid.F_PG_IS_OTHER_TEMP_SCHEMA, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		oid, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		other, err := c.Session.IsOtherTempSchema(uint32(oid))
		if err != nil {
			return nil, err
		}
		return boolDatum(other), nil
	})
	// current_database, misc.c:195: the name of the database that the session connected to.
	Register(pgoid.F_CURRENT_DATABASE, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		return c.Session.Database(), nil
	})
	// current_schema, name.c:279: NULL without a schema.
	Register(pgoid.F_CURRENT_SCHEMA, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		name, found, err := c.Session.CurrentSchema()
		if err != nil || !found {
			return nil, err
		}
		return name, nil
	})
	// current_schemas, name.c:294.
	Register(pgoid.F_CURRENT_SCHEMAS, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		implicit, err := argInt(args, 0)
		if err != nil {
			return nil, err
		}
		names, err := c.Session.CurrentSchemas(implicit != 0)
		if err != nil {
			return nil, err
		}
		a := &pgtypes.Array{ElemOID: pgoid.NAMEOID, Class: pgtypes.ClassText}
		if len(names) > 0 {
			a.Dims, a.Lbounds = []int32{int32(len(names))}, []int32{1}
		}
		for _, n := range names {
			a.Elems = append(a.Elems, n)
		}
		return pgtypes.EncodeArray(a)
	})
	// version, version.c:22: "PostgreSQL <server_version> on <platform>, compiled by <compiler>, <bits>-bit".
	Register(pgoid.F_VERSION, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		v, _, err := c.Session.CurrentSetting("server_version", false)
		if err != nil {
			return nil, err
		}
		// The platform is the triplet that PostgreSQL's configure prints (x86_64-pc-linux-gnu), and the word size
		// that of this build.
		arch := runtime.GOARCH
		switch arch {
		case "amd64":
			arch = "x86_64"
		case "arm64":
			arch = "aarch64"
		}
		sys := "-unknown-" + runtime.GOOS
		switch runtime.GOOS {
		case "linux":
			sys = "-pc-linux-gnu"
		case "darwin":
			sys = "-apple-darwin"
		case "windows":
			sys = "-w64-mingw32"
		}
		return "PostgreSQL " + v + " on " + arch + sys + ", compiled by Go " + runtime.Version() + ", " + strconv.Itoa(strconv.IntSize) + "-bit", nil
	})
	// pg_is_in_recovery, xlogfuncs.c:569: a pqlite server is a standby when its Config.InRecovery says so.
	Register(pgoid.F_PG_IS_IN_RECOVERY, func(c *Ctx, _ []pgtypes.Datum) (pgtypes.Datum, error) {
		return boolDatum(c.Session.InRecovery()), nil
	})
	// pg_promote(wait, wait_seconds), xlogfuncs.c: the defaults (true, 60) are the catalog's.
	Register(pgoid.F_PG_PROMOTE, pgPromote)
	// pg_numa_available, pg_numa.c: pqlite is built without libnuma, so never.
	Register(pgoid.F_PG_NUMA_AVAILABLE, func(*Ctx, []pgtypes.Datum) (pgtypes.Datum, error) { return int64(0), nil })
}

// pgPromote is pg_promote: it fails unless the server is in recovery, and then Config.Promote ends it.
func pgPromote(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if !c.Session.InRecovery() {
		return nil, pgerr.NoRecovery()
	}
	wait, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	secs, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	if secs <= 0 {
		return nil, pgerr.New(pgerr.InvalidParameterValue, "\"wait_seconds\" must not be negative or zero")
	}
	done, err := c.Session.Promote(wait != 0, int(secs))
	if err != nil {
		return nil, err
	}
	return boolDatum(done), nil
}

// formatType is format_type(type_oid, typemod): a NULL type is NULL, a NULL typmod is no typmod.
func formatType(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if args[0] == nil {
		return nil, nil
	}
	oid, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	var typmod int64 = -1
	if args[1] != nil {
		if typmod, err = argInt(args, 1); err != nil {
			return nil, err
		}
	}
	return c.Session.FormatType(uint32(oid), int32(typmod), args[1] != nil)
}

// pgInputIsValid is pg_input_is_valid(text, text) (misc.c:696, pg_input_is_valid_common): the second
// argument is a type name as parseTypeString reads it, and its errors are errors of the call. The first
// goes through the input function of the type with the typmod of the name. In PostgreSQL the result is
// false when the input function reports a soft error (errsave, ereturn) and an error when it raises
// one. A soft error here is a data exception, SQLSTATE class 22, which the input function of every type
// pqlite has reports softly (the typmod is applied by the input function, and a bad typmod in the name
// is already an error of ParseTypeString), and program_limit_exceeded, which array_in reports softly
// for the limits of dimensions and bounds; an error that says otherwise (pgerr.Error.Input) is what it says,
// as the syntax errors of jsonpath_in are soft and the errors of numeric_in inside it are not. The name of a
// reg* value is resolved by RegNameValid. Any other error, an unsupported type for example, is raised.
func pgInputIsValid(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	soft, err := inputError(c, args)
	return boolDatum(soft == nil && err == nil), err
}

// inputError is the soft error that the input function of the type named by args[1] reports for the text args[0],
// nil if it takes the text; any other error is err.
func inputError(c *Ctx, args []pgtypes.Datum) (*pgerr.Error, error) {
	s, err := argStr(args, 0)
	if err != nil {
		return nil, err
	}
	name, err := argStr(args, 1)
	if err != nil {
		return nil, err
	}
	oid, typmod, err := c.Session.ParseTypeString(name)
	if err != nil {
		return nil, err
	}
	t, ok, err := pgtypes.Resolve(oid, c.Env)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, pgerr.Unsupported("type with OID %d", oid)
	}
	if constrained, err := c.Session.DomainConstrained(oid); err != nil || constrained {
		if err == nil {
			err = pgerr.Unsupported("pg_input_is_valid for a domain with constraints")
		}
		return nil, err
	}
	_, err = t.In(s, typmod, c.Env)
	var nl *pgtypes.NameLookup
	if errors.As(err, &nl) {
		valid, verr := c.Session.RegNameValid(nl.Type, nl.Text)
		if valid || verr != nil {
			return nil, verr
		}
		// The input function reported the error softly: raised, it is the error that PostgreSQL reports.
		if _, _, err = c.Session.RegIn(nl.Type, nl.Text, false); err == nil {
			return nil, pgerr.New(pgerr.InternalError, "pgfunc: %q is a name that type %d reports softly and then takes", nl.Text, nl.Type)
		}
	}
	var pe *pgerr.Error
	if errors.As(err, &pe) && (pe.Soft() || nl != nil) {
		return pe, nil
	}
	return nil, err
}

// pgInputErrorInfo is pg_input_error_info(text, text) (misc.c:716): the record of the message, detail, hint and SQLSTATE
// of the soft error that pgInputIsValid finds, all NULL if there is none.
func pgInputErrorInfo(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	soft, err := inputError(c, args)
	if err != nil {
		return nil, err
	}
	vals := make([]pgtypes.Datum, 4)
	if soft != nil {
		vals[0], vals[3] = soft.Message, soft.Code
		if soft.Detail != "" {
			vals[1] = soft.Detail
		}
		if soft.Hint != "" {
			vals[2] = soft.Hint
		}
	}
	text := uint32(pgoid.TEXTOID)
	return pgtypes.AppendRecord(pgtypes.RecordHeader([]string{"message", "detail", "hint", "sql_error_code"}, []uint32{text, text, text, text}), vals)
}

// setConfig is set_config(name, value, is_local). A NULL name is an error, a NULL value is RESET and
// a NULL is_local is false.
func setConfig(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if args[0] == nil {
		return nil, pgerr.New(pgerr.NullValueNotAllowed, "SET requires parameter name")
	}
	name, err := argStr(args, 0)
	if err != nil {
		return nil, err
	}
	var value *string
	if args[1] != nil {
		v, err := argStr(args, 1)
		if err != nil {
			return nil, err
		}
		value = &v
	}
	var local int64
	if args[2] != nil {
		if local, err = argInt(args, 2); err != nil {
			return nil, err
		}
	}
	return c.Session.SetConfig(name, value, local != 0)
}

// badArgs is the error of a helper called with the wrong arguments: a bug of the rewriter.
func badArgs(id int64, want string) error {
	return pgerr.New(pgerr.InternalError, "helper %d takes %s", id, want)
}

// noCollation is helper -65: the text comparison functions are strict, so a NULL operand gives NULL, and else they call
// check_collation_set (varlena.c:1637, varchar.c:727), which refuses the collation 0 that a conflict of implicit collations leaves.
// A third argument is the hashed SubPlan of an equality over a sub-select: buildSubPlanHash (nodeSubplan.c:1007) hashes each
// value of a row of the sub-select that is not NULL, and the left operand is hashed only if such a value has been, so the hash
// function (hashtext and hashbpchar, which call check_collation_set too) is the error for a value of the sub-select (the
// second operand), and a NULL gives NULL.
func noCollation(args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) != 2 && len(args) != 3 {
		return nil, badArgs(HelperNoCollation, "two operands, and 1 for a hash")
	}
	what := "comparison"
	if len(args) == 3 {
		what = "hashing"
		if args[1] == nil {
			return nil, nil
		}
	} else if args[0] == nil || args[1] == nil {
		return nil, nil
	}
	e := pgerr.New(pgerr.IndeterminateCollation, "could not determine which collation to use for string %s", what)
	e.Hint = "Use the COLLATE clause to set the collation explicitly."
	return nil, e
}

// typeOf is helper -3: the first argument. SQLite evaluates the second, the expression that
// pg_typeof was asked about, before the call.
func typeOf(args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) != 2 {
		return nil, badArgs(HelperTypeOf, "two arguments")
	}
	return args[0], nil
}

// ioCast is helper -10: the output function of the source type, then the input function of the
// target type (EEOP_IOCOERCE, execExprInterp.c:1377). The input function always gets the typmod
// -1 (execExpr.c:1674); a typmod of the target is applied by a separate length-coercion call. A NULL
// stays NULL. The output of a reg* type is the name of its object and the input of one resolves a name
// in the catalog, both by the session.
func ioCast(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) != 3 {
		return nil, badArgs(HelperIOCast, "three arguments")
	}
	src, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	dst, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	from, err := lookupType(uint32(src), c.Env)
	if err != nil {
		return nil, err
	}
	to, err := lookupType(uint32(dst), c.Env)
	if err != nil {
		return nil, err
	}
	if args[2] == nil {
		return nil, nil
	}
	var s string
	named := false
	if oid, isInt := args[2].(int64); isInt && pgtypes.IsReg(uint32(src)) && oid != 0 && c.Session != nil {
		// The output function of a reg* type prints the name of the object, which the session reads.
		if s, named, err = c.Session.RegOut(uint32(src), uint32(oid)); err != nil {
			return nil, err
		}
	}
	if !named {
		if s, err = from.Out(args[2], c.Env); err != nil {
			return nil, err
		}
	}
	d, err := to.In(s, -1, c.Env)
	var nl *pgtypes.NameLookup
	if errors.As(err, &nl) {
		if c.Session == nil {
			return nil, pgerr.Unsupported("conversion of the name %q to type %d", nl.Text, nl.Type)
		}
		oid, _, err := c.Session.RegIn(nl.Type, nl.Text, false)
		return int64(oid), err
	}
	return d, err
}

// The operations of helper -11, numbered as analyze.SVFOp, which follows SQLValueFunctionOp
// (primnodes.h): 0 to 8 are CURRENT_DATE to LOCALTIMESTAMP(n). A test of package analyze pins them to
// SVFOp.
const (
	SVFCurrentDate       = 0
	SVFCurrentTime       = 1
	SVFCurrentTimeN      = 2
	SVFCurrentTimestamp  = 3
	SVFCurrentTimestampN = 4
	SVFLocalTime         = 5
	SVFLocalTimeN        = 6
	SVFLocalTimestamp    = 7
	SVFLocalTimestampN   = 8
	SVFCurrentRole       = 9
	SVFCurrentUser       = 10
	SVFUser              = 11
	SVFSessionUser       = 12
	SVFCurrentCatalog    = 13
	SVFCurrentSchema     = 14
)

// sqlValue is helper -11: ExecEvalSQLValueFunction (execExprInterp.c:3203). The second argument, if
// there is one, is the typmod of CURRENT_TIME(n), CURRENT_TIMESTAMP(n), LOCALTIME(n) and
// LOCALTIMESTAMP(n).
func sqlValue(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) < 1 || len(args) > 2 {
		return nil, badArgs(HelperSQLValue, "one or two arguments")
	}
	op, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	typmod := int64(-1)
	if len(args) == 2 {
		if typmod, err = argInt(args, 1); err != nil {
			return nil, err
		}
	}
	switch {
	case op == SVFCurrentDate:
		return currentDate(c) // GetSQLCurrentDate, date.c:317
	case op == SVFCurrentTime || op == SVFCurrentTimeN:
		return sqlTime(c, typmod, true) // GetSQLCurrentTime, date.c:345
	case op == SVFLocalTime || op == SVFLocalTimeN:
		return sqlTime(c, typmod, false) // GetSQLLocalTime, date.c:367
	case op == SVFCurrentTimestamp || op == SVFCurrentTimestampN:
		return sqlTimestamp(xactStart(c), typmod) // GetSQLCurrentTimestamp, timestamp.c:1663
	case op == SVFLocalTimestamp || op == SVFLocalTimestampN:
		ts, err := timestamptzToTimestamp(c, xactStart(c)) // GetSQLLocalTimestamp, timestamp.c:1677
		if err != nil {
			return nil, err
		}
		return sqlTimestamp(ts, typmod)
	case op == SVFCurrentRole || op == SVFCurrentUser || op == SVFUser || op == SVFSessionUser:
		return c.Session.User(), nil
	case op == SVFCurrentCatalog:
		return c.Session.Database(), nil
	case op == SVFCurrentSchema:
		name, found, err := c.Session.CurrentSchema() // current_schema, name.c:279: NULL without a schema
		if err != nil || !found {
			return nil, err
		}
		return name, nil
	}
	return nil, pgerr.New(pgerr.InternalError, "helper %d: unknown operation %d", HelperSQLValue, op)
}

// scalarArrayOp is helper -40: ExecEvalScalarArrayOp and ExecEvalArrayCompareInternal
// (execExprInterp.c:4031, :4109) for the operator function with the given OID. useOr is ANY, else
// ALL. A NULL array is NULL; an empty one is !useOr, even for a NULL on the left; a strict
// operator is not called with a NULL. A fifth argument replaces the operator with the refusal of noCollation.
func scalarArrayOp(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if len(args) != 4 && len(args) != 5 {
		return nil, badArgs(HelperScalarArrayOp, "four arguments")
	}
	op, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	useOr, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	f, strict, ok := Lookup(int32(op))
	if !ok {
		return nil, pgerr.Unsupported("function %d", op)
	}
	if len(args) == 5 { // the operator is a text comparison that refuses the collation 0 (see noCollation)
		f = func(_ *Ctx, a []pgtypes.Datum) (pgtypes.Datum, error) { return noCollation(a) }
	}
	if args[3] == nil {
		return nil, nil
	}
	blob, err := argBytes(args, 3)
	if err != nil {
		return nil, err
	}
	arr, err := pgtypes.NewArrayReader(blob)
	if err != nil {
		return nil, err
	}
	if arr.N == 0 {
		return boolDatum(useOr == 0), nil
	}
	if args[2] == nil && strict {
		return nil, nil
	}
	sawNull := false
	for {
		e, _, ok := arr.Next()
		if !ok {
			break
		}
		var r pgtypes.Datum
		if e != nil || !strict {
			if r, err = f(c, []pgtypes.Datum{args[2], e}); err != nil {
				return nil, err
			}
		}
		if r == nil {
			sawNull = true
			continue
		}
		v, err := argInt([]pgtypes.Datum{r}, 0)
		if err != nil {
			return nil, err
		}
		if (v != 0) == (useOr != 0) { // ANY found a true, ALL found a false
			return boolDatum(useOr != 0), nil
		}
	}
	if arr.Err() != nil {
		return nil, arr.Err()
	}
	if sawNull {
		return nil, nil
	}
	return boolDatum(useOr == 0), nil
}

// minMax is helpers -41 and -42, GREATEST and LEAST: ExecEvalMinMax (execExprInterp.c:3691). NULLs
// are ignored; of equal values the first stays. The values are compared as SQLite orders their
// stored form, or by their Key bytes for a Key type, so only the types with CompareKind Native,
// NativeRTrim or Key are supported.
func minMax(id int64, env *pgtypes.Env, args []pgtypes.Datum) (pgtypes.Datum, error) {
	least := id == HelperLeast
	if len(args) < 1 {
		return nil, badArgs(id, "a type and values")
	}
	oid, err := argInt(args, 0)
	if err != nil {
		return nil, err
	}
	t, err := lookupType(uint32(oid), env)
	if err != nil {
		return nil, err
	}
	if k := t.Compare(); k != pgtypes.Native && k != pgtypes.NativeRTrim && k != pgtypes.Key {
		return nil, pgerr.UnsupportedPlural("GREATEST and LEAST of type %d", oid)
	}
	best := -1
	for i := 1; i < len(args); i++ {
		if args[i] == nil {
			continue
		}
		if best < 0 {
			best = i
			continue
		}
		c, err := storedOrder(t, []pgtypes.Datum{args[best], args[i]})
		if err != nil {
			return nil, err
		}
		if (least && c > 0) || (!least && c < 0) {
			best = i
		}
	}
	if best < 0 {
		return nil, nil
	}
	return args[best], nil
}

// storedOrder is the three-way comparison of two stored values of type t in SQLite's order (the
// order of the Key bytes for a Key type): numbers by value (NaN above every number), strings and blobs bytewise, and for a NativeRTrim type
// without the trailing blanks.
func storedOrder(t pgtypes.Type, pair []pgtypes.Datum) (int, error) {
	if t.Compare() == pgtypes.Key {
		a, err := t.Key(pair[0])
		if err != nil {
			return 0, err
		}
		b, err := t.Key(pair[1])
		return bytes.Compare(a, b), err
	}
	switch t.Storage() {
	case "INTEGER":
		a, err := argInt(pair, 0)
		if err != nil {
			return 0, err
		}
		b, err := argInt(pair, 1)
		return cmp.Compare(a, b), err
	case "", "REAL": // a float has no declared storage type: it holds a number or the string "NaN"
		a, b, err := floatArgs2(pair)
		switch {
		case floatOps[2](a, b):
			return -1, err
		case floatOps[4](a, b):
			return 1, err
		}
		return 0, err
	case "TEXT":
		return strOrder(t.Compare() == pgtypes.NativeRTrim)(pair)
	case "BLOB":
		return byteaOrder(pair)
	}
	return 0, pgerr.UnsupportedPlural("GREATEST and LEAST of type %d", t.OID())
}

// concat is helper -43: text_concat (varlena.c:5770) over text values, with concat_internal
// (varlena.c:5690) skipping the NULLs; no value gives "".
func concat(args []pgtypes.Datum) (pgtypes.Datum, error) {
	var sb strings.Builder
	for i, a := range args {
		if a == nil {
			continue
		}
		s, err := argStr(args, i)
		if err != nil {
			return nil, err
		}
		sb.WriteString(s)
	}
	return sb.String(), nil
}
