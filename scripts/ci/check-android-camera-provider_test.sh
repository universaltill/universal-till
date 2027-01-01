#!/usr/bin/env bash
# Regression test for check-android-camera-provider.sh
set -euo pipefail
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
CHECK="${ROOT_DIR}/scripts/ci/check-android-camera-provider.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "${TMP}"' EXIT
fails=0

manifest() { # <file> <body>
  printf '<manifest xmlns:android="http://schemas.android.com/apk/res/android"><application>%s</application></manifest>\n' "$2" >"${TMP}/$1"
}
expect() { # <name> <exit code> <file>
  local rc=0
  bash "${CHECK}" "${TMP}/$3" >/dev/null 2>&1 || rc=$?
  if [ "${rc}" -eq "$2" ]; then echo "PASS: $1"; else echo "FAIL: $1 (exit ${rc}, want $2)"; fails=$((fails + 1)); fi
}

META='<meta-data android:name="android.support.FILE_PROVIDER_PATHS" android:resource="@xml/p" />'
open() { printf '<provider android:name="x" android:authorities="%s" android:grantUriPermissions="true">' "$1"; }

manifest good.xml "$(open a.captures)${META}</provider>$(open a.updates)${META}</provider>"
manifest nometa.xml "$(open a.captures)</provider>"
manifest commented.xml "$(open a.captures)<!-- ${META} --></provider>"
manifest noresource.xml "$(open a.captures)<meta-data android:name=\"android.support.FILE_PROVIDER_PATHS\" /></provider>"
manifest othernometa.xml "$(open a.captures)${META}</provider>$(open a.updates)</provider>"
manifest nocamera.xml "$(open a.updates)${META}</provider>"
manifest plain.xml "$(open a.captures)${META}</provider><provider android:name=\"y\" android:authorities=\"a.startup\" />"
echo '<manifest' >"${TMP}/broken.xml"

expect "both providers name their paths" 0 good.xml
expect "a provider that hands out no addresses needs none" 0 plain.xml
expect "camera provider without meta-data (0.36.0 to 0.50.2)" 1 nometa.xml
expect "meta-data only in a comment" 1 commented.xml
expect "meta-data without a resource" 1 noresource.xml
expect "another provider without meta-data" 1 othernometa.xml
expect "no camera provider" 1 nocamera.xml
expect "not a manifest" 2 broken.xml
expect "missing file" 2 none.xml

[ "${fails}" -eq 0 ] || { echo "check-android-camera-provider_test: ${fails} failed"; exit 1; }
echo "check-android-camera-provider_test: all cases passed"
