#!/usr/bin/env bash
set -euo pipefail

scan() {
  local base=$1 head=$2 range=$2
  if [[ -n $base ]]; then
    range="$base..$head"
  fi
  bash tools/precommit/hook.sh gitleaks-history --log-opts="$range"
}

# prek passes one range via the pre-commit hook environment. With no base
# (a new ref without a common ancestor), scan its full reachable history.
if [[ -n ${PRE_COMMIT_TO_REF:-} ]]; then
  scan "${PRE_COMMIT_FROM_REF:-}" "$PRE_COMMIT_TO_REF"
else
  # Also accept raw Git pre-push input when invoked directly for testing.
  received=false
  while read -r _local_ref head _remote_ref base; do
    received=true
    [[ $head =~ ^0+$ ]] && continue
    if [[ $base =~ ^0+$ ]]; then
      base=''
    fi
    scan "$base" "$head"
  done
  if ! "$received"; then
    printf '%s\n' 'No pre-push ref range received' >&2
    exit 1
  fi
fi

command -v make >/dev/null || {
  printf '%s\n' 'prek: make is not installed; skipping local checks (CI enforces them)' >&2; exit 0
}
options=()
while read -r target tools; do
  for tool in $tools; do
    if ! command -v "$tool" >/dev/null; then
      printf 'prek: %s is not installed; skipping %s (CI enforces it)\n' "$tool" "$target" >&2
      options+=(-o "$target")
      break
    fi
  done
done <<'TOOLS'
lint-go golangci-lint
lint-python uv
lint-shell shellcheck shfmt
lint-docker hadolint
lint-docs markdownlint-cli2 xmllint python3
lint-workflows go uvx
lint-repo python3
lint-compose uv
test-go go
test-py uv
test-eval uv go
test-e2e-controls uv
check-capability node
TOOLS
if [[ -z ${REDIS_URL:-} ]]; then
  printf '%s\n' 'prek: REDIS_URL is unset; skipping test-go (CI enforces it)' >&2
  options+=(-o test-go)
fi
make ${options[@]+"${options[@]}"} check-fast
