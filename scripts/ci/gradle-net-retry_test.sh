#!/usr/bin/env bash
# Test of gradle-net-retry.sh with a fake gradlew, plus the wiring: the jobs
# that build Android resolve their dependencies in a step of their own, and the
# release job does so before any signing secret exists.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${ROOT_DIR}"
SCRIPT="scripts/ci/gradle-net-retry.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "${TMP}"' EXIT
fails=0
pass() { echo "PASS: $1"; }
fail() { echo "FAIL: $1" >&2; fails=$((fails + 1)); }

# A fake gradlew: fails with the text in $TMP/error (exit 7) until its
# $TMP/ok_at-th call, then succeeds. It logs each call's arguments.
cat >"${TMP}/gradlew" <<'EOF'
#!/usr/bin/env bash
here="$(dirname "$0")"
echo "$*" >>"${here}/calls"
if [ "$(wc -l <"${here}/calls")" -ge "$(cat "${here}/ok_at")" ]; then
  echo "BUILD SUCCESSFUL"
  exit 0
fi
cat "${here}/error" >&2
exit 7
EOF
chmod +x "${TMP}/gradlew"

# check <name> <ok_at> <want exit> <want calls> <error text>
check() {
  local rc=0 calls
  : >"${TMP}/calls"
  echo "$2" >"${TMP}/ok_at"
  printf '%s\n' "$5" >"${TMP}/error"
  bash "${SCRIPT}" 3 0 -- "${TMP}/gradlew" assembleX "-Pa=b c" >"${TMP}/out" 2>&1 || rc=$?
  calls="$(wc -l <"${TMP}/calls" | tr -d ' ')"
  if [ "${rc}" = "$3" ] && [ "${calls}" = "$4" ]; then
    pass "$1"
  else
    fail "$1: exit ${rc} (want $3), ${calls} call(s) (want $4)"
    cat "${TMP}/out" >&2
  fi
}

GET="Could not GET 'https://repo.maven.apache.org/maven2/a/b/1/b-1.pom'."
R429="   > ${GET} Received status code 429 from server: Too Many Requests"

check "a good build runs once" 1 0 1 ""
check "429 twice, then good" 3 0 3 "${R429}"
if grep -qx 'assembleX -Pa=b c' "${TMP}/calls"; then pass "arguments are passed on unchanged"; else fail "arguments changed: $(cat "${TMP}/calls")"; fi
check "503 once, then good" 2 0 2 "   > ${GET} Received status code 503 from server: Service Unavailable"
check "429 for ever: gives up after 3, Gradle's exit code" 99 7 3 "${R429}"
check "read timeout under a download is repeated" 2 0 2 "   > ${GET}
      > Read timed out"
check "DNS failure under a download is repeated" 2 0 2 "   > Could not get resource 'https://dl.google.com/a.pom'.
      > java.net.UnknownHostException: dl.google.com"
check "the wrapper's own download, 502" 2 0 2 'Exception in thread "main" java.io.IOException: Server returned HTTP response code: 502 for URL: https://services.gradle.org/distributions/gradle-8.11.1-bin.zip'

# Gradle 8.11.1 prints no network cause for a plugin (same text with a
# dead proxy and with a real 429, 503 and 404).
check "a plugin lookup without an answer is repeated" 2 0 2 "Plugin [id: 'com.android.application', version: '8.7.3', apply: false] was not found in any of the following sources:
- Plugin Repositories (could not resolve plugin artifact 'com.android.application:com.android.application.gradle.plugin:8.7.3')"
check "a Kotlin compile error is not repeated" 2 7 1 "e: file:///w/A.kt:3:5 Unresolved reference: x
> Compilation error. See log for more details"
check "a javac error is not repeated" 2 7 1 "/w/A.java:3: error: cannot find symbol"
check "a compile error beside a 429 is not repeated" 2 7 1 "${R429}
e: file:///w/A.kt:3:5 Unresolved reference: x"
check "a failed test is not repeated" 2 7 1 "There were failing tests. See the report"
check "a missing version (404) is not repeated" 2 7 1 "   > ${GET} Received status code 404 from server: Not Found"
check "forbidden (403) is not repeated" 2 7 1 "   > ${GET} Received status code 403 from server: Forbidden"
check "'timed out' without a download is not repeated" 2 7 1 "UpdateLogicTest: the server timed out"
check "a signing failure is not repeated" 2 7 1 "Keystore was tampered with, or password was incorrect"

