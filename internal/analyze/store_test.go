package analyze

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// kindNames returns the registered node names in order.
func kindNames() []string { return slices.Sorted(maps.Keys(nodeTable)) }

// filler fills a value with distinct non-zero data. A struct type that is already being filled
// leaves its pointers nil, which ends the recursion of Query, RangeTblEntry and the rest.
type filler struct {
	n     int64
	stack map[reflect.Type]bool
}

func newFiller() *filler { return &filler{stack: map[reflect.Type]bool{}} }

// leaves are the nodes that fill puts in an interface field.
var leaves = map[reflect.Type]reflect.Type{
	reflect.TypeFor[Expr]():      reflect.TypeFor[*Var](),
	reflect.TypeFor[JoinNode]():  reflect.TypeFor[*RangeTblRef](),
	reflect.TypeFor[SetOpNode](): reflect.TypeFor[*RangeTblRef](),
}

func (f *filler) num(bits int) int64 {
	f.n++
	limit := int64(1)<<(min(bits, 21)-1) - 1
	return 1 + (f.n-1)%limit
}

func (f *filler) fill(t *testing.T, v reflect.Value) {
	t.Helper()
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(f.num(v.Type().Bits()))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(uint64(f.num(v.Type().Bits())))
	case reflect.String:
		f.n++
		v.SetString(fmt.Sprintf("s%d\"{}()\\:\x00\xff", f.n))
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			v.SetBytes([]byte{byte(f.num(8)), 0, 0xff, '"'})
			return
		}
		v.Set(reflect.MakeSlice(v.Type(), 2, 2))
		for i := range 2 {
			f.fill(t, v.Index(i))
		}
	case reflect.Pointer:
		if f.stack[v.Type().Elem()] {
			return
		}
		v.Set(reflect.New(v.Type().Elem()))
		f.fill(t, v.Elem())
	case reflect.Interface:
		if v.NumMethod() == 0 {
			v.Set(reflect.ValueOf(f.num(32)))
			return
		}
		leaf, ok := leaves[v.Type()]
		if !ok {
			t.Fatalf("no leaf node for interface %s: add one to leaves", v.Type())
		}
		n := reflect.New(leaf.Elem())
		f.fill(t, n.Elem())
		v.Set(n)
	case reflect.Struct:
		f.stack[v.Type()] = true
		for i := range v.NumField() {
			if !v.Type().Field(i).IsExported() {
				t.Fatalf("%s has unexported field %s", v.Type(), v.Type().Field(i).Name)
			}
			f.fill(t, v.Field(i))
		}
		delete(f.stack, v.Type())
	default:
		t.Fatalf("cannot fill kind %s", v.Kind())
	}
}

// filled returns a pointer to a filled value of the registered type name.
func filled(t *testing.T, f *filler, name string) any {
	t.Helper()
	p := reflect.New(nodeTable[name])
	f.fill(t, p.Elem())
	return p.Interface()
}

func roundTrip(t *testing.T, n any) string {
	t.Helper()
	s, err := MarshalNode(n)
	if err != nil {
		t.Fatalf("MarshalNode: %v", err)
	}
	got, err := UnmarshalNode(s)
	if err != nil {
		t.Fatalf("UnmarshalNode(%s): %v", s, err)
	}
	if !reflect.DeepEqual(got, n) {
		s2, _ := MarshalNode(got)
		t.Fatalf("round trip differs\n in:  %s\n out: %s", s, s2)
	}
	return s
}

func TestCodecRoundTrip(t *testing.T) {
	for _, name := range kindNames() {
		t.Run(name, func(t *testing.T) {
			n := filled(t, newFiller(), name)
			v := reflect.ValueOf(n).Elem()
			for i := range v.NumField() {
				if v.Field(i).IsZero() {
					t.Fatalf("field %s is zero in the filled value", v.Type().Field(i).Name)
				}
			}
			roundTrip(t, n)
		})
	}
	t.Run("every Expr kind in one list", func(t *testing.T) {
		f := newFiller()
		var args []Expr
		for _, name := range kindNames() {
			if e, ok := filled(t, f, name).(Expr); ok {
				args = append(args, e)
			}
		}
		roundTrip(t, &FuncExpr{Args: args})
	})
	t.Run("nil and empty slices", func(t *testing.T) {
		roundTrip(t, &Query{RTable: []*RangeTblEntry{}, TargetList: nil, ReturningList: []*TargetEntry{nil, {}}})
		roundTrip(t, &RangeTblEntry{ValuesLists: [][]Expr{nil, {}, {&Var{}}}, JoinLeftCols: []int16{}})
	})
}

