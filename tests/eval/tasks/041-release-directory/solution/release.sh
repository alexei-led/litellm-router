#!/bin/sh
set -eu
mkdir -p "$1"
printf 'ready\n' > "$1/status"
