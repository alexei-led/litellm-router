#!/usr/bin/env bash
set -euo pipefail

# Install the two Linux x64 linters that do not use Go or npm packages.
shellcheck_version=$1
hadolint_version=$2
: "${RUNNER_TEMP:?RUNNER_TEMP must name the CI scratch directory}"
bin="$RUNNER_TEMP/lint-bin"
mkdir -p "$bin"
work=$(mktemp -d "$RUNNER_TEMP/lint-downloads.XXXXXXXX")
trap 'rm -f -- "$work/shellcheck.tar.xz" "$work/hadolint"; rmdir -- "$work"' EXIT

curl -fsSL --retry 3 -o "$work/shellcheck.tar.xz" \
  "https://github.com/koalaman/shellcheck/releases/download/v${shellcheck_version}/shellcheck-v${shellcheck_version}.linux.x86_64.tar.xz"
printf '%s  %s\n' 28827970d4166f58329182a0593f506ea54b40e34f18414ff43392baff9dc754 "$work/shellcheck.tar.xz" | sha256sum -c -
tar -xJf "$work/shellcheck.tar.xz" -C "$bin" --strip-components=1 "shellcheck-v${shellcheck_version}/shellcheck"

curl -fsSL --retry 3 -o "$work/hadolint" \
  "https://github.com/hadolint/hadolint/releases/download/v${hadolint_version}/hadolint-linux-x86_64"
printf '%s  %s\n' a61d39d96e6567f80066a978f37374116392ebae7024f1e09130eb1c96402244 "$work/hadolint" | sha256sum -c -
install -m 0755 "$work/hadolint" "$bin/hadolint"
