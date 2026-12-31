#!/usr/bin/env bash
#
# Regression test for check-aab.sh's native-debug-symbols check (ut-docs#6935):
# a Play bundle whose base/lib/<abi>/<lib>.so has no matching
# BUNDLE-METADATA/com.android.tools.build.debugsymbols/<abi>/<lib>.so.sym (or
# .so.dbg) must FAIL, one with them must pass. aapt2 is a stub on PATH and the
# bundles are synthetic zips, so this needs only bash, python3 and zip/unzip
# (no Android SDK). Everything is written under one mktemp dir.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHECK="${HERE}/check-aab.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "${WORK}"' EXIT
mkdir "${WORK}/bin"

# Stub aapt2: `convert` just creates the -o target; `dump xmltree` prints a
# canned play-flavor manifest; `dump badging` prints nothing.
cat >"${WORK}/bin/aapt2" <<'STUB'
#!/usr/bin/env bash
case "$1 $2" in
  "convert "*)
    while [ $# -gt 0 ]; do
      if [ "$1" = "-o" ]; then : >"$2"; fi
      shift
    done ;;
  "dump xmltree")
    cat <<'XML'
N: android=http://schemas.android.com/apk/res/android
  E: manifest
      A: http://schemas.android.com/apk/res/android:versionCode(0x0101021b)=10005
      E: uses-sdk
        A: http://schemas.android.com/apk/res/android:minSdkVersion(0x0101020c)=24
        A: http://schemas.android.com/apk/res/android:targetSdkVersion(0x01010270)=36
      E: uses-permission
        A: http://schemas.android.com/apk/res/android:name(0x01010003)="android.permission.INTERNET"
      E: application
        E: meta-data
          A: http://schemas.android.com/apk/res/android:name(0x01010003)="com.universaltill.pos.install_channel"
          A: http://schemas.android.com/apk/res/android:value(0x01010024)="play"
XML
    # STUB_EXTRA_PERM: one more uses-permission (bare name, android.permission. is added).
    if [ -n "${STUB_EXTRA_PERM:-}" ]; then
      echo '      E: uses-permission'
      echo "        A: http://schemas.android.com/apk/res/android:name(0x01010003)=\"android.permission.${STUB_EXTRA_PERM}\""
    fi
    if [ -n "${STUB_BATTERY_PERM:-}" ]; then
      echo '      E: uses-permission'
      echo '        A: http://schemas.android.com/apk/res/android:name(0x01010003)="android.permission.REQUEST_IGNORE_BATTERY_OPTIMIZATIONS"'
    fi
    ;;
esac
exit 0
STUB
chmod +x "${WORK}/bin/aapt2"

SYM="BUNDLE-METADATA/com.android.tools.build.debugsymbols"

# make_aab <out> <extra entry>...  (base module with both ABIs + extras)
make_aab() {
  local out="$1"; shift
  python3 -I - "${out}" "$@" <<'PY'
import sys, zipfile
out, extra = sys.argv[1], sys.argv[2:]
base = ["base/manifest/AndroidManifest.xml", "base/resources.pb",
        "base/lib/arm64-v8a/libgojni.so", "base/lib/armeabi-v7a/libgojni.so"]
with zipfile.ZipFile(out, "w") as z:
    for n in base + extra:
        z.writestr(n, "x")
PY
}

FAIL_COUNT=0
run_case() { # <label> <expect-exit> <expect-text|-> <aab>
  local label="$1" want="$2" text="$3" aab="$4" got=0
  PATH="${WORK}/bin:${PATH}" bash "${CHECK}" "${aab}" --allow-unsigned >"${WORK}/out.txt" 2>&1 || got=$?
  if [ "${got}" != "${want}" ]; then
    echo "FAIL: ${label}: exit ${got}, want ${want}"; sed 's/^/    /' "${WORK}/out.txt"
    FAIL_COUNT=$((FAIL_COUNT + 1)); return
  fi
  if [ "${text}" != "-" ] && ! grep -qF -- "${text}" "${WORK}/out.txt"; then
    echo "FAIL: ${label}: output lacks '${text}'"; sed 's/^/    /' "${WORK}/out.txt"
    FAIL_COUNT=$((FAIL_COUNT + 1)); return
  fi
  echo "PASS: ${label}"
}

make_aab "${WORK}/a.aab" "${SYM}/arm64-v8a/libgojni.so.sym" "${SYM}/armeabi-v7a/libgojni.so.sym"
run_case "symbols for both ABIs (.so.sym) pass" 0 "native debug symbols" "${WORK}/a.aab"

