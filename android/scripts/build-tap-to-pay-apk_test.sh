#!/usr/bin/env bash
#
# Regression test for build-tap-to-pay-apk.sh (#6533): env checks come before any
# build, the flag guard must pass, and the built APK must carry the sideload
# manifest entries and be signed by the pinned release cert. gradlew, aapt2 and
# apksigner are stubs, the repo is a temp tree, so this needs only bash and
# python3 (no Android SDK, no keystore). Everything lives under one mktemp dir.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT="${HERE}/build-tap-to-pay-apk.sh"
REAL_GUARD="${HERE}/../../scripts/ci/guard-android-tap-to-pay-flag.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "${WORK}"' EXIT

PW="s3cret-test-password"
DIGEST="8bd8e604f8350722aa89aa1f73dbeb6ef6d340ba407e309419d256445e160db4"
fails=0

mkdir -p "${WORK}/bin" "${WORK}/repo/android/app" "${WORK}/repo/scripts/ci" "${WORK}/repo/.github/workflows"
cp "${REAL_GUARD}" "${WORK}/repo/scripts/ci/"
printf '# comment\n\n%s\n' "${DIGEST}" >"${WORK}/repo/android/app/apk-signer-sha256.txt"
: >"${WORK}/keystore.p12"

cat >"${WORK}/bin/gradlew" <<'STUB'
#!/usr/bin/env bash
echo "$*" >>"${STUB_LOG}"
d=app/build/outputs/apk/arm64/release
mkdir -p "${d}"
printf 'dummy-apk' >"${d}/app-arm64-release.apk"
STUB
cat >"${WORK}/bin/aapt2" <<'STUB'
#!/usr/bin/env bash
NS='http://schemas.android.com/apk/res/android:name(0x01010003)='
echo "E: manifest"
[ -n "${STUB_NO_INSTALL:-}" ] || echo "  A: ${NS}\"android.permission.REQUEST_INSTALL_PACKAGES\""
[ -n "${STUB_NO_NFC:-}" ] || echo "  A: ${NS}\"android.permission.NFC\""
echo "  A: ${NS}\"androidx.core.content.FileProvider\""
STUB
cat >"${WORK}/bin/apksigner" <<'STUB'
#!/usr/bin/env bash
if [ "$1" = "verify" ] && [ "${2:-}" = "--print-certs" ]; then
  [ -z "${STUB_UNSIGNED:-}" ] || exit 1
  echo "Signer #1 certificate SHA-256 digest: ${STUB_DIGEST}"
  [ -z "${STUB_TWO_SIGNERS:-}" ] || echo "Signer #2 certificate SHA-256 digest: ${STUB_DIGEST}"
else
  [ -z "${STUB_UNSIGNED:-}" ] || exit 1
fi
STUB
chmod +x "${WORK}/bin/"*

# run <name> <expect: ok|fail> <grep-pattern-or-empty> [VAR=val ...]
run() {
  local name="$1" expect="$2" pat="$3"; shift 3
  : >"${WORK}/log"; rm -rf "${WORK}/repo/android/app/build"
  local rc=0
  env -i PATH="${PATH}" HOME="${WORK}" \
    UT_REPO_ROOT="${WORK}/repo" GRADLEW="${WORK}/bin/gradlew" AAPT2="${WORK}/bin/aapt2" \
    APKSIGNER="${WORK}/bin/apksigner" STUB_LOG="${WORK}/log" STUB_DIGEST="${DIGEST}" \
    ANDROID_KEYSTORE_PATH="${WORK}/keystore.p12" ANDROID_KEYSTORE_PASSWORD="${PW}" ANDROID_KEY_ALIAS=alias \
    "$@" bash "${SCRIPT}" 1.2.3-ttp >"${WORK}/out" 2>&1 || rc=$?
  local good=1
  if [ "${expect}" = ok ]; then [ "${rc}" -eq 0 ] || good=0; else [ "${rc}" -ne 0 ] || good=0; fi
  if [ -n "${pat}" ] && ! grep -q -- "${pat}" "${WORK}/out"; then good=0; fi
  if [ "${good}" -eq 1 ]; then echo "PASS ${name}"; else echo "FAIL ${name} (rc=${rc})"; sed 's/^/  | /' "${WORK}/out"; fails=$((fails + 1)); fi
}
gradle_not_run() { if [ -s "${WORK}/log" ]; then echo "FAIL gradle ran before checks"; fails=$((fails + 1)); fi; }

for v in ANDROID_KEYSTORE_PATH ANDROID_KEYSTORE_PASSWORD ANDROID_KEY_ALIAS; do
  # an empty value counts as missing
  run "missing ${v}" fail "${v}" "${v}="
  gradle_not_run
done
run "keystore file missing" fail "ANDROID_KEYSTORE_PATH" "ANDROID_KEYSTORE_PATH=${WORK}/nope.p12"
gradle_not_run

# Guard failure: release.yml turns the flag on, no marker.
printf 'run: ./gradlew -PtapToPay=true assembleArm64Release\n' >"${WORK}/repo/.github/workflows/release.yml"
run "guard fails" fail "guard"
gradle_not_run
rm "${WORK}/repo/.github/workflows/release.yml"

run "happy path" ok "$(printf 'dummy-apk' | { shasum -a 256 2>/dev/null || sha256sum; } | cut -d' ' -f1)"
if ! { grep -q -- "-PtapToPay=true" "${WORK}/log" && grep -q "assembleArm64Release" "${WORK}/log" && grep -q -- "-PversionName=1.2.3-ttp" "${WORK}/log"; }; then
  echo "FAIL gradle args: $(cat "${WORK}/log")"; fails=$((fails + 1))
fi
if grep -q "${PW}" "${WORK}/out" "${WORK}/log"; then echo "FAIL password leaked"; fails=$((fails + 1)); fi
grep -q "not for release" "${WORK}/out" || { echo "FAIL reminder missing"; fails=$((fails + 1)); }

run "no NFC" fail "NFC" STUB_NO_NFC=1
run "no REQUEST_INSTALL_PACKAGES" fail "REQUEST_INSTALL_PACKAGES" STUB_NO_INSTALL=1
run "digest not pinned" fail "pin" "STUB_DIGEST=$(printf '0%.0s' $(seq 64))"
run "unsigned" fail "" STUB_UNSIGNED=1
run "two signers" fail "signer" STUB_TWO_SIGNERS=1
run "uppercase digest accepted" ok "" "STUB_DIGEST=$(echo "${DIGEST}" | tr a-f A-F)"

# Static: never writes release.yml, never creates the approval marker.
if grep -v '^[[:space:]]*#' "${SCRIPT}" | grep -Eq 'release\.yml|tap-to-pay-release-approved'; then
  echo "FAIL script touches release.yml or the marker outside comments"; fails=$((fails + 1))
else echo "PASS no release.yml / marker use"; fi

if [ "${fails}" -ne 0 ]; then echo "${fails} failure(s)"; exit 1; fi
echo "all ok"
