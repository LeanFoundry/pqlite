package analyze

import (
	"bytes"
	"context"
	"reflect"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// The strategy numbers of a btree operator class (stratnum.h).
const (
	btreeLess          = 1
	btreeLessEqual     = 2
	btreeEqual         = 3
	btreeEqualStrategy = btreeEqual
	btreeGreaterEqual  = 4
	btreeGreater       = 5
)

// PartitionBoundSpec is the stored bound of a partition (relpartbound), as transformPartitionBound
// (parse_utilcmd.c:4296) leaves it: for a LIST partition the values as constants of the key's type, without
// duplicates, for a RANGE one the lower and upper datums, one per key column, and for a DEFAULT one only IsDefault.
// Strategy is that of the parent: 'l' or 'r'.
type PartitionBoundSpec struct {
	Strategy    byte
	IsDefault   bool
	ListDatums  []Expr
	LowerDatums []*PartitionRangeDatum
	UpperDatums []*PartitionRangeDatum
	Loc         int
}

// The kinds of a PartitionRangeDatum, in the order of the values they stand for (PartitionRangeDatumKind).
const (
	RangeDatumMinValue = -1
	RangeDatumValue    = 0
	RangeDatumMaxValue = 1
)

// PartitionRangeDatum is one column of a lower or upper bound of a RANGE partition: a constant of the key column's
// type, or MINVALUE or MAXVALUE, which has no value. Loc is where it is in the statement.
type PartitionRangeDatum struct {
	Kind  int
	Value *Const
	Loc   int
}

// PartitionBound reads the relpartbound of the partition cl.
func PartitionBound(cl *catalog.Class) (*PartitionBoundSpec, error) {
	n, err := UnmarshalNode(cl.PartBound)
	if err != nil {
		return nil, err
	}
	b, ok := n.(*PartitionBoundSpec)
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, "relpartbound of relation %d is a %T", cl.OID, n)
	}
	return b, nil
}

// PartitionQual is the partition constraint of the partition cl (RelationGetPartitionQual, partcache.c:277): the
// condition that a row of the root of its tree has to meet to belong to cl, the local conditions of every partition
// above it and its own (PartitionLocalQual) as one expression over range table entry 1, the root. It is nil for a
// partition that takes every row.
func PartitionQual(ctx context.Context, cat *catalog.Snapshot, cl *catalog.Class) (Expr, error) {
	own, err := PartitionLocalQual(ctx, cat, cl)
	if err != nil {
		return nil, err
	}
	parent, err := cat.Class(ctx, cl.Parent)
	if err != nil {
		return nil, err
	}
	if parent == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for relation %d", cl.Parent)
	}
	if !parent.IsPartition {
		return own, nil
	}
	up, err := PartitionQual(ctx, cat, parent)
	switch {
	case err != nil || up == nil:
		return own, err
	case own == nil:
		return up, nil
	}
	// The conditions are the implicit-AND lists that RelationGetPartitionQual concatenates: the ANDs of both are flattened.
	conds := func(e Expr) []Expr {
		if and, ok := e.(*BoolExpr); ok && and.Op == AndExpr {
			return and.Args
		}
		return []Expr{e}
	}
	return &BoolExpr{Op: AndExpr, Args: append(slices.Clone(conds(up)), conds(own)...)}, nil
}

