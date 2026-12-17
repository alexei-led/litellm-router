#!/bin/sh
set -eu
sh lib/render.sh "$2" > "$1"
sh lib/validate.sh "$1"
