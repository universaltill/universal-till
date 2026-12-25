#!/usr/bin/env bash
# Regression test for scripts/ci/guard-cloud-floors.sh (ut-docs#7436).
set -euo pipefail
cd "$(dirname "$0")/../.."
GUARD="$(pwd)/scripts/ci/guard-cloud-floors.sh"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
fail=0
printf '# comment\n\n0.46.0 a/b.go owner_checked\n' >"$TMP/floors.txt"

expect() { # name want-exit root args...
    local name="$1" want="$2" root="$3"; shift 3
    local got=0
    UT_REPO_ROOT="$root" UT_CLOUD_FLOORS="$TMP/floors.txt" bash "$GUARD" "$@" >"$TMP/out" 2>&1 || got=$?
    if [ "$got" != "$want" ]; then
        echo "FAIL: ${name}: exit ${got}, want ${want}"; cat "$TMP/out"; fail=1
    else
        echo "ok: ${name}"
    fi
}

mkdir -p "$TMP/without/a" "$TMP/with/a"
echo 'package a' >"$TMP/without/a/b.go"
printf 'package a\n// owner_checked\n' >"$TMP/with/a/b.go"
expect "below the floor, without the code" 0 "$TMP/without" v0.45.9
expect "at the floor, without the code" 1 "$TMP/without" v0.46.0
expect "above the floor, without the code" 1 "$TMP/without" v0.100.0
expect "above the floor, file missing" 1 "$TMP/none" v1.0.0
expect "at the floor, with the code" 0 "$TMP/with" v0.46.0
expect "0.9 is below 0.46" 0 "$TMP/without" v0.9.99
expect "non-semver refuses" 1 "$TMP/with" 0.46.0
expect "no tag is a usage error" 2 "$TMP/with"
printf '0.46 a/b.go\n' >"$TMP/floors.txt"
expect "a bad table line refuses" 1 "$TMP/with" v0.46.0
# The real table is well formed on this tree (below the floor only the lines
# are checked); at the floor it may name only missing markers, never a bad
# line: whether the code is in depends on which pull requests have merged.
got=0; bash "$GUARD" v0.45.9 >"$TMP/out" 2>&1 || got=$?
if [ "$got" = 0 ]; then
    echo "ok: real table well formed"
else
    echo "FAIL: real table: exit ${got}"; cat "$TMP/out"; fail=1
fi
bash "$GUARD" v0.46.0 >"$TMP/out" 2>&1 || true
if grep -q "bad line" "$TMP/out"; then
    echo "FAIL: real table at the floor"; cat "$TMP/out"; fail=1
else
    echo "ok: real table at the floor names only missing markers"
fi
exit "$fail"
