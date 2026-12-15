#!/usr/bin/env bash
#
# Local, owner-run build of a signed, flag-on (-PtapToPay=true) arm64 APK for a
# sideload device test of Tap to Pay on an NFC Android 13+ phone (#6533).
#
# This is NOT a release: ADR-0125 Amendment 1 keeps release.yml flag-off (the
# flag goes on there only via an owner-signed card that adds
# android/tap-to-pay-release-approved.txt) and ADR-0198 has no store path for
# it. This script never runs in CI, never edits a workflow, never creates that
# marker, uploads nothing and writes no secret anywhere.
#
# Usage: build-tap-to-pay-apk.sh [versionName]      (default 0.0.0-ttp)
# Env (names only; the keystore stays outside the repo, values are never printed):
#   ANDROID_KEYSTORE_PATH, ANDROID_KEYSTORE_PASSWORD, ANDROID_KEY_ALIAS
#     the same release key build.gradle.kts reads and the updater pins.
#   UT_TTP_OUT   optional directory to copy the APK into.
# Test/tool overrides: UT_REPO_ROOT, GRADLEW, AAPT2, APKSIGNER (else
#   $ANDROID_HOME/build-tools/36.1.0, else PATH).
# Exit: 2 missing env, 1 any failed check.
set -euo pipefail

V="${1:-0.0.0-ttp}"
ROOT="${UT_REPO_ROOT:-$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)}"
ANDROID="${ROOT}/android"
die() { echo "build-tap-to-pay-apk: $*" >&2; exit 1; }
[[ "${V}" =~ ^[0-9A-Za-z][0-9A-Za-z._+-]*$ ]] || die "versionName '${V}' has characters outside [0-9A-Za-z._+-]"

# 1. Env, before any build.
missing=0
for v in ANDROID_KEYSTORE_PATH ANDROID_KEYSTORE_PASSWORD ANDROID_KEY_ALIAS; do
  if [ -z "${!v:-}" ]; then echo "build-tap-to-pay-apk: ${v} is not set" >&2; missing=1; fi
done
if [ "${missing}" -eq 0 ] && [ ! -f "${ANDROID_KEYSTORE_PATH}" ]; then
  echo "build-tap-to-pay-apk: ANDROID_KEYSTORE_PATH is not a file" >&2; missing=1
fi
[ "${missing}" -eq 0 ] || exit 2
export ANDROID_KEYSTORE_PATH ANDROID_KEYSTORE_PASSWORD ANDROID_KEY_ALIAS

# 2. Flag guard.
bash "${ROOT}/scripts/ci/guard-android-tap-to-pay-flag.sh" "${ROOT}" \
  || die "flag guard failed; do not build"

tool() { # <env override value> <name>
  if [ -n "$1" ]; then echo "$1"
  elif [ -n "${ANDROID_HOME:-}" ] && [ -x "${ANDROID_HOME}/build-tools/36.1.0/$2" ]; then echo "${ANDROID_HOME}/build-tools/36.1.0/$2"
  else command -v "$2" || die "$2 not found (set ANDROID_HOME or the override env var)"; fi
}
AAPT2_BIN="$(tool "${AAPT2:-}" aapt2)"
APKSIGNER_BIN="$(tool "${APKSIGNER:-}" apksigner)"

# 3. Build (arm64 only honours the flag). Password travels via env, not argv.
cd "${ANDROID}"
"${GRADLEW:-./gradlew}" -PtapToPay=true -PversionName="${V}" assembleArm64Release

# 4. The APK.
APK="app/build/outputs/apk/arm64/release/app-arm64-release.apk"
[ -f "${APK}" ] || die "${APK} was not produced"

# 5. Manifest: sideload self-update + NFC.
manifest="$("${AAPT2_BIN}" dump xmltree --file AndroidManifest.xml "${APK}")"
for want in android.permission.REQUEST_INSTALL_PACKAGES android.permission.NFC androidx.core.content.FileProvider; do
  grep -q -F "\"${want}\"" <<<"${manifest}" || die "manifest lacks ${want}"
done

# 6. Signature: valid, one signer, digest pinned in apk-signer-sha256.txt.
"${APKSIGNER_BIN}" verify "${APK}" || die "apksigner verify failed (unsigned APK?)"
certs="$("${APKSIGNER_BIN}" verify --print-certs "${APK}")" || die "apksigner --print-certs failed"
digests="$(grep 'SHA-256 digest' <<<"${certs}" | awk '{print tolower($NF)}')"
[ "$(grep -c . <<<"${digests}")" -eq 1 ] || die "expected exactly one signer"
pins="$(sed 's/#.*//' app/apk-signer-sha256.txt | tr -d ' \t\r' | grep . | tr 'A-F' 'a-f')"
grep -qx -F "${digests}" <<<"${pins}" || die "signer cert is not in the pin file app/apk-signer-sha256.txt"

# 7. Report.
if command -v sha256sum >/dev/null 2>&1; then sum="$(sha256sum "${APK}" | cut -d' ' -f1)"; else sum="$(shasum -a 256 "${APK}" | cut -d' ' -f1)"; fi
out="${ANDROID}/${APK}"
if [ -n "${UT_TTP_OUT:-}" ]; then mkdir -p "${UT_TTP_OUT}"; cp "${APK}" "${UT_TTP_OUT}/"; out="${UT_TTP_OUT}/app-arm64-release.apk"; fi
echo "APK:    ${out}"
echo "SHA256: ${sum}"
echo "Flag-on, unverified by Stripe attestation: internal/sideload test only, not for release or any store."
