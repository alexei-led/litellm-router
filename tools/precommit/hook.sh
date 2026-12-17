#!/usr/bin/env bash
# One staged-file check, invoked by prek. Missing formatters and linters skip
# with a warning because CI enforces all of them. gitleaks is different: the
# owner decided a missing or wrongly pinned gitleaks fails the hook.
set -euo pipefail

GITLEAKS_VERSION=8.30.1
name=$1
shift

skip() {
  printf 'prek: %s is not installed; skipping %s (CI enforces it)\n' "$1" "$name" >&2
  exit 0
}

case $name in
gofmt)
  command -v gofmt >/dev/null || skip gofmt
  out=$(gofmt -l "$@")
  if [[ -n $out ]]; then
    printf 'gofmt would rewrite these files (run gofmt -w on them):\n%s\n' "$out" >&2
    exit 1
  fi
  ;;
ruff-check)
  command -v uv >/dev/null || skip uv
  uv run --locked --python "$(<.python-version)" ruff check --force-exclude -- "$@"
  ;;
ruff-format)
  command -v uv >/dev/null || skip uv
  uv run --locked --python "$(<.python-version)" ruff format --check --force-exclude -- "$@"
  ;;
shellcheck | shfmt | markdownlint-cli2 | hadolint)
  command -v "$name" >/dev/null || skip "$name"
  command -v make >/dev/null || skip make
  pins=$(make -s hook-tool-pins)
  read -r shellcheck_v shfmt_v markdownlint_v hadolint_v <<<"$pins"
  found=$("$name" --version)
  case $name in
  shellcheck) [[ $found == *"version: $shellcheck_v"$'\n'* ]] ;;
  shfmt) [[ ${found#v} == "$shfmt_v" ]] ;;
  markdownlint-cli2) [[ $found == "markdownlint-cli2 v$markdownlint_v "* ]] ;;
  hadolint) [[ $found == *" $hadolint_v" ]] ;;
  esac || {
    printf 'Use the %s version pinned in Makefile\n' "$name" >&2; exit 1
  }
  if [[ $name == shfmt ]]; then
    shfmt -d "$@"
  else
    "$name" "$@"
  fi
  ;;
gitleaks-staged | gitleaks-history)
  if ! command -v gitleaks >/dev/null; then
    printf 'gitleaks %s is required\n' "$GITLEAKS_VERSION" >&2
    exit 1
  fi
  found=$(gitleaks version)
  if [[ $found != "$GITLEAKS_VERSION" ]]; then
    printf 'prek: gitleaks %s is required, found %s\n' "$GITLEAKS_VERSION" "$found" >&2
    exit 1
  fi
  if [[ $name == gitleaks-staged ]]; then
    gitleaks git --staged --redact --no-banner .
  else
    gitleaks git --redact --no-banner "$@" .
  fi
  ;;
*)
  printf 'Unknown pre-commit hook: %s\n' "$name" >&2
  exit 2
  ;;
esac
