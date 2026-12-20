package pgfunc_test

import (
	"strconv"
	"sync"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The answers are those that PostgreSQL 18.7 gave when the cases were recorded (tests/golden/types/json/jsonpath_datetime).
// The statements of jsonb_jsonpath.sql are run by TestJsonPathRegressOutput.
func TestJsonPathDatetime(t *testing.T) {
	var warnings []string
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: pgfunc.NewAccountant(1 << 28), Sink: func(e *pgerr.Error) { warnings = append(warnings, e.Severity+": "+e.Message) }}
	call := func(oid int32, doc, path string, silent bool) (string, error) {
		t.Helper()
		f, _, _ := pgfunc.Lookup(oid)
		s := int64(0)
		if silent {
			s = 1
		}
		d, err := f(ctx, args(doc, path, "{}", s))
		if err != nil {
			return "", err
		}
		if d == nil {
			return "<null>", nil
		}
		return d.(string), nil
	}
	for _, c := range []struct {
		doc, path string
		oid       int32
		silent    bool
		want      string // the result, or "code message" of the error
	}{
		// the answer of each ISO format, in the zone of the item
		{`["2017-03-10", "12:34:56.789", "12:34:56-05", "2017-03-10 12:34:56.5", "2017-03-10T12:34:56Z", "2017-03-10 12:34:56+05:30"]`, `$[*].datetime()`, pgoid.F_JSONB_PATH_QUERY_ARRAY, false,
			`["2017-03-10", "12:34:56.789", "12:34:56-05:00", "2017-03-10T12:34:56.5", "2017-03-10T12:34:56+00:00", "2017-03-10T12:34:56+05:30"]`},
		{`"0000-01-01"`, `$.datetime()`, pgoid.F_JSONB_PATH_QUERY_FIRST, false, `"0001-01-01 BC"`},
		{`"23:59:59.9"`, `$.time(0)`, pgoid.F_JSONB_PATH_QUERY_FIRST, false, `"24:00:00"`},
		{`"2017-03-10 12:34:56.789"`, `$.timestamp(2)`, pgoid.F_JSONB_PATH_QUERY_FIRST, false, `"2017-03-10T12:34:56.79"`},
		{`"12:34:56"`, `$.datetime().type()`, pgoid.F_JSONB_PATH_QUERY_FIRST, false, `"time without time zone"`},
		{`"2017-03-10 12:34:56 EST"`, `$.datetime("YYYY-MM-DD HH24:MI:SS TZ")`, pgoid.F_JSONB_PATH_QUERY_FIRST, false, `"2017-03-10T12:34:56-05:00"`},
		{`"2017-03-10"`, `$.date().string()`, pgoid.F_JSONB_PATH_QUERY_FIRST, false, `"2017-03-10"`},
		// comparisons: types that cannot be compared are unknown, and the other casts need the zone
		{`"12:00:00"`, `$.time() == "12:00:00".timestamp()`, pgoid.F_JSONB_PATH_QUERY_FIRST, false, `null`},
		{`"2017-03-10"`, `$.date() == $.timestamp()`, pgoid.F_JSONB_PATH_QUERY_FIRST, false, `true`},
		{`"12:00:00"`, `$.time() == "12:00:00+00".time_tz()`, pgoid.F_JSONB_PATH_QUERY_FIRST, false, `0A000 cannot convert value from time to timetz without time zone usage`},
		{`"2017-03-10"`, `$.timestamp_tz()`, pgoid.F_JSONB_PATH_QUERY_FIRST, true, `0A000 cannot convert value from date to timestamptz without time zone usage`},
		{`"2017-03-10"`, `$.timestamp_tz()`, pgoid.F_JSONB_PATH_QUERY_FIRST_TZ, false, `"2017-03-10T00:00:00+00:00"`},
		// errors that silent suppresses, and the one that it does not
		{`"x"`, `$.datetime()`, pgoid.F_JSONB_PATH_EXISTS, false, `22031 datetime format is not recognized: "x"`},
		{`"x"`, `$.datetime()`, pgoid.F_JSONB_PATH_QUERY_FIRST, true, `<null>`},
		{`"x"`, `$.datetime("HH24")`, pgoid.F_JSONB_PATH_QUERY_FIRST, true, `<null>`},
		{`"x"`, `$.datetime("aaa")`, pgoid.F_JSONB_PATH_QUERY_FIRST, true, `22007 invalid datetime format separator: "a"`},
		{`"2017-03-10"`, `$.time()`, pgoid.F_JSONB_PATH_QUERY_FIRST, false, `22031 time format is not recognized: "2017-03-10"`},
		{`1`, `$.datetime()`, pgoid.F_JSONB_PATH_QUERY_FIRST, false, `22031 jsonpath item method .datetime() can only be applied to a string`},
	} {
		got, err := call(c.oid, c.doc, c.path, c.silent)
		if err != nil {
			pe := err.(*pgerr.Error)
			got = pe.Code + " " + pe.Message
		}
		if got != c.want {
			t.Errorf("%s on %s (silent %v, oid %d)\n  got  %s\n  want %s", c.path, c.doc, c.silent, c.oid, got, c.want)
		}
	}

	// A precision above 6 is a warning and the maximum.
	warnings = nil
	got, err := call(pgoid.F_JSONB_PATH_QUERY_FIRST, `"12:34:56.789123"`, `$.time(10)`, false)
	if err != nil || got != `"12:34:56.789123"` || len(warnings) != 1 || warnings[0] != "WARNING: TIME(10) precision reduced to maximum allowed, 6" {
		t.Errorf("time(10): %q %v %q", got, err, warnings)
	}
}

// TestJsonPathDatetimeTemplateCache: the templates are kept and shared by goroutines (go test -race), and a bad
// template is still an error when it comes from the cache.
func TestJsonPathDatetimeTemplateCache(t *testing.T) {
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: pgfunc.NewAccountant(1 << 24)}
			f, _, _ := pgfunc.Lookup(pgoid.F_JSONB_PATH_QUERY_FIRST)
			for i := 0; i < 200; i++ {
				d, err := f(ctx, args(`"2017-03-`+strconv.Itoa(10+i%10)+`"`, `$.datetime("YYYY-MM-DD")`, "{}", int64(0)))
				if err != nil || d != `"2017-03-`+strconv.Itoa(10+i%10)+`"` {
					t.Errorf("%v %v", d, err)
					return
				}
				if _, err := f(ctx, args(`"x"`, `$.datetime("aaa`+strconv.Itoa(g)+`")`, "{}", int64(1))); err == nil {
					t.Error("a bad template was accepted")
					return
				}
			}
		}(g)
	}
	wg.Wait()
}
