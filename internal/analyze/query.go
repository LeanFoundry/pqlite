package analyze

// The nodes of a transformed query: Query of parsenodes.h and the range table, join tree and clause
// nodes it holds. Only the fields that a SELECT, VALUES, set operation, INSERT, UPDATE, DELETE or MERGE can
// set are here. Enum fields hold PostgreSQL's numbers, so that a dump matches the node text.

// Query is a transformed SELECT, VALUES, set operation, INSERT, UPDATE, DELETE or MERGE. CommandType is
// CmdSelect for the first three. CTEList holds the WITH items of the level and HasRecursive and
// HasModifyingCTE say that WITH is RECURSIVE or has an INSERT, UPDATE or DELETE. ResultRelation is the range table index of the target of a DML
// statement; Override is 0 OVERRIDING_NOT_SET, 1 USER_VALUE, 2 SYSTEM_VALUE. ReturningList and the
// two aliases are those of RETURNING.
type Query struct {
	CommandType                                                                    CmdType
	HasAggs, HasWindowFuncs, HasSubLinks, HasDistinctOn, HasGroupRTE, HasForUpdate bool
	HasRecursive, HasModifyingCTE                                                  bool
	GroupDistinct                                                                  bool
	CTEList                                                                        []*CommonTableExpr
	RTable                                                                         []*RangeTblEntry
	JoinTree                                                                       *FromExpr
	TargetList                                                                     []*TargetEntry
	ResultRelation                                                                 int
	Override                                                                       byte
	ReturningOldAlias, ReturningNewAlias                                           string
	ReturningList                                                                  []*TargetEntry
	OnConflict                                                                     *OnConflictExpr
	MergeTargetRelation                                                            int // MERGE: the range table index of the target, ResultRelation
	MergeJoinCondition                                                             Expr
	MergeActionList                                                                []*MergeAction
	GroupClause                                                                    []*SortGroupClause
	GroupingSets                                                                   []*GroupingSet
	HavingQual                                                                     Expr
	WindowClause                                                                   []*WindowClause
	DistinctClause, SortClause                                                     []*SortGroupClause
	LimitOffset, LimitCount                                                        Expr
	LimitOption                                                                    byte // 0 LIMIT_OPTION_COUNT, 1 WITH TIES
	RowMarks                                                                       []*RowMarkClause
	SetOperations                                                                  SetOpNode // a *SetOperationStmt or a *RangeTblRef; nil
	HasTargetSRFs                                                                  bool      // a set-returning function stands in the target list, ORDER BY, GROUP BY or DISTINCT ON
}

// CmdType is a CmdType of nodes.h.
type CmdType uint8

const (
	CmdSelect  CmdType = 1
	CmdUpdate  CmdType = 2
	CmdInsert  CmdType = 3
	CmdDelete  CmdType = 4
	CmdMerge   CmdType = 5
	CmdNothing CmdType = 7
)

// The kinds of range table entry, as RTEKind numbers them.
const (
	RTERelation byte = 0
	RTESubquery byte = 1
	RTEJoin     byte = 2
	RTEFunction byte = 3
	RTEValues   byte = 5
	RTECTE      byte = 6
	RTEGroup    byte = 9
)

// The join types, as JoinType numbers them.
const (
	JoinInner byte = 0
	JoinLeft  byte = 1
	JoinFull  byte = 2
	JoinRight byte = 3
)

// Alias is the alias of a range table entry, or its eref, the names the entry gets in the query.
type Alias struct {
	Name     string
	ColNames []string
}

// RangeTblEntry is one entry of the range table; Kind is an RTE constant and says which fields
// count.
type RangeTblEntry struct {
	Kind              byte
	Alias, Eref       *Alias
	RelID             uint32 // relation
	Inh               bool   // relation
	RelKind           byte   // relation
	Subquery          *Query // subquery
	JoinType          byte   // join
	JoinMergedCols    int
	JoinAliasVars     []Expr
	JoinLeftCols      []int16
	JoinRightCols     []int16
	JoinUsingAlias    *Alias
	ValuesLists       [][]Expr       // values
	Funcs             []Expr         // function: one set-returning FuncExpr for each function of the entry, each with one column
	FuncOrdinality    bool           // function: WITH ORDINALITY adds an int8 column after those of the functions
	TableFunc         *JsonTableFunc // function: a JSON_TABLE, whose Funcs are its document and columns (JsonTableFunc), and ColTypes its columns
	ColTypes          []uint32
	ColTypMods        []int32
	ColCollations     []uint32
	GroupExprs        []Expr // group
	CTEName           string // cte: the WITH item, CTELevelsUp query levels up
	CTELevelsUp       int
	SelfReference     bool // cte: the reference is inside the recursive term of the item itself
	Lateral, InFromCl bool
}

// CommonTableExpr is one WITH item. Query is its analyzed statement; nil while the item is being
// analyzed, which a reference inside it sees as a self-reference. AliasColNames are the column names
// that the item lists; ColNames, ColTypes, ColTypMods and ColCollations are its output columns, which
// come from the target list of a SELECT and the RETURNING list of an INSERT, UPDATE or DELETE
// (GetCTETargetList). Materialize is CTEMaterialize: 0 default, 1 MATERIALIZED, 2 NOT MATERIALIZED.
// RefCount is the number of range table entries that name the item. Loc is the position of its name.
type CommonTableExpr struct {
	Name          string
	AliasColNames []string
	Materialize   byte
	Query         *Query
	Recursive     bool
	RefCount      int
	ColNames      []string
	ColTypes      []uint32
	ColTypMods    []int32
	ColCollations []uint32
	Loc           int
}

