package session

import (
	"context"
	"strconv"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/ddl"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/wire"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// execCreateTableAs is ExecCreateTableAs (createas.c:222) for CREATE TABLE AS and SELECT INTO: the query is analyzed,
// the relation is looked for, the table is made with the type, typmod and collation of each column of the query (the
// path of CREATE TABLE) and the rows of the query, the analyzed one, go into it as INSERT ... SELECT does. The tag is
// SELECT n for the rows; WITH NO DATA, which runs no query, and a table that IF NOT EXISTS found are CREATE TABLE AS.
// EXECUTE as the query and a materialized view are not supported yet, and so is a column that is a whole row.
func (s *Session) execCreateTableAs(ctx context.Context, st stmt, single bool, w wire.Results) (string, error) {
	n, sel, err := ctasOf(st.node)
	if err != nil {
		return "", err
	}
	st.node = n
	var params []pgtypes.Datum
	var types []uint32
	var hook func([]string, int, analyze.Expr) (analyze.Expr, error)
	if s.running != nil { // the portal of the extended protocol that runs the statement
		params, types = s.running.params, s.running.stmt.types
	}
	if c := s.plCTAS; c != nil { // a statement of a function: its variables are parameters
		params, types, hook = c.params, c.types, c.hook
	}
	var q *analyze.Query
	var rel *nodes.RangeVar
	skipped := false
	_, err = s.withDDL(ctx, st, single, w, func(x *ddl.Ctx) (string, error) {
		var err error
		a := x.Analyzer()
		a.ParamTypes, a.ColumnRefHook = types, hook
		if q, err = a.Statement(ctx, st.sql, sel); err != nil {
			return "", err
		}
		// FOR UPDATE/SHARE is checked by the analysis; the writer that makes the table holds every row.
		q.RowMarks = nil
		// A WITH item that modifies data would have to move from the query to the INSERT that fills the table.
		if q.HasModifyingCTE {
			return "", pgerr.Unsupported("a WITH query that modifies data in CREATE TABLE AS")
		}
		if rel, skipped, err = ddl.CreateTableAsRelExists(ctx, x, n.Into.Rel, n.IfNotExists); err != nil || skipped {
			return "", err
		}
		// A query that runs is planned first, and its columns are those of the plan (createas.c:323): folding can
		// change a type modifier. WITH NO DATA takes them from the query as analyzed (create_ctas_nodata).
		if !n.Into.SkipData {
			if err = a.FoldQuery(ctx, q); err != nil {
				return "", err
			}
		}
		cols, err := (&rewrite.Rewriter{Cat: s.ctx.Snapshot}).Columns(ctx, q)
		if err != nil {
			return "", err
		}
		var names []nodes.Node
		if n.Into.ColNames != nil {
			names = n.Into.ColNames.Items
		}
		create := &nodes.CreateStmt{Relation: rel, TableElts: &nodes.List{}, Options: n.Into.Options, OnCommit: n.Into.OnCommit,
			Tablespacename: n.Into.TableSpaceName, AccessMethod: n.Into.AccessMethod, Loc: nodes.NoLoc()}
		for i, c := range cols {
			name := c.Name
			if i < len(names) {
				name = names[i].(*nodes.String).Str
			}
			if c.Row && c.Type == pgoid.RECORDOID {
				return "", pgerr.New(pgerr.InvalidTableDefinition, `column "%s" has pseudo-type record`, name)
			}
			if c.Row {
				return "", errUnsupported
			}
			t, err := x.Tx.Type(ctx, c.Type)
			if err != nil {
				return "", err
			}
			if c.Coll == 0 && t != nil && t.Collation != 0 {
				e := pgerr.New(pgerr.IndeterminateCollation, `no collation was derived for column "%s" with collatable type %s`, name, t.Name)
				e.Hint = "Use the COLLATE clause to set the collation explicitly."
				return "", e
			}
			create.TableElts.Items = append(create.TableElts.Items, &nodes.ColumnDef{Colname: name, CollOid: nodes.Oid(c.Coll),
				TypeName: &nodes.TypeName{TypeOid: nodes.Oid(c.Type), Typemod: c.TypMod, Loc: nodes.NoLoc()}, Loc: nodes.NoLoc()})
		}
		if len(names) > len(cols) {
			return "", pgerr.New(pgerr.SyntaxError, "too many column names were specified")
		}
		return ddl.Exec(ctx, x, create)
	})
	if err != nil {
		return "", err
	}
	if skipped || n.Into.SkipData {
		return ddl.CommandTag(n), nil
	}
	// The table exists now, and the query must not be analyzed again: it could name the new table.
	ins := &nodes.InsertStmt{Relation: rel, SelectStmt: sel, Loc: nodes.NoLoc()}
	var tag string
	err = s.withSnapshot(ctx, func(x *stmtEnv) error {
		x.a.ParamTypes = types
		iq, err := x.a.InsertSelectQuery(ctx, st.sql, ins, q)
		if err != nil {
			return err
		}
		plan, err := s.planQuery(ctx, x, ins, iq)
		if err != nil {
			return err
		}
		tag, err = s.runPlan(ctx, x.conn, x.fctx, plan, params, nil, w)
		return err
	})
	if err != nil {
		s.flushNotices(w) // the warnings of an analysis that failed after them
		return "", err
	}
	return "SELECT " + strconv.FormatInt(rowsOfTag(tag), 10), nil
}

// plCTAS is what a CREATE TABLE AS in a function takes from it: the types and values of its parameters, the variables
// of the function and the values of USING among them, and the hook that makes a name of a variable a parameter.
type plCTAS struct {
	types  []uint32
	params []pgtypes.Datum
	hook   func([]string, int, analyze.Expr) (analyze.Expr, error)
}

// ctasOf is the CREATE TABLE AS that node is, or that SELECT ... INTO is (transformOptionalSelectInto, analyze.c:263:
// the INTO clause is taken out of the query), and its query. A query that is not a SELECT, VALUES or set operation, and
// a materialized view, are not supported yet.
func ctasOf(node nodes.Node) (*nodes.CreateTableAsStmt, *nodes.SelectStmt, error) {
	n, ok := node.(*nodes.CreateTableAsStmt)
	if !ok {
		sel := *node.(*nodes.SelectStmt)
		n = &nodes.CreateTableAsStmt{Query: &sel, Into: sel.IntoClause, Objtype: nodes.OBJECT_TABLE, IsSelectInto: true}
		sel.IntoClause = nil
	}
	sel, ok := n.Query.(*nodes.SelectStmt)
	if n.Objtype == nodes.OBJECT_MATVIEW {
		return nil, nil, unsupportedStmt(n)
	}
	if !ok || n.Objtype != nodes.OBJECT_TABLE {
		return nil, nil, errUnsupported
	}
	return n, sel, nil
}

// analyzeCTAS is the parse analysis of the query of a CREATE TABLE AS or SELECT INTO with variable parameters
// (transformCreateTableAsStmt, analyze.c:3184, under pg_analyze_and_rewrite_varparams): it puts the resolved parameter
// types in p. The statement has no result columns.
func (s *Session) analyzeCTAS(ctx context.Context, st stmt, p *prepared) error {
	_, sel, err := ctasOf(st.node)
	if err != nil {
		return err
	}
	q := &prepared{types: p.types}
	if err := s.analyzeQuery(ctx, stmt{st.sql, st.idx, sel}, q); err != nil {
		return err
	}
	p.types = q.types
	return nil
}

// rowsOfTag is the count that ends a command tag.
func rowsOfTag(tag string) int64 {
	n, _ := strconv.ParseInt(tag[strings.LastIndexByte(tag, ' ')+1:], 10, 64)
	return n
}
