#!/bin/sh
set -eu
HERE=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
exec uv run --no-project python3 "$HERE/check.py" "$1"
