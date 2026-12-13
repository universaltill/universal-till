#!/usr/bin/env bash
# Behaviour + wiring test for scripts/ci/ios-ci-gate.sh (ut-docs#8169).
# Builds a throwaway git repo that reproduces the stale-base history: main
# gained an ios/ change after the PR branched, the PR touches only internal/.
# The old gate (`git diff base.sha merge-commit`) saw main's iOS change as the
# PR's own; the new one must not.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
GATE="$HERE/ios-ci-gate.sh"
FILTER="$HERE/ios-changed-files.sh"
WORKFLOW="$HERE/../../.github/workflows/ios-ci.yml"

T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT
FAILS=0

ok() { echo "  ok   $1"; }
bad() { echo "  FAIL $1" >&2; FAILS=$((FAILS + 1)); }
expect() { # <name> <want> <got>
  if [ "$2" = "$3" ]; then ok "$1"; else bad "$1: want '$2', got '$3'"; fi
}

g() { git -C "$T" "$@"; }
commit_file() { # <path> <content>: write, add and commit one file
  mkdir -p "$(dirname "$T/$1")"
  printf '%s\n' "$2" >"$T/$1"
  g add "$1"
  g commit -q -m "edit $1"
}
gate() { (cd "${2:-$T}" && UT_BEFORE="${3:-}" bash "$GATE" "$1" 2>/dev/null); }

g init -q -b main
g config user.email t@example.invalid
g config user.name t
g config gc.auto 0
g config advice.detachedHead false
g config commit.gpgsign false

commit_file internal/x.go "v1"
commit_file ios/a.swift "v1"
A="$(g rev-parse HEAD)"

# PR branch: touches only internal/.
g checkout -q -b pr
commit_file internal/x.go "v2-pr"

# main moves on with an iOS change, then the merge commit (refs/pull/N/merge).
g checkout -q main
commit_file ios/a.swift "v2-main"
B="$(g rev-parse HEAD)"
g checkout -q --detach "$B"
g merge -q --no-ff -m "Merge pr into main" pr
M="$(g rev-parse HEAD)"

echo "ios-ci-gate_test: stale-base repro"
if g diff --name-only "$A" "$M" | bash "$FILTER"; then
  ok "fixture reproduces the bug (old formula sees main's iOS change)"
else
  bad "fixture does not reproduce the stale-base bug"
fi
expect "pull_request, PR touches only internal/ -> false" false "$(gate pull_request)"

echo "ios-ci-gate_test: PR touching iOS"
g checkout -q -b pr-ios "$A"
commit_file ios/b.swift "new"
g checkout -q --detach "$B"
g merge -q --no-ff -m "Merge pr-ios" pr-ios
expect "pull_request, PR touches ios/ -> true" true "$(gate pull_request)"
g reset -q --hard "$B"
g checkout -q -b pr-mobile "$A"
commit_file mobile/m.go "new"
g checkout -q --detach "$B"
g merge -q --no-ff -m "Merge pr-mobile" pr-mobile
expect "pull_request, PR touches mobile/ -> true" true "$(gate pull_request)"

echo "ios-ci-gate_test: fail-safe"
g reset -q --hard "$M"
SHALLOW="$T-shallow"
git clone -q --depth=1 "file://$T" "$SHALLOW"
expect "pull_request, parent missing (shallow depth 1) -> true" true "$(gate pull_request "$SHALLOW")"
rm -rf "$SHALLOW"
g checkout -q --detach "$B"
expect "pull_request, HEAD is not a merge -> true" true "$(gate pull_request)"

echo "ios-ci-gate_test: push"
g checkout -q --detach "$M"
expect "push, before has only non-iOS changes -> false" false "$(gate push "$T" "$B")"
expect "push, before is old enough to include iOS -> true" true "$(gate push "$T" "$A")"
expect "push, all-zero before -> true" true "$(gate push "$T" 0000000000000000000000000000000000000000)"
expect "push, unknown before -> true" true "$(gate push "$T" 1111111111111111111111111111111111111111)"
expect "push, empty before -> true" true "$(gate push "$T" "")"

echo "ios-ci-gate_test: other events"
expect "workflow_dispatch -> true" true "$(gate workflow_dispatch)"
expect "unknown event -> true" true "$(gate schedule)"
rc=0
(cd "$T" && bash "$GATE" >/dev/null 2>&1) || rc=$?
expect "no argument -> exit 2" 2 "$rc"

echo "ios-ci-gate_test: wiring in ios-ci.yml"
if grep -q '^  workflow_dispatch:' "$WORKFLOW"; then ok "has workflow_dispatch trigger"; else bad "ios-ci.yml lacks workflow_dispatch"; fi
if grep -q 'pull_request\.base\.sha' "$WORKFLOW"; then bad "ios-ci.yml still reads pull_request.base.sha"; else ok "no pull_request.base.sha"; fi
expect "ios-ci-gate.sh invoked twice (changes + anchor)" 2 "$(grep -c 'bash scripts/ci/ios-ci-gate\.sh' "$WORKFLOW" || true)"
expect "both checkouts use fetch-depth: 2" 2 "$(grep -c 'fetch-depth: 2' "$WORKFLOW" || true)"
expect "gate steps keep id: filter" 2 "$(grep -c 'id: filter' "$WORKFLOW" || true)"

if [ "$FAILS" -ne 0 ]; then
  echo "ios-ci-gate_test: $FAILS failure(s)" >&2
  exit 1
fi
echo "ios-ci-gate_test: all ok"
