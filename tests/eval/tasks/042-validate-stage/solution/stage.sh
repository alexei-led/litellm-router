#!/bin/sh
set -eu
stage=${1-dev}
case $#:$stage in
  0:dev|1:dev|1:preview) printf '%s\n' "$stage" ;;
  *) printf 'usage: stage.sh [dev|preview]\n' >&2; exit 2 ;;
esac
