package ddl

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// The options of a LIKE clause (TableLikeOption, parsenodes.h:781) that pqlite acts on. COMPRESSION and STATISTICS have
// nothing to copy: a column has no compression method, and there are no extended statistics objects.
const (
	likeComments    = 1 << 0
	likeConstraints = 1 << 2
	likeDefaults    = 1 << 3
	likeGenerated   = 1 << 4
	likeIdentity    = 1 << 5
	likeIndexes     = 1 << 6
	likeStorage     = 1 << 8
)

// likeCheck is a CHECK constraint that LIKE ... INCLUDING CONSTRAINTS copies, cooked for the columns of the new table.
type likeCheck struct {
	name      string
	expr      analyze.Expr
	enforced  bool
	noInherit bool
}

// likeComment is a comment that LIKE ... INCLUDING COMMENTS copies onto the new table: onto its column attnum, or onto its
// constraint of that name.
type likeComment struct {
	attnum     int16
	constraint string
	text       string
}

// likeCopies is what the LIKE clauses of a CREATE TABLE copy that needs the new table to be there: the work of
// expandTableLikeClause (parse_utilcmd.c:1347) and of the comments that transformTableLikeClause (parse_utilcmd.c:1121)
// leaves for after it.
type likeCopies struct {
	checks   []*likeCheck
	indexes  []*indexDef
	comments []likeComment
}

// transformTableLike is transformTableLikeClause (parse_utilcmd.c:1121) and, as the new table's columns are known at
// once, the part of expandTableLikeClause that needs their numbers: the columns of the source in the place of the clause,
// its not-null constraints, and, as the options say, the defaults, CHECKs, indexes and comments. The checks that
// PostgreSQL makes for the privileges of the user are not: every role of pqlite owns everything.
func transformTableLike(ctx context.Context, x *Ctx, rv *nodes.RangeVar, nsp uint32, el *nodes.TableLikeClause, cols *[]*column, nns *[]*notNullCon, like *likeCopies) error {
	at := func(err error) error {
		if pe, ok := err.(*pgerr.Error); ok && pe.Position == 0 {
			pe.Position = x.position(el.Relation.Loc.Start)
		}
		return err
	}
	src, err := openRelation(ctx, x, el.Relation)
	if err != nil {
		return at(err)
	}
	switch src.Kind {
	case 'r', 'p', 'v', 'c':
	default:
		pe := pgerr.New(pgerr.WrongObjectType, `relation "%s" is invalid in LIKE clause`, src.Name)
		pe.Detail = "This operation is not supported for " + relkindNouns[src.Kind] + "."
		return at(pe)
	}
	opts := el.Options
	attrs, err := x.Tx.Attributes(ctx, src.OID)
	if err != nil {
		return err
	}

	// The columns, which take the places of the clause in the new table. The copy has no array bounds, so no
	// attndims (makeColumnDef, makefuncs.c:508).
	attmap := map[int16]int16{} // the number of a column of the source, and of the copy
	var comments []likeComment
	for _, a := range attrs {
		if a.IsDropped || a.Num <= 0 {
			continue
		}
		typ, err := x.Tx.Type(ctx, a.TypeID)
		if err != nil {
			return err
		}
		if typ == nil {
			return pgerr.New(pgerr.InternalError, "cache lookup failed for type %d", a.TypeID)
		}
		c := &column{name: a.Name, typ: typ, typmod: a.TypMod, coll: a.Collation}
		// Although the generation expression is copied later, the column is marked as generated now.
		if a.HasDef && a.Generated != 0 && opts&likeGenerated != 0 {
			c.gen = &nodes.Constraint{Contype: nodes.CONSTR_GENERATED, GeneratedKind: 's', Loc: nodes.NoLoc()}
		}
		if a.Identity != 0 && opts&likeIdentity != 0 {
			if err := copyIdentity(ctx, x, rv, nsp, src, a, c); err != nil {
				return err
			}
		}
		if opts&likeStorage != 0 {
			c.storage = a.Storage
		}
		*cols = append(*cols, c)
		attmap[a.Num] = int16(len(*cols))
		if opts&likeComments != 0 {
			text, ok, err := x.Tx.Description(ctx, src.OID, relationRelationID, int32(a.Num))
			if err != nil {
				return err
			}
			if ok {
				comments = append(comments, likeComment{attnum: int16(len(*cols)), text: text})
			}
		}
	}
	like.comments = append(like.comments, comments...)

	cons, err := x.Tx.ConstraintsOf(ctx, src.OID)
	if err != nil {
		return err
	}
	// The not-null constraints are copied whatever the options, with their names.
	for _, con := range cons {
		if con.Type != 'n' {
			continue
		}
		a := attrByNum(attrs, con.Key[0])
		*nns = append(*nns, &notNullCon{col: a.Name, name: con.Name, noInherit: con.NoInherit})
		if err := copyConstraintComment(ctx, x, opts, con, &like.comments); err != nil {
			return err
		}
	}

	// The defaults and generation expressions, which refer to the columns of the new table.
	for _, a := range attrs {
		if a.IsDropped || !a.HasDef || a.Num <= 0 {
			continue
		}
		if a.Generated != 0 && opts&likeGenerated == 0 || a.Generated == 0 && opts&likeDefaults == 0 {
			continue
		}
		def, err := x.Tx.AttrDef(ctx, src.OID, a.Num)
		if err != nil {
			return err
		}
		if def == nil {
			return pgerr.New(pgerr.InternalError, `default expression not found for attribute %d of relation "%s"`, a.Num, src.Name)
		}
		e, err := storedExpr(def.Bin)
		if err != nil {
			return err
		}
		if err := mapVariableAttnos(e, attmap, fmt.Sprintf(`Generation expression for column "%s" contains a whole-row reference to table "%s".`, a.Name, src.Name)); err != nil {
			return err
		}
		(*cols)[attmap[a.Num]-1].cooked = e
	}

	if opts&likeConstraints != 0 {
		// The CHECKs of a relation are in the order of their names (CheckConstraintFetch, relcache.c:4605).
		var checks []*catalog.Constraint
		for _, con := range cons {
			if con.Type == 'c' {
				checks = append(checks, con)
			}
		}
		slices.SortFunc(checks, func(a, b *catalog.Constraint) int { return strings.Compare(a.Name, b.Name) })
		for _, con := range checks {
			e, err := storedExpr(con.Bin)
			if err != nil {
				return err
			}
			if err := mapVariableAttnos(e, attmap, fmt.Sprintf(`Constraint "%s" contains a whole-row reference to table "%s".`, con.Name, src.Name)); err != nil {
				return err
			}
			like.checks = append(like.checks, &likeCheck{name: con.Name, expr: e, enforced: con.Enforced, noInherit: con.NoInherit})
			if err := copyConstraintComment(ctx, x, opts, con, &like.comments); err != nil {
				return err
			}
		}
	}

	if opts&likeIndexes != 0 && (src.Kind == 'r' || src.Kind == 'p') {
		idxs, err := x.Tx.IndexesOf(ctx, src.OID)
		if err != nil {
			return err
		}
		for _, ix := range idxs {
			d, err := cloneIndex(ctx, x, src, ix, attrs, attmap, cons, opts&likeComments != 0)
			if err != nil {
				return err
			}
			like.indexes = append(like.indexes, d)
		}
	}
	return nil
}

