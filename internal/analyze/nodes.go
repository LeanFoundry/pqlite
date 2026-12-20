package analyze

import "github.com/LeanFoundry/pqlite/internal/pgtypes"

// Expr is a node of a typed expression tree. Field names follow primnodes.h. Loc is a byte
// offset into the query string, -1 if unknown.
type Expr interface{ exprNode() }

// CoercionForm is how a coercion was written (primnodes.h CoercionForm).
type CoercionForm uint8

const (
	CoerceExplicitCall CoercionForm = iota
	CoerceExplicitCast
	CoerceImplicitCast
	CoerceSQLSyntax
)

// BoolOp is a BoolExprType.
type BoolOp uint8

const (
	AndExpr BoolOp = iota
	OrExpr
	NotExpr
)

// MinMaxOp is GREATEST or LEAST.
type MinMaxOp uint8

const (
	IsGreatest MinMaxOp = iota
	IsLeast
)

// NullTestType is IS NULL or IS NOT NULL.
type NullTestType uint8

const (
	IsNull NullTestType = iota
	IsNotNull
)

// BoolTestType is the truth value a BooleanTest checks.
type BoolTestType uint8

const (
	IsTrue BoolTestType = iota
	IsNotTrue
	IsFalse
	IsNotFalse
	IsUnknown
	IsNotUnknown
)

// SVFOp is the function an SQLValueFunction stands for.
type SVFOp uint8

const (
	SVFCurrentDate SVFOp = iota
	SVFCurrentTime
	SVFCurrentTimeN
	SVFCurrentTimestamp
	SVFCurrentTimestampN
	SVFLocalTime
	SVFLocalTimeN
	SVFLocalTimestamp
	SVFLocalTimestampN
	SVFCurrentRole
	SVFCurrentUser
	SVFUser
	SVFSessionUser
	SVFCurrentCatalog
	SVFCurrentSchema
)

type Const struct {
	Type   uint32
	TypMod int32
	Coll   uint32
	Val    pgtypes.Datum
	IsNull bool
	Loc    int
}

// Var is a column reference. NullingRels holds the range table indexes of the outer joins that
// can null it. RTSyn and AttSyn are varnosyn and varattnosyn, the column as the query wrote it; 0
// means the same as RT and Att. ReturningType is varreturningtype: 0 VAR_RETURNING_DEFAULT, 1
// VAR_RETURNING_OLD, 2 VAR_RETURNING_NEW.
type Var struct {
	RT            int
	Att           int16
	Type          uint32
	TypMod        int32
	Coll          uint32
	LevelsUp      int
	NullingRels   []int
	RTSyn         int
	AttSyn        int16
	ReturningType byte
	Loc           int
}

// Param is a parameter. Kind is paramkind: 0 PARAM_EXTERN, 2 PARAM_SUBLINK.
type Param struct {
	Kind   byte
	ID     int
	Type   uint32
	TypMod int32
	Coll   uint32
	Loc    int
}

// FuncExpr is a function call. Vol is 'i', 's' or 'v', copied from pg_proc.provolatile of the function.
type FuncExpr struct {
	FuncID, ResultType uint32
	RetSet, Variadic   bool
	Format             CoercionForm
	Coll, InputColl    uint32
	Args               []Expr
	Vol                byte
	Loc                int
	// How the call was written. Args are in the order of the parameters with the defaults filled in, where
	// PostgreSQL keeps the call as written and the planner expands it, so the printer needs these to print it as
	// PostgreSQL does. Defaulted is how many of the last Args a positional call took from the defaults. ArgNums,
	// for a call with named arguments, is the position of the parameter of each argument as written, of which the
	// first Positional had no name. A call with every argument written in order has none of them.
	Defaulted  int
	ArgNums    []int
	Positional int
}

type OpExpr struct {
	OpNo, OpFuncID, ResultType uint32
	RetSet                     bool
	Coll, InputColl            uint32
	Args                       []Expr
	Vol                        byte
	Loc                        int
}

// DistinctExpr is IS DISTINCT FROM; its OpNo is the equality operator.
type DistinctExpr struct{ OpExpr }

// NullIfExpr is NULLIF.
type NullIfExpr struct{ OpExpr }

// ScalarArrayOpExpr is op ANY/ALL (array); UseOr is true for ANY.
type ScalarArrayOpExpr struct {
	OpNo, OpFuncID uint32
	UseOr          bool
	InputColl      uint32
	Args           []Expr
	Vol            byte
	Loc            int
}

type ArrayExpr struct {
	ArrayType, ElemType, Coll uint32
	Elems                     []Expr
	Multidims                 bool
	Loc                       int
}