make_aab "${WORK}/b.aab"
run_case "no symbols fail" 1 "no native debug symbols for arm64-v8a/libgojni.so" "${WORK}/b.aab"

make_aab "${WORK}/c.aab" "${SYM}/arm64-v8a/libgojni.so.sym"
run_case "only arm64 symbols fail, naming armeabi-v7a" 1 "no native debug symbols for armeabi-v7a/libgojni.so" "${WORK}/c.aab"

make_aab "${WORK}/d.aab" "${SYM}/arm64-v8a/libgojni.so.dbg" "${SYM}/armeabi-v7a/libgojni.so.dbg"
run_case "symbols as .so.dbg are accepted" 0 "-" "${WORK}/d.aab"

# ADR-0228 Decision 4 (ut-docs#7327 review N8): Play restricts the
# battery-optimisation exemption permission; a bundle that declares it fails.
STUB_BATTERY_PERM=1 run_case "REQUEST_IGNORE_BATTERY_OPTIMIZATIONS in a Play bundle fails" 1 "manifest declares REQUEST_IGNORE_BATTERY_OPTIMIZATIONS" "${WORK}/a.aab"
run_case "no battery-exemption permission passes" 0 "no REQUEST_IGNORE_BATTERY_OPTIMIZATIONS" "${WORK}/a.aab"

# ut-docs#6409 / #8494: the sideload build may install its own updates with no
# tap (PackageInstaller session, UPDATE_PACKAGES_WITHOUT_USER_ACTION). The Play
# bundle is updated by Google Play only: any install / uninstall permission in
# its manifest fails, each one by its exact name.
for perm in UPDATE_PACKAGES_WITHOUT_USER_ACTION INSTALL_PACKAGES DELETE_PACKAGES REQUEST_INSTALL_PACKAGES; do
  STUB_EXTRA_PERM="${perm}" run_case "${perm} in a Play bundle fails" 1 "manifest declares ${perm}" "${WORK}/a.aab"
done
run_case "no install permission passes, each one named" 0 "no UPDATE_PACKAGES_WITHOUT_USER_ACTION" "${WORK}/a.aab"
run_case "no INSTALL_PACKAGES line" 0 "no INSTALL_PACKAGES" "${WORK}/a.aab"
run_case "no DELETE_PACKAGES line" 0 "no DELETE_PACKAGES" "${WORK}/a.aab"
# The overlay access is the sideload night update's (it reopens the till); the
# Play build has no such update, so it must not ask for it.
STUB_EXTRA_PERM=SYSTEM_ALERT_WINDOW run_case "SYSTEM_ALERT_WINDOW in a Play bundle fails" 1 "manifest declares SYSTEM_ALERT_WINDOW" "${WORK}/a.aab"
# Voice notes are gone (ut-docs#7817): no microphone in the Play bundle.
for perm in RECORD_AUDIO MODIFY_AUDIO_SETTINGS; do
  STUB_EXTRA_PERM="$perm" run_case "$perm in a Play bundle fails" 1 "manifest declares $perm" "${WORK}/a.aab"
done
run_case "no SYSTEM_ALERT_WINDOW line" 0 "no SYSTEM_ALERT_WINDOW" "${WORK}/a.aab"
# Exact names: REQUEST_INSTALL_PACKAGES alone must not be reported as INSTALL_PACKAGES.
STUB_EXTRA_PERM=REQUEST_INSTALL_PACKAGES PATH="${WORK}/bin:${PATH}" bash "${CHECK}" "${WORK}/a.aab" --allow-unsigned >"${WORK}/out.txt" 2>&1 || true
if grep -qxF "FAIL: manifest declares INSTALL_PACKAGES" "${WORK}/out.txt"; then
  echo "FAIL: REQUEST_INSTALL_PACKAGES was also reported as INSTALL_PACKAGES"; FAIL_COUNT=$((FAIL_COUNT + 1))
else echo "PASS: permission names are matched exactly"; fi
# An unrelated permission ending in a similar word is not a finding.
STUB_EXTRA_PERM=QUERY_ALL_PACKAGES run_case "an unrelated *_PACKAGES permission passes" 0 "-" "${WORK}/a.aab"

if [ "${FAIL_COUNT}" -gt 0 ]; then echo "check-aab_test: ${FAIL_COUNT} case(s) failed"; exit 1; fi
echo "check-aab_test: all cases passed"
