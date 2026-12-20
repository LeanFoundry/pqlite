package pgfunc

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgjsonb"
	"github.com/LeanFoundry/pqlite/internal/pgjsonpath"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

func init() {
	for _, f := range []struct {
		oid int32
		fn  func(tz bool) Func
		tz  bool
	}{
		{pgoid.F_JSONB_PATH_EXISTS, jsonbPathExists, false},
		{pgoid.F_JSONB_PATH_EXISTS_TZ, jsonbPathExists, true},
		{pgoid.F_JSONB_PATH_EXISTS_OPR, jsonbPathExists, false},
		{pgoid.F_JSONB_PATH_MATCH, jsonbPathMatch, false},
		{pgoid.F_JSONB_PATH_MATCH_TZ, jsonbPathMatch, true},
		{pgoid.F_JSONB_PATH_MATCH_OPR, jsonbPathMatch, false},
		{pgoid.F_JSONB_PATH_QUERY_ARRAY, jsonbPathQueryArray, false},
		{pgoid.F_JSONB_PATH_QUERY_ARRAY_TZ, jsonbPathQueryArray, true},
		{pgoid.F_JSONB_PATH_QUERY_FIRST, jsonbPathQueryFirst, false},
		{pgoid.F_JSONB_PATH_QUERY_FIRST_TZ, jsonbPathQueryFirst, true},
	} {
		Register(f.oid, f.fn(f.tz))
	}
}

// jsonPathCall is what the jsonb_path_* functions read from their arguments: the document, the path, the variables
// and whether errors are suppressed. The two-argument form (the operators @? and @@) has no variables and is silent.
type jsonPathCall struct {
	path       *pgjsonpath.Path
	doc, vars  *pgjsonb.Value
	throw      bool
	reserved   int64
	ctx        *Ctx
	tz         bool
	resultSize int64
}

// newJSONPathCall reads the arguments, with 4 bytes reserved for each byte of the documents as treeMem does. done gives
// the reserve back.
func newJSONPathCall(c *Ctx, args []pgtypes.Datum, tz bool) (*jsonPathCall, error) {
	jc := &jsonPathCall{ctx: c, tz: tz, throw: false}
	docText, err := argString(args, 0)
	if err != nil {
		return nil, err
	}
	pathText, err := argString(args, 1)
	if err != nil {
		return nil, err
	}
	varsText := ""
	if len(args) == 4 {
		if varsText, err = argString(args, 2); err != nil {
			return nil, err
		}
		silent, err := argInt(args, 3)
		if err != nil {
			return nil, err
		}
		jc.throw = silent == 0
	}
	jc.reserved = 4 * int64(len(docText)+len(varsText))
	if c != nil {
		if err := c.Mem.Reserve(jc.reserved); err != nil {
			return nil, err
		}
	}
	fail := func(err error) (*jsonPathCall, error) { jc.done(); return nil, err }
	if jc.path, err = parsePath(pathText); err != nil {
		return fail(err)
	}
	if jc.doc = pgjsonb.Decode(docText); jc.doc == nil {
		return fail(pgerr.New(pgerr.InternalError, "pgfunc: stored jsonb %q is not JSON", docText))
	}
	if len(args) == 4 {
		if jc.vars = pgjsonb.Decode(varsText); jc.vars == nil {
			return fail(pgerr.New(pgerr.InternalError, "pgfunc: stored jsonb %q is not JSON", varsText))
		}
	}
	return jc, nil
}

// done gives back what the call reserved.
func (jc *jsonPathCall) done() {
	if jc.ctx != nil {
		jc.ctx.Mem.Release(jc.reserved + jc.resultSize)
	}
	jc.reserved, jc.resultSize = 0, 0
}

// run is executeJsonPath; result is nil to only ask whether there is an item.
func (jc *jsonPathCall) run(result *jvList) (jper, error) {
	res, err := jsonPathRun(jc.ctx, jc.path, jc.doc, jc.vars, jc.throw, result, jc.tz)
	if result != nil {
		jc.resultSize += result.held // the items stay reserved until done
	}
	return res, err
}

