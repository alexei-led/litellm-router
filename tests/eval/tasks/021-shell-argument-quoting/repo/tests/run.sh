#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
out=$(sh ./join_args.sh one "two three" '*')
expected=$(printf 'one\ntwo three\n*')
[ "$out" = "$expected" ] || { printf 'got: %s\n' "$out" >&2; exit 1; }
echo ok
