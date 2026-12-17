#!/bin/sh
set -eu
while IFS= read -r line; do
  printf '%s\n' "$line"
  [ "$line" != 'render-error' ] || exit 7
done < "$1"
