#!/bin/sh
set -eu
mkdir $1
printf 'ready\n' > "$1/status"
