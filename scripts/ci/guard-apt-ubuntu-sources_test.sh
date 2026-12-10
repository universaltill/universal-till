#!/usr/bin/env bash
# Regression test for guard-apt-ubuntu-sources.sh (ut-docs#8089). Plants
# workflows under a mktemp dir and points the guard at it.
set -euo pipefail
GUARD="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/guard-apt-ubuntu-sources.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "${TMP}"' EXIT
fails=0
ENS='sudo bash scripts/ci/ensure-ubuntu-apt-sources.sh'

# plant <runs-on> <step-run-line>...   (each arg is one step's one-line run)
plant() {
  local ro="$1"
  shift
  {
    printf 'on: push\njobs:\n  a:\n    runs-on: %s\n    steps:\n' "${ro}"
    local s
    for s in "$@"; do printf '      - run: |\n          %s\n' "${s}"; done
  } >"${TMP}/w.yml"
}

expect() { # expect pass|fail <label>
  local want="$1" label="$2" got
  if bash "${GUARD}" "${TMP}" >"${TMP}/out" 2>&1; then got=pass; else got=fail; fi
  if [ "${got}" = "${want}" ]; then
    echo "ok   - ${label}"
  else
    echo "FAIL - ${label}: guard said ${got}, want ${want}"
    cat "${TMP}/out"
    fails=$((fails + 1))
  fi
}

plant ubuntu-latest 'sudo apt-get update' 'sudo apt-get install -y nsis'
expect fail "apt-get without the ensure step fails"
plant ubuntu-latest "${ENS}" 'sudo apt-get update'
expect pass "ensure step before apt-get passes"
plant ubuntu-latest 'sudo apt-get update' "${ENS}"
expect fail "ensure step after apt-get fails"
plant ubuntu-latest 'npx playwright install --with-deps chromium'
expect fail "playwright --with-deps without ensure fails"
plant ubuntu-latest "${ENS}" 'npx playwright install --with-deps chromium'
expect pass "playwright --with-deps after ensure passes"
plant ubuntu-latest 'npx playwright install chromium'
expect pass "playwright install without --with-deps passes"
plant ubuntu-latest "# sudo apt-get update" 'echo hi'
expect pass "apt-get in a comment passes"
plant macos-15 'brew install x' 'sudo apt-get update'
expect pass "macos job is skipped"
plant windows-latest 'sudo apt-get update'
expect pass "windows job is skipped"
# a literal GitHub expression, not a shell expansion
# shellcheck disable=SC2016
plant '${{ matrix.runner }}' 'sudo apt-get update'
expect fail "matrix runs-on is treated as Linux"
plant ubuntu-latest 'sudo apt-get update # apt-sources:allow local mirror'
expect pass "same-line apt-sources:allow passes"
plant ubuntu-latest 'sudo apt-get -o Acquire::Retries=3 install -y nsis'
expect fail "apt-get with options before install fails"
plant ubuntu-latest "${ENS} && sudo apt-get update"
expect pass "ensure and apt-get on one line passes"
plant ubuntu-latest 'echo no apt here'
expect pass "no apt passes"

mkdir -p "${TMP}/empty"
if bash "${GUARD}" "${TMP}/empty" >/dev/null 2>&1; then
  echo "FAIL - empty dir should fail"
  fails=$((fails + 1))
else
  echo "ok   - empty dir fails (nothing scanned)"
fi

if [ "${fails}" -ne 0 ]; then
  echo "${fails} failure(s)"
  exit 1
fi
echo "all guard-apt-ubuntu-sources cases passed"
