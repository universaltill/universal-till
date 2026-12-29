#!/usr/bin/env bash
# Regression test for the short-pages guard: long plain muted copy fails,
# a contextual hint passes, and an allowlisted kept message needs a reason.
set -euo pipefail
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WORK="$(mktemp -d)"
trap 'rm -rf -- "${WORK:?}"' EXIT
mkdir -p "${WORK}/web/ui/pages" "${WORK}/web/locales" "${WORK}/scripts/ci"
cp "${ROOT_DIR}/scripts/ci/guard-short-pages.sh" "${WORK}/scripts/ci/"
cat >"${WORK}/web/locales/en.json" <<'JSON'
{"plain":"This is a long explanation with more than twelve words that should be hidden behind a contextual hint control.","kept":"This is a long visible status message with more than twelve words that must remain visible to the operator."}
JSON
printf '%s\n' '<p class="muted">{{ T "plain" }}</p>' >"${WORK}/web/ui/pages/sample.html"
if bash "${WORK}/scripts/ci/guard-short-pages.sh" "${WORK}" >/dev/null 2>&1; then
  echo '❌ guard accepted long visible muted copy' >&2; exit 1
fi
printf '%s\n' '<p class="muted">{{ hint (T "plain") }}</p>' >"${WORK}/web/ui/pages/sample.html"
bash "${WORK}/scripts/ci/guard-short-pages.sh" "${WORK}" >/dev/null
printf '%s\n' '<p class="muted">{{ T "kept" }}</p>' >"${WORK}/web/ui/pages/sample.html"
if bash "${WORK}/scripts/ci/guard-short-pages.sh" "${WORK}" >/dev/null 2>&1; then
  echo '❌ guard accepted an unreasoned kept message' >&2; exit 1
fi
printf '%s\n' 'web/ui/pages/sample.html|kept|Operator status must stay visible.' >"${WORK}/scripts/ci/guard-short-pages.allowlist"
bash "${WORK}/scripts/ci/guard-short-pages.sh" "${WORK}" >/dev/null
echo '✓ guard-short-pages regression tests passed'
