package plexec

import (
	"context"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/plpgsql"
)

// execProtected is exec_stmt_block for a block with an EXCEPTION section (pl_exec.c:1700): the body runs in a
// subtransaction. If it fails the subtransaction is rolled back, the work of the body with it, and the first
// handler that matches the error runs in the block that holds this one; the variables keep the values that they had
// when the error was raised. An error that no handler matches goes on.
func (fr *frame) execProtected(ctx context.Context, b *plpgsql.BlockStmt) (ctl, error) {
	id, err := fr.h.Begin(ctx)
	if err != nil {
		return ctlNone, err
	}
	c, err := fr.execStmts(ctx, b.Body)
	if err == nil {
		return c, fr.h.Release(ctx, id)
	}
	if rerr := fr.h.Rollback(ctx, id); rerr != nil {
		return ctlNone, err
	}
	pe, ok := asPG(err)
	if !ok {
		return ctlNone, err
	}
	var hd *handler
	var body []plpgsql.Stmt
	for _, e := range b.Exceptions {
		if h := fr.f.handlers[e]; h.catches(pe.Code) {
			hd, body = h, e.Body
			break
		}
	}
	if hd == nil {
		return ctlNone, err
	}
	// The copy has the CONTEXT of the failed statement, as CopyErrorData gives it, so that RAISE can raise it again.
	caught := *pe
	if fr.rethrown {
		fr.rethrown = false
	} else {
		fr.addContext(&caught)
	}
	fr.errText, fr.errLine = "", 0

	if pe.Code == pgerr.QueryCanceled {
		// The timer or the cancel request has had its effect, as it has in PostgreSQL, where the function runs on until
		// the next one.
		var release func()
		fr.resumed, release = fr.h.Resume(ctx)
		fr.release = append(fr.release, release)
		ctx = fr.resumed
	}
	saved := fr.curErr
	fr.curErr = &caught
	defer func() { fr.curErr = saved }()
	fr.vals[hd.state.Slot-1], fr.vals[hd.msg.Slot-1] = pe.Code, pe.Message
	return fr.execStmts(ctx, body)
}

// catches is exception_matches_conditions (pl_exec.c:1993): a condition that is a class (its last three characters are
// zeros) matches every error of the class, and OTHERS every error but a cancel and a failed assertion. The statement that
// has to run again on the writer is not an error of the function, and nothing catches it.
func (h *handler) catches(code string) bool {
	if code == pgerr.NeedWriter {
		return false
	}
	for _, c := range h.codes {
		switch {
		case c == "others":
			if code != pgerr.QueryCanceled && code != pgerr.AssertFailure {
				return true
			}
		case c == code, strings.HasSuffix(c, "000") && c[:2] == code[:2]:
			return true
		}
	}
	return false
}
