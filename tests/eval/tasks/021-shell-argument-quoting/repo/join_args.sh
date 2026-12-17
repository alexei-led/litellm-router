#!/bin/sh
set -eu
for arg in $@; do
  printf '%s\n' "$arg"
done
