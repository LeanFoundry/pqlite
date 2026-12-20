package pgfunc

import (
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// NotifyInfo is what pg_notify needs of the session: Notify queues a notification for COMMIT (Async_Notify,
// async.c:590). The session implements it next to SessionInfo.
type NotifyInfo interface {
	Notify(channel, payload string) error
}

func init() {
	// pg_notify, async.c:869: a NULL channel is the empty one, which Async_Notify refuses, and a NULL payload is empty.
	RegisterNonStrict(pgoid.F_PG_NOTIFY, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
		ni, ok := c.Session.(NotifyInfo)
		if !ok {
			return nil, pgerr.New(pgerr.InternalError, "pgfunc: the session has no notifications")
		}
		channel, _ := args[0].(string)
		payload, _ := args[1].(string)
		if err := ni.Notify(channel, payload); err != nil {
			return nil, err
		}
		return "", nil // void, which is not NULL
	})
}
