#!/bin/sh
set -eu
IFS= read -r message < "$1"
printf '%s\n' "$message"
[ "$message" != 'reject' ]
