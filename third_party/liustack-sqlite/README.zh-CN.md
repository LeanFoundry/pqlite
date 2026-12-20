<!-- translatedFrom: 7e3969ce9286 -->
# liustack/sqlite 的 pqlite 分支

[English](README.md) · 简体中文

这是 [liustack/sqlite](https://github.com/liustack/sqlite) 的一个分支。上游是不用 cgo 的 SQLite 驱动，兼容 Go 的 `database/sql`，本分支取自上游 v0.4.1，另外移植了上游 v0.5.0 到 v0.7.0 的四个修复（见 [CHANGELOG.md](CHANGELOG.md) 的 Unreleased）。它加上了一个自己做复制、自己调度连接的服务器需要从 SQLite 连接拿到的东西。其余都是上游的驱动：它做什么、怎么用、有多快，见 [README.upstream.zh-CN.md](README.upstream.zh-CN.md)。

## 本分支改了什么

- **`raw` 包。** 在 `sql.Conn.Raw` 里调用 `raw.FromDriverConn`，程序就拿到 `database/sql` 连接底下的 SQLite 连接。程序拿着它的时候，这个连接不参与合并提交，也不用查询缓存。它提供：
  - 会话和变更集：`NewSession`、`ApplyChangeset`、`CountChanges`
  - `DBConfigBool`（`sqlite3_db_config`）和 `TotalChanges`
  - `SetAuthorizer`，在驱动自己的授权回调之后运行，并能分清列默认值里的函数和语句里的调用
  - 给自己调度连接的服务器用的：`SetPreUpdateHook`、`Interrupt`、`AutoCommit`、`DeferredFKs`、`Rollbacks` 和 `Limit`
  - `EnableMemStatus`，打开 SQLite 的内存统计，这样它的堆上限才起作用
  - `NoWriteLock`，让一个连接不经过驱动对这个文件的写锁
  - `ClearSpent`，在内存不足、I/O 出错或磁盘满了之后，让程序接着用这个连接
- **引擎。** 编译时打开 `SQLITE_ENABLE_SESSION` 和 `SQLITE_ENABLE_PREUPDATE_HOOK`。`SQLITE_DQS` 保留 SQLite 的默认值，上游设成 0，所以一个双引号字符串如果不是列名，就当字符串读，和 modernc.org/sqlite 一样。Go 汇编用 LLVM 22.1.8 生成，和上游一样。
- **不卡版本。** 上游遇到比它检查过的更新的 Go 会停止构建，`make gen` 遇到 22.1.8 以外的 LLVM 也会停止。本分支用 Go 1.26.0 或更新的版本和任何 clang 都能构建。新的 Go 或 LLVM 由 `make check-gen` 来检查。
- **没有 `replica`、`queue` 和基准测试。** 本分支去掉了上游的复制器（`replica`）、队列（`queue`）和与别的驱动对比的基准测试（`bench/`，只留下 `engine/pgo/train.sh` 用来检查 profile 的那份负载）。上游写的相关文档原样保留。驱动里给它们留的钩子也保留，这样上游的修复可以照原样移植过来。

## 怎么用

模块路径还是 `github.com/liustack/sqlite`，驱动注册的名字还是 `sqlite`。要用本分支构建程序，在程序的 `go.mod` 里加一条 `replace`，比如指向旁边的一份检出：

```
replace github.com/liustack/sqlite => ../liustack-sqlite
```
