#!/usr/bin/env bash
# Regression test for guard-android-reader-source.sh (ut-docs#7093). Fixture trees only.
set -euo pipefail
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${ROOT_DIR}"
GUARD="scripts/ci/guard-android-reader-source.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "${TMP}"' EXIT
FAIL=0
R="${TMP}/repo"
OR="android/app/src/main/java/com/universaltill/pos/onreader"

mk() {
  rm -rf "${R}"
  mkdir -p "${R}/${OR}" "${R}/android/app/src/readerReal/java/x" "${R}/android/app/src/main/java/com/universaltill/pos/reader"
  printf 'add("readerImplementation", "com.stripe:stripeterminal-core:1")\nadd("readerImplementation", "com.stripe:stripeterminal-appsondevices:1")\n' > "${R}/android/app/build.gradle.kts"
  printf 'package x\nval u = "stripe://settings/"\n' > "${R}/${OR}/ReaderSettingsTargets.kt"
  printf 'package x\nimport com.stripe.stripeterminal.Terminal\n' > "${R}/android/app/src/readerReal/java/x/Client.kt"
  printf 'package x\nval c = java.net.HttpURLConnection::class\n' > "${R}/${OR}/OnReaderShell.kt"
}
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

mk; expect "a clean tree passes" 0
mk; echo 'val k = "sk_live_abc123"' | put "${OR}/Leak.kt"; expect "a secret key literal fails" 1
mk; echo 'val k = "rk_test_abc"' | put android/app/src/readerReal/java/x/Leak.kt; expect "a restricted key literal fails" 1
mk; echo 'val u = "https://api.stripe.com/v1"' | put android/app/src/readerReal/java/x/Api.kt; expect "a Stripe API host fails" 1
mk; echo 'val c = okhttp3.OkHttpClient()' | put "${OR}/Net.kt"; expect "OkHttp fails" 1
mk; echo 'val c = java.net.HttpURLConnection::class' | put "${OR}/Other.kt"; expect "HttpURLConnection outside OnReaderShell fails" 1
mk; echo 'val u = "stripe://settings/?bypass_admin_menu_passcode=1"' | put android/app/src/main/java/com/universaltill/pos/Main.kt; expect "stripe:// outside the targets file fails" 1
mk; echo 'import com.stripe.stripeterminal.Terminal' | put "${OR}/Sdk.kt"; expect "an SDK import in main fails" 1
mk; echo 'add("readerImplementation", "com.stripe:stripeterminal-taptopay")' >> "${R}/android/app/build.gradle.kts"; expect "taptopay on the reader classpath fails" 1
mk; echo 'add("readerImplementation", "com.stripe:stripeterminal:1")' >> "${R}/android/app/build.gradle.kts"; expect "the top-level artifact fails" 1
mk; echo 'val u = "http://192.168.1.2/api"' | put android/app/src/main/java/com/universaltill/pos/reader/Lan.kt; expect "the #6538 reader package is out of scope" 0
mk; echo '// https://docs.example in a comment' | put "${OR}/Doc.kt"; expect "a comment is not code" 0

[ "${FAIL}" -eq 0 ] || { echo "${FAIL} case(s) failed" >&2; exit 1; }
echo "guard-android-reader-source_test: all cases passed"