// reserveResult takes n bytes for the result, as part of the call.
func (jc *jsonPathCall) reserveResult(n int64) error {
	if jc.ctx == nil {
		return nil
	}
	if err := jc.ctx.Mem.Reserve(n); err != nil {
		return err
	}
	jc.resultSize += n
	return nil
}

// jsonbPathExists is jsonb_path_exists and the operator @? (jsonpath_exec.c:384): true if the path gives an item,
// NULL if it fails.
func jsonbPathExists(tz bool) Func {
	return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		jc, err := newJSONPathCall(c, args, tz)
		if err != nil {
			return nil, err
		}
		defer jc.done()
		res, err := jc.run(nil)
		if err != nil || res == jperError {
			return nil, err
		}
		return boolDatum(res == jperOk), nil
	}
}

// jsonbPathMatch is jsonb_path_match and the operator @@ (jsonpath_exec.c:467): the one boolean that the path gives.
func jsonbPathMatch(tz bool) Func {
	return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		jc, err := newJSONPathCall(c, args, tz)
		if err != nil {
			return nil, err
		}
		defer jc.done()
		found := &jvList{}
		if _, err := jc.run(found); err != nil {
			return nil, err
		}
		if len(found.items) == 1 {
			switch v := found.items[0]; v.kind {
			case jvBool:
				return boolDatum(v.b), nil
			case jvNull:
				return nil, nil
			}
		}
		if jc.throw {
			return nil, pgerr.New(pgerr.SingletonSqlJsonItemRequired, "single boolean result is expected")
		}
		return nil, nil
	}
}

// jsonbPathQueryArray is jsonb_path_query_array (jsonpath_exec.c:586): the items as a jsonb array.
func jsonbPathQueryArray(tz bool) Func {
	return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		jc, err := newJSONPathCall(c, args, tz)
		if err != nil {
			return nil, err
		}
		defer jc.done()
		found := &jvList{}
		if _, err := jc.run(found); err != nil {
			return nil, err
		}
		// The text is built item by item, each reserved before it is added, so that a result too big for the memory
		// limit stops at the limit.
		out := []byte{'['}
		for i, it := range found.items {
			text := it.value().Append(nil)
			if err := jc.reserveResult(2 * (int64(len(text)) + 2)); err != nil { // the buffer and the string made of it
				return nil, err
			}
			if i > 0 {
				out = append(out, ',', ' ')
			}
			out = append(out, text...)
		}
		return string(append(out, ']')), nil
	}
}

// jsonbPathQueryFirst is jsonb_path_query_first (jsonpath_exec.c:624): the first item, NULL if there is none.
func jsonbPathQueryFirst(tz bool) Func {
	return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		jc, err := newJSONPathCall(c, args, tz)
		if err != nil {
			return nil, err
		}
		defer jc.done()
		found := &jvList{}
		if _, err := jc.run(found); err != nil {
			return nil, err
		}
		if len(found.items) == 0 {
			return nil, nil
		}
		return string(found.items[0].value().Append(nil)), nil
	}
}

// jsonPathQueryRows is the first call of jsonb_path_query (jsonpath_exec.c:304): the texts of the items, which the
// table function reads one row each.
func jsonPathQueryRows(c *Ctx, tz bool, args []pgtypes.Datum) ([]string, error) {
	jc, err := newJSONPathCall(c, args, tz)
	if err != nil {
		return nil, err
	}
	defer jc.done()
	found := &jvList{}
	if _, err := jc.run(found); err != nil {
		return nil, err
	}
	rows := make([]string, len(found.items))
	for i, it := range found.items {
		rows[i] = string(it.value().Append(nil))
		// The row and its copy in the text array that the table function reads.
		if err := jc.reserveResult(2 * int64(len(rows[i]))); err != nil {
			return nil, err
		}
	}
	return rows, nil
}