// PartitionLocalQual is get_qual_for_list (partbounds.c:4108) and get_qual_for_range (partbounds.c:4275) for the partition cl: the condition that a row of its
// parent has to meet to belong to it, as one expression over range table entry 1, whose attribute numbers are those of
// the parent's and so the root's. It is nil for the default partition of a table that has no other partition, which
// takes every row. The condition of the default partition is the negation of the others', the form that
// get_qual_for_list gives it up to the order of its terms.
func PartitionLocalQual(ctx context.Context, cat *catalog.Snapshot, cl *catalog.Class) (Expr, error) {
	spec, err := PartitionBound(cl)
	if err != nil {
		return nil, err
	}
	pt, err := cat.PartitionedTable(ctx, cl.Parent)
	if err != nil {
		return nil, err
	}
	if pt == nil {
		return nil, pgerr.New(pgerr.InternalError, "relation %d has no partition key", cl.Parent)
	}
	if spec.Strategy != pt.Strat {
		return nil, pgerr.New(pgerr.InternalError, "the partition bound of relation %d is for strategy %q, the key of its parent %d has %q", cl.OID, spec.Strategy, cl.Parent, pt.Strat)
	}
	if pt.Strat == 'r' {
		return rangeLocalQual(ctx, cat, pt, cl, spec)
	}
	if !spec.IsDefault {
		return listQual(ctx, cat, pt, spec)
	}
	parts, err := cat.PartitionsOf(ctx, cl.Parent)
	if err != nil {
		return nil, err
	}
	// get_qual_for_list of the default partition: the values of every other partition in the order of the bounds, and NULL
	// if one takes it, as one list, under NOT.
	all := &PartitionBoundSpec{Strategy: 'l'}
	var nullPart *Const
	for _, p := range parts {
		if p.OID == cl.OID {
			continue
		}
		pspec, err := PartitionBound(p)
		if err != nil {
			return nil, err
		}
		if pspec.IsDefault {
			return nil, pgerr.New(pgerr.InternalError, "relation %d has two default partitions", cl.Parent)
		}
		for _, d := range pspec.ListDatums {
			if c, ok := d.(*Const); ok && c.IsNull {
				nullPart = c
			} else {
				all.ListDatums = append(all.ListDatums, d)
			}
		}
	}
	if len(all.ListDatums) == 0 && nullPart == nil {
		return nil, nil
	}
	if len(all.ListDatums) > 1 {
		attrs, err := cat.Attributes(ctx, pt.RelID)
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(attrs, func(a *catalog.Attribute) bool { return a.Num == pt.Attrs[0] })
		if i < 0 {
			return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for attribute %d of relation %d", pt.Attrs[0], pt.RelID)
		}
		t, ok, err := cat.Codec(ctx, attrs[i].TypeID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, pgerr.New(pgerr.InternalError, "no comparison for the type %d of the partition key of relation %d", attrs[i].TypeID, pt.RelID)
		}
		cmp, err := BoundComparer(t)
		if err != nil {
			return nil, err
		}
		var cmpErr error
		slices.SortStableFunc(all.ListDatums, func(a, b Expr) int {
			c, err := cmp(a.(*Const), b.(*Const))
			if err != nil {
				cmpErr = err
			}
			return c
		})
		if cmpErr != nil {
			return nil, cmpErr
		}
	}
	if nullPart != nil {
		all.ListDatums = append(all.ListDatums, nullPart)
	}
	q, err := listQual(ctx, cat, pt, all)
	if err != nil {
		return nil, err
	}
	return &BoolExpr{Op: NotExpr, Args: []Expr{q}}, nil
}

// PartitionRouteQuery is the SELECT of the condition of the partition cl (PartitionQual) over the parameters of the
// attributes of its parent, $n for attnum n, whose value says that a row belongs to cl. It is nil for the default
// partition of a table that has no other partition.
func PartitionRouteQuery(ctx context.Context, cat *catalog.Snapshot, cl *catalog.Class) (*Query, error) {
	e, err := PartitionQual(ctx, cat, cl)
	if err != nil || e == nil {
		return nil, err
	}
	param := func(v *Var) Expr {
		return &Param{ID: int(v.Att), Type: v.Type, TypMod: v.TypMod, Coll: v.Coll, Loc: v.Loc}
	}
	if v, ok := e.(*Var); ok {
		e = param(v)
	} else {
		replaceVars(reflect.ValueOf(&e).Elem(), param)
	}
	return &Query{CommandType: CmdSelect, JoinTree: &FromExpr{}, TargetList: []*TargetEntry{{Expr: e, ResNo: 1}}}, nil
}

// BoundQual is the condition of a partition of pt that has the non-default bound spec, for a partition that is not
// in the catalog yet.
func BoundQual(ctx context.Context, cat *catalog.Snapshot, pt *catalog.PartitionedTable, spec *PartitionBoundSpec) (Expr, error) {
	if pt.Strat == 'r' {
		quals, err := rangeQual(ctx, cat, pt, spec, false)
		return andOf(quals), err
	}
	return listQual(ctx, cat, pt, spec)
}

