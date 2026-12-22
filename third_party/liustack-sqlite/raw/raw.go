// Copyright (c) 2026 The liustack/sqlite Authors.
// SPDX-License-Identifier: MIT
// Use of this source code is governed by the MIT license in LICENSE at the
// root of this repository.

//go:build ((linux || darwin) && (amd64 || arm64)) || (windows && (amd64 || arm64))

// Package raw gives a program the SQLite connection under a database/sql
// connection of the driver: SQLite's session extension, changeset apply,
// sqlite3_db_config and an authorizer.
//
// A connection raw has once never merges its writes with other
// connections' (group commit) and keeps no query between runs, for as long
// as it is open. Write with it inside BEGIN IMMEDIATE (the driver's default
// begin), so that its writes are its own. Delete each Session before the
// connection closes.
package raw

import (
	_ "github.com/LeanFoundry/pqlite/third_party/liustack-sqlite" // fills rawhook in
	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite/internal/csqlite"
	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite/internal/rawhook"
)

// The results of an authorizer.
const (
	AuthOK     = 0
	AuthDeny   = csqlite.AuthDeny
	AuthIgnore = csqlite.AuthIgnore
)

// The flags of ApplyChangeset (SQLITE_CHANGESETAPPLY_*).
const (
	ApplyNoSavepoint = 1
	ApplyInvert      = 2
	ApplyIgnoreNoop  = 4
	ApplyFKNoAction  = 8
)

// Options of DBConfigBool (SQLITE_DBCONFIG_*).
const (
	DBConfigEnableFKey    = 1002
	DBConfigEnableTrigger = 1003
)

// Conn is the SQLite connection under a driver.Conn. It holds while the
// program holds the database/sql connection, as in the function of
// sql.Conn.Raw, and is not safe for use by several goroutines at once.
type Conn struct{ c *csqlite.Conn }

// FromDriverConn gives the connection of dc, the driver.Conn sql.Conn.Raw
// gives to its function.
func FromDriverConn(dc any) (*Conn, error) {
	c, err := rawhook.Conn(dc)
	if err != nil {
		return nil, err
	}
	return &Conn{c}, nil
}

// NoWriteLock makes the connection of dc, a driver.Conn of the driver, run
// without the write lock the driver keeps for each file, which keeps the
// connections of the process from writing at once: only SQLite's own locks
// then decide, and its busy handler waits. It is for a program that takes
// care that one connection writes at a time, and that lets others run
// statements that write only their own temporary tables beside it. It also
// leaves the automatic checkpoints to SQLite, as the driver runs them as a
// connection gives the write lock back. It takes the connection out of group
// commit, as FromDriverConn does.
func NoWriteLock(dc any) error { return rawhook.NoWriteLock(dc) }

// ClearSpent lets the connection run more statements after SQLite ran out of
// memory, failed an I/O or found the disk full on it. The driver retires
// such a connection once it is out of its transaction (database/sql drops
// it, and anything else that reaches it gets driver.ErrBadConn), as SQLite
// gives no sign of what a virtual table such as FTS5 lost when it rolled
// the transaction back inside a statement. A program that goes on all the
// same, as SQLite itself allows, calls ClearSpent after the error.
func (c *Conn) ClearSpent() { c.c.ClearSpent() }

// Action is what SQLite asks an Authorizer about (sqlite3_set_authorizer):
// Op is the SQLITE_* action code, A and B its arguments, DB the schema and
// Trigger the trigger that acts, each "" when SQLite gives NULL. HasB says
// B is not NULL: a PRAGMA without a value has a NULL B, one with an empty
// value "". Default says a SQLITE_FUNCTION comes from the DEFAULT of a
// column (SQLite shows the functions of a default as it compiles a
// statement that stores or may use it), not from a call of the statement.
type Action = csqlite.Action

// Authorizer is called as SQLite prepares a statement, for each action of
// it. It returns AuthOK, AuthDeny or AuthIgnore. A panic in it denies the
// action.
type Authorizer = func(Action) int

// SetAuthorizer sets the authorizer of the connection, nil to remove it.
func (c *Conn) SetAuthorizer(fn Authorizer) {
	if fn == nil {
		c.c.SetAuthorizer(nil)
		return
	}
	c.c.SetAuthorizer(csqlite.Authorizer(fn))
}

// Session records the rows the connection changes, as a changeset.
type Session struct{ s *csqlite.Session }

// NewSession starts a session on schema (sqlite3session_create). With
// rowid it also records tables without a PRIMARY KEY, by rowid. It records
// no table until Attach.
func (c *Conn) NewSession(schema string, rowid bool) (*Session, error) {
	s, err := c.c.NewSession(schema, rowid)
	if err != nil {
		return nil, err
	}
	return &Session{s}, nil
}

// Attach records the changes of table, or of every table when table is "".
func (s *Session) Attach(table string) error { return s.s.Attach(table) }

