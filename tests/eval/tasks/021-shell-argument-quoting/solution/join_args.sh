#!/bin/sh
set -eu
if [ "${1:-}" = "--count" ]; then
  shift
  printf '%s\n' "$#"
  exit 0
fi
for arg in "$@"; do
  printf '%s\n' "$arg"
done
