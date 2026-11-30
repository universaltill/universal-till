#!/usr/bin/env bash
#
# Regression test for guard-tse-driver-tags.sh (ADR-0229): fixture trees in a
# fresh mktemp dir prove it fails a release build line, a Makefile, a Dockerfile
# and a non-test workflow step that name the tags, passes CI go test/go vet
# lines and comments, and passes on the real tree.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
GUARD="${ROOT_DIR}/scripts/ci/guard-tse-driver-tags.sh"
FAIL_COUNT=0

WORK="$(mktemp -d)"
# shellcheck disable=SC2317
cleanup() { rm -rf -- "${WORK:?}"; }
trap cleanup EXIT
REPO="${WORK}/repo"

reset_tree() {
  rm -rf -- "${REPO:?}"
  mkdir -p "${REPO}/.github/workflows"
  echo 'build:' >"${REPO}/Makefile"
  echo 'jobs: {}' >"${REPO}/.github/workflows/release.yml"
}

expect() { # name want(0|1)
  local name="$1" want="$2" got=0
  bash "${GUARD}" "${REPO}" >/dev/null 2>&1 || got=1
  if [ "${got}" -ne "${want}" ]; then
    echo "FAIL: ${name} (want exit ${want}, got ${got})" >&2
    FAIL_COUNT=$((FAIL_COUNT + 1))
  else
    echo "ok: ${name}"
  fi
}

reset_tree
expect "clean tree passes" 0

reset_tree
echo '      - run: go build -tags tsecryptovision ./cmd/x' >>"${REPO}/.github/workflows/release.yml"
expect "release workflow build line fails" 1

reset_tree
echo '	go build -tags "desktop tsesim" .' >>"${REPO}/Makefile"
expect "Makefile fails" 1

reset_tree
echo 'RUN go build -tags tsecryptovision .' >"${REPO}/Dockerfile"
expect "Dockerfile fails" 1

reset_tree
echo '      - run: go test -race -tags "tsesim tsecryptovision" ./internal/fiscal/tse/...' >"${REPO}/.github/workflows/ci.yml"
echo '      - run: go vet -tags tsecryptovision ./internal/fiscal/tse/...' >>"${REPO}/.github/workflows/ci.yml"
expect "CI go test and go vet lines pass" 0

reset_tree
echo '# build with -tags tsecryptovision only locally' >>"${REPO}/Makefile"
expect "comment passes" 0

reset_tree
echo '      - run: go build -tags tsecryptovision ./...' >"${REPO}/.github/workflows/ci.yml"
expect "CI go build (a build, not a test) fails" 1

reset_tree
echo '      - run: go test ./internal/fiscal/tse/... && go build -tags tsesim ./cmd/x' >"${REPO}/.github/workflows/ci.yml"
expect "a go test line that also builds with the tag fails" 1

reset_tree
printf 'builds:\n  - id: linux\n    flags: [-trimpath]\n' >"${REPO}/.goreleaser.yaml"
expect "goreleaser build without the release tag fails" 1

reset_tree
printf 'builds:\n  - id: linux\n    flags: [-trimpath, -tags=release]\n' >"${REPO}/.goreleaser.yaml"
expect "goreleaser build with the release tag passes" 0

reset_tree
echo '          CGO_ENABLED=1 go build -trimpath -tags desktop -o x ./cmd/y' >>"${REPO}/.github/workflows/release.yml"
expect "release workflow go build without the release tag fails" 1

reset_tree
echo '          CGO_ENABLED=1 go build -trimpath -tags desktop,release -o x ./cmd/y' >>"${REPO}/.github/workflows/release.yml"
expect "release workflow go build with the release tag passes" 0

reset_tree
mkdir -p "${REPO}/android/app"
printf '"gomobile", "bind",\n"-ldflags", "x",\n' >"${REPO}/android/app/build.gradle.kts"
expect "gomobile bind without the release tag fails" 1
printf '"gomobile", "bind",\n"-tags", "release",\n' >"${REPO}/android/app/build.gradle.kts"
expect "gomobile bind with the release tag passes" 0

got=0
bash "${GUARD}" "${ROOT_DIR}" >/dev/null 2>&1 || got=1
if [ "${got}" -ne 0 ]; then
  echo "FAIL: real tree must pass" >&2
  FAIL_COUNT=$((FAIL_COUNT + 1))
else
  echo "ok: real tree passes"
fi

[ "${FAIL_COUNT}" -eq 0 ] || { echo "${FAIL_COUNT} failure(s)" >&2; exit 1; }
