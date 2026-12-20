#!/usr/bin/env bash
# Record the ParameterStatus messages of a protocol 3.0 startup against the
# reference server into tests/golden/wire/startup_params.tsv and update
# tests/golden/PROVENANCE, and the traces of the extended-protocol scripts of
# tests/wire/extscript into tests/golden/wire/ext/<script>.trace. The scripts run in
# the database "regression", which is recreated first, and drop what they create.
# Start the server first: tests/bin/refpg start.
# This is the wire recorder because make golden-record AREA=wire needs .sql files.
# Usage: tests/golden/wire/record.sh
set -euo pipefail
unset CDPATH
unset PGDATABASE PGHOSTADDR PGSERVICE PGSERVICEFILE PGPASSFILE PGSSLMODE PGREQUIRESSL PGCONNECT_TIMEOUT PGCLIENTENCODING LC_ALL LANGUAGE

here=$(cd "$(dirname "$0")" && pwd)
golden=$(dirname "$here")
root=$(dirname "$(dirname "$golden")")
port=${PQLITE_REFPG_PORT:-55432}

version=$(PGHOST=127.0.0.1 PGPORT=$port PGUSER=postgres "$root/tests/bin/psql" -X -At -d postgres -c 'SHOW server_version')
case $version in
18.7*) ;;
*)
	echo "record.sh: server_version is '$version', want 18.7*" >&2
	exit 1
	;;
esac
image_id=$(docker inspect --format '{{.Image}}' pqlite-refpg)
today=$(date -u +%F)

scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
(cd "$root" && go run ./tests/wire/recordparams "127.0.0.1:$port" postgres postgres) >"$scratch/startup_params.tsv"
mv "$scratch/startup_params.tsv" "$here/startup_params.tsv"

prov="$golden/PROVENANCE"
touch "$prov"
{
	awk -F'\t' '$1 != "wire/startup_params"' "$prov"
	printf '%s\t%s\t%s\t%s\n' wire/startup_params "$version" "$image_id" "$today"
} | LC_ALL=C sort >"$scratch/PROVENANCE"
mv "$scratch/PROVENANCE" "$prov"
echo "recorded wire/startup_params"

"$root/tests/bin/refpg" resetdb >/dev/null
mkdir "$scratch/ext"
(cd "$root" && go run ./tests/wire/recordext "127.0.0.1:$port" postgres regression "$scratch/ext") >/dev/null
mkdir -p "$here/ext"
rm -f "$here"/ext/*.trace
mv "$scratch"/ext/*.trace "$here/ext/"
{
	awk -F'\t' '$1 !~ /^wire\/ext\//' "$prov"
	for trace in "$here"/ext/*.trace; do
		printf '%s\t%s\t%s\t%s\n' "wire/ext/$(basename "$trace" .trace)" "$version" "$image_id" "$today"
	done
} | LC_ALL=C sort >"$scratch/PROVENANCE"
mv "$scratch/PROVENANCE" "$prov"
echo "recorded wire/ext"
