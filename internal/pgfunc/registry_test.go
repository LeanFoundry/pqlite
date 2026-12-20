package pgfunc_test

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/parser"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgfunc"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Main(m)) }

func TestRegistry(t *testing.T) {
	defer pgfunc.SwapRegistry()()
	calls := 0
	count := func(c *pgfunc.Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		calls++
		return int64(len(args)), nil
	}
	// Registered out of order: Lookup must still find each.
	pgfunc.Register(300, count)
	pgfunc.Register(100, count)
	pgfunc.RegisterNonStrict(200, count)

	for _, c := range []struct {
		oid            int32
		strict, wantOK bool
	}{{100, true, true}, {200, false, true}, {300, true, true}, {150, false, false}, {-5, false, false}} {
		f, strict, ok := pgfunc.Lookup(c.oid)
		if ok != c.wantOK || (ok && (f == nil || strict != c.strict)) {
			t.Errorf("Lookup(%d) = strict %v ok %v, want strict %v ok %v", c.oid, strict, ok, c.strict, c.wantOK)
		}
	}

	ctx := &pgfunc.Ctx{}
	// A strict function with a NULL argument gives NULL and is not called
	// (ExecInterpExpr, EEOP_FUNCEXPR_STRICT).
	d, ok, err := ctx.Call(100, 0, []pgtypes.Datum{int64(1), nil})
	if d != nil || !ok || err != nil || calls != 0 {
		t.Errorf("strict, NULL argument: %v %v %v, %d calls", d, ok, err, calls)
	}
	d, ok, err = ctx.Call(100, 0, []pgtypes.Datum{int64(1), int64(2)})
	if d != int64(2) || !ok || err != nil || calls != 1 {
		t.Errorf("strict, no NULL: %v %v %v, %d calls", d, ok, err, calls)
	}
	// A non-strict function sees the NULL.
	d, ok, err = ctx.Call(200, 0, []pgtypes.Datum{nil})
	if d != int64(1) || !ok || err != nil || calls != 2 {
		t.Errorf("non-strict, NULL argument: %v %v %v, %d calls", d, ok, err, calls)
	}
	// An unknown function is not an error: the caller leaves the call alone.
	d, ok, err = ctx.Call(150, 0, nil)
	if d != nil || ok || err != nil {
		t.Errorf("unknown: %v %v %v", d, ok, err)
	}

	func() {
		defer func() {
			if recover() == nil {
				t.Error("registering an OID twice did not panic")
			}
		}()
		pgfunc.Register(100, count)
	}()
}

func TestHelperRange(t *testing.T) {
	ctx := &pgfunc.Ctx{}
	// The limits of int32 and int16 (int.c: pg_add_s32_overflow, pg_add_s16_overflow).
	for _, c := range []struct {
		id   int64
		v    pgtypes.Datum
		want pgtypes.Datum
		msg  string // the 22003 message, "" when the value passes
	}{
		{-1, int64(2147483647), int64(2147483647), ""},
		{-1, int64(-2147483648), int64(-2147483648), ""},
		{-1, int64(0), int64(0), ""},
		{-1, int64(2147483648), nil, "integer out of range"},
		{-1, int64(-2147483649), nil, "integer out of range"},
		{-1, nil, nil, ""},
		{-2, int64(32767), int64(32767), ""},
		{-2, int64(-32768), int64(-32768), ""},
		{-2, int64(32768), nil, "smallint out of range"},
		{-2, int64(-32769), nil, "smallint out of range"},
		{-2, nil, nil, ""},
	} {
		got, err := pgfunc.Helper(ctx, c.id, []pgtypes.Datum{c.v})
		if c.msg == "" {
			if err != nil || got != c.want {
				t.Errorf("Helper(%d, %v) = %v, %v; want %v", c.id, c.v, got, err, c.want)
			}
			continue
		}
		if pe, ok := err.(*pgerr.Error); !ok || pe.Code != "22003" || pe.Message != c.msg {
			t.Errorf("Helper(%d, %v) = %v, %v; want 22003 %q", c.id, c.v, got, err, c.msg)
		}
	}
	if _, err := pgfunc.Helper(ctx, -999, nil); err == nil {
		t.Error("unknown helper: no error")
	}
}

// TestStrictFlagsMatchCatalog compares the flag of each registered function with pg_proc.proisstrict.
func TestStrictFlagsMatchCatalog(t *testing.T) {
	_, snap, _ := testdb.Open(t)
	for _, oid := range pgfunc.RegisteredOIDs() {
		p, err := snap.Proc(context.Background(), uint32(oid))
		if err != nil || p == nil {
			t.Errorf("function %d: not in pg_proc (%v)", oid, err)
			continue
		}
		if _, strict, _ := pgfunc.Lookup(oid); strict != p.Strict {
			t.Errorf("function %d %s: registered strict=%v, pg_proc.proisstrict=%v", oid, p.Name, strict, p.Strict)
		}
	}
}

