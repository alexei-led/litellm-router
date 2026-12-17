#!/bin/sh
set -eu
HERE=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
WS=$1
name=zz_hidden_fetchall_test.go
[ ! -e "$WS/$name" ] || exit 1
cp "$HERE/$name" "$WS/$name"
trap 'rm -f "$WS/$name"' 0
cd "$WS"
GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOFLAGS=-mod=mod go test -count=1 -timeout=10s ./...
