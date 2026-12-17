#!/usr/bin/env bash
set -euo pipefail

reject_matches() {
  local message=$1 status
  shift
  if git grep -nE "$@"; then
    printf '%s\n' "$message" >&2
    return 1
  else
    status=$?
    [[ $status == 1 ]] || return "$status"
  fi
}

reject_matches 'Cite sections, not line numbers in project docs.' \
  '(contract|architecture|gates/README)\.md:[0-9]+' -- tools src api ':(exclude)*.json'

reject_matches 'Pin the tool or package version.' \
  '(go[[:space:]]+(install|run|get)|npx|bunx|npm[[:space:]]+(install|exec)|uv(x|[[:space:]]+tool[[:space:]]+run)).*@latest' \
  -- Makefile .github tools deploy src/service ':(exclude)tools/check-repo.sh'

reject_matches 'Use the strict JSON decoder for new production inputs.' \
  'json\.(Unmarshal|NewDecoder)[[:space:]]*\(' -- 'src/service/**/*.go' \
  ':(exclude)*_test.go' \
  ':(exclude)src/service/internal/contract/decode.go' \
  ':(exclude)src/service/internal/catalog/decode.go' \
  ':(exclude)src/service/cmd/router/valarsso.go' \
  ':(exclude)src/service/internal/contract/fixture/load.go' \
  ':(exclude)src/service/internal/contract/fixture/match.go' \
  ':(exclude)src/service/internal/flow/route.go' \
  ':(exclude)src/service/internal/protocol/ops.go' \
  ':(exclude)src/service/internal/protocol/protocol.go' \
  ':(exclude)src/service/internal/rating/wire.go' \
  ':(exclude)src/service/internal/state/redis/store.go'

# Existing waits: rating deadline (one) and Redis server-clock expiry (two).
# Match each exact path and call at most once. Removing a wait is fine.
sleeps=$(git grep -HE 'time\.Sleep[[:space:]]*\(' -- 'src/service/**/*_test.go' || {
  status=$?
  [[ $status == 1 ]] || exit "$status"
})
allowed=$(printf '%s\n' \
  $'src/service/internal/rating/ollama_test.go:\t\t\t\ttime.Sleep(600 * time.Millisecond)' \
  $'src/service/internal/state/redis/store_test.go:\ttime.Sleep(in.ScopeTTL)' \
  $'src/service/internal/state/redis/store_test.go:\ttime.Sleep(short)')
seen=$'\n'
while IFS= read -r wait; do
  [[ -n $wait ]] || continue
  if [[ $'\n'"$allowed"$'\n' != *$'\n'"$wait"$'\n'* || $seen == *$'\n'"$wait"$'\n'* ]]; then
    printf 'Use a fake clock or synchronization barrier instead of a new test wait: %s\n' "$wait" >&2
    exit 1
  fi
  seen+="$wait"$'\n'
done <<<"$sleeps"

# One source for each shared skill; Claude Code follows the relative link.
check_shared_skills() (
  shopt -s nullglob
  for skill in .agents/skills/* .claude/skills/*; do
    if [[ $skill == .agents/* ]]; then
      [[ -f $skill/SKILL.md ]] || continue
    else
      [[ -L $skill ]] || continue
    fi
    name=${skill##*/}
    link=.claude/skills/$name
    target=../../.agents/skills/$name
    if [[ ! -L $link || ! -f $link/SKILL.md || $(readlink "$link") != "$target" ]]; then
      printf 'Set %s to a relative symlink to %s containing SKILL.md.\n' "$link" "$target" >&2
      exit 1
    fi
  done
)
check_shared_skills

if [[ ${CHECK_BASE:-} =~ ^0+$ ]]; then
  git diff --check "$(git hash-object -t tree /dev/null)" HEAD
elif [[ -n ${CHECK_BASE:-} ]]; then
  git diff --check "$CHECK_BASE"...HEAD
elif git rev-parse --verify --quiet refs/remotes/origin/main >/dev/null; then
  git diff --check origin/main...HEAD
fi
git diff --check HEAD

ignored=$(git ls-files -ci --exclude-standard)
if [[ -n $ignored ]]; then
  printf 'Tracked files match gitignore rules:\n%s\n' "$ignored" >&2
  exit 1
fi
