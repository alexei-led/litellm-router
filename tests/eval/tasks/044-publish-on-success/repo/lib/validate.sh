#!/bin/sh
set -eu
IFS= read -r first < "$1"
[ "$first" = 'REPORT' ]
