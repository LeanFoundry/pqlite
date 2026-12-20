package ddl

import (
	"slices"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// transformIndexConstraints is transformIndexConstraints (parse_utilcmd.c:2253): the index of each
// UNIQUE and PRIMARY KEY constraint, the one of the primary key first, without those that repeat an
// earlier one. A repeat makes the earlier one unique and gives it the name that it has not got yet.
func transformIndexConstraints(x *Ctx, relname string, ixcons []*nodes.Constraint, cols []*column, nns *[]*notNullCon) ([]*indexDef, error) {
	var all []*indexDef
	var pkey *indexDef
	for _, con := range ixcons {
		d, err := transformIndexConstraint(x, relname, con, cols, nns, pkey != nil)
		if err != nil {
			return nil, err
		}
		if d.primary {
			pkey = d
		}
		all = append(all, d)
	}
	var final []*indexDef
	if pkey != nil {
		final = append(final, pkey)
	}
	for _, d := range all {
		if d == pkey {
			continue
		}
		keep := true
		for _, prior := range final {
			if sameIndexElems(d.params, prior.params) && sameIndexElems(d.includes, prior.includes) && d.am == prior.am &&
				d.nullsNotDistinct == prior.nullsNotDistinct && d.deferrable == prior.deferrable && d.initdeferred == prior.initdeferred {
				prior.unique = prior.unique || d.unique
				if prior.name == "" {
					prior.name = d.name
				}
				keep = false
				break
			}
		}
		if keep {
			final = append(final, d)
		}
	}
	return final, nil
}

func sameIndexElems(a, b []*nodes.IndexElem) bool {
	return slices.EqualFunc(a, b, func(a, b *nodes.IndexElem) bool { return a.Name == b.Name })
}

// transformIndexConstraint is transformIndexConstraint (parse_utilcmd.c:2352) for a UNIQUE or PRIMARY
// KEY constraint of CREATE TABLE: its keys must be columns of the table or system columns, none twice,
// and those of a primary key are NOT NULL, with a not-null constraint of their own if they have not
// one. The errors are positioned at the constraint.
func transformIndexConstraint(x *Ctx, relname string, con *nodes.Constraint, cols []*column, nns *[]*notNullCon, havePkey bool) (*indexDef, error) {
	at := func(err error) error {
		if pe, ok := err.(*pgerr.Error); ok {
			pe.Position = x.position(con.Loc.Start)
		}
		return err
	}
	if con.WithoutOverlaps {
		return nil, notYetPlural("WITHOUT OVERLAPS constraints")
	}
	primary := con.Contype == nodes.CONSTR_PRIMARY
	if primary && havePkey {
		return nil, at(pgerr.New(pgerr.InvalidTableDefinition, `multiple primary keys for table "%s" are not allowed`, relname))
	}
	d := &indexDef{name: con.Conname, am: con.AccessMethod, tablespace: con.Indexspace, storageParams: con.Options != nil,
		unique: true, primary: primary, nullsNotDistinct: con.NullsNotDistinct, isconstraint: true, deferrable: con.Deferrable, initdeferred: con.Initdeferred}
	if d.am == "" {
		d.am = "btree"
	}
	if con.Keys != nil {
		for _, it := range con.Keys.Items {
			key := it.(*nodes.String).Str
			if i := slices.IndexFunc(cols, func(c *column) bool { return c.name == key }); i >= 0 {
				c := cols[i]
				if primary {
					if c.notNull {
						for _, nn := range *nns {
							if nn.col == key {
								if nn.noInherit {
									return nil, pgerr.New(pgerr.SyntaxError, `conflicting NO INHERIT declaration for not-null constraint on column "%s"`, key)
								}
								break
							}
						}
					} else {
						c.notNull = true
						*nns = append(*nns, &notNullCon{col: key})
					}
				}
			} else if !slices.ContainsFunc(systemColumns, func(s sysColumn) bool { return s.name == key }) {
				return nil, at(pgerr.New(pgerr.UndefinedColumn, `column "%s" named in key does not exist`, key))
			}
			if slices.ContainsFunc(d.params, func(p *nodes.IndexElem) bool { return p.Name == key }) {
				what := "unique constraint"
				if primary {
					what = "primary key constraint"
				}
				return nil, at(pgerr.New(pgerr.DuplicateColumn, `column "%s" appears twice in %s`, key, what))
			}
			d.params = append(d.params, &nodes.IndexElem{Name: key})
		}
	}
	if con.Including != nil {
		for _, it := range con.Including.Items {
			key := it.(*nodes.String).Str
			if !slices.ContainsFunc(cols, func(c *column) bool { return c.name == key }) &&
				!slices.ContainsFunc(systemColumns, func(s sysColumn) bool { return s.name == key }) {
				return nil, at(pgerr.New(pgerr.UndefinedColumn, `column "%s" named in key does not exist`, key))
			}
			d.includes = append(d.includes, &nodes.IndexElem{Name: key})
		}
	}
	d.exprs = make([]analyze.Expr, len(d.params))
	return d, nil
}
