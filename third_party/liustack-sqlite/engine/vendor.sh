#!/bin/sh
# Copyright (c) 2026 The liustack/sqlite Authors.
# SPDX-License-Identifier: MIT
# Use of this source code is governed by the MIT license in LICENSE at the
# root of this repository.
#
# Copy the SQLite amalgamation this repository pins, or check the copies.
#
#   engine/vendor.sh            download the pinned amalgamation, check its
#                               SHA3-256, copy sqlite3.c and sqlite3.h here,
#                               apply patches/ and write SQLITE.sha256
#   engine/vendor.sh --verify   check sqlite3.c and sqlite3.h against SQLITE.sha256,
#                               and that undoing patches/ gives the release
#
# SQLITE.sha256 has the version on its first line, the SHA-256 of each patch on
# the next ones, and then one line per file: the SHA-256 of the file as
# released, the SHA-256 of the file here, and its name. The two differ only for
# a file that patches/ changes: patches/<file>.patch fixes a bug of the release
# in <file>, until a release fixes it, or makes it faster; it says which.
#
# To move to a new SQLite, change version, year and zip_sha3 below (the
# PRODUCT line of https://sqlite.org/download.html has all three) and run the
# script. See docs/upstream.md.
set -eu

version=3.54.1
year=2026
zip_sha3=92281c86e2957f9b9305890f9ac04204caa7b677cc868dc326d942689df28e30

here=$(cd "$(dirname "$0")" && pwd)
manifest=$here/SQLITE.sha256

if command -v sha256sum >/dev/null 2>&1; then sum() { sha256sum "$1" | cut -d' ' -f1; }
else sum() { shasum -a 256 "$1" | cut -d' ' -f1; }; fi

# 3.54.1 is 3540100 in the file name: major, two digits of minor, two of
# patch, two zeros.
name() {
	echo "$1" | awk -F. '{ printf "sqlite-amalgamation-%d%02d%02d00", $1, $2, $3 }'
}

patch_hash() { # the hash of each patch, one line each
	for f in "$here"/patches/*.patch; do
		[ -f "$f" ] && echo "$(sum "$f") patches/$(basename "$f")"
	done
	return 0
}

verify() {
	head -n 1 "$manifest" | grep -qx "version $version" || {
		echo "vendor.sh: $manifest is not for SQLite $version" >&2
		exit 1
	}
	[ "$(sed -n 's/^# patch //p' "$manifest")" = "$(patch_hash)" ] || {
		echo "vendor.sh: patches/ is not what $manifest records" >&2
		exit 1
	}
	vtmp=$(mktemp -d)
	bad=$(grep -v '^#' "$manifest" | tail -n +2 | while read -r orig want file; do
		if [ "$(sum "$here/$file")" != "$want" ]; then
			echo "$file"
			continue
		fi
		cp "$here/$file" "$vtmp/$file"
		[ ! -f "$here/patches/$file.patch" ] || patch -s -R "$vtmp/$file" <"$here/patches/$file.patch"
		[ "$(sum "$vtmp/$file")" = "$orig" ] || echo "$file"
	done)
	rm -rf "$vtmp"
	if [ -n "$bad" ]; then
		echo "vendor.sh: $(echo $bad) differ from SQLite $version with patches/" >&2
		exit 1
	fi
	echo "sqlite3.c and sqlite3.h are SQLite $version with patches/: $(cd "$here/patches" && ls *.patch 2>/dev/null | tr '\n' ' ')"
}

case "${1:-}" in
--verify) verify; exit 0 ;;
"") ;;
*) echo "usage: $0 [--verify]" >&2; exit 2 ;;
esac

n=$(name "$version")
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
curl -sSfL -o "$tmp/$n.zip" "https://sqlite.org/$year/$n.zip"
got=$(openssl dgst -sha3-256 "$tmp/$n.zip" | awk '{ print $NF }')
if [ "$got" != "$zip_sha3" ]; then
	echo "vendor.sh: $n.zip has SHA3-256 $got, want $zip_sha3" >&2
	exit 1
fi
(cd "$tmp" && unzip -q "$n.zip")
{
	echo "version $version"
	patch_hash | sed 's/^/# patch /'
	for f in sqlite3.c sqlite3.h; do
		cp "$tmp/$n/$f" "$here/$f"
		[ ! -f "$here/patches/$f.patch" ] || patch -s "$here/$f" <"$here/patches/$f.patch"
		rm -f "$here/$f.orig"
		echo "$(sum "$tmp/$n/$f") $(sum "$here/$f") $f"
	done
} >"$manifest"
verify