type BoolExpr struct {
	Op   BoolOp
	Args []Expr
	Loc  int
	// RowCmp marks the OR that a row comparison with <, <=, > or >= is written as (see rowcompare.go), so that a
	// printer can tell it from a condition that was written as such.
	RowCmp bool
}

type RelabelType struct {
	Arg          Expr
	ResultType   uint32
	ResultTypMod int32
	Coll         uint32
	Format       CoercionForm
	Loc          int
}

// CoerceViaIO converts through the text output of the source and the input of the target. Vol
// is the worse of the two functions.
type CoerceViaIO struct {
	Arg        Expr
	ResultType uint32
	Coll       uint32
	Format     CoercionForm
	Vol        byte
	Loc        int
}

// ArrayCoerceExpr converts every element of an array: ElemExpr is the conversion of one element,
// over a CaseTestExpr that stands for it (build_coercion_expression, parse_coerce.c:922).
type ArrayCoerceExpr struct {
	Arg          Expr
	ElemExpr     Expr
	ResultType   uint32
	ResultTypMod int32
	Coll         uint32
	Format       CoercionForm
	Loc          int
}

// CoerceToDomain is the check of a value against the constraints of a domain (coerce_to_domain, parse_coerce.c:665): Arg
// converted to the domain's base type and typmod, then NOT NULL and the CHECKs of the domain and the domains below it.
type CoerceToDomain struct {
	Arg          Expr
	ResultType   uint32
	ResultTypMod int32
	Coll         uint32
	Format       CoercionForm
	Loc          int
}

// CoerceToDomainValue is VALUE in the CHECK of a domain: the value being checked, of the base type of the domain.
type CoerceToDomainValue struct {
	Type   uint32
	TypMod int32
	Coll   uint32
	Loc    int
}

// SubscriptingRef is a subscript or a slice of an array (transformContainerSubscripts, parse_node.c:243).
// Upper holds the subscript, or the upper bound of the slice, of each dimension; Lower the lower bounds,
// and is empty for a subscript. A bound that a slice omits is nil.
type SubscriptingRef struct {
	ContainerType, ElemType, ResultType uint32
	TypMod                              int32
	Coll                                uint32
	Upper, Lower                        []Expr
	Container                           Expr
}

type CollateExpr struct {
	Arg     Expr
	CollOID uint32
	Loc     int
}

type CaseExpr struct {
	Type, Coll uint32
	Arg        Expr
	Whens      []*CaseWhen
	Default    Expr
	Loc        int
}

type CaseWhen struct {
	Cond, Result Expr
	Loc          int
}

type CaseTestExpr struct {
	Type   uint32
	TypMod int32
	Coll   uint32
}

type CoalesceExpr struct {
	Type, Coll uint32
	Args       []Expr
	Loc        int
}

type MinMaxExpr struct {
	Type, Coll, InputColl uint32
	Op                    MinMaxOp
	Args                  []Expr
	Loc                   int
}

// RowExpr is a ROW(...) or (a, b): RowTypeID is RECORD for a row of unknown type, or the composite type that the row
// was coerced to, in which case ColNames are its field names.
type RowExpr struct {
	Args      []Expr
	RowTypeID uint32
	Format    CoercionForm
	ColNames  []string
	Loc       int
}

// FieldSelect is the selection of one field of a composite value: FieldNum is the attnum of the field in the type of
// Arg.
type FieldSelect struct {
	Arg        Expr
	FieldNum   int16
	ResultType uint32
	TypMod     int32
	Coll       uint32
}

type NullTest struct {
	Arg      Expr
	Test     NullTestType
	ArgIsRow bool
	Loc      int
}

type BooleanTest struct {
	Arg  Expr
	Test BoolTestType
	Loc  int
}

type SQLValueFunction struct {
	Op     SVFOp
	Type   uint32
	TypMod int32
	Loc    int
}

// MergeSupportFunc is MERGE_ACTION(), which gives the command that the action of a MERGE ran, as text. It stands only
// in the RETURNING list of a MERGE.
type MergeSupportFunc struct {
	Type, Coll uint32
	Loc        int
}

// Aggref is an aggregate call. Kind is pg_aggregate.aggkind. Args holds the arguments as
// target entries, with the sort and group references that Order and Distinct use.
type Aggref struct {
	FnOID, Type, Coll, InputColl uint32
	ArgTypes                     []uint32
	DirectArgs                   []Expr
	Args                         []*TargetEntry
	Order, Distinct              []*SortGroupClause
	Filter                       Expr
	Star, Variadic               bool
	Kind                         byte
	LevelsUp                     int
	Loc                          int
}

// GroupingFunc is a GROUPING() call. Refs holds the sort group reference of each argument, set where
// the grouped columns are known; the arguments themselves are only kept for display. LevelsUp is
// the level of the query whose grouping sets the call reads.
type GroupingFunc struct {
	Args     []Expr
	Refs     []int
	LevelsUp int
	Loc      int
}

