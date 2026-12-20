// Copyright (c) 2026 The liustack/sqlite Authors.
// SPDX-License-Identifier: MIT
// Use of this source code is governed by the MIT license in LICENSE at the
// root of this repository.

package csqlite

// Restore copies the main database of the file at path over c's main
// database, with the backup API in one step, as one write of c's. Other
// connections keep the snapshot of a transaction they have open and see the
// copy from their next one. c must have no transaction open.
func (c *Conn) Restore(path string) error {
	if err := c.brokenErr(); err != nil {
		return err
	}
	src, err := Open(path, OpenReadOnly, "")
	if err != nil {
		return err
	}
	defer src.Close()
	a := c.args()
	main := a.str("main")
	b := sqlite3_backup_init(a.top, c.db, main, src.db, main)
	if b == 0 {
		return c.err(int(int32(sqlite3_extended_errcode(c.sp, c.db))))
	}
	r := int(int32(sqlite3_backup_step(c.sp, b, ^uintptr(0)))) // -1: every page
	f := int(int32(sqlite3_backup_finish(c.sp, b)))
	if r != Done {
		return c.err(r)
	}
	if f != OK {
		return c.err(f)
	}
	return nil
}