# The pause grows: 1 s, then 2 s.
echo 3 >"${TMP}/ok_at"
: >"${TMP}/calls"
echo "${R429}" >"${TMP}/error"
bash "${SCRIPT}" 3 1 -- "${TMP}/gradlew" x >"${TMP}/out" 2>&1 || fail "growing pause run failed"
if grep -q 'next try in 1s' "${TMP}/out" && grep -q 'next try in 2s' "${TMP}/out"; then pass "the pause doubles"; else fail "the pause does not double"; fi

for args in "" "3 1 gradlew" "0 1 -- x" "3 x -- y"; do
  rc=0
  # shellcheck disable=SC2086
  bash "${SCRIPT}" ${args} >/dev/null 2>&1 || rc=$?
  if [ "${rc}" = 2 ]; then pass "refuses bad usage: '${args}'"; else fail "bad usage '${args}' gave ${rc}"; fi
done

# --- wiring ---------------------------------------------------------------
# job <file> <job name>: that job's lines without comments.
job() { awk -v j="  $2:" '$0 == j {on=1; next} on && /^  [a-z_-]+:/ {exit} on' "$1" | grep -vE '^ *#'; }
# first <text> <regex>: first matching line number, or nothing.
first() { awk -v re="$2" '$0 ~ re && !n {n = NR} END {print n}' <<<"$1"; }

wired() { # <file> <job> <build task regex>
  local body res build
  body="$(job "$1" "$2")"
  res="$(first "${body}" 'gradle-net-retry\.sh .*gradlew .*resolveBuildDependencies')"
  build="$(first "${body}" "gradlew .*$3")"
  if [ -n "${res}" ] && [ -n "${build}" ] && [ "${res}" -lt "${build}" ]; then
    pass "$1 ($2): dependencies are resolved before the build"
  else
    fail "$1 ($2): no resolveBuildDependencies step before the build (${res:-none} / ${build:-none})"
  fi
  # The build fetches aapt2 itself, so it needs the same protection.
  if [ -n "$(awk -v t="$3" '/gradlew / && $0 ~ t && (/gradle-net-retry\.sh/ || /again\[@\]/)' <<<"${body}")" ]; then
    pass "$1 ($2): the build itself is repeated on a network failure"
  else
    fail "$1 ($2): the build is not run through gradle-net-retry.sh"
  fi
}
wired .github/workflows/release.yml android-app assembleArm64Release
wired .github/workflows/android-ci.yml compile assembleArm64Debug
wired .github/workflows/play-publish.yml build bundlePlayRelease

rel="$(job .github/workflows/release.yml android-app)"
res="$(first "${rel}" 'resolveBuildDependencies')"
key="$(first "${rel}" 'ANDROID_KEYSTORE_BASE64')"
if [ -n "${res}" ] && [ -n "${key}" ] && [ "${res}" -lt "${key}" ]; then
  pass "release.yml resolves before the signing key is decoded"
else
  fail "release.yml must resolve dependencies before the signing key exists"
fi
# A signing job never reads a shared Gradle cache.
for spec in release.yml:android-app play-publish.yml:build play-publish.yml:sign; do
  body="$(job ".github/workflows/${spec%%:*}" "${spec##*:}")"
  if grep -qE 'cache: *.?gradle|setup-gradle|actions/cache' <<<"${body}"; then
    fail "${spec}: a job that leads to a signed app must not use a Gradle cache"
  else
    pass "${spec}: no Gradle cache"
  fi
done

[ "${fails}" -eq 0 ] || { echo "${fails} failure(s)" >&2; exit 1; }
echo "gradle-net-retry_test: all passed"
