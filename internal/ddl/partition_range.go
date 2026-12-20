package ddl

import (
	"context"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// transformRangeBound is the RANGE case of transformPartitionBound (parse_utilcmd.c:4296): the FROM and TO values,
// one for each key column, each MINVALUE, MAXVALUE or a value coerced to the type of its column and made a constant.
func transformRangeBound(ctx context.Context, x *Ctx, p *partParent, spec *nodes.PartitionBoundSpec) (*analyze.PartitionBoundSpec, error) {
	if spec.Strategy != 'r' {
		pe := pgerr.New(pgerr.InvalidTableDefinition, "invalid bound specification for a range partition")
		pe.Position = x.position(spec.Loc.Start)
		return nil, pe
	}
	n := len(p.key.Attrs)
	var lower, upper []nodes.Node
	if spec.Lowerdatums != nil {
		lower = spec.Lowerdatums.Items
	}
	if spec.Upperdatums != nil {
		upper = spec.Upperdatums.Items
	}
	if len(lower) != n {
		return nil, pgerr.New(pgerr.InvalidTableDefinition, "FROM must specify exactly one value per partitioning column")
	}
	if len(upper) != n {
		return nil, pgerr.New(pgerr.InvalidTableDefinition, "TO must specify exactly one value per partitioning column")
	}
	out := &analyze.PartitionBoundSpec{Strategy: 'r', Loc: spec.Loc.Start}
	var err error
	if out.LowerDatums, err = transformRangeDatums(ctx, x, p, lower); err != nil {
		return nil, err
	}
	if out.UpperDatums, err = transformRangeDatums(ctx, x, p, upper); err != nil {
		return nil, err
	}
	return out, nil
}

// transformRangeDatums is transformPartitionRangeBounds (parse_utilcmd.c:4451) and validateInfiniteBounds
// (parse_utilcmd.c:4569) for the list blist of the raw values of one bound.
func transformRangeDatums(ctx context.Context, x *Ctx, p *partParent, blist []nodes.Node) ([]*analyze.PartitionRangeDatum, error) {
	var out []*analyze.PartitionRangeDatum
	for i, raw := range blist {
		var prd *analyze.PartitionRangeDatum
		// MINVALUE and MAXVALUE come as a column reference of one name.
		if ref, ok := raw.(*nodes.ColumnRef); ok && ref.Fields != nil && len(ref.Fields.Items) == 1 {
			if s, ok := ref.Fields.Items[0].(*nodes.String); ok {
				switch s.Str {
				case "minvalue":
					prd = &analyze.PartitionRangeDatum{Kind: analyze.RangeDatumMinValue, Loc: ref.Loc.Start}
				case "maxvalue":
					prd = &analyze.PartitionRangeDatum{Kind: analyze.RangeDatumMaxValue, Loc: ref.Loc.Start}
				}
			}
		}
		if prd == nil {
			att := p.attrs[p.key.Attrs[i]-1]
			c, err := x.Analyzer().CookPartitionBound(ctx, x.SQL, raw, att.TypeID, att.TypMod, att.Collation, att.Name)
			if err != nil {
				return nil, err
			}
			if c.IsNull {
				return nil, pgerr.New(pgerr.InvalidObjectDefinition, "cannot specify NULL in range bound")
			}
			prd = &analyze.PartitionRangeDatum{Kind: analyze.RangeDatumValue, Value: c, Loc: c.Loc}
		}
		out = append(out, prd)
	}
	kind := analyze.RangeDatumValue
	for _, prd := range out {
		if kind == prd.Kind {
			continue
		}
		if kind == analyze.RangeDatumValue {
			kind = prd.Kind
			continue
		}
		what := "MAXVALUE"
		if kind == analyze.RangeDatumMinValue {
			what = "MINVALUE"
		}
		pe := pgerr.New(pgerr.DatatypeMismatch, "every bound following %s must also be %s", what, what)
		pe.Position = x.position(prd.Loc)
		return nil, pe
	}
	return out, nil
}

// rangeBound is a PartitionRangeBound (partbounds.c): the datums of one lower or upper bound of a partition.
type rangeBound struct {
	datums []*analyze.PartitionRangeDatum
	lower  bool
	part   *catalog.Class // the partition, for the bounds that are upper ones
}

// rangeCmp is partition_rbound_cmp (partbounds.c:3488): whether the bound a is less than, equal to or greater than b,
// as 0 or a number whose sign says which and whose absolute value is the 1-based number of the first column that
// differs. A bound that is an upper one is less than a lower one of the same values.
func rangeCmp(cmps []func(a, b *analyze.Const) (int, error), a, b *rangeBound) (int, error) {
	colnum, cmpval := 0, 0
	for i := range cmps {
		colnum++
		ka, kb := a.datums[i].Kind, b.datums[i].Kind
		if ka < kb {
			return -colnum, nil
		}
		if ka > kb {
			return colnum, nil
		}
		if ka != analyze.RangeDatumValue {
			break
		}
		var err error
		if cmpval, err = cmps[i](a.datums[i].Value, b.datums[i].Value); err != nil {
			return 0, err
		}
		if cmpval != 0 {
			break
		}
	}
	if cmpval == 0 && a.lower != b.lower {
		if a.lower {
			cmpval = 1
		} else {
			cmpval = -1
		}
	}
	switch {
	case cmpval == 0:
		return 0, nil
	case cmpval < 0:
		return -colnum, nil
	}
	return colnum, nil
}

// rangeDatumsString is get_range_partbound_string (ruleutils.c): a bound as the DETAIL of an error prints it.
func rangeDatumsString(ctx context.Context, x *Ctx, datums []*analyze.PartitionRangeDatum) (string, error) {
	return (&Deparser{Cat: x.Tx.Snapshot, Path: x.Path, Env: x.env()}).RangeBoundString(ctx, datums)
}

// checkNewRangeBound is the RANGE case of check_new_partition_bound (partbounds.c:3097) for a partition that is not the
// default one: the range must not be empty, and must not overlap one of the partitions that p has.
func checkNewRangeBound(ctx context.Context, x *Ctx, name string, p *partParent, bound *analyze.PartitionBoundSpec) error {
	cmps := make([]func(a, b *analyze.Const) (int, error), len(p.key.Attrs))
	for i, num := range p.key.Attrs {
		t, ok, err := x.Tx.Codec(ctx, p.attrs[num-1].TypeID)
		if err != nil {
			return err
		}
		if !ok {
			return pgerr.New(pgerr.InternalError, "no comparison for the type of the partition key of relation %d", p.cl.OID)
		}
		if cmps[i], err = analyze.BoundComparer(t); err != nil {
			return err
		}
	}
	lower := &rangeBound{datums: bound.LowerDatums, lower: true}
	upper := &rangeBound{datums: bound.UpperDatums}
	cmpval, err := rangeCmp(cmps, lower, upper)
	if err != nil {
		return err
	}
	if cmpval > 0 {
		ls, err := rangeDatumsString(ctx, x, bound.LowerDatums)
		if err != nil {
			return err
		}
		us, err := rangeDatumsString(ctx, x, bound.UpperDatums)
		if err != nil {
			return err
		}
		pe := pgerr.New(pgerr.InvalidObjectDefinition, `empty range bound specified for partition "%s"`, name)
		pe.Detail = "Specified lower bound " + ls + " is greater than or equal to upper bound " + us + "."
		pe.Position = x.position(bound.LowerDatums[cmpval-1].Loc)
		return pe
	}

	parts, err := x.Tx.PartitionsOf(ctx, p.cl.OID)
	if err != nil {
		return err
	}
	// create_range_bounds (partbounds.c:677): the bounds of the partitions in order, each value once, an upper bound
	// where an upper and a lower one are equal, so that a lower bound is a gap.
	var all []*rangeBound
	for _, other := range parts {
		ob, err := analyze.PartitionBound(other)
		if err != nil {
			return err
		}
		if ob.IsDefault {
			continue
		}
		all = append(all, &rangeBound{datums: ob.LowerDatums, lower: true}, &rangeBound{datums: ob.UpperDatums, part: other})
	}
	var sortErr error
	slices.SortFunc(all, func(a, b *rangeBound) int {
		c, err := rangeCmp(cmps, a, b)
		if err != nil {
			sortErr = err
		}
		return c
	})
	if sortErr != nil {
		return sortErr
	}
	var bounds []*rangeBound
	for _, cur := range all {
		if len(bounds) > 0 && sameDatums(cmps, bounds[len(bounds)-1], cur, &sortErr) {
			continue
		}
		bounds = append(bounds, cur)
	}
	if sortErr != nil {
		return sortErr
	}
	if len(bounds) == 0 {
		return nil
	}

	// partition_range_bsearch (partbounds.c:3653), with its cmpval of the last comparison.
	lo, hi := -1, len(bounds)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if cmpval, err = rangeCmp(cmps, bounds[mid], lower); err != nil {
			return err
		}
		if cmpval <= 0 {
			lo = mid
			if cmpval == 0 {
				break
			}
		} else {
			hi = mid - 1
		}
	}
	// indexes[i] is a partition for an upper bound, -1 for a lower one, and the extra element at the end -1.
	partAt := func(i int) *catalog.Class {
		if i >= len(bounds) {
			return nil
		}
		return bounds[i].part
	}
	var with *catalog.Class
	var at *analyze.PartitionRangeDatum
	if partAt(lo+1) == nil {
		// In a gap: the new upper bound must not pass the lower bound of the next partition.
		if lo+1 < len(bounds) {
			c, err := rangeCmp(cmps, bounds[lo+1], upper)
			if err != nil {
				return err
			}
			if c < 0 {
				at, with = bound.UpperDatums[-c-1], partAt(lo+2)
			}
		}
	} else {
		// The new lower bound is inside the partition whose upper bound is next.
		if cmpval == 0 {
			at = bound.LowerDatums[0]
		} else {
			if cmpval < 0 {
				cmpval = -cmpval
			}
			at = bound.LowerDatums[cmpval-1]
		}
		with = partAt(lo + 1)
	}
	if with != nil {
		pe := pgerr.New(pgerr.InvalidObjectDefinition, `partition "%s" would overlap partition "%s"`, name, with.Name)
		pe.Position = x.position(at.Loc)
		return pe
	}
	return nil
}

