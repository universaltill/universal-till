#!/usr/bin/env bash
# Regression test for check-android-reader-manifest.sh (ut-docs#7093). Fixture manifests in a temp dir only.
set -euo pipefail
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${ROOT_DIR}"
CHECK="scripts/ci/check-android-reader-manifest.sh"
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

# mk name extra-permissions extra-components [minSdk] [orientation] [appName]
mk() {
  local perms="" p
  for p in $2; do perms="${perms}<uses-permission android:name=\"${p}\"/>"; done
  cat > "${TMP}/$1.xml" <<XML
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.universaltill.pos.reader">
  <uses-sdk android:minSdkVersion="${4:-29}" android:targetSdkVersion="36"/>
  <uses-permission android:name="android.permission.INTERNET"/>
  <uses-permission android:name="android.permission.NFC"/>
  <uses-permission android:name="com.universaltill.pos.reader.DYNAMIC_RECEIVER_NOT_EXPORTED_PERMISSION"/>
  ${perms}
  <application android:name="${6:-com.universaltill.pos.onreader.ReaderApplication}">
    <activity android:name="com.universaltill.pos.MainActivity" android:exported="true" android:screenOrientation="${5:-portrait}">
      <intent-filter><action android:name="android.intent.action.MAIN"/><category android:name="android.intent.category.LAUNCHER"/></intent-filter>
    </activity>
    <service android:name="com.universaltill.pos.TillService" android:exported="false"/>
    <receiver android:name="androidx.profileinstaller.ProfileInstallerReceiver" android:exported="true" android:permission="android.permission.DUMP"/>
    $3
  </application>
</manifest>
XML
}

mk good "" ""
expect "a clean reader manifest passes" 0 manifest "${TMP}/good.xml"
mk other "android.permission.REQUEST_INSTALL_PACKAGES" ""
expect "installer permission fails" 1 manifest "${TMP}/other.xml"
mk wake "android.permission.WAKE_LOCK" ""
expect "a removed (least-privilege) permission fails" 1 manifest "${TMP}/wake.xml"
mk sms "android.permission.SEND_SMS" ""
expect "a permission off the allowlist fails" 1 manifest "${TMP}/sms.xml"
mk foreign "com.example.DYNAMIC_RECEIVER_NOT_EXPORTED_PERMISSION" ""
expect "another app's receiver permission is not the exception" 1 manifest "${TMP}/foreign.xml"
mk exp "" '<receiver android:name="com.example.Open" android:exported="true"/>'
expect "an exported component without a permission fails" 1 manifest "${TMP}/exp.xml"
mk ra "" '<activity android:name="com.universaltill.pos.reader.ReaderActivity" android:exported="false"/>'
expect "the phone-as-reader activity fails" 1 manifest "${TMP}/ra.xml"
mk da "" '<receiver android:name="com.universaltill.pos.TillDeviceAdminReceiver" android:exported="false"/>'
expect "the device-admin receiver fails" 1 manifest "${TMP}/da.xml"
mk sdk "" "" 24
expect "minSdk other than 29 fails" 1 manifest "${TMP}/sdk.xml"
mk land "" "" 29 landscape
expect "a non-portrait MainActivity fails" 1 manifest "${TMP}/land.xml"
mk appn "" "" 29 portrait android.app.Application
expect "the wrong Application class fails" 1 manifest "${TMP}/appn.xml"
mk libf "" '<activity android:name="com.stripe.stripeterminal.internal.common.usb.UsbEventReceiverActivity" android:exported="false"><intent-filter><action android:name="android.hardware.usb.action.USB_DEVICE_ATTACHED"/></intent-filter></activity><receiver android:name="androidx.profileinstaller.ProfileInstallReceiver" android:exported="true" android:permission="android.permission.DUMP"><intent-filter><action android:name="androidx.profileinstaller.action.INSTALL_PROFILE"/></intent-filter></receiver>'
expect "a library filter on a non-exported or permission-guarded component passes" 0 manifest "${TMP}/libf.xml"
mk ownf "" '<receiver android:name="com.universaltill.pos.BootReceiver" android:exported="false"><intent-filter><action android:name="android.intent.action.BOOT_COMPLETED"/></intent-filter></receiver>'
expect "our own component with a non-launcher intent filter fails" 1 manifest "${TMP}/ownf.xml"
mk openf "" '<activity android:name="com.example.Lib" android:exported="true" android:permission="android.permission.DUMP"><intent-filter><action android:name="android.intent.action.VIEW"/><category android:name="android.intent.category.BROWSABLE"/><data android:scheme="https"/></intent-filter></activity>'
expect "a BROWSABLE (deep link) filter fails even behind a permission" 1 manifest "${TMP}/openf.xml"
mk implf "" '<service android:name="com.example.Implicit"><intent-filter><action android:name="com.example.START"/></intent-filter></service>'
expect "a filter on a component with no exported attribute and no permission fails" 1 manifest "${TMP}/implf.xml"
sed 's#<category android:name="android.intent.category.LAUNCHER"/></intent-filter>#<category android:name="android.intent.category.LAUNCHER"/></intent-filter><intent-filter><action android:name="android.intent.action.VIEW"/><category android:name="android.intent.category.DEFAULT"/></intent-filter>#' "${TMP}/good.xml" > "${TMP}/mainview.xml"
expect "a second (non-launcher) filter on the launcher activity fails" 1 manifest "${TMP}/mainview.xml"

printf 'not xml' > "${TMP}/junk.xml"
expect "unparseable manifest fails" 1 manifest "${TMP}/junk.xml"
expect "missing manifest fails" 1 manifest "${TMP}/nope.xml"
expect "bad mode is a usage error" 1 maybe "${TMP}/good.xml"

mkdir -p "${TMP}/bc/reader/debug" "${TMP}/bc/arm64/debug"
# bc dir flavor channel flag
bc() { printf 'public static final String FLAVOR = "%s";\npublic static final String INSTALL_CHANNEL = "%s";\npublic static final boolean ON_READER_APP = %s;\n' "$2" "$3" "$4" > "${TMP}/bc/$1/debug/BuildConfig.java"; }
bc reader reader reader true
bc arm64 arm64 sideload false
expect "flag true only on reader passes" 0 buildconfig "${TMP}/bc"
bc arm64 arm64 sideload true
expect "flag true on arm64 fails" 1 buildconfig "${TMP}/bc"
bc arm64 arm64 sideload false
bc reader reader appstore true
expect "the reader variant with INSTALL_CHANNEL other than reader fails" 1 buildconfig "${TMP}/bc"
printf 'public static final String FLAVOR = "reader";\npublic static final boolean ON_READER_APP = true;\n' > "${TMP}/bc/reader/debug/BuildConfig.java"
expect "the reader variant with no INSTALL_CHANNEL fails" 1 buildconfig "${TMP}/bc"
bc reader reader reader true
bc arm64 arm64 reader false
expect "a shipped variant stamped INSTALL_CHANNEL reader fails" 1 buildconfig "${TMP}/bc"
mkdir -p "${TMP}/empty"
expect "no BuildConfig at all fails" 1 buildconfig "${TMP}/empty"

[ "${FAIL}" -eq 0 ] || { echo "${FAIL} case(s) failed" >&2; exit 1; }
echo "check-android-reader-manifest_test: all cases passed"