// listQual is the condition of a non-default list partition: key IS NOT NULL AND key = ANY (ARRAY[values]), key
// IS NULL OR key = ANY (...) when it takes NULL as well, and key IS NULL when NULL is all it takes.
func listQual(ctx context.Context, cat *catalog.Snapshot, pt *catalog.PartitionedTable, spec *PartitionBoundSpec) (Expr, error) {
	attrs, err := cat.Attributes(ctx, pt.RelID)
	if err != nil {
		return nil, err
	}
	var att *catalog.Attribute
	for _, a := range attrs {
		if a.Num == pt.Attrs[0] {
			att = a
		}
	}
	if att == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for attribute %d of relation %d", pt.Attrs[0], pt.RelID)
	}
	key := &Var{RT: 1, Att: att.Num, Type: att.TypeID, TypMod: att.TypMod, Coll: att.Collation, Loc: -1}
	var vals []Expr
	hasNull := false
	for _, d := range spec.ListDatums {
		if c, ok := d.(*Const); ok && c.IsNull {
			hasNull = true
		} else {
			vals = append(vals, d)
		}
	}
	nullTest := func(t NullTestType) Expr { return &NullTest{Arg: key, Test: t, Loc: -1} }
	if len(vals) == 0 {
		if !hasNull {
			return makeBoolConst(false, false), nil
		}
		return nullTest(IsNull), nil
	}
	opc, err := cat.Opclass(ctx, pt.Class[0])
	if err != nil {
		return nil, err
	}
	if opc == nil {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for operator class %d", pt.Class[0])
	}
	opno, err := cat.AmopOperator(ctx, opc.Family, opc.InType, opc.InType, btreeEqualStrategy)
	if err != nil {
		return nil, err
	}
	op, err := cat.Operator(ctx, opno)
	if err != nil {
		return nil, err
	}
	typ, err := cat.Type(ctx, att.TypeID)
	if err != nil {
		return nil, err
	}
	if op == nil || typ == nil {
		return nil, pgerr.New(pgerr.InternalError, "no equality operator for the partition key of relation %d", pt.RelID)
	}
	// The operator takes the type of the operator class: a key of a type that is binary coercible to it is relabeled.
	var left Expr = key
	if opc.InType != att.TypeID {
		left = &RelabelType{Arg: key, ResultType: opc.InType, ResultTypMod: -1, Coll: att.Collation, Format: CoerceImplicitCast, Loc: -1}
	}
	// A single value is key = value; more are key = ANY (ARRAY[...]) (make_partition_op_expr, partbounds.c:3903).
	var any Expr
	if len(vals) == 1 {
		any = &OpExpr{OpNo: opno, OpFuncID: op.Code, ResultType: pgoid.BOOLOID, InputColl: att.Collation, Args: []Expr{left, vals[0]}, Vol: 'i', Loc: -1}
	} else {
		arr := &ArrayExpr{ArrayType: typ.Array, ElemType: att.TypeID, Coll: att.Collation, Elems: vals, Loc: -1}
		any = &ScalarArrayOpExpr{OpNo: opno, OpFuncID: op.Code, UseOr: true, InputColl: att.Collation, Args: []Expr{left, arr}, Vol: 'i', Loc: -1}
	}
	if hasNull {
		return &BoolExpr{Op: OrExpr, Args: []Expr{nullTest(IsNull), any}}, nil
	}
	return &BoolExpr{Op: AndExpr, Args: []Expr{nullTest(IsNotNull), any}}, nil
}

// andOf is the conjunction of the implicitly ANDed list quals: the one qual of a list of one.
func andOf(quals []Expr) Expr {
	if len(quals) == 1 {
		return quals[0]
	}
	return &BoolExpr{Op: AndExpr, Args: quals}
}

// BoundComparer is the comparison of two constants that are not NULL and of the type t of a partition key column, by the
// btree operator class of the type: negative, zero or positive as a is less than, equal to or greater than b. The key of
// a value (pgtypes.ElementKey) orders as the class does: 1.0 and 1.00 are equal, so are 0 and -0, the NaNs, and CHAR(n)
// values that differ in trailing spaces.
func BoundComparer(t pgtypes.Type) (func(a, b *Const) (int, error), error) {
	key, err := pgtypes.ElementKey(t)
	if err != nil {
		return nil, err
	}
	return func(a, b *Const) (int, error) {
		ka, err := key(nil, a.Val)
		if err != nil {
			return 0, err
		}
		kb, err := key(nil, b.Val)
		if err != nil {
			return 0, err
		}
		return bytes.Compare(ka, kb), nil
	}, nil
}

// rangeKeyCol is a column of the partition key of a RANGE partitioned table: its attribute, and the operators of its
// operator class.
type rangeKeyCol struct {
	att *catalog.Attribute
	opc *catalog.Opclass
	cmp func(a, b *Const) (int, error)
}

