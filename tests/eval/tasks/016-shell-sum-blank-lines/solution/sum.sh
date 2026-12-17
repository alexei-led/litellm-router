#!/bin/sh
set -eu
total=0
while IFS= read -r line || [ -n "$line" ]; do
  [ -z "$line" ] && continue
  total=$((total + line))
done < "$1"
printf '%s\n' "$total"
