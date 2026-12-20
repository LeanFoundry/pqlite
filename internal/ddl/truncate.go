package ddl

import (
	"context"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// truncateCheckRel is truncate_check_rel (tablecmds.c:2394) for a relation of pqlite, which has no foreign
// tables: it must be a table or a partitioned table, and no system catalog. The permission check
// (truncate_check_perms) is not made: every role of pqlite owns everything.
func truncateCheckRel(cl *catalog.Class) error {
	if cl.Kind != 'r' && cl.Kind != 'p' {
		return pgerr.New(pgerr.WrongObjectType, `"%s" is not a table`, cl.Name)
	}
	if isSystemClass(cl) {
		return pgerr.New(pgerr.InsufficientPrivilege, `permission denied: "%s" is a system catalog`, cl.Name)
	}
	return nil
}

// execTruncate is ExecuteTruncate (tablecmds.c:1883) and ExecuteTruncateGuts (tablecmds.c:2007) for tables
// without children, so that ONLY and * both mean the table itself; a partitioned table takes its
// partitions, and ONLY is an error for it. The rows go with a DELETE per table, and RESTART IDENTITY resets the
// sequences that the columns of the tables own.
func execTruncate(ctx context.Context, x *Ctx, n *nodes.TruncateStmt) error {
	var relids []uint32
	for _, item := range n.Relations.Items {
		rv := item.(*nodes.RangeVar)
		cl, err := openRelation(ctx, x, rv)
		if err != nil {
			return err
		}
		if err := truncateCheckRel(cl); err != nil {
			return err
		}
		if cl.Kind == 'p' && !rv.Inh {
			pe := pgerr.New(pgerr.WrongObjectType, "cannot truncate only a partitioned table")
			pe.Hint = "Do not specify the ONLY keyword, or use TRUNCATE ONLY on the partitions directly."
			return pe
		}
		if slices.Contains(relids, cl.OID) { // not an error for TRUNCATE foo, foo
			continue
		}
		// truncate_check_activity (tablecmds.c:2460)
		if cl.Persistence == 't' && cl.Namespace != x.Path.Temp {
			return pgerr.New(pgerr.FeatureNotSupported, "cannot truncate temporary tables of other sessions")
		}
		relids = append(relids, cl.OID)
		if cl.Kind == 'p' {
			parts, err := x.Tx.DescendantsOf(ctx, cl.OID)
			if err != nil {
				return err
			}
			for _, p := range parts {
				if !slices.Contains(relids, p.OID) {
					relids = append(relids, p.OID)
				}
			}
		}
	}

	// CASCADE sucks in the tables that reference the ones found so far, and those that reference them in turn.
	if n.Behavior == nodes.DROP_CASCADE {
		for {
			var add []uint32
			for _, relid := range relids {
				refs, err := referencingTables(ctx, x, relid, relids)
				if err != nil {
					return err
				}
				for _, ref := range refs {
					if !slices.Contains(add, ref) {
						add = append(add, ref)
					}
				}
			}
			if len(add) == 0 {
				break
			}
			slices.Sort(add)
			for _, ref := range add {
				cl, err := x.Tx.Class(ctx, ref)
				if err != nil {
					return err
				}
				x.notice(pgerr.SuccessfulCompletion, `truncate cascades to table "%s"`, cl.Name)
				if err := truncateCheckRel(cl); err != nil {
					return err
				}
				relids = append(relids, ref)
			}
		}
	} else if err := truncateCheckFKs(ctx, x, relids, false); err != nil {
		return err
	}

	var seqs []uint32
	if n.RestartSeqs {
		for _, relid := range relids {
			owned, err := ownedSequences(ctx, x, relid)
			if err != nil {
				return err
			}
			seqs = append(seqs, owned...)
		}
	}

	// The keys among the tables are deferred; turned off, the pragma drops every violation pending in the
	// transaction, not only the emptied tables' ones, so DeferForeignKeys notes the loss for the COMMIT probe,
	// and the keys of the transaction's later statements stay immediate.
	defer x.Conn.DeferForeignKeys(context.WithoutCancel(ctx), false)
	if err := deleteRows(ctx, x, relids); err != nil {
		return err
	}
	for _, seq := range seqs {
		if err := resetSequence(ctx, x, seq); err != nil {
			return err
		}
	}
	if x.Truncated != nil {
		x.Truncated(relids)
	}
	return nil
}