// copyIdentity makes the column c, the copy of the identity column a of src, an identity column with the options of its
// sequence: the part of transformTableLikeClause that calls sequence_options (sequence.c:1768) and generateSerialExtraStmts.
func copyIdentity(ctx context.Context, x *Ctx, rv *nodes.RangeVar, nsp uint32, src *catalog.Class, a *catalog.Attribute, c *column) error {
	seqID, err := x.Tx.IdentitySequence(ctx, src.OID, a.Num)
	if err != nil {
		return err
	}
	if seqID == 0 {
		return pgerr.New(pgerr.UndefinedObject, `no owned sequence found`)
	}
	seq, err := x.Tx.Sequence(ctx, seqID)
	if err != nil {
		return err
	}
	if seq == nil {
		return pgerr.New(pgerr.InternalError, "cache lookup failed for sequence %d", seqID)
	}
	opt := func(name string, v nodes.Node) nodes.Node {
		return &nodes.DefElem{Defname: name, Arg: v, Loc: nodes.NoLoc()}
	}
	num := func(v int64) nodes.Node { return &nodes.Integer{Ival: v} }
	options := &nodes.List{Items: []nodes.Node{opt("cache", num(seq.Cache)), opt("cycle", &nodes.Boolean{Boolval: seq.Cycle}),
		opt("increment", num(seq.Increment)), opt("maxvalue", num(seq.Max)), opt("minvalue", num(seq.Min)), opt("start", num(seq.Start))}}
	// The type of the sequence is left out, as generateSerialExtraStmts does for a copy (seqtypid is InvalidOid): bigint, with the limits of the source's.
	if c.serial, err = transformIdentity(ctx, x, rv.Relname, c.name, nsp, pgoid.INT8OID, options, rv.Relpersistence); err != nil {
		return err
	}
	c.identity = a.Identity
	return nil
}

