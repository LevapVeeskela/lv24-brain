#!/bin/sh
# Usage: console-embed-check.sh <console-build-dir> <binary>...
#
# Fails unless every binary embeds this console build. index.html of the
# build names its hashed script (assets/index-<hash>.js); a binary built
# from the same tree holds that name in its embedded file table and index
# page, while a binary built with only the placeholder does not (embedded
# data is not removed by -s -w). Nothing is run, so no database is needed.
set -eu
[ $# -ge 2 ] || { echo "usage: $0 <console-build-dir> <binary>..." >&2; exit 2; }
index="$1/index.html"
shift
[ -f "$index" ] || { echo "console-embed-check: no console build at $index" >&2; exit 1; }
asset="$(grep -o 'assets/[A-Za-z0-9._-]*\.js' "$index" | head -n 1)"
[ -n "$asset" ] || { echo "console-embed-check: $index names no assets/*.js" >&2; exit 1; }
status=0
for binary in "$@"; do
  if grep -F -q "$asset" "$binary"; then
    echo "console-embed-check: $binary embeds $asset"
  else
    echo "console-embed-check: $binary does not embed the console build ($asset)" >&2
    status=1
  fi
done
exit "$status"
