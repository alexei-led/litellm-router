#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT
printf '1\n\n2\n-3' > "$tmp"
out=$(sh ./sum.sh "$tmp")
[ "$out" = "0" ] || { echo "expected 0, got $out" >&2; exit 1; }
echo ok
