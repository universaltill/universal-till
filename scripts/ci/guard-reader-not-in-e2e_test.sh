#!/usr/bin/env bash
# Regression test for guard-reader-not-in-e2e.sh (ut-docs#7093, ADR-0235 D10). Fixture trees in a temp dir only.
set -euo pipefail
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${ROOT_DIR}"
GUARD="scripts/ci/guard-reader-not-in-e2e.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "${TMP}"' EXIT
FAIL=0
R="${TMP}/repo"

mk() { rm -rf "${R}"; mkdir -p "${R}/e2e/tests" "${R}/.github/workflows" "${R}/scripts/ci"; }
put() { mkdir -p "$(dirname "${R}/$1")"; cat > "${R}/$1"; }
expect() { # label want(0|1)
  local label="$1" want="$2" rc=0
  bash "${GUARD}" "${R}" >/dev/null 2>&1 || rc=$?
  if { [ "${want}" = 0 ] && [ "${rc}" = 0 ]; } || { [ "${want}" = 1 ] && [ "${rc}" != 0 ]; }; then
    echo "PASS: ${label}"
  else
    echo "FAIL: ${label} (exit ${rc})"; FAIL=$((FAIL + 1))
  fi
}

mk; echo 'go build -ldflags "-X github.com/x/internal/buildinfo.Channel=sideload" -o till .' | put e2e/run-till.sh
expect "a sideload till is fine" 0
mk; echo "// drives the REAL reader.js against a stubbed server; no till has channel reader" | put e2e/tests/reader-resume-in-flight-7093.spec.ts
expect "a stubbed spec that merely says reader is fine" 0
mk; echo 'go build -ldflags "-X github.com/x/internal/buildinfo.Channel=reader" -o till .' | put e2e/run-till.sh
expect "an e2e till stamped channel reader fails" 1
mk; echo "UT_TILL_LDFLAGS='-X buildinfo.Channel=reader'" | put e2e/scripts/docs-shots.sh
expect "the docs-shots harness stamping reader fails" 1
mk; echo 'func init() { buildinfo.SetChannelOnce("reader") }' | put e2e/seed_demo/zz.go
expect "an e2e seed setting the reader channel fails" 1
mk; echo 'restore := buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)' | put e2e/seed_x/main.go
expect "an e2e helper naming ChannelReader fails" 1
mk; printf 'steps:\n  - run: go build -ldflags "-X internal/buildinfo.Channel=reader" .\n' | put .github/workflows/e2e.yml
expect "the e2e workflow stamping reader fails" 1
mk; printf 'steps:\n  - run: ./gradlew assembleReaderDebug\n' | put .github/workflows/docs-shots-determinism.yml
expect "a docs-shots workflow building the reader flavor fails" 1
mk; printf 'docs-shots:\n\tbash e2e/scripts/docs-shots.sh -PreaderApp=true\n' | put Makefile
expect "the Makefile docs-shots target naming readerApp fails" 1
mk; echo '# buildinfo.Channel=reader would be wrong here (comment only)' | put e2e/run-till.sh
expect "a comment is not a stamp" 0
mk; echo 'go test -run TestOnReader ./internal/pages/ # buildinfo.ChannelReader in Go unit tests is fine' | put scripts/other.sh
expect "files outside the e2e/docs-shots surface are not scanned" 0

[ "${FAIL}" -eq 0 ] || { echo "${FAIL} case(s) failed" >&2; exit 1; }
echo "guard-reader-not-in-e2e_test: all cases passed"
