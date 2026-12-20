package sqlite

import (
	"database/sql"

	"github.com/LeanFoundry/pqlite/third_party/liustack-sqlite/raw"
)

// handle is the raw SQLite connection behind one database/sql connection.
// The session extension and the authorizer need it.
type handle = *raw.Conn

// withHandle runs fn with the raw handle of c. fn must only copy the handle
// out: sql.Conn.Raw holds the driver connection lock for the whole callback,
// so using c inside fn deadlocks. Use the copied handle after withHandle
// returns, for as long as the caller keeps c checked out and unshared.
func withHandle(c *sql.Conn, fn func(h handle) error) error {
	return c.Raw(func(dc any) error {
		h, err := raw.FromDriverConn(dc)
		if err != nil {
			return err
		}
		return fn(h)
	})
}
