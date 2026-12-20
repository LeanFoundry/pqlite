package pgfunc_test

import (
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// jsonPathCall runs a registered jsonb_path_* function on a document and a path, with no variables and not silent.
func jsonPathCall(t *testing.T, ctx *pgfunc.Ctx, oid int32, doc, path string) (pgtypes.Datum, error) {
	t.Helper()
	f, _, ok := pgfunc.Lookup(oid)
	if !ok {
		t.Fatalf("function %d is not registered", oid)
	}
	return f(ctx, args(doc, path, "{}", int64(0)))
}

// dateStrings is an array of n strings that .datetime() reads as a date.
func dateStrings(n int) string {
	return "[" + strings.TrimSuffix(strings.Repeat(`"2017-03-10", `, n), ", ") + "]"
}

// dateTimeStrings is an array of n strings that .datetime() reads as a timestamp.
func dateTimeStrings(n int) string {
	return "[" + strings.TrimSuffix(strings.Repeat(`"2017-03-10 12:34:56", `, n), ", ") + "]"
}

// bigNumbers is an array of n strings that .number() reads as a number of 130,001 digits.
func bigNumbers(n int) string {
	return "[" + strings.TrimSuffix(strings.Repeat(`"1e130000", `, n), ", ") + "]"
}

func nested(depth int) string { return strings.Repeat("[", depth) + strings.Repeat("]", depth) }

func wantCode(t *testing.T, what string, err error, code string) *pgerr.Error {
	t.Helper()
	pe, ok := err.(*pgerr.Error)
	if !ok || pe.Code != code {
		t.Fatalf("%s: error %v, want %s", what, err, code)
	}
	return pe
}

// TestJsonPathStackDepth: a path that recurses deeper than the executor allows is 54001 with PostgreSQL's hint,
// where Go would end the whole process with "stack overflow" at 1 GB of stack.
func TestJsonPathStackDepth(t *testing.T) {
	defer debug.SetMaxStack(debug.SetMaxStack(64 << 20)) // a failure of the guard ends this test and not the machine's memory
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: pgfunc.NewAccountant(1 << 30)}

	// 9999 nested arrays, and 700 filters that each run .** over all of them from the root.
	path := "lax $" + strings.Repeat(".**{9990 to last} ? (exists($", 700) + strings.Repeat("))", 700)
	_, err := jsonPathCall(t, ctx, pgoid.F_JSONB_PATH_EXISTS, nested(9999), path)
	pe := wantCode(t, "nested filters", err, pgerr.StatementTooComplex)
	if pe.Message != "stack depth limit exceeded" || pe.Hint != pgerr.StackDepthHint {
		t.Errorf("message %q hint %q", pe.Message, pe.Hint)
	}

	// An accessor chain as long as the parser allows (14,000), and .** over a document of 3000 levels, still run.
	if _, err := jsonPathCall(t, ctx, pgoid.F_JSONB_PATH_EXISTS, `{"a": 1}`, "lax $"+strings.Repeat(".a", 2000)); err != nil {
		t.Errorf("2000 accessors: %v", err)
	}
	if d, err := jsonPathCall(t, ctx, pgoid.F_JSONB_PATH_EXISTS, nested(3000), "lax $.**"); err != nil || d != int64(1) {
		t.Errorf("3000 levels with .**: %v %v", d, err)
	}
}

// TestJsonPathMemory: what a path collects counts against the memory limit of the statement, so small documents and
// recursive paths are 53200 and no longer a runaway.
func TestJsonPathMemory(t *testing.T) {
	for _, c := range []struct {
		name, doc, path string
		oid             int32
		limit           int64
	}{
		{"exists, strict, collected values", nested(100), "strict $.**.**.**", pgoid.F_JSONB_PATH_EXISTS, 1 << 20},
		{"query_array, output", nested(300), "lax $.**.**", pgoid.F_JSONB_PATH_QUERY_ARRAY, 4 << 20},
		{"query_first, collected values", nested(100), "strict $.**.**.**", pgoid.F_JSONB_PATH_QUERY_FIRST, 1 << 20},
		{"strings that .string() makes", bigNumbers(300), "strict $[*].number().string()", pgoid.F_JSONB_PATH_EXISTS, 4 << 20},
		{"datetime items with their text", dateStrings(4000), "strict $[*].datetime()", pgoid.F_JSONB_PATH_QUERY_FIRST, 800 << 10},
		{"a comparison collects its arguments", nested(100), "lax $ ? ($.**.**.** == 5)", pgoid.F_JSONB_PATH_EXISTS, 1 << 20},
	} {
		mem := pgfunc.NewAccountant(c.limit)
		ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: mem}
		_, err := jsonPathCall(t, ctx, c.oid, c.doc, c.path)
		wantCode(t, c.name, err, pgerr.OutOfMemory)
		if err := mem.Reserve(c.limit); err != nil {
			t.Errorf("%s: memory is still reserved after the error: %v", c.name, err)
		}
	}
	// Items that a filter makes and drops are given back with the lists of the filter: they do not add up.
	for _, c := range []struct{ name, doc, path string }{
		{"datetime items in a filter", dateTimeStrings(40000), `$[*] ? (@.datetime() > "2030-01-01".datetime())`},
		{"strings of .string() in a filter", bigNumbers(300), `$[*] ? (@.number().string() == "x")`},
		{"numbers of .number() in a filter", bigNumbers(300), `$[*] ? (@.number() + 1 == 2)`},
	} {
		mem := pgfunc.NewAccountant(8 << 20)
		d, err := jsonPathCall(t, &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: mem}, pgoid.F_JSONB_PATH_EXISTS, c.doc, c.path)
		if err != nil || d != int64(0) {
			t.Errorf("%s: %v, %v; want false", c.name, d, err)
		}
	}
	// The same document and limit without the datetime items fit.
	if _, err := jsonPathCall(t, &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: pgfunc.NewAccountant(800 << 10)}, pgoid.F_JSONB_PATH_QUERY_FIRST, dateStrings(4000), "strict $[*]"); err != nil {
		t.Errorf("strict $[*] on 4000 strings: %v", err)
	}
	// What fits is released after the call.
	mem := pgfunc.NewAccountant(1 << 20)
	ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: mem}
	if _, err := jsonPathCall(t, ctx, pgoid.F_JSONB_PATH_QUERY_ARRAY, `[1, 2, 3]`, "lax $[*]"); err != nil {
		t.Fatal(err)
	}
	if err := mem.Reserve(1 << 20); err != nil {
		t.Errorf("memory is still reserved after a call that fits: %v", err)
	}
}