// The kinds of GroupingSet, as GroupingSetKind numbers them.
const (
	GroupingSetEmpty  byte = 0
	GroupingSetSimple byte = 1
	GroupingSetRollup byte = 2
	GroupingSetCube   byte = 3
	GroupingSetSets   byte = 4
)

// GroupingSet is a GROUPING SETS, ROLLUP, CUBE or "()" item of GROUP BY. A simple one holds the sort
// group references of its columns in Refs, the others the sets in Content.
type GroupingSet struct {
	Kind    byte
	Refs    []int
	Content []*GroupingSet
	Loc     int
}

// WindowFunc is a window function call, or an aggregate with an OVER clause (Agg). Args are plain
// expressions, unlike an Aggref's target entries. WinRef is the 1-based index of its WindowClause
// in Query.WindowClause.
type WindowFunc struct {
	FnOID, Type, Coll, InputColl uint32
	Args                         []Expr
	Filter                       Expr
	WinRef                       int
	Star, Agg                    bool
	Loc                          int
}

// The kinds of SubLink, as SubLinkType numbers them.
const (
	SubLinkExists     byte = 0
	SubLinkAll        byte = 1
	SubLinkAny        byte = 2
	SubLinkRowCompare byte = 3
	SubLinkExpr       byte = 4
	SubLinkArray      byte = 6
)

// SubLink is a sub-SELECT in an expression. TestExpr and OperName are those of ANY, ALL and ROWCOMPARE. ArrayType is the
// result type of ARRAY(...), the array type of the output column: exprType finds it in the catalog
// (get_promoted_array_type, nodeFuncs.c:112), which the typed tree cannot.
type SubLink struct {
	Kind      byte
	TestExpr  Expr
	OperName  []string
	Subselect *Query
	ArrayType uint32
	Loc       int
}

// The formats of SQL/JSON values (JsonFormatType) and the encodings of FORMAT JSON (JsonEncoding), as parsenodes.h
// numbers them.
const (
	JsonFormatDefault byte = 0
	JsonFormatJSON    byte = 1
	JsonFormatJSONB   byte = 2

	JsonEncDefault byte = 0
	JsonEncUTF8    byte = 1
	JsonEncUTF16   byte = 2
	JsonEncUTF32   byte = 3
)

// JsonFormat is the FORMAT clause of a SQL/JSON value or of RETURNING. Loc is that of the clause, -1 for a default one.
type JsonFormat struct {
	Type     byte
	Encoding byte
	Loc      int
}

// JsonReturning is the RETURNING clause of a SQL/JSON constructor: the type of the result and the format it is
// written in. A constructor stores its own copy.
type JsonReturning struct {
	Format *JsonFormat
	Type   uint32
	TypMod int32
}

// JsonValueExpr is an argument of a SQL/JSON constructor that is read as JSON: Raw as the user wrote it, and
// Formatted, which holds Raw as a subtree, converted to the json or jsonb that the constructor takes. It exists only
// where a conversion or a FORMAT clause makes one.
type JsonValueExpr struct {
	Raw, Formatted Expr
	Format         *JsonFormat
}

// The kinds of SQL/JSON constructor, as JsonConstructorType numbers them.
const (
	JsonCtorObject    byte = 1
	JsonCtorArray     byte = 2
	JsonCtorObjectAgg byte = 3
	JsonCtorArrayAgg  byte = 4
	JsonCtorParse     byte = 5
	JsonCtorScalar    byte = 6
	JsonCtorSerialize byte = 7
)

// JsonConstructorExpr is JSON_OBJECT, JSON_ARRAY, JSON_OBJECTAGG, JSON_ARRAYAGG, JSON(), JSON_SCALAR or JSON_SERIALIZE.
// Args are the arguments of a scalar one, and Func the Aggref or WindowFunc of an aggregate one, whose arguments are
// its own. Coercion converts the json or jsonb that the constructor makes to the RETURNING type, over a CaseTestExpr
// that stands for that value; it is nil when no conversion is needed.
type JsonConstructorExpr struct {
	Kind         byte
	Args         []Expr
	Func         Expr
	Coercion     Expr
	Returning    *JsonReturning
	Unique       bool
	AbsentOnNull bool
	Loc          int
}

// The kinds of JsonIsPredicate item, as JsonValueType numbers them.
const (
	JsonItemAny    byte = 0
	JsonItemObject byte = 1
	JsonItemArray  byte = 2
	JsonItemScalar byte = 3
)