// sameDatums reports that the bounds a and b have the same kinds and values, as create_range_bounds (partbounds.c:754)
// takes two bounds to be one, whether lower or upper; a comparison error is left in *errp.
func sameDatums(cmps []func(a, b *analyze.Const) (int, error), a, b *rangeBound, errp *error) bool {
	for i := range cmps {
		ka, kb := a.datums[i].Kind, b.datums[i].Kind
		if ka != kb {
			return false
		}
		if ka != analyze.RangeDatumValue {
			return true
		}
		c, err := cmps[i](a.datums[i].Value, b.datums[i].Value)
		if err != nil {
			*errp = err
			return false
		}
		if c != 0 {
			return false
		}
	}
	return true
}

// rangeBound writes the bound datums as get_range_partbound_string (ruleutils.c:13803) does: in parentheses, MINVALUE,
// MAXVALUE or the constant of each datum.
func (d *dp) rangeBound(datums []*analyze.PartitionRangeDatum) {
	d.w("(")
	for i, v := range datums {
		if i > 0 {
			d.w(", ")
		}
		switch v.Kind {
		case analyze.RangeDatumMinValue:
			d.w("MINVALUE")
		case analyze.RangeDatumMaxValue:
			d.w("MAXVALUE")
		default:
			d.constant(v.Value, -1)
		}
	}
	d.w(")")
}

// RangeBoundString is get_range_partbound_string for the datums of one bound.
func (p *Deparser) RangeBoundString(ctx context.Context, datums []*analyze.PartitionRangeDatum) (string, error) {
	return p.run(ctx, 0, func(d *dp) { d.rangeBound(datums) })
}
