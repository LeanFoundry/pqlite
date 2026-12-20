package session

import (
	"context"
	"fmt"

	"github.com/LeanFoundry/pqlite/internal/ddl"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/wire"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// PREPARE, EXECUTE, DEALLOCATE and DISCARD. The statements that PREPARE makes are those of the extended
// protocol: one namespace, as PostgreSQL has one hash table of them (prepare.c:376).

// execPrepare is PrepareQuery (prepare.c:56): it analyses the query with the parameter types that the statement
// declares, and stores it under the name. The text kept is the query's own, cut out of the statement by its
// location, so that the statement runs as one that the extended protocol parsed.
func (s *Session) execPrepare(ctx context.Context, st stmt, n *nodes.PrepareStmt) (string, error) {
	if k, err := kindOf(n.Query); err != nil || k != kindQuery {
		return "", errUnsupported
	}
	loc := queryLoc(n.Query)
	p := &prepared{kind: kindQuery}
	if n.Argtypes != nil {
		err := s.withSnapshot(ctx, func(x *stmtEnv) error {
			for _, item := range n.Argtypes.Items {
				oid, _, err := x.a.TypeNameType(ctx, st.sql, item.(*nodes.TypeName))
				if err != nil {
					return err
				}
				p.types = append(p.types, oid)
			}
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	if err := s.analyzeQuery(ctx, stmt{st.sql, st.idx, n.Query}, p); err != nil {
		return "", err
	}
	if err := s.store(n.Name, st.sql[loc.Start:loc.End], p); err != nil {
		return "", err
	}
	return "PREPARE", nil
}

// queryLoc is the location of the query of PREPARE in the text of the statement.
func queryLoc(n nodes.Node) nodes.Loc {
	switch n := n.(type) {
	case *nodes.SelectStmt:
		return n.Loc
	case *nodes.InsertStmt:
		return n.Loc
	case *nodes.UpdateStmt:
		return n.Loc
	case *nodes.MergeStmt:
		return n.Loc
	}
	return n.(*nodes.DeleteStmt).Loc
}

// execExecute is ExecuteQuery (prepare.c:150): a statement that does not exist is 26000 (FetchPreparedStatement,
// prepare.c:452), and a call with the wrong number of arguments is the syntax error of EvaluateParams. The arguments are
// evaluated as constants, and the statement runs as a portal bound to those values does (runPortal), with its own tag.
// A statement that is not a query (SET, SHOW, DDL) is not supported yet.
func (s *Session) execExecute(ctx context.Context, st stmt, n *nodes.ExecuteStmt, w wire.Results) (string, error) {
	p, err := s.lookup(n.Name)
	if err != nil {
		return "", err
	}
	if p.kind != kindQuery {
		return "", errUnsupported
	}
	var args []nodes.Node
	if n.Params != nil {
		args = n.Params.Items
	}
	if len(args) != len(p.types) {
		e := pgerr.New(pgerr.SyntaxError, `wrong number of parameters for prepared statement "%s"`, n.Name)
		e.Detail = fmt.Sprintf("Expected %d parameters but got %d.", len(p.types), len(args))
		return "", e
	}
	run := func() (tag string, err error) {
		err = s.withSnapshot(ctx, func(x *stmtEnv) error {
			// The plan comes first only to learn whether it needs the writer: the arguments are evaluated once, on the
			// connection that runs the plan. An error of the plan is returned after those of the arguments, as in
			// PostgreSQL, which evaluates them first.
			plan, planErr := s.plan(ctx, x, stmt{sql: p.sql}, p.types)
			if planErr == nil && s.needsWriter(plan) && s.vars[txReadOnly].val != "on" {
				return errNeedWriter
			}
			params, err := s.evalParams(ctx, x, st, args, p.types)
			if err != nil {
				return err
			}
			if planErr != nil {
				return withoutPosition(planErr)
			}
			if err := checkResult(p, plan.Described); err != nil {
				return err
			}
			tag, err = s.runPlan(ctx, x.conn, x.fctx, plan, params, s.runningFormats(), w)
			return err
		})
		if err != nil && err != errNeedWriter {
			s.flushNotices(w) // the warnings of an analysis that failed after them
		}
		return tag, err
	}
	return s.runWithWriter(ctx, run)
}

// withoutPosition is err without the position that an analysis of the text of a prepared statement gave it: the text is
// not the one that the client sent, and PostgreSQL sends none.
func withoutPosition(err error) error {
	pe, ok := err.(*pgerr.Error)
	if !ok || pe.Position == 0 {
		return err
	}
	c := *pe
	c.Position = 0
	return &c
}

// evalParams is EvaluateParams (prepare.c:281) for the arguments args of EXECUTE, found in st: each is analyzed and
// coerced to the type of its parameter, and the expressions are evaluated, as one SELECT without a FROM, to the values
// that the statement runs with. An argument that writes (nextval) needs the writer, as a plan does.
func (s *Session) evalParams(ctx context.Context, x *stmtEnv, st stmt, args []nodes.Node, types []uint32) ([]pgtypes.Datum, error) {
	if len(args) == 0 {
		return nil, nil
	}
	x.a.ParamTypes = nil // the arguments are not in a statement that has parameters
	q, err := x.a.ExecuteParams(ctx, st.sql, args, types)
	if err != nil {
		return nil, err
	}
	if err := x.a.FoldQuery(ctx, q); err != nil {
		return nil, err
	}
	plan, err := (&rewrite.Rewriter{Cat: x.snap, Fold: x.a.Fold}).Query(ctx, q)
	if err != nil {
		return nil, err
	}
	if s.needsWriter(plan) && s.vars[txReadOnly].val != "on" {
		return nil, errNeedWriter
	}
	if plan.Writes {
		s.lockFresh = false // the writer holds the write of an argument: it cannot go back at the end of a register-mode statement
	}
	return exec.Row(&rewrite.ExecCtx{Ctx: ctx, Conn: x.conn, Fn: x.fctx}, plan)
}

// execDeallocate is DeallocateQuery (prepare.c:505).
func (s *Session) execDeallocate(n *nodes.DeallocateStmt) (string, error) {
	if n.IsAll {
		s.dropNamed()
		return "DEALLOCATE ALL", nil
	}
	p, err := s.lookup(n.Name)
	if err != nil {
		return "", err
	}
	s.drop(p)
	delete(s.stmts, nameKey(n.Name))
	return "DEALLOCATE", nil
}

// execDiscard is DiscardCommand (discard.c:31). The plans of a prepared statement are made again at each
// EXECUTE (D2) and the plan cache is shared, so DISCARD PLANS has nothing to reset. DISCARD ALL closes the cursors
// (PortalHashTableDeleteAll, discard.c:63) and does not close the portals of the protocol, which the transaction that
// ends right after it does.
func (s *Session) execDiscard(ctx context.Context, st stmt, n *nodes.DiscardStmt, single bool, w wire.Results) (string, error) {
	switch n.Target {
	case nodes.DISCARD_ALL:
		inBlock, topLevel := s.preventLevel(single)
		if err := ddl.PreventIn(n, inBlock, topLevel); err != nil {
			return "", err
		}
		for name := range s.sqlCursors {
			s.dropCursor(name)
		}
		if _, err := s.setVar("session_authorization", nil, false, modeSQL); err != nil {
			return "", err
		}
		s.resetAll()
		s.dropNamed()
		if err := s.discardTemp(ctx, st, single, w); err != nil {
			return "", err
		}
		s.resetSequences()
		// Async_UnlistenAll (discard.c:70)
		s.notify.acts = append(s.notify.acts, listenAct{all: true})
		s.AdvisoryUnlockAll() // LockReleaseAll(USER_LOCKMETHOD, true) (discard.c:74); none is held at the transaction level, for DISCARD ALL cannot run in a block
	case nodes.DISCARD_SEQUENCES:
		s.resetSequences()
	case nodes.DISCARD_TEMP:
		if err := s.discardTemp(ctx, st, single, w); err != nil {
			return "", err
		}
	}
	return ddl.CommandTag(n), nil
}

// discardTemp is ResetTempTableNamespace: ddl drops the session's temp schema. A session that has made none
// has nothing to drop, and takes no writer.
func (s *Session) discardTemp(ctx context.Context, st stmt, single bool, w wire.Results) error {
	if !s.hasTempNum {
		return nil
	}
	_, err := s.execUtility(ctx, st, single, w)
	return err
}

// resetSequences is ResetSequenceCaches (sequence.c:1958): what the session knows of its sequences goes, so that
// currval and lastval are undefined again and the cached values are lost.
func (s *Session) resetSequences() {
	s.seqs, s.lastSeq = nil, nil
}
