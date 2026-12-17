#!/bin/sh
set -eu
total=0
while IFS= read -r line; do
  total=$((total + line))
done < "$1"
printf '%s\n' "$total"