// SetTableFilter has the session record a table only if fn returns true for
// its name (sqlite3session_table_filter); nil records every table again.
// SQLite asks once per table, when the session first sees a change of it.
func (s *Session) SetTableFilter(fn func(table string) bool) { s.s.SetTableFilter(fn) }

// Changeset gives what the session recorded so far, nil when nothing.
// The session keeps a compiled statement per changed table for its next
// changeset in a transaction, until Delete, which must come before the
// connection closes.
func (s *Session) Changeset() ([]byte, error) { return s.s.Changeset() }

// Reset forgets the changes the session recorded and keeps recording. It is
// cheaper than a new session, which reads the columns of each table again.
func (s *Session) Reset() { s.s.Reset() }

// Delete ends the session. It may be called again.
func (s *Session) Delete() { s.s.Delete() }

// ApplyChangeset applies cs to the main database with the Apply* flags
// (sqlite3changeset_apply_v2). It stops at the first conflict, with an
// error of code sqlite.ABORT.
func (c *Conn) ApplyChangeset(cs []byte, flags int) error { return c.c.ApplyChangeset(cs, flags) }

// Restore copies the main database of the file at path over the
// connection's main database (the backup API, in one step) as one write.
// Other connections keep the snapshot of a transaction they have open and see
// the copy from their next one. The connection must have no transaction open.
func (c *Conn) Restore(path string) error { return c.c.Restore(path) }

// CountChanges gives how many row changes cs holds.
func (c *Conn) CountChanges(cs []byte) (int, error) { return c.c.CountChanges(cs) }

// DBConfigBool turns the DBConfig* option op of the connection on or off.
func (c *Conn) DBConfigBool(op int, on bool) error { return c.c.DBConfigBool(op, on) }

// TotalChanges is the number of rows the connection changed since it opened
// (sqlite3_total_changes64).
func (c *Conn) TotalChanges() int64 { return c.c.TotalChanges() }

// Interrupt makes the statement that runs on the connection stop with
// SQLITE_INTERRUPT (sqlite3_interrupt). It is the one method that any
// goroutine may call while the connection runs a statement, and it must not
// come after the connection is closed.
func (c *Conn) Interrupt() error { return c.c.Interrupt() }

// AutoCommit says no transaction is open (sqlite3_get_autocommit).
func (c *Conn) AutoCommit() bool { return c.c.AutoCommit() }

// DeferredFKs says the open transaction has foreign key violations that
// SQLite counted and did not resolve yet (SQLITE_DBSTATUS_DEFERRED_FKS).
func (c *Conn) DeferredFKs() bool { return c.c.DeferredFKs() }

// Rollbacks is how many transactions SQLite has rolled back on the
// connection, by ROLLBACK or by itself. It only grows, and wraps at 2^32.
func (c *Conn) Rollbacks() uint32 { return c.c.Rollbacks() }

// LimitLength is the id of Limit for SQLITE_LIMIT_LENGTH, the longest string
// or BLOB, and the longest row, in bytes.
const LimitLength = 0

// Limit sets the limit id of the connection (SQLITE_LIMIT_*) to v and
// returns the limit it had. A negative v only reads it.
func (c *Conn) Limit(id, v int) int { return c.c.Limit(id, v) }

// The operations of a PreUpdate (SQLITE_DELETE, SQLITE_INSERT, SQLITE_UPDATE).
const (
	PreUpdateDelete = csqlite.PreUpdateDelete
	PreUpdateInsert = csqlite.PreUpdateInsert
	PreUpdateUpdate = csqlite.PreUpdateUpdate
)

// PreUpdate is a row SQLite is about to insert, update or delete: Op, the
// schema DB ("main", "temp" or an attached name), the Table and the rowid of
// the row before the change (OldRowID) and after it (NewRowID), which are the
// same for an INSERT, a DELETE and an UPDATE that keeps the rowid.
type PreUpdate = csqlite.PreUpdate

// SetPreUpdateHook has SQLite call fn before each row that a statement of
// the connection changes (sqlite3_preupdate_hook), nil to remove it. fn runs
// on the goroutine that runs the statement, may wait, and must not use the
// connection. SQLite deletes the rows of a DELETE with no WHERE one by one,
// as it prepares the statement while the hook is set: a statement prepared
// before is not changed. A Session replaces the hook.
func (c *Conn) SetPreUpdateHook(fn func(PreUpdate)) {
	if fn == nil {
		c.c.SetPreUpdateHook(nil)
		return
	}
	c.c.SetPreUpdateHook(csqlite.PreUpdateHook(fn))
}

// EnableMemStatus has SQLite count the memory it uses, which its heap limits
// (PRAGMA soft_heap_limit and hard_heap_limit) need: they do nothing without
// it. The engine is built with the count off, as it costs a mutex on each
// allocation. It applies to every connection of the process, and fails once
// the first connection has opened.
func EnableMemStatus() error { return csqlite.EnableMemStatus() }