// JsonIsPredicate is expr IS JSON [VALUE | OBJECT | ARRAY | SCALAR] [WITH | WITHOUT UNIQUE KEYS], of type boolean. Expr is
// of type text, json or jsonb.
type JsonIsPredicate struct {
	Expr     Expr
	ItemType byte
	Unique   bool
	Loc      int
}

// The operations of JsonExpr, as JsonExprOp numbers them.
const (
	JsonOpExists byte = 0
	JsonOpQuery  byte = 1
	JsonOpValue  byte = 2
	JsonOpTable  byte = 3
)

// The kinds of JsonBehavior, as JsonBehaviorType numbers them.
const (
	JsonBehNull        byte = 0
	JsonBehError       byte = 1
	JsonBehEmpty       byte = 2
	JsonBehTrue        byte = 3
	JsonBehFalse       byte = 4
	JsonBehUnknown     byte = 5
	JsonBehEmptyArray  byte = 6
	JsonBehEmptyObject byte = 7
	JsonBehDefault     byte = 8
)

// The wrappers of JSON_QUERY, as JsonWrapper numbers them.
const (
	JsonWrapUnspec        byte = 0
	JsonWrapNone          byte = 1
	JsonWrapConditional   byte = 2
	JsonWrapUnconditional byte = 3
)

// JsonBehavior is an ON ERROR or ON EMPTY clause: what the function gives instead of its value. Expr is the value
// of the behavior, nil for ERROR, already converted to the RETURNING type unless Coerce is set, which says that the
// conversion is made when the value is used (a jsonb, boolean or NULL value that json_populate_type converts).
type JsonBehavior struct {
	Type   byte
	Expr   Expr
	Coerce bool
	Loc    int
}

// JsonExpr is JSON_EXISTS, JSON_QUERY or JSON_VALUE (the JSON_TABLE operation is not made). Formatted is the
// context item converted to jsonb and PathSpec the path converted to jsonpath; PassingValues, named by
// PassingNames, are the PASSING arguments, which stay in their own type where jsonpath takes it. UseIOCoercion
// and UseJSONCoercion say how the result is converted to the RETURNING type, OmitQuotes that a string result is
// taken without its quotes.
type JsonExpr struct {
	Op                             byte
	ColumnName                     string
	Formatted                      Expr
	Format                         *JsonFormat
	PathSpec                       Expr
	PassingNames                   []string
	PassingValues                  []Expr
	Returning                      *JsonReturning
	OnEmpty, OnError               *JsonBehavior
	UseIOCoercion, UseJSONCoercion bool
	OmitQuotes                     bool
	Wrapper                        byte
	Collation                      uint32
	Loc                            int
}

// SetToDefault carries a type, typmod, collation and location and nothing else. It is the dummy
// output column of a set operation node, in the lists that analysis passes upward, and the DEFAULT
// of an INSERT or UPDATE, with the type, typmod and collation of the column it is assigned to; the
// rewriter replaces it with the column's default.
type SetToDefault struct {
	Type   uint32
	TypMod int32
	Coll   uint32
	Loc    int
}

func (*Const) exprNode()               {}
func (*Var) exprNode()                 {}
func (*Param) exprNode()               {}
func (*FuncExpr) exprNode()            {}
func (*OpExpr) exprNode()              {}
func (*DistinctExpr) exprNode()        {}
func (*NullIfExpr) exprNode()          {}
func (*ScalarArrayOpExpr) exprNode()   {}
func (*ArrayExpr) exprNode()           {}
func (*BoolExpr) exprNode()            {}
func (*RelabelType) exprNode()         {}
func (*CoerceViaIO) exprNode()         {}
func (*ArrayCoerceExpr) exprNode()     {}
func (*CoerceToDomain) exprNode()      {}
func (*CoerceToDomainValue) exprNode() {}
func (*SubscriptingRef) exprNode()     {}
func (*CollateExpr) exprNode()         {}
func (*CaseExpr) exprNode()            {}
func (*CaseTestExpr) exprNode()        {}
func (*CoalesceExpr) exprNode()        {}
func (*MinMaxExpr) exprNode()          {}
func (*RowExpr) exprNode()             {}
func (*FieldSelect) exprNode()         {}
func (*NullTest) exprNode()            {}
func (*BooleanTest) exprNode()         {}
func (*SQLValueFunction) exprNode()    {}
func (*MergeSupportFunc) exprNode()    {}
func (*Aggref) exprNode()              {}
func (*GroupingFunc) exprNode()        {}
func (*WindowFunc) exprNode()          {}
func (*SubLink) exprNode()             {}
func (*SetToDefault) exprNode()        {}
func (*JsonValueExpr) exprNode()       {}
func (*JsonConstructorExpr) exprNode() {}
func (*JsonIsPredicate) exprNode()     {}
func (*JsonExpr) exprNode()            {}