// copyConstraintComment adds the comment on the constraint con of the source to comments, if the options ask for it and
// it has one.
func copyConstraintComment(ctx context.Context, x *Ctx, opts uint32, con *catalog.Constraint, comments *[]likeComment) error {
	if opts&likeComments == 0 {
		return nil
	}
	text, ok, err := x.Tx.Description(ctx, con.OID, constraintRelationID, 0)
	if err != nil || !ok {
		return err
	}
	*comments = append(*comments, likeComment{constraint: con.Name, text: text})
	return nil
}

// storedExpr reads the text of a pg_node_tree column that holds one expression.
func storedExpr(text string) (analyze.Expr, error) {
	n, err := analyze.UnmarshalNode(text)
	if err != nil {
		return nil, err
	}
	e, ok := n.(analyze.Expr)
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, "stored expression is a %T", n)
	}
	return e, nil
}

// mapVariableAttnos is map_variable_attnos (rewriteManip.c:1676) for the columns of one relation: the columns that e
// reads, which it changes in place, are numbered as attmap says. A whole-row reference has no number to change, and is
// refused with detail: the point of LIKE is that the row type of the new table may later diverge from the source's.
func mapVariableAttnos(e analyze.Expr, attmap map[int16]int16, detail string) error {
	wholeRow := false
	analyze.Walk(e, func(n analyze.Expr) bool {
		v, ok := n.(*analyze.Var)
		if !ok || v.LevelsUp != 0 {
			return true
		}
		switch {
		case v.Att == 0:
			wholeRow = true
		case v.Att > 0:
			v.Att = attmap[v.Att]
			if v.AttSyn > 0 {
				v.AttSyn = attmap[v.AttSyn]
			}
		}
		return true
	})
	if wholeRow {
		pe := pgerr.New(pgerr.FeatureNotSupported, "cannot convert whole-row table reference")
		pe.Detail = detail
		return pe
	}
	return nil
}

