#!/usr/bin/env bash
#
# ut-docs#7093 / ADR-0235 D10: Stripe caps an Apps on Devices APK at 200 MB; fail at the margin (default 190 MB) so a
# growing build is caught in CI, not at upload. Bytes via `wc -c` (portable; GNU `stat -f` is file-system status).
#
# Usage: check-android-apk-size.sh <apk> [max-MB]
set -euo pipefail
APK="${1:-}"
MAX_MB="${2:-190}"
[ -n "${APK}" ] && [ -f "${APK}" ] || { echo "check-android-apk-size: ${APK:-<none>} missing" >&2; exit 1; }
case "${MAX_MB}" in '' | *[!0-9]*) echo "check-android-apk-size: max must be whole MB" >&2; exit 2 ;; esac
bytes="$(wc -c < "${APK}" | tr -d '[:space:]')"
limit=$((MAX_MB * 1000 * 1000))
if [ "${bytes}" -ge "${limit}" ]; then
  echo "check-android-apk-size: ${APK} is ${bytes} bytes, at or over ${MAX_MB} MB (Stripe's cap is 200 MB)" >&2
  exit 1
fi
echo "check-android-apk-size: OK ${APK} ${bytes} bytes (< ${MAX_MB} MB)"
