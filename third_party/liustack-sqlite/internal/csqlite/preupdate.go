// Copyright (c) 2026 The liustack/sqlite Authors.
// SPDX-License-Identifier: MIT
// Use of this source code is governed by the MIT license in LICENSE at the
// root of this repository.

//go:build ((linux || darwin) && (amd64 || arm64)) || (windows && (amd64 || arm64))

package csqlite

// The operations a PreUpdate reports (sqlite3.h).
const (
	PreUpdateDelete = 9
	PreUpdateInsert = 18
	PreUpdateUpdate = 23
)

// PreUpdate is a row SQLite is about to insert, update or delete
// (sqlite3_preupdate_hook). DB is "main", "temp" or the name of an attached
// database. OldRowID is the rowid of the row before the change, NewRowID the
// one after it: they are the same for an INSERT, a DELETE and an UPDATE that
// keeps the rowid (the INSERT's is the rowid the new row gets).
type PreUpdate struct {
	Op       int
	DB       string
	Table    string
	OldRowID int64
	NewRowID int64
}

// PreUpdateHook is called on the goroutine that runs the statement, before
// the row changes, and may wait. It must not use the connection. SQLite
// deletes the rows of a DELETE with no WHERE one by one, not as a truncate,
// in the statements it prepares while a hook is set.
type PreUpdateHook func(PreUpdate)

// preupdates holds the hooks set on connections.
var preupdates table[PreUpdateHook]

// SetPreUpdateHook has SQLite call fn before each row of a statement of the
// connection changes. nil removes it. The sessions of the connection see
// every row too, whether they were made before fn or after it. When SQLite
// has no memory for the hook, the connection is broken.
func (c *Conn) SetPreUpdateHook(fn PreUpdateHook) {
	if c.preupdate != 0 {
		go_preupdate_hook(c.sp, c.db, 0)
		preupdates.remove(c.preupdate)
		c.preupdate = 0
	}
	if fn != nil {
		c.preupdate = preupdates.add(&fn)
		if int32(go_preupdate_hook(c.sp, c.db, c.preupdate)) != OK {
			preupdates.remove(c.preupdate)
			c.preupdate = 0
			poison(c.sp, "sqlite: no memory for the pre-update hook")
		}
	}
}

// sessionsChange runs fn, which creates or deletes a session, with SQLite's
// own hook in place of the Go one: the session extension finds its list in
// the hook's argument.
func (c *Conn) sessionsChange(fn func()) {
	if c.preupdate == 0 {
		fn()
		return
	}
	go_preupdate_sessions(c.sp, c.db)
	fn()
	if int32(go_preupdate_hook(c.sp, c.db, c.preupdate)) != OK {
		preupdates.remove(c.preupdate)
		c.preupdate = 0
		poison(c.sp, "sqlite: no memory for the pre-update hook")
	}
}

// host_preupdate calls the hook of engine/host.h's struct host_preupdate_args
// at a. A hook that panics marks the connection broken: SQLite cannot be told
// of a failure of it.
func host_preupdate(sp, a uintptr) {
	defer failQuiet(sp)
	fn := *preupdates.get(*(*uintptr)(at(a)))
	fn(PreUpdate{
		Op:       int(*(*int32)(at(a + 8))),
		DB:       cstring(*(*uintptr)(at(a + 16))),
		Table:    cstring(*(*uintptr)(at(a + 24))),
		OldRowID: *(*int64)(at(a + 32)),
		NewRowID: *(*int64)(at(a + 40)),
	})
}
