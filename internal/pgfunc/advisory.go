package pgfunc

import (
	"github.com/LeanFoundry/pqlite/internal/advlock"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
)

// AdvisoryInfo is what the advisory lock functions (lockfuncs.c) need of the session: its place in the server's
// table of locks, the level of a lock that a transaction ends, and the wait of a blocking request with its
// cancel and lock_timeout. The keys come with no database; the session adds its own. The session implements it
// next to SessionInfo.
type AdvisoryInfo interface {
	// AdvisoryLock takes the lock; with wait it blocks until it has it, or until cancel, which Ctx.Cancel is,
	// reports an error. Without wait, it reports false for a conflict.
	AdvisoryLock(k advlock.Key, m advlock.Mode, lv advlock.Level, wait bool, cancel func() error) (bool, error)
	// AdvisoryUnlock gives up one session level hold, and reports whether there was one.
	AdvisoryUnlock(k advlock.Key, m advlock.Mode) bool
	// AdvisoryUnlockAll gives up every session level hold.
	AdvisoryUnlockAll()
}

func advisoryInfo(c *Ctx) (AdvisoryInfo, error) {
	ai, ok := c.Session.(AdvisoryInfo)
	if !ok {
		return nil, pgerr.New(pgerr.InternalError, "pgfunc: the session has no advisory locks")
	}
	return ai, nil
}

// advisoryKey is the key of a call: the one bigint, or the two integers.
func advisoryKey(args []pgtypes.Datum) (advlock.Key, error) {
	a, err := argInt(args, 0)
	if err != nil {
		return advlock.Key{}, err
	}
	if len(args) == 1 {
		return advlock.Int8Key("", a), nil
	}
	b, err := argInt(args, 1)
	return advlock.Int4Key("", int32(a), int32(b)), err
}

// The advisory locks of lockfuncs.c, in the bigint and the two integer forms. Each of the three kinds is a table of
// the pg_proc OIDs of its forms by mode.
func init() {
	lock := func(m advlock.Mode, lv advlock.Level, try bool) Func {
		return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
			k, err := advisoryKey(args)
			if err != nil {
				return nil, err
			}
			ai, err := advisoryInfo(c)
			if err != nil {
				return nil, err
			}
			got, err := ai.AdvisoryLock(k, m, lv, !try, c.Cancel)
			if err != nil || try {
				return boolDatum(got), err
			}
			return "", nil // void
		}
	}
	unlock := func(m advlock.Mode) Func { // pg_advisory_unlock, lockfuncs.c:778
		return func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
			k, err := advisoryKey(args)
			if err != nil {
				return nil, err
			}
			ai, err := advisoryInfo(c)
			if err != nil {
				return nil, err
			}
			held := ai.AdvisoryUnlock(k, m)
			if !held {
				w := pgerr.New(pgerr.Warning, "you don't own a lock of type %s", m)
				w.Severity = "WARNING"
				c.Notice(w)
			}
			return boolDatum(held), nil
		}
	}
	for _, r := range []struct {
		m       advlock.Mode
		sess    [2]int32 // pg_advisory_lock: the bigint and the two integer form
		try     [2]int32
		unlock  [2]int32
		xact    [2]int32
		tryXact [2]int32
	}{
		{advlock.Exclusive,
			[2]int32{pgoid.F_PG_ADVISORY_LOCK_INT8, pgoid.F_PG_ADVISORY_LOCK_INT4_INT4},
			[2]int32{pgoid.F_PG_TRY_ADVISORY_LOCK_INT8, pgoid.F_PG_TRY_ADVISORY_LOCK_INT4_INT4},
			[2]int32{pgoid.F_PG_ADVISORY_UNLOCK_INT8, pgoid.F_PG_ADVISORY_UNLOCK_INT4_INT4},
			[2]int32{pgoid.F_PG_ADVISORY_XACT_LOCK_INT8, pgoid.F_PG_ADVISORY_XACT_LOCK_INT4_INT4},
			[2]int32{pgoid.F_PG_TRY_ADVISORY_XACT_LOCK_INT8, pgoid.F_PG_TRY_ADVISORY_XACT_LOCK_INT4_INT4}},
		{advlock.Share,
			[2]int32{pgoid.F_PG_ADVISORY_LOCK_SHARED_INT8, pgoid.F_PG_ADVISORY_LOCK_SHARED_INT4_INT4},
			[2]int32{pgoid.F_PG_TRY_ADVISORY_LOCK_SHARED_INT8, pgoid.F_PG_TRY_ADVISORY_LOCK_SHARED_INT4_INT4},
			[2]int32{pgoid.F_PG_ADVISORY_UNLOCK_SHARED_INT8, pgoid.F_PG_ADVISORY_UNLOCK_SHARED_INT4_INT4},
			[2]int32{pgoid.F_PG_ADVISORY_XACT_LOCK_SHARED_INT8, pgoid.F_PG_ADVISORY_XACT_LOCK_SHARED_INT4_INT4},
			[2]int32{pgoid.F_PG_TRY_ADVISORY_XACT_LOCK_SHARED_INT8, pgoid.F_PG_TRY_ADVISORY_XACT_LOCK_SHARED_INT4_INT4}},
	} {
		for i := range 2 {
			Register(r.sess[i], lock(r.m, advlock.Session, false))
			Register(r.try[i], lock(r.m, advlock.Session, true))
			Register(r.unlock[i], unlock(r.m))
			Register(r.xact[i], lock(r.m, advlock.Xact, false))
			Register(r.tryXact[i], lock(r.m, advlock.Xact, true))
		}
	}
	Register(pgoid.F_PG_ADVISORY_UNLOCK_ALL, func(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) { // lockfuncs.c:1006
		ai, err := advisoryInfo(c)
		if err != nil {
			return nil, err
		}
		ai.AdvisoryUnlockAll()
		return "", nil
	})
}
