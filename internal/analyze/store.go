package analyze

import (
	"encoding/hex"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// The stored form of a tree, for the pg_node_tree columns (adbin, conbin, indexprs, indpred,
// ev_action), is text in the style of PostgreSQL's nodeToString:
//
//	{NAME :Field value :Field value}
//
// NAME is an entry of nodeTable and Field an exported field of its struct. A field that holds its
// zero value is left out, and a field that is missing reads as zero. Values are: true and false;
// decimal integers; Go-quoted strings; (v v) for a slice, with <> for a nil slice, pointer or
// interface; {NAME ...} for a node. A Const's value is typed: i123 for int64, f<16 hex digits> for
// the bits of a float64, \x<hex> for bytes, "..." for a string. An unknown NAME or Field is an
// error. A decoded tree shares nothing with the text, or with an earlier decode.

// nodeTable is the registry of node names. The names are those of PostgreSQL's node text.
var nodeTable = map[string]reflect.Type{
	"ALIAS":               reflect.TypeFor[Alias](),
	"AGGREF":              reflect.TypeFor[Aggref](),
	"ARRAYCOERCEEXPR":     reflect.TypeFor[ArrayCoerceExpr](),
	"ARRAYEXPR":           reflect.TypeFor[ArrayExpr](),
	"SUBSCRIPTINGREF":     reflect.TypeFor[SubscriptingRef](),
	"BOOLEXPR":            reflect.TypeFor[BoolExpr](),
	"BOOLEANTEST":         reflect.TypeFor[BooleanTest](),
	"CASEEXPR":            reflect.TypeFor[CaseExpr](),
	"CASETESTEXPR":        reflect.TypeFor[CaseTestExpr](),
	"CASEWHEN":            reflect.TypeFor[CaseWhen](),
	"COALESCEEXPR":        reflect.TypeFor[CoalesceExpr](),
	"COERCETODOMAIN":      reflect.TypeFor[CoerceToDomain](),
	"COERCETODOMAINVALUE": reflect.TypeFor[CoerceToDomainValue](),
	"COERCEVIAIO":         reflect.TypeFor[CoerceViaIO](),
	"COMMONTABLEEXPR":     reflect.TypeFor[CommonTableExpr](),
	"COLLATEEXPR":         reflect.TypeFor[CollateExpr](),
	"CONST":               reflect.TypeFor[Const](),
	"DISTINCTEXPR":        reflect.TypeFor[DistinctExpr](),
	"FROMEXPR":            reflect.TypeFor[FromExpr](),
	"FUNCEXPR":            reflect.TypeFor[FuncExpr](),
	"GROUPINGFUNC":        reflect.TypeFor[GroupingFunc](),
	"GROUPINGSET":         reflect.TypeFor[GroupingSet](),
	"INFERENCEELEM":       reflect.TypeFor[InferenceElem](),
	"JOINEXPR":            reflect.TypeFor[JoinExpr](),
	"JSONCONSTRUCTOREXPR": reflect.TypeFor[JsonConstructorExpr](),
	"JSONBEHAVIOR":        reflect.TypeFor[JsonBehavior](),
	"JSONEXPR":            reflect.TypeFor[JsonExpr](),
	"JSONFORMAT":          reflect.TypeFor[JsonFormat](),
	"JSONISPREDICATE":     reflect.TypeFor[JsonIsPredicate](),
	"JSONRETURNING":       reflect.TypeFor[JsonReturning](),
	"JSONTABLEFUNC":       reflect.TypeFor[JsonTableFunc](),
	"JSONTABLEPLAN":       reflect.TypeFor[JsonTablePlan](),
	"JSONVALUEEXPR":       reflect.TypeFor[JsonValueExpr](),
	"MERGEACTION":         reflect.TypeFor[MergeAction](),
	"MERGESUPPORTFUNC":    reflect.TypeFor[MergeSupportFunc](),
	"MINMAXEXPR":          reflect.TypeFor[MinMaxExpr](),
	"NULLIFEXPR":          reflect.TypeFor[NullIfExpr](),
	"NULLTEST":            reflect.TypeFor[NullTest](),
	"ONCONFLICTEXPR":      reflect.TypeFor[OnConflictExpr](),
	"OPEXPR":              reflect.TypeFor[OpExpr](),
	"PARAM":               reflect.TypeFor[Param](),
	"PARTITIONBOUNDSPEC":  reflect.TypeFor[PartitionBoundSpec](),
	"PARTITIONRANGEDATUM": reflect.TypeFor[PartitionRangeDatum](),
	"QUERY":               reflect.TypeFor[Query](),
	"RANGETBLENTRY":       reflect.TypeFor[RangeTblEntry](),
	"RANGETBLREF":         reflect.TypeFor[RangeTblRef](),
	"RELABELTYPE":         reflect.TypeFor[RelabelType](),
	"ROWMARKCLAUSE":       reflect.TypeFor[RowMarkClause](),
	"SCALARARRAYOPEXPR":   reflect.TypeFor[ScalarArrayOpExpr](),
	"SETOPERATIONSTMT":    reflect.TypeFor[SetOperationStmt](),
	"SETTODEFAULT":        reflect.TypeFor[SetToDefault](),
	"SORTGROUPCLAUSE":     reflect.TypeFor[SortGroupClause](),
	"SQLVALUEFUNCTION":    reflect.TypeFor[SQLValueFunction](),
	"SUBLINK":             reflect.TypeFor[SubLink](),
	"TARGETENTRY":         reflect.TypeFor[TargetEntry](),
	"VAR":                 reflect.TypeFor[Var](),
	"WINDOWCLAUSE":        reflect.TypeFor[WindowClause](),
	"WINDOWFUNC":          reflect.TypeFor[WindowFunc](),
}

// nodeNames is nodeTable the other way round.
var nodeNames = func() map[reflect.Type]string {
	m := make(map[reflect.Type]string, len(nodeTable))
	for name, t := range nodeTable {
		m[t] = name
	}
	return m
}()

// MarshalNode returns the stored text of n, a pointer to a node of nodeTable: a Query or an Expr.
func MarshalNode(n any) (string, error) {
	v := reflect.ValueOf(n)
	if v.Kind() != reflect.Pointer || v.IsNil() {
		return "", fmt.Errorf("analyze: cannot store %T: want a non-nil node pointer", n)
	}
	var b strings.Builder
	if err := encode(&b, v); err != nil {
		return "", err
	}
	return b.String(), nil
}

// MarshalExprs returns the stored text of the expressions es, a list of nodes of nodeTable, as the
// indexprs column of pg_index holds them: (node node ...).
func MarshalExprs(es []Expr) (string, error) {
	var b strings.Builder
	if err := encode(&b, reflect.ValueOf(es)); err != nil {
		return "", err
	}
	return b.String(), nil
}

func encode(b *strings.Builder, v reflect.Value) error {
	switch v.Kind() {
	case reflect.Bool:
		b.WriteString(strconv.FormatBool(v.Bool()))
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		b.WriteString(strconv.FormatInt(v.Int(), 10))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		b.WriteString(strconv.FormatUint(v.Uint(), 10))
	case reflect.String:
		b.WriteString(strconv.Quote(v.String()))
	case reflect.Slice:
		if v.IsNil() {
			b.WriteString("<>")
			break
		}
		b.WriteByte('(')
		for i := range v.Len() {
			if i > 0 {
				b.WriteByte(' ')
			}
			if err := encode(b, v.Index(i)); err != nil {
				return err
			}
		}
		b.WriteByte(')')
	case reflect.Pointer:
		if v.IsNil() {
			b.WriteString("<>")
			break
		}
		if v.Elem().Kind() != reflect.Struct {
			return fmt.Errorf("analyze: cannot store %s", v.Type())
		}
		return encode(b, v.Elem())
	case reflect.Interface:
		if v.IsNil() {
			b.WriteString("<>")
			break
		}
		if v.NumMethod() == 0 {
			return encodeDatum(b, v.Elem())
		}
		if v.Elem().Kind() != reflect.Pointer || v.Elem().IsNil() {
			return fmt.Errorf("analyze: cannot store %s holding %s", v.Type(), v.Elem().Type())
		}
		return encode(b, v.Elem())
	case reflect.Struct:
		if t := v.Type(); t == reflect.TypeFor[RowExpr]() || t == reflect.TypeFor[FieldSelect]() {
			return pgerr.Unsupported("ROW expressions and field selection in a stored expression")
		}
		name, ok := nodeNames[v.Type()]
		if !ok {
			return fmt.Errorf("analyze: %s is not in the node table", v.Type())
		}
		b.WriteByte('{')
		b.WriteString(name)
		for i := range v.NumField() {
			f := v.Type().Field(i)
			if !f.IsExported() {
				return fmt.Errorf("analyze: %s has the unexported field %s", v.Type(), f.Name)
			}
			if v.Field(i).IsZero() {
				continue
			}
			b.WriteString(" :")
			b.WriteString(f.Name)
			b.WriteByte(' ')
			if err := encode(b, v.Field(i)); err != nil {
				if _, ok := err.(*pgerr.Error); ok {
					return err
				}
				return fmt.Errorf("%s.%s: %w", name, f.Name, err)
			}
		}
		b.WriteByte('}')
	default:
		return fmt.Errorf("analyze: cannot store kind %s", v.Kind())
	}
	return nil
}

// encodeDatum writes a pgtypes.Datum: int64, float64, string or []byte. A nil byte slice is
// written as an empty one.
func encodeDatum(b *strings.Builder, v reflect.Value) error {
	switch d := v.Interface().(type) {
	case int64:
		b.WriteByte('i')
		b.WriteString(strconv.FormatInt(d, 10))
	case float64:
		fmt.Fprintf(b, "f%016x", math.Float64bits(d))
	case string:
		b.WriteString(strconv.Quote(d))
	case []byte:
		b.WriteString(`\x`)
		b.WriteString(hex.EncodeToString(d))
	default:
		return fmt.Errorf("analyze: cannot store a value of type %T", d)
	}
	return nil
}

// UnmarshalNode reads the text that MarshalNode wrote and returns a pointer to the node.
func UnmarshalNode(s string) (any, error) {
	d := &decoder{s: s}
	v, err := d.node()
	if err != nil {
		return nil, err
	}
	if d.pos != len(s) {
		return nil, d.errorf("unexpected text after the tree")
	}
	return v.Addr().Interface(), nil
}

// UnmarshalExprs reads the text that MarshalExprs wrote.
func UnmarshalExprs(s string) ([]Expr, error) {
	d := &decoder{s: s}
	v, err := d.value(reflect.TypeFor[[]Expr]())
	if err != nil {
		return nil, err
	}
	if d.pos != len(s) {
		return nil, d.errorf("unexpected text after the list")
	}
	return v.Interface().([]Expr), nil
}

type decoder struct {
	s   string
	pos int
}

func (d *decoder) errorf(format string, args ...any) error {
	return fmt.Errorf("analyze: stored tree at byte %d: %s", d.pos, fmt.Sprintf(format, args...))
}

// peek returns the next byte, 0 at the end of the text.
func (d *decoder) peek() byte {
	if d.pos < len(d.s) {
		return d.s[d.pos]
	}
	return 0
}

func (d *decoder) skipSpace() {
	for d.peek() == ' ' {
		d.pos++
	}
}

// accept consumes tok if the text continues with it.
func (d *decoder) accept(tok string) bool {
	if strings.HasPrefix(d.s[d.pos:], tok) {
		d.pos += len(tok)
		return true
	}
	return false
}

// word returns the text up to the next space, ), } or the end.
func (d *decoder) word() string {
	start := d.pos
	for d.pos < len(d.s) && !strings.ContainsRune(" )}", rune(d.s[d.pos])) {
		d.pos++
	}
	return d.s[start:d.pos]
}

// node reads {NAME :Field value ...} and returns the struct, addressable.
func (d *decoder) node() (reflect.Value, error) {
	if !d.accept("{") {
		return reflect.Value{}, d.errorf("want {")
	}
	name := d.word()
	t, ok := nodeTable[name]
	if !ok {
		return reflect.Value{}, d.errorf("unknown node %q", name)
	}
	v := reflect.New(t).Elem()
	seen := map[string]bool{}
	for {
		d.skipSpace()
		if d.accept("}") {
			return v, nil
		}
		if !d.accept(":") {
			return reflect.Value{}, d.errorf("want :Field or } in %s", name)
		}
		field := d.word()
		sf, ok := t.FieldByName(field)
		if !ok || len(sf.Index) != 1 {
			return reflect.Value{}, d.errorf("unknown field %q of %s", field, name)
		}
		if seen[field] {
			return reflect.Value{}, d.errorf("field %s of %s twice", field, name)
		}
		seen[field] = true
		d.skipSpace()
		x, err := d.value(sf.Type)
		if err != nil {
			return reflect.Value{}, err
		}
		v.FieldByIndex(sf.Index).Set(x)
	}
}

// value reads a value of type t.
func (d *decoder) value(t reflect.Type) (reflect.Value, error) {
	v := reflect.New(t).Elem()
	switch t.Kind() {
	case reflect.Bool:
		switch w := d.word(); w {
		case "true", "false":
			v.SetBool(w == "true")
		default:
			return v, d.errorf("want true or false, have %q", w)
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		w := d.word()
		n, err := strconv.ParseInt(w, 10, t.Bits())
		if err != nil {
			return v, d.errorf("want a %s, have %q", t, w)
		}
		v.SetInt(n)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		w := d.word()
		n, err := strconv.ParseUint(w, 10, t.Bits())
		if err != nil {
			return v, d.errorf("want a %s, have %q", t, w)
		}
		v.SetUint(n)
	case reflect.String:
		s, err := d.quoted()
		if err != nil {
			return v, err
		}
		v.SetString(s)
	case reflect.Slice:
		if d.accept("<>") {
			break
		}
		if !d.accept("(") {
			return v, d.errorf("want ( or <> for %s", t)
		}
		v.Set(reflect.MakeSlice(t, 0, 0))
		for {
			d.skipSpace()
			if d.accept(")") {
				break
			}
			if d.pos >= len(d.s) {
				return v, d.errorf("text ends inside a list")
			}
			x, err := d.value(t.Elem())
			if err != nil {
				return v, err
			}
			v.Set(reflect.Append(v, x))
		}
	case reflect.Pointer:
		if d.accept("<>") {
			break
		}
		n, err := d.nodeOf(t.Elem())
		if err != nil {
			return v, err
		}
		v.Set(n.Addr())
	case reflect.Interface:
		if d.accept("<>") {
			break
		}
		if t.NumMethod() == 0 {
			x, err := d.datum()
			if err != nil {
				return v, err
			}
			v.Set(reflect.ValueOf(x))
			break
		}
		start := d.pos
		n, err := d.node()
		if err != nil {
			return v, err
		}
		if !n.Addr().Type().Implements(t) {
			d.pos = start
			return v, d.errorf("%s is not a %s", n.Type(), t)
		}
		v.Set(n.Addr())
	case reflect.Struct:
		n, err := d.nodeOf(t)
		if err != nil {
			return v, err
		}
		v.Set(n)
	default:
		return v, d.errorf("cannot read kind %s", t.Kind())
	}
	return v, nil
}

// nodeOf reads a node that must be a t.
func (d *decoder) nodeOf(t reflect.Type) (reflect.Value, error) {
	start := d.pos
	n, err := d.node()
	if err != nil {
		return n, err
	}
	if n.Type() != t {
		d.pos = start
		return n, d.errorf("%s where %s is wanted", n.Type(), t)
	}
	return n, nil
}

// quoted reads a Go-quoted string.
func (d *decoder) quoted() (string, error) {
	q, err := strconv.QuotedPrefix(d.s[d.pos:])
	if err != nil {
		return "", d.errorf("want a quoted string")
	}
	s, err := strconv.Unquote(q)
	if err != nil {
		return "", d.errorf("bad string: %v", err)
	}
	d.pos += len(q)
	return strings.Clone(s), nil // Unquote returns a substring of the text when there is no escape
}

// datum reads the value of a pgtypes.Datum.
func (d *decoder) datum() (any, error) {
	if d.peek() == '"' {
		return d.quoted()
	}
	w := d.word()
	switch {
	case strings.HasPrefix(w, `\x`):
		b, err := hex.DecodeString(w[2:])
		if err != nil {
			return nil, d.errorf("bad bytes %q", w)
		}
		return b, nil
	case strings.HasPrefix(w, "i"):
		n, err := strconv.ParseInt(w[1:], 10, 64)
		if err != nil {
			return nil, d.errorf("bad integer %q", w)
		}
		return n, nil
	case strings.HasPrefix(w, "f") && len(w) == 17:
		bits, err := strconv.ParseUint(w[1:], 16, 64)
		if err != nil {
			return nil, d.errorf("bad float %q", w)
		}
		return math.Float64frombits(bits), nil
	}
	return nil, d.errorf("bad value %q", w)
}
