#!/usr/bin/env bash
# Regression test for guard-host-functions.sh (ut-docs#8865). Runs in a
# sandbox copy with tags and a list of its own, never on the real ones.
set -euo pipefail

# shellcheck source=scripts/ci/guard-test-sandbox.sh
source "$(dirname "${BASH_SOURCE[0]}")/guard-test-sandbox.sh"
enter_guard_test_sandbox internal/plugins/wasm_hostfns.go
GUARD=scripts/ci/guard-host-functions.sh
git config user.email t@example.com
git config user.name t
LIST=internal/plugins/hostfunctions.json
GO=internal/plugins/wasm_hostfns.go

fail() {
  echo "FAIL: $1"
  exit 1
}

list() { # name since [name since ...]: every function with the shape i32 -> i32
  local rows=""
  while [[ $# -gt 0 ]]; do
    rows+="${rows:+,}\"$1\":{\"since\":\"$2\",\"params\":[\"i32\"],\"results\":[\"i32\"]}"
    shift 2
  done
  printf '{"oldest_counted_till":"0.10.0","functions":{%s}}\n' "${rows}" >"${LIST}"
}

release() {
  git add -A
  git commit -q --allow-empty -m "$1"
  git tag "$1"
}

ok() { bash "${GUARD}" "$1" >/dev/null 2>&1 || fail "$2"; }
bad() { # tag, text the message must hold, what is wrong
  local out
  if out="$(bash "${GUARD}" "$1" 2>&1)"; then fail "passed, but $3"; fi
  [[ "${out}" == *"$2"* ]] || fail "$3: the message does not name \"$2\": ${out}"
}

# The last release has no list yet: its functions come from the Go file.
printf 'x.Export("old").\n' >"${GO}"
release v0.46.1

list old 0.10.0
ok v0.46.2 "nothing new must pass"
list old 0.10.0 fresh 0.46.2
ok v0.46.2 "a new function with this release must pass"
bad v0.47.0 fresh "the release moved to 0.47.0 and the list still says 0.46.2"
list old 0.10.0 fresh 0.47.0
bad v0.46.2 fresh "the function ships in 0.46.2, earlier than the list says"
list old 0.10.0 fresh 0.46.1
bad v0.46.2 fresh "0.46.1 does not have the function"

# From now on the last release has a list.
list old 0.10.0 fresh 0.46.2
release v0.46.2
ok v0.46.3 "a released function keeps its version"
list old 0.46.3 fresh 0.46.2
bad v0.46.3 old "a released function got a new version without a new shape"
list fresh 0.46.2
bad v0.46.3 old "a released function is gone from the list"

# A changed shape is a new function for a plugin.
list old 0.10.0 fresh 0.46.2
sed 's/"params":\["i32"\],"results":\["i32"\]}}}/"params":["i32","i32"],"results":["i32"]}}}/' "${LIST}" >new.json
cmp -s "${LIST}" new.json && fail "the test did not change the shape"
mv new.json "${LIST}"
bad v0.46.3 fresh "the shape changed and the version did not"
sed 's/"since":"0.46.2"/"since":"0.46.3"/' "${LIST}" >new.json
mv new.json "${LIST}"
ok v0.46.3 "a changed shape with the new version must pass"

# 0.46.10 is newer than 0.46.9, and a pre-release tag is not a release.
list old 0.10.0 fresh 0.46.2
release v0.46.9
release v0.46.10
git tag v0.46.11-rc1
list old 0.10.0 fresh 0.46.2 last 0.46.11
ok v0.46.11 "the previous release is 0.46.10"

if bash "${GUARD}" >/dev/null 2>&1; then fail "no tag given must fail"; fi
if bash "${GUARD}" nonsense >/dev/null 2>&1; then fail "a bad tag must fail"; fi
rm "${LIST}"
if bash "${GUARD}" v0.46.11 >/dev/null 2>&1; then fail "a missing list must fail"; fi
echo "guard-host-functions tests pass"
