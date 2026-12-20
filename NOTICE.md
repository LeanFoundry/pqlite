# Notices

pqlite holds code from several sources, each under its own license. This file says which license covers which path. It is not legal advice.

## In this repository

| Code | Written by | License | License file |
|---|---|---|---|
| Everything not named below | Fajar Nugraha | Apache-2.0 | [LICENSE](LICENSE), [NOTICE](NOTICE) |
| Go ports of PostgreSQL 18.7 source, e.g. `internal/pgnum` (`numeric.c`), `internal/pgfmt` (`formatting.c`), `internal/pgdt` (`datetime.c`, `timestamp.c`), `internal/plexec` (`pl_exec.c`), `internal/pgjson` (`jsonapi.c`), `internal/pgjsonb` (`jsonb.c`, `jsonb_util.c`) | PostgreSQL Global Development Group, University of California; ported by Fajar Nugraha | PostgreSQL License for the PostgreSQL portions, Apache-2.0 for the port's own code | [third_party/postgres/COPYRIGHT](third_party/postgres/COPYRIGHT), [LICENSE](LICENSE) |
| `third_party/postgres/`: catalog data, SQL and error codes of PostgreSQL 18.7 (`REL_18_7`), unchanged | PostgreSQL Global Development Group, University of California | PostgreSQL License | [third_party/postgres/COPYRIGHT](third_party/postgres/COPYRIGHT) |
| `third_party/omni/`: the PostgreSQL parser of bytebase/omni | Bytebase | MIT | [third_party/omni/LICENSE](third_party/omni/LICENSE) |
| `third_party/liustack-sqlite/`: liustack/sqlite, a Go SQLite without cgo. It holds the SQLite amalgamation (public domain) and parts of musl (MIT); its own notice lists each | The liustack/sqlite Authors | MIT | [LICENSE](third_party/liustack-sqlite/LICENSE), [NOTICE.md](third_party/liustack-sqlite/NOTICE.md) |

## Go modules linked into the binary

Release archives carry each module's license and NOTICE file in `THIRD_PARTY_NOTICES.txt` (`scripts/third-party-notices.sh`).

| Module | License |
|---|---|
| `github.com/beorn7/perks` | MIT |
| `github.com/cespare/xxhash/v2` | MIT |
| `github.com/coder/websocket` | ISC |
| `github.com/dustin/go-humanize` | MIT |
| `github.com/google/uuid` | BSD-3-Clause |
| `github.com/jackc/pgpassfile` | MIT |
| `github.com/jackc/pgservicefile` | MIT |
| `github.com/jackc/pgx/v5` | MIT |
| `github.com/klauspost/compress` | BSD-3-Clause, with parts under Apache-2.0 and MIT |
| `github.com/klauspost/cpuid/v2` | MIT |
| `github.com/klauspost/crc32` | BSD-3-Clause |
| `github.com/minio/crc64nvme` | Apache-2.0 |
| `github.com/minio/md5-simd` | Apache-2.0 |
| `github.com/minio/minio-go/v7` | Apache-2.0, has a NOTICE |
| `github.com/munnerz/goautoneg` | BSD-3-Clause |
| `github.com/philhofer/fwd` | MIT |
| `github.com/prometheus/client_golang` | Apache-2.0, has a NOTICE |
| `github.com/prometheus/client_model` | Apache-2.0, has a NOTICE |
| `github.com/prometheus/common` | Apache-2.0, has a NOTICE |
| `github.com/prometheus/procfs` | Apache-2.0, has a NOTICE |
| `github.com/rs/xid` | MIT |
| `github.com/tinylib/msgp` | MIT |
| `github.com/zeebo/xxh3` | BSD-2-Clause |
| `go.yaml.in/yaml/v3` | MIT and Apache-2.0, has a NOTICE |
| `golang.org/x/crypto` | BSD-3-Clause |
| `golang.org/x/net` | BSD-3-Clause |
| `golang.org/x/sys` | BSD-3-Clause |
| `golang.org/x/text` | BSD-3-Clause |
| `google.golang.org/protobuf` | BSD-3-Clause |
| `gopkg.in/ini.v1` | Apache-2.0 |
| Go runtime and standard library | BSD-3-Clause |
