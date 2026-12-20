# liustack/sqlite, pqlite fork

English · [简体中文](README.zh-CN.md)

This is a fork of [liustack/sqlite](https://github.com/liustack/sqlite), the cgo-free SQLite driver for Go's `database/sql`, taken at upstream v0.4.1, with four fixes of upstream v0.5.0 to v0.7.0 ported (under Unreleased in [CHANGELOG.md](CHANGELOG.md)). It adds what a server that runs its own replication and scheduling needs from the SQLite connection. The rest is upstream's driver: what it does, how to use it and how fast it is are in [README.upstream.md](README.upstream.md).

## What the fork changes

- **The `raw` package.** `raw.FromDriverConn`, called inside `sql.Conn.Raw`, gives a program the SQLite connection under a `database/sql` connection. While the program holds it, that connection is out of group commit and the query cache. It offers:
  - sessions and changesets: `NewSession`, `ApplyChangeset`, `CountChanges`
  - `DBConfigBool` (`sqlite3_db_config`) and `TotalChanges`
  - `SetAuthorizer`, which runs after the driver's own authorizer and tells a function of a column default from a call
  - for a server that schedules its own connections: `SetPreUpdateHook`, `Interrupt`, `AutoCommit`, `DeferredFKs`, `Rollbacks` and `Limit`
  - `EnableMemStatus`, which turns on SQLite's memory count so that its heap limits work
  - `NoWriteLock`, which runs a connection without the driver's write lock of the file
  - `ClearSpent`, which lets a program go on with a connection after out of memory, an I/O error or a full disk
- **The engine.** It is built with `SQLITE_ENABLE_SESSION` and `SQLITE_ENABLE_PREUPDATE_HOOK`. It keeps SQLite's default for `SQLITE_DQS`, where upstream sets 0, so a double-quoted string that names no column reads as a string, as in modernc.org/sqlite. The Go assembly is generated with LLVM 22.1.8, as upstream does.
- **No version gate.** Upstream stops a build with a Go newer than it checked, and `make gen` with any LLVM but 22.1.8. This fork builds with Go 1.26.0 or later and any clang. `make check-gen` is what checks a new Go or LLVM.
- **No `replica`, `queue` or benchmarks.** The fork drops upstream's replicator (`replica`), its queue (`queue`) and its benchmarks against other drivers (`bench/`, all but the workload `engine/pgo/train.sh` checks its profile against). Upstream's docs of them stay as upstream wrote them. The hooks the driver keeps for them stay too, so that upstream's fixes port as they are.

## Using it

The module path is still `github.com/liustack/sqlite`, and the driver still registers as `sqlite`. To build a program with this fork, add a `replace` directive to its `go.mod`, for example to a checkout beside it:

```
replace github.com/liustack/sqlite => ../liustack-sqlite
```
