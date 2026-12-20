package session

import (
	"context"

	"github.com/LeanFoundry/pqlite/internal/ddl"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// execLock is LockTableCommand (lockcmds.c:41) in a transaction block (RequireTransactionBlock, xact.c:3689). pqlite has
// no table locks: a lock of SHARE or stronger, the modes that conflict with the ROW EXCLUSIVE of a writing statement,
// takes the writer of the session, which every writing statement of another session waits for until this transaction
// ends; a weaker mode conflicts with no statement that pqlite runs, so it only checks the relations. A read-only
// transaction writes nothing and a temporary table is no other session's, so neither takes the writer.
func (s *Session) execLock(ctx context.Context, n *nodes.LockStmt, single bool) (string, error) {
	if !s.inBlock(single) {
		return "", pgerr.New(pgerr.NoActiveSqlTransaction, "LOCK TABLE can only be used in transaction blocks")
	}
	take := false
	s.lookupOnly = true // LockTableCommand looks the relations up on the current catalog and takes no snapshot
	err := s.withSnapshot(ctx, func(x *stmtEnv) error {
		for _, it := range n.Relations.Items {
			rv := it.(*nodes.RangeVar)
			cl, err := lookupRelation(ctx, x, s.database, rv)
			if err != nil {
				return err
			}
			// RangeVarCallbackForLockTable (lockcmds.c:80)
			if cl.Kind != 'r' && cl.Kind != 'p' && cl.Kind != 'v' {
				e := pgerr.New(pgerr.WrongObjectType, `cannot lock relation "%s"`, rv.Relname)
				e.Detail = ddl.NotSupportedDetail(cl.Kind)
				return e
			}
			take = take || cl.Persistence != 't'
		}
		return nil
	})
	s.lookupOnly = false
	if err != nil {
		return "", err
	}
	if take && n.Mode >= nodes.ShareLock && s.vars[txReadOnly].val != "on" {
		if _, err := s.writer(ctx); err != nil {
			return "", err
		}
	}
	return ddl.CommandTag(n), nil
}
