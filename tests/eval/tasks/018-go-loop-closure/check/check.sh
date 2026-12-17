#!/bin/sh
set -eu
HERE=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
WS=$1
cd "$WS"
export GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOFLAGS=-mod=mod
if [ "$(go list -m -f '{{.GoVersion}}')" != '1.21' ]; then
    printf '%s\n' 'go.mod must declare go 1.21' >&2
    exit 1
fi
name=zz_hidden_closures_test.go
[ ! -e "$WS/$name" ] || exit 1
cp "$HERE/$name" "$WS/$name"
trap 'rm -f "$WS/$name"' 0
go test -count=1 -timeout=10s ./...
