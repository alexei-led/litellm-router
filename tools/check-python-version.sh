#!/bin/sh
set -eu

case $#:$* in
0: | 1:--image) ;;
*)
  printf 'Usage: %s [--image]\n' "$0" >&2; exit 2
  ;;
esac

root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"
IFS= read -r expected <.python-version
if ! printf '%s\n' "$expected" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$'; then
  printf '.python-version must contain an exact CPython release\n' >&2
  exit 1
fi

# Inspect the scalar setup-uv inputs without installing a YAML parser.
awk -v expected="$expected" -v quote="'" '
    /^[[:space:]]+python-version(-file)?:[[:space:]]*/ {
        file_input = $0 ~ /python-version-file:/
        sub(/^[^:]+:[[:space:]]*/, "")
        sub(/[[:space:]]*#.*/, "")
        sub(/[[:space:]]+$/, "")
        if ((substr($0, 1, 1) == quote || substr($0, 1, 1) == "\"") &&
            substr($0, length($0), 1) == substr($0, 1, 1)) {
            $0 = substr($0, 2, length($0) - 2)
        }
        want = file_input ? ".python-version" : expected
        if ($0 != want) {
            printf "%s:%d: expected %s, got %s\n", FILENAME, FNR, want, $0
            bad = 1
        }
        found = 1
    }
    END {
        if (!found) print "No Python version inputs found in CI workflows"
        exit (bad || !found)
    }
' .github/workflows/*.y*ml >&2
printf 'CI Python pins match .python-version (%s)\n' "$expected"

if [ "$#" -eq 1 ]; then
  config=$(docker compose --env-file /dev/null -f deploy/compose/compose.yaml config --no-interpolate --format json)
  image=$(printf '%s\n' "$config" | jq -er '.services["litellm-1"].image')
  # Override the entrypoint so the check cannot start a proxy.
  runtime=$(docker run --rm --network none --entrypoint python "$image" -V)
  if [ "$runtime" != "Python $expected" ]; then
    printf 'Python version mismatch: .python-version has %s; %s uses %s\n' "$expected" "$image" "$runtime" >&2
    exit 1
  fi
  printf '%s matches the pinned LiteLLM image\n' "$runtime"
fi