// CTETargetList is GetCTETargetList: the output columns of a WITH item's analyzed query q, its target
// list for a SELECT and its RETURNING list for an INSERT, UPDATE or DELETE.
func CTETargetList(q *Query) []*TargetEntry {
	if q.CommandType == CmdSelect {
		return q.TargetList
	}
	return q.ReturningList
}

// JoinNode is an item of a FROM list: a *RangeTblRef or a *JoinExpr.
type JoinNode interface{ joinNode() }

// SetOpNode is a node of a set operation tree: a *RangeTblRef or a *SetOperationStmt.
type SetOpNode interface{ setOpNode() }

// FromExpr is the join tree: the FROM items and the WHERE condition.
type FromExpr struct {
	FromList []JoinNode
	Quals    Expr
}

// JoinExpr is a join of the FROM clause; its columns are the range table entry RTIndex.
type JoinExpr struct {
	JoinType       byte
	IsNatural      bool
	Larg, Rarg     JoinNode
	UsingClause    []string
	JoinUsingAlias *Alias
	Quals          Expr
	Alias          *Alias
	RTIndex        int
}

// RangeTblRef refers to a range table entry by its 1-based index.
type RangeTblRef struct{ RTIndex int }

func (*RangeTblRef) joinNode()  {}
func (*JoinExpr) joinNode()     {}
func (*RangeTblRef) setOpNode() {}

// TargetEntry is a result column, or a junk column that a sort or group clause refers to.
type TargetEntry struct {
	Expr         Expr
	ResNo        int16
	ResName      string
	SortGroupRef int
	ResOrigTbl   uint32
	ResOrigCol   int16
	ResJunk      bool
}

// SortGroupClause is an ORDER BY, GROUP BY, DISTINCT or DISTINCT ON item: the target entry it
// refers to and the operators.
type SortGroupClause struct {
	TLESortGroupRef         int
	EqOp, SortOp            uint32
	ReverseSort, NullsFirst bool
	Hashable                bool
}

// WindowClause is a window definition of the query: a WINDOW item or an OVER clause that is not a
// name. RefName is the window it copies, kept for the dump. FrameOptions are the FRAMEOPTION_* bits of
// parsenodes.h. The in-range functions and the collation are those of RANGE with an offset, and
// CopiedOrder says that the ORDER BY is the one of the window that RefName names.
type WindowClause struct {
	Name, RefName                    string
	PartitionClause, OrderClause     []*SortGroupClause
	FrameOptions                     int
	StartOffset, EndOffset           Expr
	StartInRangeFunc, EndInRangeFunc uint32
	InRangeColl                      uint32
	InRangeAsc, InRangeNullsFirst    bool
	WinRef                           int
	CopiedOrder                      bool
}

// RowMarkClause is a FOR UPDATE/SHARE item. Strength is 1 FOR KEY SHARE, 2 FOR SHARE, 3 FOR NO KEY
// UPDATE, 4 FOR UPDATE; WaitPolicy is 0 block, 1 SKIP LOCKED, 2 NOWAIT.
type RowMarkClause struct {
	RTI                  int
	Strength, WaitPolicy byte
	PushedDown           bool
}

// OnConflictExpr is the ON CONFLICT clause of an INSERT. Action is 1 for DO NOTHING and 2 for DO UPDATE, as
// OnConflictAction numbers them. ArbiterElems and ArbiterWhere are the inference clause and Constraint the OID of
// the constraint that ON CONSTRAINT names, 0 for none. Set and Where are those of DO UPDATE, and ExclRelIndex is the
// range table index of its pseudo relation excluded, 0 for DO NOTHING.
type OnConflictExpr struct {
	Action       byte
	ArbiterElems []*InferenceElem
	ArbiterWhere Expr
	Constraint   uint32
	Set          []*TargetEntry
	Where        Expr
	ExclRelIndex int
}

// The kinds of match of a MERGE action, as MergeMatchKind numbers them.
const (
	MergeMatched       byte = 0
	MergeNotMatchedSrc byte = 1 // NOT MATCHED BY SOURCE
	MergeNotMatchedTgt byte = 2 // NOT MATCHED [BY TARGET]
)

// MergeAction is one WHEN clause of a MERGE: the rows it applies to (MatchKind), its command (CmdUpdate, CmdInsert,
// CmdDelete or CmdNothing), its condition and, for an UPDATE or INSERT, the assigned columns. Override is that of an
// INSERT.
type MergeAction struct {
	MatchKind   byte
	CommandType CmdType
	Override    byte
	Qual        Expr
	TargetList  []*TargetEntry
}

// InferenceElem is an element of an inference clause: a column or an expression, with the collation that the
// clause names, 0 for none.
type InferenceElem struct {
	Expr      Expr
	Collation uint32
}

// SetOperationStmt is a UNION, INTERSECT or EXCEPT: Op is 1, 2 or 3. Its inputs are range table
// entries of subqueries or set operations.
type SetOperationStmt struct {
	Op            byte
	All           bool
	Larg, Rarg    SetOpNode
	ColTypes      []uint32
	ColTypMods    []int32
	ColCollations []uint32
	GroupClauses  []*SortGroupClause
	// LCoerce and RCoerce hold, for each column, the coercion of the output of the left and right
	// input to the type of the column, over a CaseTestExpr that stands for the output; nil for a
	// column that needs none. PostgreSQL makes it when it plans the operation (generate_setop_tlist,
	// prepunion.c:1357), so the inputs themselves stay as written.
	LCoerce, RCoerce []Expr
}

func (*SetOperationStmt) setOpNode() {}
