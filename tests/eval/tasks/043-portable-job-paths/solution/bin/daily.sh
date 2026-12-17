#!/bin/sh
set -eu
if [ "$#" -ne 1 ]; then
  printf 'usage: daily.sh STATUS_FILE\n' >&2
  exit 2
fi
root=$(CDPATH='' cd "$(dirname "$0")/.." && pwd)
sh "$root/lib/collect.sh" > "$1"
