// Package analyze turns a parsed expression or statement into a typed tree, as PostgreSQL's
// parse analysis (parser/parse_*.c) does, and folds constants as the planner does.
package analyze

import (
	"context"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// CallFunc runs the function with the given pg_proc OID. A NULL argument is a nil Datum, and so
// is a NULL result. ok is false when there is no Go implementation of it.
type CallFunc func(procOID, collation uint32, args []pgtypes.Datum) (d pgtypes.Datum, ok bool, err error)

// Analyzer holds what analysis reads: the catalog snapshot, the search path and the session settings.
type Analyzer struct {
	Cat        *catalog.Snapshot
	Path       *catalog.SearchPath
	Env        *pgtypes.Env
	Call       CallFunc // nil in WP2.4 production use
	ParamTypes []uint32 // fixed $n types; nil means no parameters
	// VarParams makes ParamTypes variable, as setup_parse_variable_parameters does: it grows as
	// parameters are met, an entry of 0 is inferred from the context of the parameter, and the
	// caller reads the resolved types from it after Statement.
	VarParams bool
	Database  string // the current database, the only catalog name a column reference may carry
	// NoViewExpansion keeps a view in a FROM clause a relation, as CREATE VIEW needs to record what
	// the new view uses; the rest of the time a view is the subquery of its rule.
	NoViewExpansion bool
	// Notice receives the WARNINGs of analysis (a precision above 6 of timestamp(7) is reduced with
	// one), as ereport sends them while the statement is parsed; nil drops them.
	Notice func(*pgerr.Error)
	// ColumnRefHook matches PostgreSQL's p_post_columnref_hook: called near the end of
	// transformColumnRef for non-* references with the resolved Expr (or nil if unresolved).
	ColumnRefHook func(names []string, loc int, col Expr) (Expr, error)
}

// Scope is the set of range table entries a column reference can name, innermost first through Parent.
// Items is the namespace of the level (p_namespace). Statement sets the rest, which a scope built by
// hand leaves zero: All holds every entry of the level in range table order, which the search for a
// hint reads, and then Items is used; LateralActive is p_lateral_active; NullingRels is p_nullingrels,
// the outer joins that null each entry, indexed by range table index minus 1.
type Scope struct {
	Items         []*ScopeItem
	Parent        *Scope
	All           []*ScopeItem
	LateralActive bool
	NullingRels   [][]int
}

// ScopeItem is one range table entry, a ParseNamespaceItem. Name is its alias, or the relation's
// name when it has none (Aliased false). RelID is the OID of the relation, 0 for an item that is
// not a plain relation. RTE, LateralOnly and LateralOK are set by Statement; a hand-built item has
// no RTE and is never lateral. ReturningType is p_returning_type: 1 for the OLD item of a RETURNING
// list and 2 for the NEW item, which are of the entry of the target, 0 for any other.
type ScopeItem struct {
	Name                    string
	RTIndex                 int
	RelID                   uint32
	Aliased                 bool
	Cols                    []ScopeCol
	RelVisible, ColsVisible bool
	LateralOnly, LateralOK  bool
	RTE                     *RangeTblEntry
	ReturningType           byte
}

// ScopeCol is one column of a ScopeItem, a ParseNamespaceColumn. RT is the range table entry its Var
// names, 0 for the item's own; RTSyn and AttSyn are varnosyn and varattnosyn, 0 for the same as RT and
// AttNum.
type ScopeCol struct {
	Name      string
	AttNum    int16
	Type      uint32
	TypMod    int32
	Coll      uint32
	Dropped   bool
	RT, RTSyn int
	AttSyn    int16
}

// ExprKind says where an expression stands, as ParseExprKind does.
type ExprKind uint8

const (
	ExprKindSelectTarget ExprKind = iota
	ExprKindWhere
	ExprKindHaving
	ExprKindFilter
	ExprKindJoinOn
	ExprKindFromSubselect
	ExprKindGroupBy
	ExprKindOrderBy
	ExprKindDistinctOn
	ExprKindLimit
	ExprKindOffset
	ExprKindValues
	ExprKindValuesSingle
	ExprKindUpdateSource
	ExprKindReturning
	ExprKindColumnDefault
	ExprKindCheckConstraint
	ExprKindDomainCheck
	ExprKindIndexExpression
	ExprKindIndexPredicate
	ExprKindAlterColTransform
	ExprKindTriggerWhen
	ExprKindGeneratedColumn
	ExprKindPartitionBound
	ExprKindFromFunction
	ExprKindWindowPartition
	ExprKindWindowOrder
	ExprKindWindowFrameRange
	ExprKindWindowFrameRows
	ExprKindWindowFrameGroups
	ExprKindExecuteParameter
	ExprKindMergeWhen
	ExprKindMergeReturning
)

// exprKindName is ParseExprKindName: the SQL construct that an expression of the kind stands in,
// for the kinds that an error names.
func exprKindName(k ExprKind) string {
	switch k {
	case ExprKindWhere:
		return "WHERE"
	case ExprKindHaving:
		return "HAVING"
	case ExprKindFilter:
		return "FILTER"
	case ExprKindJoinOn:
		return "JOIN/ON"
	case ExprKindFromSubselect:
		return "subquery in FROM"
	case ExprKindFromFunction:
		return "function in FROM"
	case ExprKindGroupBy:
		return "GROUP BY"
	case ExprKindOrderBy:
		return "ORDER BY"
	case ExprKindDistinctOn:
		return "DISTINCT ON"
	case ExprKindLimit:
		return "LIMIT"
	case ExprKindOffset:
		return "OFFSET"
	case ExprKindValues, ExprKindValuesSingle:
		return "VALUES"
	case ExprKindUpdateSource:
		return "UPDATE"
	case ExprKindReturning, ExprKindMergeReturning:
		return "RETURNING"
	case ExprKindColumnDefault:
		return "DEFAULT"
	case ExprKindCheckConstraint, ExprKindDomainCheck:
		return "CHECK"
	case ExprKindIndexExpression:
		return "index expression"
	case ExprKindIndexPredicate:
		return "index predicate"
	case ExprKindAlterColTransform:
		return "USING"
	case ExprKindTriggerWhen:
		return "WHEN"
	case ExprKindGeneratedColumn:
		return "GENERATED AS"
	case ExprKindPartitionBound:
		return "partition bound"
	case ExprKindWindowPartition:
		return "window PARTITION BY"
	case ExprKindWindowOrder:
		return "window ORDER BY"
	case ExprKindWindowFrameRange:
		return "window RANGE"
	case ExprKindWindowFrameRows:
		return "window ROWS"
	case ExprKindWindowFrameGroups:
		return "window GROUPS"
	case ExprKindExecuteParameter:
		return "EXECUTE"
	case ExprKindMergeWhen:
		return "MERGE WHEN"
	}
	return "SELECT"
}

// pstate is the state of one analysis: ParseState of PostgreSQL. The functions that port parse_*.c
// are its methods.
type pstate struct {
	*Analyzer
	ctx  context.Context
	src  string // the whole query string; locations are byte offsets into it
	sc   *Scope
	kind ExprKind

	// parent is the state of the query that this one is a sub-SELECT of, nil for the outermost.
	// hasAggs is p_hasAggs: an aggregate of this level has been seen.
	parent  *pstate
	hasAggs bool

	// target is p_target_nsitem: the target of the UPDATE or DELETE of this level, nil otherwise.
	target *ScopeItem

	// source is the analyzed query that the INSERT of this level takes its rows from, when InsertSelectQuery was
	// given one; nil otherwise.
	source *Query

	// hasSubLinks is p_hasSubLinks: a sub-SELECT of this level has been seen. sublinkQueries holds
	// their analyzed queries by the node they came from, for the name of a result column.
	hasSubLinks    bool
	sublinkQueries map[*nodes.SubLink]*Query

	// ctes is p_ctenamespace: the WITH items of this level that its queries can name. futureCTEs are
	// the names of those that are not visible yet, and hasModifyingCTE is p_hasModifyingCTE.
	ctes            []*CommonTableExpr
	futureCTEs      []string
	hasModifyingCTE bool

	// parentCTE is p_parent_cte: the WITH item whose query this level is, nil for any other.
	parentCTE *CommonTableExpr

	// lastSRF is p_last_srf: the last set-returning function call seen at this level.
	// hasTargetSRFs is p_hasTargetSRFs: one stands where checkSRFCallPlacement allows it in the target list.
	lastSRF       Expr
	hasTargetSRFs bool

	// windowDefs is p_windowdefs: the named windows of the WINDOW clause, then the others that the OVER
	// clauses of this level made; WindowFunc.WinRef counts from 1 in it. hasWindowFuncs is
	// p_hasWindowFuncs.
	windowDefs     []*nodes.WindowDef
	hasWindowFuncs bool

	// domainValue is what VALUE stands for in the CHECK of a domain: the value of its base type.
	domainValue *CoerceToDomainValue

	// What a query level adds: the join list and the next result column number, and whether
	// unknown-type outputs become text.
	joinlist        []JoinNode
	nextResNo       int16
	resolveUnknowns bool
}

func (a *Analyzer) state(ctx context.Context, src string, sc *Scope, kind ExprKind) *pstate {
	return &pstate{Analyzer: a, ctx: ctx, src: src, sc: sc, kind: kind}
}

// errAt is parser_errposition on a new error.
func (p *pstate) errAt(code string, loc int, format string, args ...any) *pgerr.Error {
	return errAt(p.src, code, loc, format, args...)
}

// unsupported is the error for a feature that a later work package adds; what is its name.
func (p *pstate) unsupported(loc int, what string, args ...any) *pgerr.Error {
	return p.errAt(pgerr.FeatureNotSupported, loc, what+pgerr.UnsupportedSuffix, args...)
}

// atLoc is setup_parser_errposition_callback: an error from a catalog or type function that has no
// position gets loc.
func (p *pstate) atLoc(err error, loc int) error {
	if e, ok := err.(*pgerr.Error); ok && e.Position == 0 && loc >= 0 {
		e.Position = errAt(p.src, e.Code, loc, "").Position
	}
	return err
}

// typeName is format_type_be.
func (p *pstate) typeName(oid uint32) (string, error) { return p.formatTypeBE(p.ctx, oid) }
