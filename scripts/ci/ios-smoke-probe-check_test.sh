#!/usr/bin/env bash
#
# Self-test for ios-smoke-probe-check.py (ut-docs#7448): the launch smoke's
# sell-screen assertions. Each broken report must fail, a good one must pass.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
check="$HERE/ios-smoke-probe-check.py"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

good='{"path":"/","sale_screen":true,"inner_width":375,"scroll_width":375,"clicked":false}'

expect_pass() {
  printf '%s' "$2" >"$tmp/r.json"
  python3 "$check" "$tmp/r.json" ${3:+"$3"} >/dev/null 2>&1 || { echo "FAIL: $1 should pass"; exit 1; }
}
expect_fail() {
  printf '%s' "$2" >"$tmp/r.json"
  if python3 "$check" "$tmp/r.json" ${3:+"$3"} >/dev/null 2>&1; then
    echo "FAIL: $1 should fail"
    exit 1
  fi
}

expect_pass "good report" "$good"
expect_pass "good report, expected width 375" "$good" 375
expect_pass "scroll narrower than window" \
  '{"path":"/","sale_screen":true,"inner_width":820,"scroll_width":800,"clicked":false}'
expect_fail "wrong path (login page)" \
  '{"path":"/login","sale_screen":true,"inner_width":375,"scroll_width":375,"clicked":false}'
expect_fail "not the sale screen (first-run)" \
  '{"path":"/","sale_screen":false,"inner_width":375,"scroll_width":375,"clicked":false}'
expect_fail "horizontal overflow by 1 px" \
  '{"path":"/","sale_screen":true,"inner_width":375,"scroll_width":376,"clicked":false}'
expect_fail "wrong width (iPhone SE must be 375)" \
  '{"path":"/","sale_screen":true,"inner_width":390,"scroll_width":390,"clicked":false}' 375
expect_fail "malformed JSON" 'not json {'
expect_fail "missing field" '{"path":"/"}'
expect_fail "non-integer width" \
  '{"path":"/","sale_screen":true,"inner_width":"375","scroll_width":375,"clicked":false}'
if python3 "$check" "$tmp/absent.json" >/dev/null 2>&1; then
  echo "FAIL: a missing report file should fail"
  exit 1
fi
echo "ios-smoke-probe-check: OK"
