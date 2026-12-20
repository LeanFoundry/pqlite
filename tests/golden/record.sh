#!/usr/bin/env bash
# Record tests/golden/AREA/*.sql against the reference server into <case>.out
# and update tests/golden/PROVENANCE. Start the server first: tests/bin/refpg start.
# The database "regression" is recreated first.
# Usage: tests/golden/record.sh AREA
set -euo pipefail
unset CDPATH
# Variables pg_regress clears: they redirect the connection or change output bytes.
unset PGDATABASE PGHOSTADDR PGSERVICE PGSERVICEFILE PGPASSFILE PGSSLMODE PGREQUIRESSL PGCONNECT_TIMEOUT PGCLIENTENCODING LC_ALL LANGUAGE

if [ $# -ne 1 ]; then
	echo "usage: $0 AREA" >&2
	exit 2
fi
area=$1
case $area in
/* | *..*)
	echo "record.sh: AREA must be a path below tests/golden" >&2
	exit 2
	;;
esac
here=$(cd "$(dirname "$0")" && pwd)
tests=$(dirname "$here")
shopt -s nullglob
cases=("$here/$area"/*.sql)
if [ ${#cases[@]} -eq 0 ]; then
	echo "record.sh: no .sql files in tests/golden/$area" >&2
	exit 1
fi

export PGHOST=127.0.0.1 PGPORT=${PQLITE_REFPG_PORT:-55432} PGUSER=postgres

version=$("$tests/bin/psql" -X -At -d postgres -c 'SHOW server_version')
case $version in
18.7*) ;;
*)
	echo "record.sh: server_version is '$version', want 18.7*" >&2
	exit 1
	;;
esac
image_id=$(docker inspect --format '{{.Image}}' pqlite-refpg)
# Each run starts from an empty database, as the replay does: objects a case leaves behind
# must not reach the next recording.
"$tests/bin/refpg" resetdb >/dev/null
today=$(date -u +%F)

scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
mkdir "$scratch/results"

# pg_regress's environment (plan section 10, cmd/pqregress).
export PGAPPNAME=pg_regress PGTZ=America/Los_Angeles PGDATESTYLE="Postgres, MDY" LC_MESSAGES=C
export PGOPTIONS="-c intervalstyle=postgres_verbose"
export PG_ABS_SRCDIR="$tests/regress/pg18" PG_ABS_BUILDDIR="$scratch"
export PG_LIBDIR=/pqlite PG_DLSUFFIX=.so
# Directory of the server files the copy cases read and write (writable in the reference container).
export PG_COPY_DIR=/var/lib/postgresql

prov="$here/PROVENANCE"
touch "$prov"
for sql in "${cases[@]}"; do
	name=$(basename "$sql" .sql)
	key="$area/$name"
	PQLITE_PSQL_MERGE_STDERR=1 "$tests/bin/psql" -X -a -q -d regression -v HIDE_TABLEAM=on -v HIDE_TOAST_COMPRESSION=on <"$sql" >"$scratch/$name.out" 2>&1
	mv "$scratch/$name.out" "${sql%.sql}.out"
	{
		awk -F'\t' -v k="$key" '$1 != k' "$prov"
		printf '%s\t%s\t%s\t%s\n' "$key" "$version" "$image_id" "$today"
	} | LC_ALL=C sort >"$scratch/PROVENANCE"
	mv "$scratch/PROVENANCE" "$prov"
	echo "recorded $key"
done