// emitterHandled are the functions that the rewriter emits as SQLite code, and that pgfunc does not
// register (plan WP2.5, section 6): pg_typeof, the concatenations with any type, and the aggregates
// that SQLite has, and the set-returning unnest, generate_subscripts, generate_series, string_to_table and jsonb functions, which the
// table function of internal/srf runs.
var emitterHandled = []string{"pg_typeof", "anytextcat", "textanycat", "concat", "count", "min", "max", "unnest", "generate_subscripts", "generate_series", "string_to_table",
	"jsonb_array_elements", "jsonb_array_elements_text", "jsonb_object_keys", "jsonb_each", "jsonb_each_text", "jsonb_path_query", "jsonb_path_query_tz"}

// TestGoldenProcsCovered analyzes every statement of the golden files of the analyzer and of the
// types, and fails on a function of their trees that is neither registered nor emitterHandled.
func TestGoldenProcsCovered(t *testing.T) {
	_, snap, sp := testdb.Open(t)
	a := &analyze.Analyzer{Cat: snap, Path: sp, Env: pgtypes.DefaultEnv(), Database: "postgres"}
	ctx := context.Background()

	var files []string
	for _, pat := range []string{"../../tests/golden/analyze/*.sql", "../../tests/golden/types/*/*.sql", "../../tests/golden/select/*.sql"} {
		m, err := filepath.Glob(pat)
		if err != nil || len(m) == 0 {
			t.Fatalf("%s: %v (%d files)", pat, err, len(m))
		}
		files = append(files, m...)
	}
	uncovered := map[uint32]bool{}
	note := func(oid uint32) {
		if _, _, ok := pgfunc.Lookup(int32(oid)); ok {
			return
		}
		if _, ok := pgfunc.LookupAgg(int64(oid)); !ok {
			uncovered[oid] = true
		}
	}
	for _, file := range files {
		for _, src := range goldenStatements(t, file) {
			stmts, err := parser.Parse(src)
			if err != nil {
				continue
			}
			for _, st := range stmts {
				q, err := a.Statement(ctx, src, st.Node)
				if err != nil {
					continue
				}
				walkFuncs(reflect.ValueOf(q), map[uintptr]bool{}, note)
			}
		}
	}

	var lines []string
	for oid := range uncovered {
		p, err := snap.Proc(ctx, oid)
		if err != nil || p == nil {
			t.Fatalf("function %d: %v", oid, err)
		}
		if slices.Contains(emitterHandled, p.Name) {
			continue
		}
		var args []string
		for _, at := range p.ArgTypes {
			ty, err := snap.Type(ctx, at)
			if err != nil || ty == nil {
				t.Fatalf("type %d: %v", at, err)
			}
			args = append(args, ty.Name)
		}
		lines = append(lines, fmt.Sprintf("%d %s(%s)", oid, p.Name, strings.Join(args, ", ")))
	}
	byOID := func(x, y string) int {
		var a, b int
		fmt.Sscan(x, &a)
		fmt.Sscan(y, &b)
		return a - b
	}
	slices.SortFunc(lines, byOID)
	if len(lines) > 0 {
		t.Errorf("%d functions of the golden statements are not registered:\n%s", len(lines), strings.Join(lines, "\n"))
	}
}

// goldenStatements returns the statements of a golden .sql file: lines up to one that ends in ";",
// comment lines left out.
func goldenStatements(t *testing.T, file string) []string {
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []string
	var cur []string
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if len(cur) == 0 && (strings.HasPrefix(line, "--") || strings.TrimSpace(line) == "") {
			continue
		}
		cur = append(cur, line)
		if strings.HasSuffix(strings.TrimSpace(line), ";") {
			out = append(out, strings.Join(cur, "\n"))
			cur = nil
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(cur) > 0 {
		out = append(out, strings.Join(cur, "\n"))
	}
	return out
}

// walkFuncs calls note with the function OID of every FuncExpr, OpExpr, DistinctExpr, NullIfExpr,
// ScalarArrayOpExpr and Aggref below v.
func walkFuncs(v reflect.Value, seen map[uintptr]bool, note func(oid uint32)) {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() || seen[v.Pointer()] {
			return
		}
		seen[v.Pointer()] = true
		if v.CanInterface() {
			switch x := v.Interface().(type) {
			case *analyze.FuncExpr:
				note(x.FuncID)
			case *analyze.OpExpr:
				note(x.OpFuncID)
			case *analyze.DistinctExpr:
				note(x.OpFuncID)
			case *analyze.NullIfExpr:
				note(x.OpFuncID)
			case *analyze.ScalarArrayOpExpr:
				note(x.OpFuncID)
			case *analyze.Aggref:
				note(x.FnOID)
			}
		}
		walkFuncs(v.Elem(), seen, note)
	case reflect.Interface:
		if !v.IsNil() {
			walkFuncs(v.Elem(), seen, note)
		}
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			walkFuncs(v.Field(i), seen, note)
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			walkFuncs(v.Index(i), seen, note)
		}
	}
}
