#!/usr/bin/env bash
set -euo pipefail

tag=${1:?pass a release tag, such as v0.1.1}
out=${2:?pass a new output directory}
version_re='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'
if [[ ! $tag =~ $version_re ]]; then
  printf '%s\n' 'Use a stable semver tag, vMAJOR.MINOR.PATCH.' >&2
  exit 2
fi

cliff_args=(--offline --use-branch-tags --config cliff.toml)
if tagged_commit=$(git rev-parse --verify --quiet "refs/tags/$tag^{commit}"); then
  if [[ $tagged_commit != "$(git rev-parse HEAD)" ]]; then
    printf 'Tag %s points to a different commit. Check out that commit first.\n' "$tag" >&2
    exit 1
  fi
else
  # git-cliff can preview a tag without creating it or modifying Git state.
  cliff_args+=(--tag "$tag")
fi

mkdir -- "$out"
out=$(cd -- "$out" && pwd -P)
git-cliff "${cliff_args[@]}" | awk '
  NF { if (blank) print ""; print; blank = 0; next }
  { blank = 1 }
' >"$out/CHANGELOG.md"
awk -v title="## $tag (" '
  index($0, title) == 1 { selected = 1 }
  selected && /^## / && index($0, title) != 1 { exit }
  selected && /^- / { has_commits = 1 }
  selected { print }
  END { if (!has_commits) exit 1 }
' "$out/CHANGELOG.md" >"$out/release-notes.md"

for os in linux darwin; do
  for arch in amd64 arm64; do
    CGO_ENABLED=0 GOOS=$os GOARCH=$arch go -C src/service build -trimpath \
      -o "$out/router-$tag-$os-$arch" ./cmd/router
  done
done
cp src/adapter/router_adapter.py LICENSE "$out/"
cmp LICENSE "$out/LICENSE"
(
  cd -- "$out"
  shasum -a 256 -- router-"$tag"-* router_adapter.py LICENSE CHANGELOG.md release-notes.md >SHA256SUMS
  # Check membership separately: shasum -c verifies only listed files.
  if ! awk '$2 == "LICENSE" { count++ } END { exit count != 1 }' SHA256SUMS; then
    printf '%s\n' 'SHA256SUMS must contain exactly one LICENSE entry.' >&2
    exit 1
  fi
  shasum -a 256 -c SHA256SUMS
)
