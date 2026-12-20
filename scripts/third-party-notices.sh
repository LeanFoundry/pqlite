#!/bin/sh
# Writes the license and NOTICE files of every module linked into cmd/pqlite,
# and of the Go standard library, to stdout. Run from the repository root.
set -eu
for m in $(go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}{{end}}{{end}}' ./cmd/pqlite | sort -u); do
	dir=$(go list -m -f '{{.Dir}}' "$m")
	for f in "$dir"/LICENSE* "$dir"/LICENCE* "$dir"/COPYING* "$dir"/NOTICE*; do
		[ -f "$f" ] || continue
		printf '==== %s: %s ====\n\n' "$m" "$(basename "$f")"
		cat "$f"
		printf '\n'
	done
done
printf '==== Go runtime and standard library: LICENSE ====\n\n'
cat "$(go env GOROOT)/LICENSE"
