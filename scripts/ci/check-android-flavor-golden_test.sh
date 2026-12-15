#!/usr/bin/env bash
# Regression test for check-android-flavor-golden.sh (ut-docs#7093, ADR-0235 D10). Fixture manifests in a temp dir only.
set -euo pipefail
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${ROOT_DIR}"
CHECK="scripts/ci/check-android-flavor-golden.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "${TMP}"' EXIT
FAIL=0

expect() { # label want(0|1) args...
  local label="$1" want="$2" rc=0
  shift 2
  bash "${CHECK}" "$@" >/dev/null 2>&1 || rc=$?
  if { [ "${want}" = 0 ] && [ "${rc}" = 0 ]; } || { [ "${want}" = 1 ] && [ "${rc}" != 0 ]; }; then
    echo "PASS: ${label}"
  else
    echo "FAIL: ${label} (exit ${rc})"; FAIL=$((FAIL + 1))
  fi
}

# mk name [extra inside <manifest>] [extra inside <application>] [versionCode] [minSdk]
mk() {
  cat > "${TMP}/$1.xml" <<XML
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.universaltill.pos" android:versionCode="${4:-1001}" android:versionName="1.0.${4:-1001}">
  <uses-sdk android:minSdkVersion="${5:-24}" android:targetSdkVersion="36"/>
  <!-- <uses-permission android:name="android.permission.CAMERA"/> a comment is not a permission -->
  <uses-permission android:name="android.permission.INTERNET"/>
  <uses-permission android:name="android.permission.BLUETOOTH" android:maxSdkVersion="30"/>
  <uses-feature android:name="android.hardware.camera" android:required="false"/>
  $2
  <application android:name="com.universaltill.pos.TillApplication">
    <activity android:name="com.universaltill.pos.MainActivity" android:exported="true">
      <intent-filter><action android:name="android.intent.action.MAIN"/><category android:name="android.intent.category.LAUNCHER"/></intent-filter>
    </activity>
    <service android:name="com.universaltill.pos.TillService" android:exported="false"/>
    $3
  </application>
</manifest>
XML
}

mk base "" ""
bash "${CHECK}" print "${TMP}/base.xml" > "${TMP}/golden.txt"
grep -q "uses-permission android.permission.INTERNET" "${TMP}/golden.txt" || { echo "FAIL: print lists no permission"; FAIL=$((FAIL + 1)); }
grep -q "CAMERA\"" "${TMP}/golden.txt" && { echo "FAIL: a commented-out permission was listed"; FAIL=$((FAIL + 1)); }
expect "the same manifest matches its golden" 0 check "${TMP}/base.xml" "${TMP}/golden.txt"
mk ver "" "" 2002
expect "a different versionCode/versionName still matches (not part of the golden)" 0 check "${TMP}/ver.xml" "${TMP}/golden.txt"
mk reorder "" ""
sed -i.bak 's#<uses-permission android:name="android.permission.INTERNET"/>##; s#</manifest>#<uses-permission android:name="android.permission.INTERNET"/></manifest>#' "${TMP}/reorder.xml"
expect "declaration order does not matter" 0 check "${TMP}/reorder.xml" "${TMP}/golden.txt"
mk perm '<uses-permission android:name="android.permission.CAMERA"/>' ""
expect "an added permission fails" 1 check "${TMP}/perm.xml" "${TMP}/golden.txt"
mk feat '<uses-feature android:name="android.hardware.nfc" android:required="true"/>' ""
expect "an added uses-feature fails" 1 check "${TMP}/feat.xml" "${TMP}/golden.txt"
mk comp "" '<receiver android:name="com.example.New" android:exported="false"/>'
expect "an added component fails" 1 check "${TMP}/comp.xml" "${TMP}/golden.txt"
mk filt "" '<receiver android:name="com.example.New" android:exported="false"><intent-filter><action android:name="x.Y"/></intent-filter></receiver>'
bash "${CHECK}" print "${TMP}/filt.xml" > "${TMP}/golden-filt.txt"
sed 's#x.Y#x.Z#' "${TMP}/filt.xml" > "${TMP}/filt2.xml"
expect "a changed intent filter fails" 1 check "${TMP}/filt2.xml" "${TMP}/golden-filt.txt"
sed 's#android:exported="false"/>#android:exported="true"/>#' "${TMP}/base.xml" > "${TMP}/exp.xml"
expect "a component turning exported fails" 1 check "${TMP}/exp.xml" "${TMP}/golden.txt"
mk sdk "" "" 1001 29
expect "a changed minSdk fails" 1 check "${TMP}/sdk.xml" "${TMP}/golden.txt"
expect "a missing manifest fails" 1 check "${TMP}/nope.xml" "${TMP}/golden.txt"
expect "a missing golden fails" 1 check "${TMP}/base.xml" "${TMP}/nope.txt"
: > "${TMP}/empty.txt"
expect "an empty golden fails" 1 check "${TMP}/base.xml" "${TMP}/empty.txt"
expect "bad mode is a usage error" 1 maybe "${TMP}/base.xml"

# The checked-in goldens exist for the four shipped CI variants and never mention the reader.
for v in arm64Debug universalDebug armv7Debug playRelease; do
  g="android/app/golden/${v}-manifest.txt"
  if [ ! -s "${g}" ]; then echo "FAIL: ${g} missing or empty"; FAIL=$((FAIL + 1)); continue; fi
  if grep -qiE "onreader|appsondevices|com\.universaltill\.pos\.reader( |$)" "${g}"; then echo "FAIL: ${g} mentions the reader"; FAIL=$((FAIL + 1)); fi
done

[ "${FAIL}" -eq 0 ] || { echo "${FAIL} case(s) failed" >&2; exit 1; }
echo "check-android-flavor-golden_test: all cases passed"
