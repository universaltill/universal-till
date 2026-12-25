#!/usr/bin/env bash
# Regression test for guard-android-play-no-self-update.sh (ut-docs#6409,
# fence for ut-docs#8494). Fixture trees in a fresh mktemp dir only; the last
# case runs the guard on the real tree (read-only).
set -euo pipefail
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${ROOT_DIR}"
GUARD="scripts/ci/guard-android-play-no-self-update.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "${TMP}"' EXIT
FAIL=0
R="${TMP}/repo"
SRC="android/app/src"
PKG="java/com/universaltill/pos"

# A minimal tree shaped like the real one: main, play (with its removal
# manifest), sideload (the real installer) and the Gradle wiring.
mk() {
  rm -rf "${R}"
  mkdir -p "${R}/${SRC}/main/${PKG}" "${R}/${SRC}/play/${PKG}" "${R}/${SRC}/sideload/${PKG}" "${R}/${SRC}/testPlay/${PKG}"
  printf '%s\n' 'package x' 'class MainActivity : SelfUpdateActivity() { fun go() = selfUpdateInstall() }' >"${R}/${SRC}/main/${PKG}/MainActivity.kt"
  printf '%s\n' '<manifest>' '  <uses-permission android:name="android.permission.INTERNET" />' '</manifest>' >"${R}/${SRC}/main/AndroidManifest.xml"
  printf '%s\n' 'package x' 'abstract class SelfUpdateActivity { fun selfUpdateInstall() = Unit }' >"${R}/${SRC}/play/${PKG}/SelfUpdateActivity.kt"
  {
    printf '%s\n' '<manifest xmlns:tools="t">'
    for p in REQUEST_INSTALL_PACKAGES UPDATE_PACKAGES_WITHOUT_USER_ACTION INSTALL_PACKAGES DELETE_PACKAGES; do
      printf '%s\n' '    <uses-permission' "        android:name=\"android.permission.${p}\"" '        tools:node="remove" />'
    done
    printf '%s\n' '</manifest>'
  } >"${R}/${SRC}/play/AndroidManifest.xml"
  printf '%s\n' 'package x' 'import android.content.pm.PackageInstaller' 'const val M = "application/vnd.android.package-archive"' \
    'val f = PackageInstaller.SessionParams.USER_ACTION_NOT_REQUIRED' >"${R}/${SRC}/sideload/${PKG}/SelfUpdateActivity.kt"
  printf '%s\n' '<manifest>' '  <uses-permission android:name="android.permission.REQUEST_INSTALL_PACKAGES" />' \
    '  <uses-permission android:name="android.permission.UPDATE_PACKAGES_WITHOUT_USER_ACTION" />' '</manifest>' >"${R}/${SRC}/sideload/AndroidManifest.xml"
  printf '%s\n' 'val forbidden = listOf("PackageInstaller", "REQUEST_INSTALL_PACKAGES")' >"${R}/${SRC}/testPlay/${PKG}/T.kt"
  cat >"${R}/android/app/build.gradle.kts" <<'EOF'
android {
    sourceSets {
        for (f in listOf("arm64", "armv7", "universal")) {
            getByName(f) {
                java.srcDir("src/sideload/java")
                manifest.srcFile("src/sideload/AndroidManifest.xml")
            }
        }
        // the play flavor never gets src/sideload
        getByName("play").java.srcDir("src/ttpStub/java")
    }
}
EOF
}
put() { mkdir -p "$(dirname "${R}/$1")"; cat >"${R}/$1"; }
expect() { # label want(0|1) [text the output must carry]
  local label="$1" want="$2" text="${3:-}" rc=0
  bash "${GUARD}" "${R}" >"${TMP}/out" 2>&1 || rc=$?
  if { [ "${want}" = 0 ] && [ "${rc}" = 0 ]; } || { [ "${want}" = 1 ] && [ "${rc}" = 1 ]; }; then
    if [ -n "${text}" ] && ! grep -qF -- "${text}" "${TMP}/out"; then
      echo "FAIL: ${label}: output lacks '${text}'"; sed 's/^/    /' "${TMP}/out"; FAIL=$((FAIL + 1)); return
    fi
    echo "PASS: ${label}"
  else
    echo "FAIL: ${label} (exit ${rc}, want ${want})"; sed 's/^/    /' "${TMP}/out"; FAIL=$((FAIL + 1))
  fi
}

mk; expect "a clean tree passes (installer code only in src/sideload, tokens in a test source set)" 0

