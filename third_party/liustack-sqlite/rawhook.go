// Copyright (c) 2026 The liustack/sqlite Authors.
// SPDX-License-Identifier: MIT
// Use of this source code is governed by the MIT license in LICENSE at the
// root of this repository.

//go:build ((linux || darwin) && (amd64 || arm64)) || (windows && (amd64 || arm64))

package sqlite

import (
	"errors"

	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite/internal/csqlite"
	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite/internal/rawhook"
)

func init() {
	rawhook.Conn = rawConn
	rawhook.NoWriteLock = noWriteLock
}

// rawConn is rawhook.Conn.
func rawConn(dc any) (*csqlite.Conn, error) {
	c, ok := dc.(*conn)
	if !ok {
		return nil, errors.New("sqlite: raw: not a connection of this driver")
	}
	if c.retired() {
		return nil, c.refusal()
	}
	if !c.raw {
		c.raw, c.alone = true, true
		c.dropQueries()
		c.dropWrites()
	}
	return c.c, nil
}

// noWriteLock is rawhook.NoWriteLock.
func noWriteLock(dc any) error {
	c, ok := dc.(*conn)
	if !ok {
		return errors.New("sqlite: raw: not a connection of this driver")
	}
	if _, err := rawConn(dc); err != nil {
		return err
	}
	c.noLock = true
	// SQLite runs the automatic checkpoints of the connection, as the driver
	// does not (takeCheckpoints).
	c.c.GiveAutoCheckpoint()
	c.walSQLite = true
	return nil
}
