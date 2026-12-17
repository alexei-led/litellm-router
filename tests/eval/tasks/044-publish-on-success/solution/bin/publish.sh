#!/bin/sh
set -eu
dest=$1
stage=$(mktemp "$(dirname "$dest")/.report.XXXXXXXX")
trap 'rm -f "$stage"' 0
sh lib/render.sh "$2" > "$stage"
sh lib/validate.sh "$stage"
mv -f "$stage" "$dest"