# --- each install / self-update API, in main and in play, in code -------------
for tok in 'android.content.pm.PackageInstaller' 'Intent.ACTION_INSTALL_PACKAGE' '"application/vnd.android.package-archive"' \
  'params.setRequireUserAction(USER_ACTION_NOT_REQUIRED)' '"android.permission.REQUEST_INSTALL_PACKAGES"' \
  'Manifest.permission.UPDATE_PACKAGES_WITHOUT_USER_ACTION' '"android.permission.INSTALL_PACKAGES"' '"android.permission.DELETE_PACKAGES"'; do
  for set in main play; do
    mk; printf 'package x\nval a = %s\n' "${tok}" | put "${SRC}/${set}/${PKG}/Leak.kt"
    expect "${tok} in src/${set} code fails" 1 "${SRC}/${set}/${PKG}/Leak.kt:2"
  done
done
# Review 2026-12-23: the same APIs without the constant's name: the raw intent action
# string, and Kotlin's property form of PackageManager.getPackageInstaller().
for tok in 'Intent("android.intent.action.INSTALL_PACKAGE")' 'context.packageManager.packageInstaller' \
  'getPackageManager().getPackageInstaller()' 'Intent("android.intent.action.UNINSTALL_PACKAGE")'; do
  mk; printf 'package x\nval a = %s\n' "${tok}" | put "${SRC}/main/${PKG}/Leak.kt"
  expect "${tok} in src/main code fails" 1 "${SRC}/main/${PKG}/Leak.kt:2"
done
mk; printf 'class L { String m = "application/vnd.android.package-archive"; }\n' | put "${SRC}/main/${PKG}/Leak.java"
expect "a .java file is scanned too" 1 "Leak.java:1"

# --- manifests ----------------------------------------------------------------
for perm in REQUEST_INSTALL_PACKAGES UPDATE_PACKAGES_WITHOUT_USER_ACTION INSTALL_PACKAGES DELETE_PACKAGES; do
  mk; printf '<manifest>\n  <uses-permission android:name="android.permission.%s" />\n</manifest>\n' "${perm}" | put "${SRC}/main/AndroidManifest.xml"
  expect "${perm} declared in the main manifest fails" 1 "${SRC}/main/AndroidManifest.xml:2"
done
mk; sed -i.bak 's/        tools:node="remove" \/>/        \/>/' "${R}/${SRC}/play/AndroidManifest.xml"; rm -f "${R}/${SRC}/play/AndroidManifest.xml.bak"
expect "the play manifest DECLARING the permissions (removal attribute dropped) fails" 1 "${SRC}/play/AndroidManifest.xml"
mk; python3 -I - "${R}/${SRC}/play/AndroidManifest.xml" <<'PY'
import re, sys
p = sys.argv[1]; s = open(p).read()
s = re.sub(r'\s*<uses-permission\s+android:name="android\.permission\.UPDATE_PACKAGES_WITHOUT_USER_ACTION"\s+tools:node="remove" />', "", s)
open(p, "w").write(s)
PY
expect "the play manifest without the UPDATE_PACKAGES_WITHOUT_USER_ACTION removal line fails" 1 "does not remove android.permission.UPDATE_PACKAGES_WITHOUT_USER_ACTION"
mk; rm "${R}/${SRC}/play/AndroidManifest.xml"
expect "a missing play manifest fails" 1 "play/AndroidManifest.xml"
mk; printf '<paths><files-path name="u" path="updates/" /><!-- application/vnd.android.package-archive --></paths>\n' | put "${SRC}/main/res/xml/ok.xml"
expect "a token only inside an XML comment passes" 0

# --- comments are not code; code next to a comment still is ---------------------
mk; printf '%s\n' 'package x' '/**' ' * the same OS behavior [launchPackageInstaller] documents' ' */' '// REQUEST_INSTALL_PACKAGES is sideload-only' 'val a = 1 // PackageInstaller' | put "${SRC}/main/${PKG}/Doc.kt"
expect "KDoc, block and line comments naming the API pass (the MainActivity.kt case)" 0
mk; printf '%s\n' 'package x' '/* note */ val a = "application/vnd.android.package-archive" // mime' | put "${SRC}/main/${PKG}/Doc.kt"
expect "code between two comments is still scanned" 1 "Doc.kt:2"
mk; printf '%s\n' 'package x' 'val u = "https://example.test/x" + PackageInstaller.EXTRA_STATUS' | put "${SRC}/main/${PKG}/Doc.kt"
expect "a // inside a string does not hide the code after it" 1 "Doc.kt:2"
mk; printf '%s\n' 'package x' 'val u = "/* not a comment" + "application/vnd.android.package-archive" + "*/"' | put "${SRC}/main/${PKG}/Doc.kt"
expect "a /* inside a string does not open a comment" 1 "Doc.kt:2"
mk; printf '%s\n' 'package x' 'val a = 1 /* open' 'still comment PackageInstaller */ val b = Intent.ACTION_INSTALL_PACKAGE' | put "${SRC}/main/${PKG}/Doc.kt"
expect "code after a multi-line block comment closes is scanned, with its own line number" 1 "Doc.kt:3"