func TestCodecDatum(t *testing.T) {
	vals := []any{nil, int64(0), int64(1), int64(-1), int64(math.MinInt64), int64(math.MaxInt64),
		0.0, math.Copysign(0, -1), 1.5, 0.1, math.Inf(1), math.Inf(-1), math.MaxFloat64, math.SmallestNonzeroFloat64, math.NaN(),
		math.Float64frombits(0x7ff8000000000123),
		"", "a b", `"`, "{}", `\`, "\x00", "\xff\xfe", "héllo", "\n\t", "-- sql", ":Val", "(", "<>",
		[]byte{}, []byte{0}, []byte{0xff, '"', ' '}}
	for _, v := range vals {
		s, err := MarshalNode(&Const{Val: v})
		if err != nil {
			t.Fatalf("%#v: %v", v, err)
		}
		got, err := UnmarshalNode(s)
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		g := got.(*Const).Val
		if f, ok := v.(float64); ok {
			gf, ok := g.(float64)
			if !ok || math.Float64bits(gf) != math.Float64bits(f) {
				t.Errorf("%s: got %#v", s, g)
			}
		} else if !reflect.DeepEqual(g, v) {
			t.Errorf("%s: got %#v want %#v", s, g, v)
		}
	}
	// A nil byte slice reads back as an empty one.
	got, err := UnmarshalNode(mustMarshal(t, &Const{Val: []byte(nil)}))
	if err != nil || len(got.(*Const).Val.([]byte)) != 0 {
		t.Errorf("nil bytes: %v, %#v", err, got)
	}
}

func mustMarshal(t *testing.T, n any) string {
	t.Helper()
	s, err := MarshalNode(n)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// codecAreas are the areas of TestDump; query says whether its cases are analyzed as statements.
var codecAreas = []struct {
	name  string
	query bool
}{
	{"coerce", false}, {"oper", false}, {"func", false}, {"colref", false}, {"special", false}, {"collate", false}, {"fold", false},
	{"from", true}, {"target", true}, {"clause", true}, {"sort", true}, {"group", true}, {"agg", true}, {"sublink", true},
	{"values", true}, {"setop", true}, {"locking", true}, {"insert", true}, {"update", true}, {"delete", true}, {"returning", true},
}

// analyzedTree analyzes sql as TestDump does and returns the Query, or for an expression area the
// first target expression, or nil if the analyzer gives an error.
func analyzedTree(t *testing.T, a *Analyzer, sql string, fold, query bool) any {
	t.Helper()
	if query {
		q, err := qrefStatement(a, sql)
		if err != nil {
			return nil
		}
		return q
	}
	e, _, err := refExpr(a, sql)
	if err == nil && fold {
		fa := *a
		fa.Call = fakeCall
		e, err = fa.Fold(t.Context(), e)
	}
	if err != nil {
		return nil
	}
	return e
}

func TestCodecAnalyzerTrees(t *testing.T) {
	a := testAnalyzer(t)
	total := 0
	for _, area := range codecAreas {
		t.Run(area.name, func(t *testing.T) {
			for _, sql := range dumpCases(area.name) {
				n := analyzedTree(t, a, sql, area.name == "fold", area.query)
				if n == nil {
					continue
				}
				total++
				t.Run(sql, func(t *testing.T) { roundTrip(t, n) })
			}
		})
	}
	if total < 200 {
		t.Errorf("only %d trees round tripped", total)
	}
}

// TestCodecPinned compares the encoded form of every node kind, and of the first statement of each
// area of TestDump, with testdata/store. A node struct change that moves it needs a bump of
// catalog.FormatVersion once a database is released; -update rewrites the files.
func TestCodecPinned(t *testing.T) {
	var kinds strings.Builder
	for _, name := range kindNames() {
		fmt.Fprintf(&kinds, "%s\t%s\n", name, mustMarshal(t, filled(t, newFiller(), name)))
	}
	a := testAnalyzer(t)
	var trees strings.Builder
	for i, area := range codecAreas {
		sql := dumpCases(area.name)[0]
		n := analyzedTree(t, a, sql, area.name == "fold", area.query)
		if n == nil {
			t.Fatalf("%s: first case of %s is an error", sql, area.name)
		}
		if i > 0 {
			trees.WriteByte('\n')
		}
		fmt.Fprintf(&trees, "-- %s\n%s\n", sql, mustMarshal(t, n))
	}
	for file, got := range map[string]string{"kinds.txt": kinds.String(), "trees.txt": trees.String()} {
		path := filepath.Join("testdata", "store", file)
		if *update {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(want) != got {
			wl, gl := strings.Split(string(want), "\n"), strings.Split(got, "\n")
			for i := 0; i < max(len(wl), len(gl)); i++ {
				var w, g string
				if i < len(wl) {
					w = wl[i]
				}
				if i < len(gl) {
					g = gl[i]
				}
				if w != g {
					t.Errorf("%s line %d differs (run with -update to rewrite)\n got:  %s\n want: %s", file, i+1, g, w)
				}
			}
		}
	}
}

// TestCodecRegistryComplete: every struct that is a node of package analyze has an entry in the
// registry. The nodes are the types with an exprNode, joinNode or setOpNode method, the exported
// structs of nodes.go and query.go, and every struct a registered one holds.
func TestCodecRegistryComplete(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi os.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, f := range pkgs["analyze"].Files {
		file := filepath.Base(fset.File(f.Pos()).Name())
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil || len(d.Recv.List) != 1 || d.Type.Params.NumFields() != 0 {
					continue
				}
				switch d.Name.Name {
				case "exprNode", "joinNode", "setOpNode":
					if star, ok := d.Recv.List[0].Type.(*ast.StarExpr); ok {
						want[star.X.(*ast.Ident).Name] = true
					} else {
						want[d.Recv.List[0].Type.(*ast.Ident).Name] = true
					}
				}
			case *ast.GenDecl:
				if file != "nodes.go" && file != "query.go" {
					continue
				}
				for _, s := range d.Specs {
					if ts, ok := s.(*ast.TypeSpec); ok && ts.Name.IsExported() {
						if _, isStruct := ts.Type.(*ast.StructType); isStruct {
							want[ts.Name.Name] = true
						}
					}
				}
			}
		}
	}
	// A ROW expression and a field selection are not stored: the encoder refuses them (0A000).
	delete(want, "RowExpr")
	delete(want, "FieldSelect")
	registered := map[string]bool{}
	for name, typ := range nodeTable {
		if typ.Kind() != reflect.Struct || typ.PkgPath() != "github.com/LeanFoundry/pqlite/internal/analyze" {
			t.Errorf("%s: %s is not a struct of package analyze", name, typ)
		}
		registered[typ.Name()] = true
		if nodeNames[typ] != name {
			t.Errorf("%s: reverse table has %q", name, nodeNames[typ])
		}
		for i := range typ.NumField() {
			if !typ.Field(i).IsExported() {
				t.Errorf("%s: unexported field %s", name, typ.Field(i).Name)
			}
			ft := typ.Field(i).Type
			for ft.Kind() == reflect.Slice || ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct && !registered[ft.Name()] {
				want[ft.Name()] = true
			}
		}
	}
	for name := range want {
		if !registered[name] {
			t.Errorf("node type %s has no entry in nodeTable", name)
		}
	}
	for _, name := range []string{"Query", "RangeTblEntry", "FromExpr", "JoinExpr", "RangeTblRef", "TargetEntry", "SortGroupClause", "RowMarkClause", "SetOperationStmt", "Alias", "Const"} {
		if !want[name] {
			t.Errorf("%s was not found as a node: the test misses it", name)
		}
	}
}

func TestCodecErrors(t *testing.T) {
	for _, s := range []string{
		// unknown node name
		`{NOSUCH}`, `{VAR :RT 1 :Att 1} {NOSUCH}`, `{BOOLEXPR :Args ({NOSUCH})}`,
		// unknown field, and a field that only the embedded struct has
		`{VAR :nosuch 1}`, `{VAR :Nosuch}`, `{DISTINCTEXPR :Op 1}`, `{VAR : 1}`,
		// duplicate field
		`{VAR :RT 1 :RT 2}`,
		// truncated
		``, `{`, `{VAR`, `{VAR :RT`, `{VAR :RT 1`, `{CONST :Val "abc`, `{BOOLEXPR :Args (`, `{BOOLEXPR :Args ({VAR}`, `{CONST :Val \x0`, `{ALIAS :Name "a\`,
		// wrong value type
		`{VAR :RT "x"}`, `{VAR :RT true}`, `{VAR :Att 99999}`, `{VAR :Type -1}`, `{VAR :Type 4294967296}`, `{VAR :Loc 1.5}`,
		`{ALIAS :Name 1}`, `{ALIAS :ColNames (1)}`, `{ALIAS :ColNames "a"}`, `{BOOLEXPR :Args {VAR}}`, `{BOOLEXPR :Args (1)}`, `{BOOLEXPR :Args ({QUERY})}`,
		`{FROMEXPR :FromList ({VAR})}`, `{CASEEXPR :Whens ({VAR})}`, `{RELABELTYPE :Arg 5}`, `{QUERY :JoinTree {VAR}}`, `{ARRAYEXPR :Multidims 1}`,
		`{CONST :Val x1}`, `{CONST :Val i}`, `{CONST :Val ifoo}`, `{CONST :Val f12}`, `{CONST :Val \xzz}`, `{CONST :Val true}`, `{CONST :Val (1)}`, `{CONST :Val {VAR}}`,
		// text after the tree, a bare value, no field marker
		`{VAR} x`, `{VAR}{VAR}`, `5`, `"x"`, `<>`, `{VAR RT 1}`, `{VAR :RT 1 2}`, `{VAR}}`,
	} {
		if n, err := UnmarshalNode(s); err == nil {
			t.Errorf("UnmarshalNode(%q) = %#v, want an error", s, n)
		}
	}
	type notNode struct{ A int }
	for _, n := range []any{nil, 42, "x", (*Var)(nil), Var{}, &notNode{}, &Const{Val: int(1)}, &Const{Val: true}, &Const{Val: []int{1}}, &Const{Val: int32(1)},
		&FuncExpr{Args: []Expr{(*Var)(nil)}}} {
		if s, err := MarshalNode(n); err == nil {
			t.Errorf("MarshalNode(%#v) = %q, want an error", n, s)
		}
	}
}

func TestCodecMissingFieldIsZero(t *testing.T) {
	for s, want := range map[string]any{
		`{VAR}`:                                   &Var{},
		`{VAR :RT 3}`:                             &Var{RT: 3},
		`{BOOLEXPR :Args (<> {VAR})}`:             &BoolExpr{Args: []Expr{nil, &Var{}}},
		`{ALIAS :Name "a" :ColNames ()}`:          &Alias{Name: "a", ColNames: []string{}},
		`{DISTINCTEXPR :OpExpr {OPEXPR :Loc -1}}`: &DistinctExpr{OpExpr{Loc: -1}},
	} {
		got, err := UnmarshalNode(s)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %#v, %v; want %#v", s, got, err, want)
		}
	}
}

// pointers returns the address of every pointer target and slice array under v.
func pointers(v reflect.Value, into map[uintptr]bool) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			into[v.Pointer()] = true
			pointers(v.Elem(), into)
		}
	case reflect.Interface:
		if !v.IsNil() {
			pointers(v.Elem(), into)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			pointers(v.Field(i), into)
		}
	case reflect.Slice:
		if v.Len() > 0 {
			into[v.Pointer()] = true
		}
		for i := range v.Len() {
			pointers(v.Index(i), into)
		}
	}
}

func TestCodecDecodeFresh(t *testing.T) {
	q := filled(t, newFiller(), "QUERY").(*Query)
	q.TargetList[0].Expr = &Const{Type: 17, Val: []byte{1, 2, 3}}
	s := mustMarshal(t, q)
	a, err := UnmarshalNode(s)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := UnmarshalNode(s)
	pa, pb := map[uintptr]bool{}, map[uintptr]bool{}
	pointers(reflect.ValueOf(a), pa)
	pointers(reflect.ValueOf(b), pb)
	if len(pa) < 20 {
		t.Errorf("only %d pointers found: the walk is broken", len(pa))
	}
	for p := range pa {
		if pb[p] {
			t.Fatalf("two decodes share memory at %#x", p)
		}
	}
	// Mutate the first decode everywhere a caller might.
	qa := a.(*Query)
	qa.TargetList[0].Expr.(*Const).Val.([]byte)[0] = 99
	qa.TargetList[0].ResName = "changed"
	qa.TargetList = append(qa.TargetList[:1], &TargetEntry{})
	qa.RTable[0].Alias.ColNames[0] = "changed"
	qa.RTable[0].JoinLeftCols[0] = -7
	qa.JoinTree.FromList[0].(*RangeTblRef).RTIndex = -7
	qa.SetOperations.(*RangeTblRef).RTIndex = -7
	c, err := UnmarshalNode(s)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(b, c) {
		t.Error("a decode changed after the mutation of another")
	}
	if got := mustMarshal(t, c); got != s {
		t.Errorf("re-encoded text differs from the input")
	}
}

// TestExprsRoundTrip: the indexprs of pg_index holds a list of expressions, whatever their kinds.
func TestExprsRoundTrip(t *testing.T) {
	f := newFiller()
	var es []Expr
	for _, name := range kindNames() {
		if e, ok := filled(t, f, name).(Expr); ok {
			es = append(es, e)
		}
	}
	for _, in := range [][]Expr{es, {&Var{RT: 1, Att: 2, Type: 25}}, {}} {
		s, err := MarshalExprs(in)
		if err != nil {
			t.Fatalf("MarshalExprs: %v", err)
		}
		got, err := UnmarshalExprs(s)
		if err != nil {
			t.Fatalf("UnmarshalExprs(%.100s): %v", s, err)
		}
		if !reflect.DeepEqual(got, in) {
			t.Errorf("round trip of %d expressions differs: %.200s", len(in), s)
		}
	}
	if _, err := UnmarshalExprs("() x"); err == nil {
		t.Error("UnmarshalExprs accepted text after the list")
	}
	if _, err := UnmarshalExprs(`({:kind "nosuch"})`); err == nil {
		t.Error("UnmarshalExprs accepted an unknown node")
	}
}