// rangeQual is get_qual_for_range (partbounds.c:4275) for a partition of pt whose bound is spec and that is not the
// default one. for_default says that the conditions are those that the default partition takes the negation of, which
// leave out the NOT NULL test of the key columns, that the caller makes once.
func rangeQual(ctx context.Context, cat *catalog.Snapshot, pt *catalog.PartitionedTable, spec *PartitionBoundSpec, forDefault bool) ([]Expr, error) {
	attrs, err := cat.Attributes(ctx, pt.RelID)
	if err != nil {
		return nil, err
	}
	cols := make([]rangeKeyCol, len(pt.Attrs))
	for i, num := range pt.Attrs {
		for _, a := range attrs {
			if a.Num == num {
				cols[i].att = a
			}
		}
		if cols[i].att == nil {
			return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for attribute %d of relation %d", num, pt.RelID)
		}
		if cols[i].opc, err = cat.Opclass(ctx, pt.Class[i]); err != nil {
			return nil, err
		}
		if cols[i].opc == nil {
			return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for operator class %d", pt.Class[i])
		}
		t, ok, err := cat.Codec(ctx, cols[i].att.TypeID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, pgerr.New(pgerr.InternalError, "no comparison for the type %d of the partition key of relation %d", cols[i].att.TypeID, pt.RelID)
		}
		if cols[i].cmp, err = BoundComparer(t); err != nil {
			return nil, err
		}
	}
	keyVar := func(i int) *Var {
		a := cols[i].att
		return &Var{RT: 1, Att: a.Num, Type: a.TypeID, TypMod: a.TypMod, Coll: a.Collation, Loc: -1}
	}
	nullTests := func() []Expr {
		out := make([]Expr, len(cols))
		for i := range cols {
			out[i] = &NullTest{Arg: keyVar(i), Test: IsNotNull, Loc: -1}
		}
		return out
	}
	// op is make_partition_op_expr (partbounds.c:3868): the btree operator of the strategy on the key column i, with the
	// key column as left argument, relabeled as the operator class's type if that differs from its own.
	op := func(i int, strategy int16, arg Expr, val *Const) (Expr, error) {
		c := cols[i]
		opno, err := cat.AmopOperator(ctx, c.opc.Family, c.opc.InType, c.opc.InType, strategy)
		if err != nil {
			return nil, err
		}
		o, err := cat.Operator(ctx, opno)
		if err != nil {
			return nil, err
		}
		if o == nil {
			return nil, pgerr.New(pgerr.InternalError, "missing operator %d(%d,%d) in partition opfamily %d", strategy, c.opc.InType, c.opc.InType, c.opc.Family)
		}
		if c.att.TypeID != c.opc.InType && c.opc.InType != pgoid.RECORDOID && !isPolymorphic(c.opc.InType) {
			arg = &RelabelType{Arg: arg, ResultType: c.opc.InType, ResultTypMod: -1, Coll: c.att.Collation, Format: CoerceExplicitCast, Loc: -1}
		}
		return &OpExpr{OpNo: opno, OpFuncID: o.Code, ResultType: pgoid.BOOLOID, InputColl: c.att.Collation, Args: []Expr{arg, val}, Vol: 'i', Loc: -1}, nil
	}

	if spec.IsDefault {
		return nil, pgerr.New(pgerr.InternalError, "rangeQual of a default partition")
	}
	var result []Expr
	if !forDefault {
		result = nullTests()
	}
	// The leading columns whose lower and upper values are equal give key = value.
	i := 0
	for ; i < len(cols); i++ {
		l, u := spec.LowerDatums[i], spec.UpperDatums[i]
		if l.Kind != RangeDatumValue || u.Kind != RangeDatumValue {
			break
		}
		cmp, err := cols[i].cmp(l.Value, u.Value)
		if err != nil {
			return nil, err
		}
		if cmp != 0 {
			break
		}
		if i == len(cols)-1 {
			return nil, pgerr.New(pgerr.InternalError, "invalid range bound specification")
		}
		e, err := op(i, btreeEqual, keyVar(i), l.Value)
		if err != nil {
			return nil, err
		}
		result = append(result, e)
	}
	// From the first column that differs, an OR of arms, each with one more column than the one before.
	numArms := len(cols) - i
	var lowerArms, upperArms []Expr
	needLower, needUpper := true, true
	for arm := 0; arm < numArms; arm++ {
		var lowerArgs, upperArgs []Expr
		for j := i; j < len(cols); j++ {
			l, u := spec.LowerDatums[j], spec.UpperDatums[j]
			var lnext, unext *PartitionRangeDatum
			if j+1 < len(cols) {
				lnext, unext = spec.LowerDatums[j+1], spec.UpperDatums[j+1]
			}
			if needLower && l.Kind == RangeDatumValue {
				// Equal for the columns before the last of the arm; at the last, greater, or greater or equal if it is the
				// last column of the bound or the next lower datum is MINVALUE.
				strategy := int16(btreeGreater)
				switch {
				case j-i < arm:
					strategy = btreeEqual
				case j == len(cols)-1 || lnext != nil && lnext.Kind == RangeDatumMinValue:
					strategy = btreeGreaterEqual
				}
				e, err := op(j, strategy, keyVar(j), l.Value)
				if err != nil {
					return nil, err
				}
				lowerArgs = append(lowerArgs, e)
			}
			if needUpper && u.Kind == RangeDatumValue {
				strategy := int16(btreeLess)
				switch {
				case j-i < arm:
					strategy = btreeEqual
				case unext != nil && unext.Kind == RangeDatumMaxValue:
					strategy = btreeLessEqual
				}
				e, err := op(j, strategy, keyVar(j), u.Value)
				if err != nil {
					return nil, err
				}
				upperArgs = append(upperArgs, e)
			}
			if j+1-i > arm {
				// No more arms once the next column to consider is unbounded, or this one was.
				if l.Kind != RangeDatumValue || lnext == nil || lnext.Kind != RangeDatumValue {
					needLower = false
				}
				if u.Kind != RangeDatumValue || unext == nil || unext.Kind != RangeDatumValue {
					needUpper = false
				}
				break
			}
		}
		if lowerArgs != nil {
			lowerArms = append(lowerArms, andOf(lowerArgs))
		}
		if upperArgs != nil {
			upperArms = append(upperArms, andOf(upperArgs))
		}
		if !needLower && !needUpper {
			break
		}
	}
	orOf := func(arms []Expr) Expr {
		if len(arms) == 1 {
			return arms[0]
		}
		return &BoolExpr{Op: OrExpr, Args: arms}
	}
	if lowerArms != nil {
		result = append(result, orOf(lowerArms))
	}
	if upperArms != nil {
		result = append(result, orOf(upperArms))
	}
	if result == nil {
		if forDefault {
			return nullTests(), nil
		}
		return []Expr{makeBoolConst(true, false)}, nil
	}
	return result, nil
}