# --- every source set a store build can compile, not only main and play --------
for set in ttpStub ttpReal readerStub readerReal reader debug release playRelease newFlavor; do
  mk; printf 'package x\nval a = Intent.ACTION_INSTALL_PACKAGE\n' | put "${SRC}/${set}/${PKG}/Leak.kt"
  expect "an install API in src/${set} fails (only src/sideload may hold it)" 1 "${SRC}/${set}/"
done
mk; printf '<manifest>\n  <uses-permission android:name="android.permission.REQUEST_INSTALL_PACKAGES" />\n</manifest>\n' | put "${SRC}/ttpReal/AndroidManifest.xml"
expect "a Tap to Pay overlay manifest re-adding the install permission fails" 1 "${SRC}/ttpReal/AndroidManifest.xml:2"
mk; printf '<manifest xmlns:tools="t">\n  <uses-permission android:name="android.permission.REQUEST_INSTALL_PACKAGES" tools:node="remove" />\n</manifest>\n' | put "${SRC}/reader/AndroidManifest.xml"
expect "another flavor's removal line passes (a removal cannot add)" 0
for set in sideload testSideload test testPlay androidTest; do
  mk; printf 'package x\nval a = Intent.ACTION_INSTALL_PACKAGE\n' | put "${SRC}/${set}/${PKG}/Ok.kt"
  expect "an install API in src/${set} passes" 0
done

# --- Gradle: src/sideload is never wired into a store flavor --------------------
mk; sed -i.bak 's/listOf("arm64", "armv7", "universal")/listOf("arm64", "armv7", "universal", "play")/' "${R}/android/app/build.gradle.kts"; rm -f "${R}/android/app/build.gradle.kts.bak"
expect "play added to the sideload source-set loop fails" 1 "build.gradle.kts"
mk; printf '%s\n' 'android { sourceSets { getByName("play").java.srcDir("src/sideload/java") } }' >>"${R}/android/app/build.gradle.kts"
expect "getByName(\"play\") given src/sideload fails" 1 "build.gradle.kts"
mk; printf '%s\n' 'android { sourceSets { maybeCreate("playRelease").manifest.srcFile("src/sideload/AndroidManifest.xml") } }' >>"${R}/android/app/build.gradle.kts"
expect "the playRelease variant given the sideload manifest fails" 1 "build.gradle.kts"
mk; printf '%s\n' 'android { sourceSets { getByName("main").java.srcDir("src/sideload/java") } }' >>"${R}/android/app/build.gradle.kts"
expect "src/sideload wired into main (every flavor) fails" 1 "build.gradle.kts"
mk; printf '%s\n' 'android { sourceSets { getByName("reader").java.srcDir("src/sideload/java") } }' >>"${R}/android/app/build.gradle.kts"
expect "src/sideload wired into the reader flavor fails" 1 "build.gradle.kts"
# Review 2026-12-23: a block for the play set right below the sideload loop must not be
# credited to that loop (the nearest enclosing set name wins, not the nearest for-loop).
mk; python3 -I - "${R}/android/app/build.gradle.kts" <<'PY'
import sys
p = sys.argv[1]; s = open(p).read()
s = s.replace('        // the play flavor never gets src/sideload\n',
              '        getByName("play") {\n            java.srcDir("src/sideload/java")\n        }\n')
open(p, "w").write(s)
PY
expect "a getByName(\"play\") block under the sideload loop given src/sideload fails" 1 "source set \"play\""
mk; printf '%s\n' 'android { sourceSets["play"].java.srcDir("src/sideload/java") }' >>"${R}/android/app/build.gradle.kts"
expect "src/sideload wired in by a form the guard cannot name fails closed" 1 "not to a named sideload flavor"
mk; printf '%s\n' '// getByName("play").java.srcDir("src/sideload/java") would be wrong' >>"${R}/android/app/build.gradle.kts"
expect "src/sideload named only in a Gradle comment passes" 0
mk; rm "${R}/android/app/build.gradle.kts"
expect "a missing build.gradle.kts fails closed" 1 "build.gradle.kts"
mk; rm -rf "${R:?}/${SRC}/main"
expect "a missing src/main fails closed (nothing scanned)" 1 "src/main"

# --- real tree ------------------------------------------------------------------
if bash "${GUARD}" >"${TMP}/out" 2>&1; then echo "PASS: the real tree passes"; else echo "FAIL: the real tree is rejected"; sed 's/^/    /' "${TMP}/out"; FAIL=$((FAIL + 1)); fi

if [ "${FAIL}" -gt 0 ]; then echo "guard-android-play-no-self-update_test: ${FAIL} case(s) failed"; exit 1; fi
echo "guard-android-play-no-self-update_test: all cases passed"
