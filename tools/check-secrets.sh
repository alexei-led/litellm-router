#!/usr/bin/env bash
set -euo pipefail

base=${1:?base required}
head=${2:?head required}
event=${3:?event required}
if [[ $event == pull_request ]]; then
  base=$(git merge-base "$base" "$head")
fi
if [[ $event == push && $base =~ ^0+$ ]]; then
  if ! git cat-file -e "$head^{commit}" 2>/dev/null; then
    printf '%s\n' 'Cannot scan pushed commits: the head commit is unavailable.' >&2
    exit 1
  fi
  range=$head
else
  if ! git cat-file -e "$base^{commit}" 2>/dev/null; then
    printf '%s\n' 'Cannot scan pushed commits: the previous ref tip is unavailable.' >&2
    exit 1
  fi
  range="$base..$head"
fi

version=8.30.1
work=$(mktemp -d)
trap 'rm -f -- "$work/gitleaks.tar.gz" "$work/gitleaks"; rmdir -- "$work"' EXIT
curl -fsSL --retry 3 -o "$work/gitleaks.tar.gz" \
  "https://github.com/gitleaks/gitleaks/releases/download/v$version/gitleaks_${version}_linux_x64.tar.gz"
printf '%s  %s\n' 551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb "$work/gitleaks.tar.gz" | sha256sum -c -
tar -xzf "$work/gitleaks.tar.gz" -C "$work" gitleaks
"$work/gitleaks" git --redact --no-banner --log-opts="$range" .
PATH="$work:$PATH" bash tools/precommit/test-gitleaks.sh