// rangeLocalQual is get_qual_for_range for the partition cl of the RANGE partitioned table pt: the bound's conditions;
// for the default partition, the negation of the other partitions' with the NOT NULL tests of the key (nil when it is the
// only partition).
func rangeLocalQual(ctx context.Context, cat *catalog.Snapshot, pt *catalog.PartitionedTable, cl *catalog.Class, spec *PartitionBoundSpec) (Expr, error) {
	if !spec.IsDefault {
		quals, err := rangeQual(ctx, cat, pt, spec, false)
		return andOf(quals), err
	}
	parts, err := cat.PartitionsOf(ctx, cl.Parent)
	if err != nil {
		return nil, err
	}
	var arms []Expr
	for _, p := range parts {
		pspec, err := PartitionBound(p)
		if err != nil {
			return nil, err
		}
		if pspec.IsDefault {
			continue
		}
		q, err := rangeQual(ctx, cat, pt, pspec, true)
		if err != nil {
			return nil, err
		}
		arms = append(arms, andOf(q))
	}
	if arms == nil {
		return nil, nil
	}
	attrs, err := cat.Attributes(ctx, pt.RelID)
	if err != nil {
		return nil, err
	}
	var args []Expr
	for _, num := range pt.Attrs {
		for _, a := range attrs {
			if a.Num == num {
				args = append(args, &NullTest{Arg: &Var{RT: 1, Att: a.Num, Type: a.TypeID, TypMod: a.TypMod, Coll: a.Collation, Loc: -1}, Test: IsNotNull, Loc: -1})
			}
		}
	}
	if len(arms) == 1 {
		args = append(args, arms[0])
	} else {
		args = append(args, &BoolExpr{Op: OrExpr, Args: arms})
	}
	return &BoolExpr{Op: NotExpr, Args: []Expr{&BoolExpr{Op: AndExpr, Args: args}}}, nil
}
