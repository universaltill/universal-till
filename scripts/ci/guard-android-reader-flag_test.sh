#!/usr/bin/env bash
# Regression test for guard-android-reader-flag.sh (ut-docs#7093). Fixture trees only.
set -euo pipefail
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${ROOT_DIR}"
GUARD="scripts/ci/guard-android-reader-flag.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "${TMP}"' EXIT
FAIL=0
R="${TMP}/repo"

mk() { rm -rf "${R}"; mkdir -p "${R}/.github/workflows" "${R}/scripts" "${R}/android"; }
put() { mkdir -p "$(dirname "${R}/$1")"; cat > "${R}/$1"; }
expect() { # label want(0|1) [marker]
  local label="$1" want="$2" marker="${3:-${TMP}/no-such-marker}" rc=0
  bash "${GUARD}" "${R}" "${marker}" >/dev/null 2>&1 || rc=$?
  if { [ "${want}" = 0 ] && [ "${rc}" = 0 ]; } || { [ "${want}" = 1 ] && [ "${rc}" != 0 ]; }; then
    echo "PASS: ${label}"
  else
    echo "FAIL: ${label} (exit ${rc})"; FAIL=$((FAIL + 1))
  fi
}
touch "${TMP}/marker"

mk; echo './gradlew assembleArm64Release' | put .github/workflows/release.yml
expect "release without the reader is fine" 0
mk; printf 'steps:\n  - name: reader\n    run: ./gradlew assembleReaderDebug testReaderDebugUnitTest assembleReaderRelease\n' | put .github/workflows/android-ci.yml
expect "android-ci compile/test step is fine" 0
mk; printf 'steps:\n  - name: reader\n    run: |\n      ./gradlew assembleReaderRelease\n      gh release upload v1 app.apk\n' | put .github/workflows/android-ci.yml
expect "android-ci step that uploads fails" 1
mk; echo './gradlew assembleReaderRelease' | put .github/workflows/release.yml
expect "release.yml naming the reader fails" 1
expect "release.yml naming the reader fails even with the marker" 1 "${TMP}/marker"
mk; echo './gradlew :app:bundleReaderRelease' | put .github/workflows/other.yml
expect "another workflow building it fails" 1
expect "another workflow building it passes with the marker" 0 "${TMP}/marker"
mk; echo 'gradle assembleReaderRelease' | put scripts/build.sh
expect "a script building it fails" 1
mk; echo '# ./gradlew assembleReaderRelease (comment only)' | put .github/workflows/other.yml
expect "a comment is not a build" 0
mk; echo './gradlew -PreaderApp=true assembleDebug' | put .github/workflows/other.yml
expect "-PreaderApp=true elsewhere fails" 1
mk; echo './gradlew -PreaderMode=true assembleArm64Debug' | put .github/workflows/other.yml
expect "the #6538 readerMode property is a different feature" 0

# Review R5: a reader invocation switches the whole build to Kotlin 2.3.21, so it must never also build a shipped
# flavor (app/build.gradle.kts refuses it at graph time; this keeps CI from even trying).
mk; printf 'steps:\n  - name: reader\n    run: ./gradlew assembleReaderDebug assembleArm64Release\n' | put .github/workflows/android-ci.yml
expect "android-ci mixing a reader task with a shipped flavor task fails" 1
mk; printf 'steps:\n  - name: reader\n    run: ./gradlew assembleRelease -PreaderApp=true\n' | put .github/workflows/android-ci.yml
expect "android-ci: -PreaderApp=true with an aggregate task fails" 1
mk; printf 'steps:\n  - name: reader\n    run: ./gradlew testReaderDebugUnitTest testPlayReleaseUnitTest\n' | put .github/workflows/android-ci.yml
expect "android-ci: reader tests with a shipped flavor's tests fails" 1
mk; printf 'steps:\n  - name: shipped\n    run: ./gradlew assembleArm64Debug testArm64DebugUnitTest\n  - name: reader\n    run: ./gradlew assembleReaderDebug testReaderDebugUnitTest\n' | put .github/workflows/android-ci.yml
expect "android-ci: reader and shipped flavors in separate invocations pass" 0

[ "${FAIL}" -eq 0 ] || { echo "${FAIL} case(s) failed" >&2; exit 1; }
echo "guard-android-reader-flag_test: all cases passed"
