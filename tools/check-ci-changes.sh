#!/usr/bin/env bash
set -euo pipefail

base=${1:?base required}
head=${2:?head required}
event=${3:?event required}

go=false
python=false
eval=false
integration=false
docs=false
capability=false
lint=false

all() {
  go=true python=true eval=true integration=true docs=true lint=true capability=true
}

# Diff PRs from the merge base and pushes from the previous ref tip. Treat a
# deletion and addition as separate paths so renames check both file classes.
if ! git cat-file -e "$base^{commit}" 2>/dev/null; then
  if [[ $event != push ]]; then
    printf 'PR base commit is unavailable.\n' >&2
    exit 1
  fi
  all # Initial or force push: do not guess what stayed the same.
else
  changed=$(mktemp)
  trap 'rm -f -- "$changed"' EXIT
  range=("$base" "$head")
  if [[ $event == pull_request ]]; then range=("$base...$head"); fi
  git diff --name-only --no-renames -z "${range[@]}" -- >"$changed"
  while IFS= read -r -d '' path; do
    docs=true # Code paths may be link destinations, especially on rename.
    case $path in
    .github/* | Makefile | .python-version | uv.lock | pyproject.toml | .editorconfig | .golangci.yaml | ruff.toml | tools/check-python-version.sh | tools/check-repo.sh | tools/check-lint-tools.sh | tools/check-ci-changes.sh | tools/check-secrets.sh | tools/release-bundle.sh | cliff.toml)
      all
      ;;
    tests/eval/tasks/*)
      eval=true
      ;;
    tools/check-docs-links | .markdownlint-cli2.yaml | *.md | *.svg) ;;
    tools/capability/*)
      capability=true
      ;;
    src/service/*)
      go=true lint=true integration=true
      ;;
    src/adapter/*)
      python=true lint=true integration=true
      ;;
    api/*)
      go=true python=true lint=true integration=true
      ;;
    tests/eval/*)
      eval=true lint=true
      ;;
    deploy/compose/scripts/* | deploy/compose/tests/* | deploy/compose/litellm/config.yaml | deploy/compose/router/catalogs/* | deploy/personal/litellm.*.example.yaml | deploy/personal/*.example.json)
      python=true integration=true lint=true
      ;;
    experiments/perf/r1/* | experiments/adaptive/* | experiments/cache/*)
      python=true lint=true
      ;;
    tests/integration/* | deploy/*)
      integration=true lint=true
      ;;
    docs/* | experiments/*)
      lint=true
      ;;
    *)
      all
      ;;
    esac
  done <"$changed"
fi

printf '%s\n' "go=$go" "python=$python" "eval=$eval" "integration=$integration" "docs=$docs" "lint=$lint" "capability=$capability"
