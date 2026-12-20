package ddl

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// This file has the part of the "Key (...)=(...)" description that the errors of ALTER TABLE need: the
// unique index that cannot be built and the foreign key that the rows break. WP2.6 builds the whole
// formatter, for INSERT and UPDATE, and these two functions are what it can share.

// KeyValue is a value of a key in the output form of its type under the session settings env (nil for the
// defaults), or "null" (BuildIndexValueDescription, genam.c:241).
func KeyValue(env *pgtypes.Env, typ uint32, v driver.Value) string {
	if v == nil {
		return "null"
	}
	if t, ok, _ := pgtypes.Resolve(typ, env); ok {
		if s, err := t.Out(v, env); err == nil {
			return s
		}
	}
	return fmt.Sprint(v)
}

// KeyDescription is "(a, b)=(1, 2)", the key of the columns names, whose values vals are of the types types.
func KeyDescription(env *pgtypes.Env, names []string, types []uint32, vals []driver.Value) string {
	out := make([]string, len(vals))
	for i, v := range vals {
		out[i] = KeyValue(env, types[i], v)
	}
	return "(" + strings.Join(names, ", ") + ")=(" + strings.Join(out, ", ") + ")"
}

// env is the settings that the output functions read, nil without a function context.
func (x *Ctx) env() *pgtypes.Env {
	if x.Fn == nil {
		return nil
	}
	return x.Fn.Env
}

// buildIndex makes the SQLite indexes of the index relation relid. A unique index over rows that repeat
// a key is 23505 with PostgreSQL's message (tuplesortvariants.c:1708) and the first key that repeats.
func buildIndex(ctx context.Context, x *Ctx, relid uint32) error {
	stmts, err := PhysIndexDDL(ctx, x.Tx.Snapshot, relid)
	if err != nil {
		return err
	}
	for _, s := range stmts {
		if _, err := x.Conn.Exec(ctx, s); err != nil {
			var pe *pgerr.Error
			if errors.As(err, &pe) && pe.Code == pgerr.UniqueViolation {
				return duplicateKeyError(ctx, x, relid, err)
			}
			return err
		}
	}
	return nil
}

// duplicateKeyError is the error of the unique index relid that SQLite could not build, cause: the first
// key, in the order of the index with NULLs last, that two rows have. A key with a NULL is no repeat
// unless the index is NULLS NOT DISTINCT. If no key repeats, which SQLite and PostgreSQL see differently,
// it is cause.
func duplicateKeyError(ctx context.Context, x *Ctx, relid uint32, cause error) error {
	cl, err := x.Tx.Class(ctx, relid)
	if err != nil || cl == nil {
		return cause
	}
	ix, err := x.Tx.Index(ctx, relid)
	if err != nil || ix == nil {
		return cause
	}
	tbl, err := x.Tx.Class(ctx, ix.RelID)
	if err != nil || tbl == nil {
		return cause
	}
	attrs, err := x.Tx.Attributes(ctx, relid)
	if err != nil {
		return cause
	}
	keys, pred, err := PhysIndexKeys(ctx, x.Tx.Snapshot, ix, tbl)
	if err != nil {
		return cause
	}
	names, err := IndexColumnsDef(ctx, x.Tx.Snapshot, ix, x.env(), x.Path)
	if err != nil {
		return cause
	}
	var terms, vals, order, nonnull []string
	var types []uint32
	for i, k := range keys {
		t := k.Cmp
		if k.Expr && k.RTrim {
			t += " COLLATE RTRIM"
		}
		terms = append(terms, t)
		vals = append(vals, k.SQL)
		order = append(order, t+" NULLS LAST")
		nonnull = append(nonnull, t+" IS NOT NULL")
		if i < len(attrs) {
			types = append(types, attrs[i].TypeID)
		}
	}
	// The values are those of the first row of each group, which min(rowid) selects among the bare columns.
	sql := `SELECT ` + strings.Join(vals, ", ") + `, min(rowid) FROM ` + catalog.PhysTable(tbl) + pred + ` GROUP BY ` + strings.Join(terms, ", ") + ` HAVING count(*) > 1`
	if !ix.NullsNotDistinct {
		sql += ` AND ` + strings.Join(nonnull, " AND ")
	}
	rows, err := rawRows(ctx, x, len(keys)+1, sql+` ORDER BY `+strings.Join(order, ", ")+` LIMIT 1`)
	if err != nil || len(rows) == 0 || len(types) != len(keys) {
		return cause
	}
	pe := pgerr.New(pgerr.UniqueViolation, `could not create unique index "%s"`, cl.Name)
	pe.Detail = "Key " + KeyDescription(x.env(), names, types, rows[0][:len(keys)]) + " is duplicated."
	return pe
}

// foreignKeyViolation is the first row of the table child whose key, the columns fk, is not in the table
// parent, whose columns are pk, which ri_ReportViolation (ri_triggers.c:2705) reports as 23503 with the
// constraint's name con. A key with a NULL, which MATCH SIMPLE does not check, is no violation. A nil
// error is no violation.
func foreignKeyViolation(ctx context.Context, x *Ctx, child *catalog.Class, fk []*catalog.Attribute, parent *catalog.Class, pk []*catalog.Attribute, con string) error {
	var sel, nonnull, join []string
	var names []string
	var types []uint32
	for i, a := range fk {
		c := "c." + catalog.PhysColumn(child, a)
		sel = append(sel, c)
		nonnull = append(nonnull, c+" IS NOT NULL")
		join = append(join, "p."+catalog.PhysColumn(parent, pk[i])+" = "+c)
		names = append(names, a.Name)
		types = append(types, a.TypeID)
	}
	rows, err := rawRows(ctx, x, len(fk), `SELECT `+strings.Join(sel, ", ")+` FROM `+catalog.PhysTable(child)+` AS c WHERE `+strings.Join(nonnull, " AND ")+
		` AND NOT EXISTS (SELECT 1 FROM `+catalog.PhysTable(parent)+` AS p WHERE `+strings.Join(join, " AND ")+`) LIMIT 1`)
	if err != nil || len(rows) == 0 {
		return err
	}
	pe := ForeignKeyError(x.env(), child.Name, parent.Name, con, names, types, rows[0])
	pe.Constraint = con
	return inTable(ctx, x, child, pe)
}

// ForeignKeyError is the error of a row of the table child whose key, the columns names of the types types and
// the values vals, the table parent does not have: ri_ReportViolation on the foreign key side (ri_triggers.c:2828-2832),
// 23503 with the key as the output functions of the session settings env print it.
func ForeignKeyError(env *pgtypes.Env, child, parent, con string, names []string, types []uint32, vals []driver.Value) *pgerr.Error {
	pe := pgerr.New(pgerr.ForeignKeyViolation, `insert or update on table "%s" violates foreign key constraint "%s"`, child, con)
	pe.Detail = "Key " + KeyDescription(env, names, types, vals) + fmt.Sprintf(` is not present in table "%s".`, parent)
	return pe
}
