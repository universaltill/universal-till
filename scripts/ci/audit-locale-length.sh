#!/usr/bin/env bash
#
# Length check at 1024x600 (ut-docs#4475): for each locale, (1) no string is
# over its max_length in web/i18n-meta/en.meta.json and (2) no such string
# overflows its box on a help-topic page of a real till rendered at 1024x600.
# The check itself is e2e/tests-i18n-audit/length-render.spec.ts, run with
# playwright.locale-audit.config.ts like scripts/ci/audit-locale-render.sh.
#
# Two ways to name the locales:
#   UT_LENGTH_AUDIT_LOCALES=de,es   (default de) build each from a
#       ut-translations checkout (UT_TRANSLATIONS_DIR, default the sibling
#       checkout) with scripts/ci/build-locale-overlay.sh, which accepts
#       2-3 letter codes only.
#   --locale-file PATH --locale TAG   (repeatable, pairwise, in order) copy a
#       finished bundle's locales/<tag>.json straight into the overlay. This
#       is the pre-publish use and the only way to check a regional code such
#       as pt-br or zh-hans. With these, UT_LENGTH_AUDIT_LOCALES is ignored.
#
# The test-only locale qps (fixtures/qps.json) is always copied in: it is the
# fixture proving the detectors find a known problem. Symlinks are refused,
# like the overlay builder. Missing translations checkout: skipped locally,
# an error with UT_LOCALE_AUDIT_STRICT=1 (the workflow sets it).
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${ROOT_DIR}"

fail() { echo "audit-locale-length: $*" >&2; exit 1; }

FILES=()
TAGS=()
while [[ $# -gt 0 ]]; do
  case "$1" in
    --locale-file) FILES+=("${2-}"); shift 2 ;;
    --locale) TAGS+=("${2-}"); shift 2 ;;
    *) fail "unknown argument: $1" ;;
  esac
done
[[ "${#FILES[@]}" -eq "${#TAGS[@]}" ]] || fail "--locale-file and --locale must be given in pairs"

OVERLAY_DIR="$(mktemp -d)"
trap 'rm -rf "${OVERLAY_DIR}"' EXIT

if [[ "${#TAGS[@]}" -gt 0 ]]; then
  for i in "${!TAGS[@]}"; do
    tag="${TAGS[$i]}"; file="${FILES[$i]}"
    [[ "${tag}" =~ ^[a-z]{2,3}(-[a-z0-9]{2,8})?$ ]] || fail "--locale '${tag}' is not a locale tag"
    [[ ! -L "${file}" ]] || fail "refusing symlink: ${file}"
    [[ -f "${file}" ]] || fail "${file} not found"
    cp "${file}" "${OVERLAY_DIR}/${tag}.json"
  done
  LOCALES="$(IFS=,; echo "${TAGS[*]}")"
else
  LOCALES="${UT_LENGTH_AUDIT_LOCALES:-de}"
  TRANSLATIONS_DIR="${UT_TRANSLATIONS_DIR:-${ROOT_DIR}/../ut-translations}"
  if [[ ! -f "${TRANSLATIONS_DIR}/meta/areas.json" ]]; then
    if [[ "${UT_LOCALE_AUDIT_STRICT:-}" == "1" ]]; then
      fail "${TRANSLATIONS_DIR} is not a ut-translations checkout, and UT_LOCALE_AUDIT_STRICT=1 -- it must be cloned before this script runs"
    fi
    echo "audit-locale-length: ${TRANSLATIONS_DIR} is not a ut-translations checkout -- skipping (set UT_TRANSLATIONS_DIR, or UT_LOCALE_AUDIT_STRICT=1 to fail)."
    exit 0
  fi
  IFS=',' read -r -a want <<<"${LOCALES}"
  for tag in "${want[@]}"; do
    bash "${ROOT_DIR}/scripts/ci/build-locale-overlay.sh" --translations "${TRANSLATIONS_DIR}" --locale "${tag}" --out "${OVERLAY_DIR}"
  done
fi

[[ ! -L "${ROOT_DIR}/e2e/tests-i18n-audit/fixtures/qps.json" ]] || fail "refusing symlink: fixtures/qps.json"
cp "${ROOT_DIR}/e2e/tests-i18n-audit/fixtures/qps.json" "${OVERLAY_DIR}/qps.json"
export UT_TEST_I18N_OVERLAY_DIR="${OVERLAY_DIR}"
export UT_LENGTH_AUDIT_LOCALES="${LOCALES}"

cd "${ROOT_DIR}/e2e"
# Not exec: the EXIT trap must run to remove the overlay dir.
npx playwright test --config=playwright.locale-audit.config.ts length-render.spec.ts
