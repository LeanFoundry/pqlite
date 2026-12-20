#!/usr/bin/env bash
# Record the statements that Zitadel sends PostgreSQL 18 during start-from-init,
# for TestZitadelStartFromInit. The log stays out of the repository (Zitadel v3
# and later are AGPL-3.0, and the log holds their SQL verbatim).
# Usage: tests/zitadel/record.sh [out]   (default tests/results/zitadel/start-from-init.log)
# Never pulls an image: PQLITE_ZITADEL_IMAGE (ghcr.io/zitadel/zitadel:latest) and
# PQLITE_REFPG_IMAGE (postgres:18-bookworm) must be present locally.
set -euo pipefail
unset CDPATH

here=$(cd "$(dirname "$0")" && pwd)
out=${1:-$here/../results/zitadel/start-from-init.log}
PG_IMAGE=${PQLITE_REFPG_IMAGE:-postgres:18-bookworm}
ZT_IMAGE=${PQLITE_ZITADEL_IMAGE:-ghcr.io/zitadel/zitadel:latest}
PG=pqlite-zitadel-pg
ZT=pqlite-zitadel
PGPORT=${PQLITE_ZITADEL_PGPORT:-55437}
ZTPORT=${PQLITE_ZITADEL_PORT:-58087}

cleanup() { docker rm -f "$PG" "$ZT" >/dev/null 2>&1 || true; }
trap cleanup EXIT
cleanup

docker run -d --pull=never --name "$PG" --memory=512m -p "127.0.0.1:$PGPORT:5432" \
	-e POSTGRES_HOST_AUTH_METHOD=trust "$PG_IMAGE" -c log_statement=all >/dev/null
deadline=$((SECONDS + 60))
until docker exec "$PG" pg_isready -q -t 2 -h 127.0.0.1 -U postgres; do
	[ "$SECONDS" -lt "$deadline" ] || { echo "record: PostgreSQL not ready within 60 s" >&2; exit 1; }
	sleep 1
done

version=$(docker run --rm --pull=never "$ZT_IMAGE" --version)
docker run -d --pull=never --name "$ZT" --network host --memory=1g \
	-e ZITADEL_DATABASE_POSTGRES_HOST=127.0.0.1 -e ZITADEL_DATABASE_POSTGRES_PORT="$PGPORT" \
	-e ZITADEL_DATABASE_POSTGRES_DATABASE=postgres \
	-e ZITADEL_DATABASE_POSTGRES_USER_USERNAME=postgres -e ZITADEL_DATABASE_POSTGRES_USER_SSL_MODE=disable \
	-e ZITADEL_DATABASE_POSTGRES_ADMIN_USERNAME=postgres -e ZITADEL_DATABASE_POSTGRES_ADMIN_SSL_MODE=disable \
	-e ZITADEL_EXTERNALSECURE=false -e ZITADEL_EXTERNALDOMAIN=localhost \
	-e ZITADEL_EXTERNALPORT="$ZTPORT" -e ZITADEL_PORT="$ZTPORT" \
	-e ZITADEL_MASTERKEY=MasterkeyNeedsToHave32Characters \
	"$ZT_IMAGE" start-from-init --masterkeyFromEnv --tlsMode disabled >/dev/null

# Ready, then PQLITE_ZITADEL_SETTLE seconds (30) for the projections to catch up.
# Zitadel polls on its own after that, so the log never stops growing.
deadline=$((SECONDS + 300))
until curl --fail --silent --output /dev/null "http://127.0.0.1:$ZTPORT/debug/ready"; do
	if [ "$SECONDS" -ge "$deadline" ] || [ "$(docker inspect --format '{{.State.Running}}' "$ZT")" != true ]; then
		echo "record: Zitadel not ready within 300 s" >&2
		docker logs --tail 20 "$ZT" >&2 || true
		exit 1
	fi
	sleep 2
done
sleep "${PQLITE_ZITADEL_SETTLE:-30}"
docker stop -t 10 "$ZT" >/dev/null

mkdir -p "$(dirname "$out")"
# Keep the statement and parameter entries with their continuation lines, from
# the server that runs after the image's init (whose output joins the log).
docker logs "$PG" 2>&1 | awk '/PostgreSQL init process complete/ { up = 1; next }
	up && /^[0-9][0-9][0-9][0-9]-/ { keep = / LOG:  (statement|execute)/ || / DETAIL:  Parameters: / } up && keep' >"$out.part"
echo "$version" >"$(dirname "$out")/VERSION"
mv "$out.part" "$out"
echo "record: $(grep -c ' LOG:  \(statement\|execute\)' "$out") statements of $version in $out"
