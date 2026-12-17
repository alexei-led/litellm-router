#!/bin/sh
set -eu
LC_ALL=C
export LC_ALL
root=$(CDPATH='' cd "$(dirname "$0")/.." && pwd)
succeeded=0
failed=0
for file in "$1"/*.job; do
  [ -f "$file" ] || continue
  if sh "$root/lib/job.sh" "$file"; then
    succeeded=$((succeeded + 1))
  else
    failed=$((failed + 1))
  fi
done
printf 'succeeded=%s failed=%s\n' "$succeeded" "$failed"
[ "$failed" -eq 0 ]
