#!/bin/sh
set -eu
for file in "$1"/*.job; do
  sh lib/job.sh $file
done