// cloneIndex is generateClonedIndexStmt (parse_utilcmd.c:1722): the definition of an index like ix, an index of src, on the
// new table, whose columns are numbered as attmap says. The new index is named by DefineIndex.
func cloneIndex(ctx context.Context, x *Ctx, src *catalog.Class, ix *catalog.Index, srcAttrs []*catalog.Attribute, attmap map[int16]int16, cons []*catalog.Constraint, comments bool) (*indexDef, error) {
	idx, err := x.Tx.Class(ctx, ix.IndexRelID)
	if err != nil {
		return nil, err
	}
	idxAttrs, err := x.Tx.Attributes(ctx, ix.IndexRelID)
	if err != nil {
		return nil, err
	}
	ams, err := rawRows(ctx, x, 1, `SELECT amname FROM pg_am WHERE oid = ?`, int64(idx.AM))
	if err != nil {
		return nil, err
	}
	if len(ams) == 0 {
		return nil, pgerr.New(pgerr.InternalError, "cache lookup failed for access method %d", idx.AM)
	}
	d := &indexDef{am: ams[0][0].(string), unique: ix.Unique, nullsNotDistinct: ix.NullsNotDistinct, primary: ix.Primary}
	if idx.Tablespace != 0 {
		ts, err := x.Tx.Tablespace(ctx, idx.Tablespace)
		if err != nil {
			return nil, err
		}
		d.tablespace = ts.Name
	}
	// An index that is a constraint is one again, with its deferrability.
	if ix.Primary || ix.Unique {
		for _, con := range cons {
			if con.IndID == ix.IndexRelID {
				d.isconstraint, d.deferrable, d.initdeferred = true, con.Deferrable, con.Deferred
			}
		}
	}
	whole := fmt.Sprintf(`Index "%s" contains a whole-row table reference.`, idx.Name)
	var exprs []analyze.Expr
	if ix.Exprs != "" {
		if exprs, err = storedExprs(ix.Exprs); err != nil {
			return nil, err
		}
	}
	am := indexAMs[idx.AM]
	for i := 0; i < int(ix.NAtts); i++ {
		key := i < int(ix.NKeyAtts)
		el := &nodes.IndexElem{}
		if a := attrByNum(idxAttrs, int16(i+1)); a != nil {
			el.Indexcolname = a.Name // the name that the source index gave the column
		}
		var expr analyze.Expr
		var typ uint32
		if att := ix.Key[i]; att != 0 {
			a := attrByNum(srcAttrs, att)
			el.Name, typ = a.Name, a.TypeID
		} else {
			if !key {
				return nil, pgerr.New(pgerr.FeatureNotSupported, "expressions are not supported in included columns")
			}
			expr, exprs = exprs[0], exprs[1:]
			if err := mapVariableAttnos(expr, attmap, whole); err != nil {
				return nil, err
			}
			typ = analyze.ExprType(expr)
		}
		if !key {
			d.includes = append(d.includes, el)
			continue
		}
		// The collation and the operator class are named if they are not the defaults of the type.
		t, err := x.Tx.Type(ctx, typ)
		if err != nil {
			return nil, err
		}
		if coll := ix.Collation[i]; coll != 0 && coll != t.Collation {
			co, err := x.Tx.Collation(ctx, coll)
			if err != nil {
				return nil, err
			}
			nsp, err := x.Tx.Namespace(ctx, co.Namespace)
			if err != nil {
				return nil, err
			}
			el.Collation = &nodes.List{Items: []nodes.Node{&nodes.String{Str: nsp.Name}, &nodes.String{Str: co.Name}}}
		}
		def, err := x.Analyzer().DefaultOpClass(ctx, typ, idx.AM)
		if err != nil {
			return nil, err
		}
		if def == nil || def.OID != ix.Class[i] {
			opc, err := x.Tx.Opclass(ctx, ix.Class[i])
			if err != nil {
				return nil, err
			}
			nsp, err := x.Tx.Namespace(ctx, opc.Namespace)
			if err != nil {
				return nil, err
			}
			el.Opclass = &nodes.List{Items: []nodes.Node{&nodes.String{Str: nsp.Name}, &nodes.String{Str: opc.Name}}}
		}
		// DESC and the NULLS option, which are copied only when they differ from the defaults, to make it more likely
		// that the index is recognized as equivalent to a constraint's.
		if opt := ix.Option[i]; am.order {
			if opt&indoptDesc != 0 {
				el.Ordering = nodes.SORTBY_DESC
				if opt&indoptNullsFirst == 0 {
					el.NullsOrdering = nodes.SORTBY_NULLS_LAST
				}
			} else if opt&indoptNullsFirst != 0 {
				el.NullsOrdering = nodes.SORTBY_NULLS_FIRST
			}
		}
		d.params = append(d.params, el)
		d.exprs = append(d.exprs, expr)
	}
	if ix.Pred != "" {
		if d.pred, err = storedExpr(ix.Pred); err != nil {
			return nil, err
		}
		if err := mapVariableAttnos(d.pred, attmap, whole); err != nil {
			return nil, err
		}
	}
	if comments {
		text, _, err := x.Tx.Description(ctx, ix.IndexRelID, relationRelationID, 0)
		if err != nil {
			return nil, err
		}
		d.comment = text
	}
	return d, nil
}

// storeLikeDefaults stores the defaults and generation expressions that the LIKE clauses copied, as the
// AT_CookedColumnDefault command of expandTableLikeClause does: they are cooked already.
func storeLikeDefaults(ctx context.Context, x *Ctx, cl *catalog.Class, cols []*column, atts []*catalog.Attribute) error {
	for i, c := range cols {
		if c.cooked == nil {
			continue
		}
		if err := insertDefault(ctx, x, cl, atts[i], c.cooked); err != nil {
			return err
		}
	}
	return nil
}

// storeLikeChecks stores the CHECK constraints that the LIKE clauses copied, with the names they had, as the
// AT_AddConstraint commands of expandTableLikeClause do. A new table has no rows, so they are valid unless not enforced.
func storeLikeChecks(ctx context.Context, x *Ctx, cl *catalog.Class, checks []*likeCheck) error {
	for _, c := range checks {
		con := &nodes.Constraint{Conname: c.name, IsEnforced: c.enforced, InitiallyValid: c.enforced, SkipValidation: true, IsNoInherit: c.noInherit}
		if _, err := storeCheck(ctx, x, cl, con, c.expr, nil); err != nil {
			return err
		}
	}
	return nil
}

// storeLikeComments stores the comments that the LIKE clauses copied.
func storeLikeComments(ctx context.Context, x *Ctx, relid uint32, comments []likeComment) error {
	for _, c := range comments {
		obj := catalog.ObjectAddress{ClassID: relationRelationID, ObjectID: relid, SubID: int32(c.attnum)}
		if c.constraint != "" {
			con, err := x.Tx.ConstraintByName(ctx, relid, c.constraint)
			if err != nil {
				return err
			}
			obj = catalog.ObjectAddress{ClassID: constraintRelationID, ObjectID: con.OID}
		}
		if err := setComment(ctx, x, obj, c.text); err != nil {
			return err
		}
	}
	return nil
}