// TestJsonPathCaches: the cache of parsed paths and of compiled regular expressions is safe for goroutines (go test -race).
func TestJsonPathCaches(t *testing.T) {
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			ctx := &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: pgfunc.NewAccountant(1 << 24)}
			for i := 0; i < 200; i++ {
				path := "$[*] ? (@ like_regex \"^a" + strings.Repeat("b", (g+i)%90) + "\")"
				d, err := jsonPathCall(t, ctx, pgoid.F_JSONB_PATH_EXISTS, `["abbb", "x"]`, path)
				if err != nil {
					t.Error(err)
					return
				}
				if want := int64(1); (g+i)%90 <= 3 && d != want && (g+i)%90 > 0 {
					t.Errorf("path %s: %v", path, d)
				}
			}
		}(g)
	}
	wg.Wait()
}

// objectArray is the text jsonb_agg gives for n objects {"a": i}.
func objectArray(n int) string {
	var b strings.Builder
	b.WriteString("[")
	for i := 1; i <= n; i++ {
		if i > 1 {
			b.WriteString(", ")
		}
		b.WriteString(`{"a": `)
		b.WriteString(strconv.Itoa(i))
		b.WriteString("}")
	}
	b.WriteString("]")
	return b.String()
}

// TestKeyvalueMemory: the offsets that .keyvalue() needs for the id count against the memory limit at 12 bytes for each
// object of the base object, on top of the 4 bytes for each byte of the document, and are given back with the call. A
// document of 100,000 objects runs at the default limit of 8 MB (PostgreSQL gives the id 400004 of the first), and a limit
// that holds the document and not its offsets is 53200.
func TestKeyvalueMemory(t *testing.T) {
	doc := objectArray(100000)
	mem := pgfunc.NewAccountant(8 << 20)
	got, err := jsonPathCall(t, &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: mem}, pgoid.F_JSONB_PATH_QUERY_ARRAY, doc, "$[0].keyvalue()")
	if err != nil || got != `[{"id": 400004, "key": "a", "value": 1}]` {
		t.Errorf("100,000 objects at 8 MB: %v, %v", got, err)
	}
	if err := mem.Reserve(8 << 20); err != nil {
		t.Errorf("memory is still reserved after the call: %v", err)
	}
	// The last object, whose id PostgreSQL 18.7 gives as 3159944, needs the offsets of all of them.
	if got, err = jsonPathCall(t, &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: pgfunc.NewAccountant(8 << 20)}, pgoid.F_JSONB_PATH_QUERY_ARRAY, doc, "$[last].keyvalue().id"); err != nil || got != "[3159944]" {
		t.Errorf("the last object: %v, %v", got, err)
	}
	docOnly := 4 * int64(len(doc)+len("{}"))
	for _, c := range []struct {
		limit int64
		fits  bool
	}{{docOnly + 12*100000 - 1, false}, {docOnly + 12*100000 + 1<<16, true}} {
		_, err := jsonPathCall(t, &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: pgfunc.NewAccountant(c.limit)}, pgoid.F_JSONB_PATH_QUERY_ARRAY, doc, "$[0].keyvalue()")
		if c.fits && err != nil {
			t.Errorf("limit %d: %v", c.limit, err)
		}
		if !c.fits {
			wantCode(t, "limit under the offsets", err, pgerr.OutOfMemory)
		}
	}
}

// TestKeyvalueChainMemory: the offsets of an object that .keyvalue() made are given back when the path leaves it, so a
// chain of .keyvalue().value.keyvalue() through 1000 nested objects does not hold the offsets of all its levels together (about 6 MB of them, in a limit of 1 MB).
func TestKeyvalueChainMemory(t *testing.T) {
	doc := strings.Repeat(`{"a": `, 1000) + "1" + strings.Repeat("}", 1000)
	mem := pgfunc.NewAccountant(1 << 20)
	got, err := jsonPathCall(t, &pgfunc.Ctx{Env: pgtypes.DefaultEnv(), Mem: mem}, pgoid.F_JSONB_PATH_QUERY_ARRAY, doc,
		`strict $.** ? (@.type() == "object").keyvalue().value ? (@.type() == "object").keyvalue().id`)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(got.(string), ",") + 1; n != 999 {
		t.Errorf("%d ids, want 999", n)
	}
	if err := mem.Reserve(1 << 20); err != nil {
		t.Errorf("memory is still reserved after the call: %v", err)
	}
}
