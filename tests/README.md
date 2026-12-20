# Tests

- Prerequisites: Go 1.27; psql 18 or the reference container that `tests/bin/refpg` runs; Linux `/proc`.
- `tests/bin/refpg start|stop|status`: listens on `127.0.0.1:55432`; override with `PQLITE_REFPG_PORT`, `PQLITE_REFPG_IMAGE`; never pulls an image.
- `tests/bin/psql`: a local psql 18 if on `PATH`, else the reference image's psql.
- Golden cases must not use `PG_ABS_SRCDIR`/`PG_ABS_BUILDDIR` files: neither container mounts them.
- Suites under `tests/` talk to a running server over TCP and import nothing from `internal/`.
- `make qa-fast`: `go vet` and unit tests for every package except `tests/{mem,conc,crash,compat,zitadel}`.
- `make qa-regress`: all regression tests in schedule order, then `--check-baseline`.
- `make regress TEST=int4`: one regression test, with its diff.
- `make qa-mem`: `tests/mem`, server memory limits via `/proc`.
- `make qa-conc`: `tests/conc`, then `internal/sched` unit tests with `-race`.
- `make qa-crash`: `tests/crash`.
- `make qa-compat`: `tests/compat`, psql and pgbench.
- `make qa-zitadel`: `tests/zitadel`, a replay of Zitadel's start-from-init statements; the first run records them with `tests/zitadel/record.sh` (docker: PostgreSQL 18 and the local Zitadel image, about 40 s) into `tests/results/zitadel/`, kept out of git because Zitadel's SQL is AGPL-3.0.
- `make qa-all`: the six suites above in order.
- `make golden-record AREA=types/numeric`: re-records one golden area from the reference server.

## pqregress

- `go run ./cmd/pqregress --run NAME --group A[-B]`: runs schedule groups A to B in one process; group 1 is test_setup, wipes the run and saves the snapshot, and group N refuses unless the run's `done` file says N-1.
- `--test T` (or `make regress TEST=T`): restores the snapshot, runs T's `deps.tsv` dependencies, then T, and prints `T.diff` and the failing chunks; it always uses run `test`.
- `--check-baseline` fails when a test is missing from the run, passes fewer chunks, loses its exact match or has another chunk count. Only the main session runs `--update-baseline`, which needs a run with all 235 tests and refuses if a test falls.
- Results land in `tests/results/regress/<run>/`: `results/T.out`, `T.diff`, `T.chunks.tsv`, `summary.tsv`, `server.log`, `data/` and `done`. The server binary is `tests/results/regress/bin/pqlite`, built per invocation.
- The snapshot `tests/results/snapshots/<hash>.db` is named by the server binary and test_setup.sql; if either changes, `--test` exits 2 and names the `--run snap --group 1` command that makes a new one.
- Each test gets `--timeout` (default 120 s) and all tests of one process share `--group-budget` (default 9 min, counted from start-up); tests after the budget are `timeout` rows and leave `done` unchanged.
- Exit status: 0 when tests ran, 1 when a baseline check or update refuses, 2 on a runner error.
