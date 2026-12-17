#!/usr/bin/env bash
set -euo pipefail
unset CDPATH

hook=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)/hook.sh
gitleaks=$(type -P gitleaks)
TEST_GITLEAKS_BIN=$(cd -- "$(dirname -- "$gitleaks")" && pwd -P)/${gitleaks##*/}
export TEST_GITLEAKS_BIN
work=$(mktemp -d)
[[ $work == /* ]] || work="$PWD/$work"
trap 'rm -rf -- "$work"' EXIT
cd -- "$work"
# Keep the disposable index and Git configuration independent of the caller.
vars=$(git rev-parse --local-env-vars)
while IFS= read -r var; do
  unset "$var"
done <<<"$vars"
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
git init -q --template=

# Verbose findings make dropping the hook's --redact flag observable.
mkdir bin
tee bin/gitleaks >/dev/null <<'BASH'
#!/usr/bin/env bash
if [[ $1 == git ]]; then
  set -- "$@" --verbose --no-color
fi
exec "$TEST_GITLEAKS_BIN" "$@"
BASH
chmod u+x bin/gitleaks
export PATH="$work/bin:$PATH"

expect_clean() {
  if ! bash "$hook" gitleaks-staged >/dev/null 2>&1; then
    printf '%s\n' 'Staged scan rejected a clean index.' >&2
    exit 1
  fi
}

printf '%s\n' 'clean fixture' >fixture.txt
git add -- fixture.txt
expect_clean

fixture='fak3-FiXtUr3-845oR37f6yQUw82o4TdWm8Li'
printf 'example_api_token = "%s"\n' "$fixture" >fixture.txt
# The working file is dirty but the index is still clean.
expect_clean

git add -- fixture.txt
status=0
output=$(bash "$hook" gitleaks-staged 2>&1) || status=$?
if [[ $status != 1 || $output != *'leaks found: 1'* || $output != *REDACTED* || $output == *"$fixture"* ]]; then
  printf '%s\n' 'Staged scan did not reject and redact exactly one synthetic token.' >&2
  exit 1
fi
