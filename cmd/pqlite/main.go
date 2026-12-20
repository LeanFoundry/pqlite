// Command pqlite is a PostgreSQL-compatible server on SQLite, with a streaming replica, backups to S3 and a stream
// of changes to S3. It is pqlite's own command (initdb, serve, version) with the replication and S3 options of
// package streamserve added to serve, and the restore command. It runs no Raft.
package main

import (
	"os"

	"github.com/LeanFoundry/pqlite/cli"
)

// version is overridden at build time with -ldflags "-X main.version=...".
var version = "0.0.0-dev"

func main() {
	cli.Version = version
	os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr, newExtension()))
}
