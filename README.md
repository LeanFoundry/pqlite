# pqlite

A PostgreSQL 18.7 server that stores its data in one SQLite file. Clients connect with the PostgreSQL wire protocol and SQL; pqlite translates each statement to SQLite and answers as PostgreSQL does, with PostgreSQL's types, catalogs, error codes and messages.

- One static Go binary (30 MB stripped, linux/amd64), no cgo: SQLite comes from [liustack/sqlite](third_party/liustack-sqlite), vendored in `third_party/`.
- Bounded memory: `pqlite.memory_limit`, 128 MB by default; the benchmarks run it in 64 MB.
- One writer at a time; readers run in parallel on their own snapshots.
- A streaming read replica, and a change stream to S3 with point-in-time restore.
- Runs Zitadel v4.21.0 end to end: setup, console, API, OIDC login.

Website: https://leanfoundry.github.io/pqlite/

## Install

Go 1.27 or later:

```sh
CGO_ENABLED=0 go install github.com/LeanFoundry/pqlite/cmd/pqlite@latest
```

## Run

```sh
pqlite initdb -D data
pqlite serve -D data -h 127.0.0.1 -p 5432
psql -h 127.0.0.1 -U postgres postgres
```

| Option | Default | Meaning |
|---|---|---|
| `-h` | `localhost` | listen addresses, comma-separated; `*` for all |
| `-U` | `postgres` | the one user that may connect |
| `--auth` | `trust` | or `scram-sha-256`, with the password in `$PQLITE_PASSWORD` |
| `-k` | none | directory for a Unix socket |
| `-c name=value` | | any setting, e.g. `-c pqlite.memory_limit=64MB` |

### A primary and a streaming replica

Both servers share a cluster key file. The replica copies the primary's database, then follows its change log; it refuses writes (SQLSTATE 25006) until `POST /admin/v1/promote` on its admin address.

```sh
openssl rand -hex 32 > cluster.key
pqlite serve -D primary -p 5432 --cluster-key-file cluster.key --listen 127.0.0.1:8301 --admin 127.0.0.1:8080
pqlite serve -D replica -p 5433 --cluster-key-file cluster.key --listen 127.0.0.1:8302 --primary 127.0.0.1:8301 --admin 127.0.0.1:8081
```

### Changes to S3, and restore

With `--s3`, a primary uploads its new changes as one segment a minute (`--stream-interval`), merges them into one object an hour, and takes a base backup on a schedule (`--backup-schedule`, daily at 00:00 UTC by default). An object over 1/32 of `pqlite.memory_limit` (4 MiB for the default 128MB) is built in a temporary file in the data directory, up to 1 GiB. Keys come from `$PQLITE_S3_ACCESS_KEY_ID` and `$PQLITE_S3_SECRET_KEY`.

```sh
pqlite serve -D data --s3 s3://bucket/prefix --s3-endpoint https://s3.example.com
pqlite restore --s3 s3://bucket/prefix --s3-endpoint https://s3.example.com --to restored [--index N | --time 2026-12-21T10:00:00Z]
```

`pqlite serve --help` lists every option. pqlite runs on Linux and macOS; Windows is not supported.

## Know before you deploy

- The admin address (`--admin`, `127.0.0.1:8080` by default) has no authentication: keep it private.
- pqlite covers much of PostgreSQL, not all of it: see the [differences](docs/differences.md).
- A replica follows one primary; there is no automatic failover.

## Test

| Command | Runs |
|---|---|
| `make qa-fast` | unit and package tests |
| `make qa-regress` | PostgreSQL's regression suite against the recorded baseline |
| `make qa-mem` | memory gates |
| `make qa-conc` | concurrency |
| `make qa-crash` | crash recovery |
| `make qa-compat` | client and application compatibility |

## Documentation

- [Design and status](https://leanfoundry.github.io/pqlite/docs/): architecture, packages and test results
- [Performance](https://leanfoundry.github.io/pqlite/docs/performance.html) against PostgreSQL and SQLite
- [Regression suite](https://leanfoundry.github.io/pqlite/docs/regress.html): 51.9% of PostgreSQL's regression output matches (27,786 of 53,565 chunks)
- [Differences from PostgreSQL](docs/differences.md)
- [Built-in functions](docs/builtins.tsv)

## License

[Apache-2.0](LICENSE), with the attribution in [NOTICE](NOTICE). pqlite contains code ported from PostgreSQL 18.7, whose PostgreSQL portions stay under the [PostgreSQL License](third_party/postgres/COPYRIGHT); [NOTICE.md](NOTICE.md) lists every component and its license.
