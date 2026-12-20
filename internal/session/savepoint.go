package session

import (
	"context"
	"strconv"

	"github.com/LeanFoundry/pqlite/internal/dml"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

// frame is a savepoint of the transaction block, which PostgreSQL keeps as a TransactionState (xact.c:195).
type frame struct {
	name     string         // as the parser gives it: folded unless quoted; a duplicate is allowed (xact.c:4392)
	readOnly string         // transaction_read_only when the savepoint was made, which RELEASE restores (prevXactReadOnly, xact.c:5475)
	files    map[uint32]int // how many files each sequence of seqSaved had: ROLLBACK TO drops the later ones
	deferral *dml.Deferral  // what SET CONSTRAINTS had set, which ROLLBACK TO puts back (AfterTriggerEndSubXact, trigger.c:5500)
	lost     bool           // sqlitex.Conn.CountersLost when the savepoint was made, which ROLLBACK TO puts back with SQLite's counters
	locks    int            // how many transaction level advisory locks were held: ROLLBACK TO gives up the later ones
	rowLocks int            // the mark of the row locks (rowlock.Table.Mark): ROLLBACK TO gives up the later ones and the upgrades
	notes    int            // how many notifications the transaction had sent, and how many LISTEN and UNLISTEN it had run: ROLLBACK TO forgets the later ones
	acts     int
}

// spName is the name of frame i in SQLite. While the writer is held every frame exists there under it, so that
// ROLLBACK TO and RELEASE find the frame by its index and a duplicate name cannot be mistaken (D1, D2).
func spName(i int) string { return "pqlite_u" + strconv.Itoa(i) }

// savepointVerbs are the names that CheckTransactionBlock puts in its 25P01 (xact.c:3744-3767).
var savepointVerbs = map[nodes.TransactionStmtKind]string{
	nodes.TRANS_STMT_SAVEPOINT:   "SAVEPOINT",
	nodes.TRANS_STMT_RELEASE:     "RELEASE SAVEPOINT",
	nodes.TRANS_STMT_ROLLBACK_TO: "ROLLBACK TO SAVEPOINT",
}

// execSavepoint is SAVEPOINT, RELEASE and ROLLBACK TO (DefineSavepoint, ReleaseSavepoint and
// RollbackToSavepoint, xact.c:4392-4699). They are valid only in a transaction block: the implicit block of a
// query string of several statements is none (xact.c:4438).
func (s *Session) execSavepoint(ctx context.Context, n *nodes.TransactionStmt) (string, error) {
	if !s.block {
		return "", pgerr.New(pgerr.NoActiveSqlTransaction, "%s can only be used in transaction blocks", savepointVerbs[n.Kind])
	}
	if n.Kind == nodes.TRANS_STMT_SAVEPOINT {
		return "SAVEPOINT", s.defineSavepoint(ctx, n.Savepoint)
	}
	// The innermost one of the name is the one that counts (xact.c:4500, 4610).
	i := len(s.frames) - 1
	for i >= 0 && s.frames[i].name != n.Savepoint {
		i--
	}
	if i < 0 {
		return "", pgerr.New(pgerr.SEInvalidSpecification, `savepoint "%s" does not exist`, n.Savepoint)
	}
	if n.Kind == nodes.TRANS_STMT_RELEASE {
		return "RELEASE", s.releaseSavepoint(ctx, i)
	}
	return "ROLLBACK", s.rollbackToSavepoint(ctx, i)
}

// defineSavepoint pushes a frame. Until the transaction takes the writer the frame is only noted, and writer
// makes it in SQLite then; a read-only transaction never takes the writer.
func (s *Session) defineSavepoint(ctx context.Context, name string) error {
	if s.write != nil {
		if _, err := s.write.Conn.Exec(ctx, "SAVEPOINT "+spName(len(s.frames))); err != nil {
			return err
		}
	}
	f := frame{name: name, readOnly: s.vars[txReadOnly].val, deferral: s.deferral.Clone(), lost: s.countersLost(), locks: len(s.xactLocks), rowLocks: s.handler.rowLocks.Mark(&s.rowOwner), notes: len(s.notify.notes), acts: len(s.notify.acts)}
	if len(s.seqSaved) > 0 {
		f.files = make(map[uint32]int, len(s.seqSaved))
		for oid, sv := range s.seqSaved {
			f.files[oid] = len(sv.files)
		}
	}
	s.frames = append(s.frames, f)
	return nil
}

// releaseSavepoint ends frame i and every frame above it, keeping their work (xact.c:4500-4576). The portals
// that they made go to the level below (AtSubCommit_Portals, portalmem.c:1007).
func (s *Session) releaseSavepoint(ctx context.Context, i int) error {
	if s.write != nil {
		if _, err := s.write.Conn.Exec(ctx, "RELEASE "+spName(i)); err != nil {
			return err
		}
	}
	for level := len(s.frames) + s.fnLevels + 1; level >= i+2+s.fnLevels; level-- {
		s.endSub(true, level)
	}
	s.vars[txReadOnly].val = s.frames[i].readOnly // xact.c:5222
	s.frames = s.frames[:i]
	s.reassignPortals(i)
	s.reassignCursors(i)
	return nil
}

// rollbackToSavepoint undoes the work since frame i and ends the frames above it; frame i stays, as a new
// subtransaction (xact.c:4610-4699). It is also what ends the failed state.
//
// After a failure that ended the SQLite transaction the frames are lost (D4), and the statement is refused as
// anything but the end of the block is.
func (s *Session) rollbackToSavepoint(ctx context.Context, i int) error {
	if s.spLost {
		return errFailedTx()
	}
	if s.write != nil {
		// A rollback that a cancel interrupted would leave the work in place.
		ctx = context.WithoutCancel(ctx)
		if _, err := s.write.Conn.Exec(ctx, "ROLLBACK TO "+spName(i)); err != nil {
			return err
		}
		s.write.Conn.SetCountersLost(s.frames[i].lost)
		s.ctx.Invalidate() // the catalog Tx may have cached rows that the rollback undid
		if s.ctx.Changed() {
			s.undone++
		}
		s.rewriteSequences(ctx, s.frames[i])
	}
	s.endSub(false, i+2+s.fnLevels) // transaction_read_only goes back with the rest (xact.c:5392)
	s.deferral = s.frames[i].deferral.Clone()
	s.releaseXactLocks(s.frames[i].locks)
	s.handler.rowLocks.ReleaseTo(&s.rowOwner, s.frames[i].rowLocks)
	s.rewindNotify(s.frames[i].notes, s.frames[i].acts)
	s.frames = s.frames[:i+1]
	s.dropPortalsAbove(i)
	s.dropCursorsAbove(i)
	s.tx = txOpen
	return nil
}

// replayFrames makes the frames that the transaction noted before it took the writer in SQLite, on conn, which
// has just started its transaction.
func (s *Session) replayFrames(ctx context.Context, conn *sqlitex.Conn) error {
	for i := range s.frames {
		if _, err := conn.Exec(ctx, "SAVEPOINT "+spName(i)); err != nil {
			return err
		}
	}
	return nil
}
