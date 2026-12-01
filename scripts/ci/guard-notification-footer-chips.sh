#!/usr/bin/env bash
#
# Guard 1 of ut-docs#6386 (ADR-0193 decision 11): the status-bar footer keeps
# STATE chips only; an EVENT notice (something happened, someone should look
# once) goes to the notification centre, not onto web/ui/layouts/base.html as a
# new sb-* chip. The footer chips that exist today are listed in
# scripts/ci/footer-chip-allowlist.txt; the list may only shrink (a chip
# migrated to the centre is removed from base.html and from the list in the
# same change).
#
# The set read from base.html is:
#   - the class token right after "sb-item" in class="sb-item sb-..." and
#   - every id="sb-...-mount".
# Fails when the set differs from the list in either direction (a new chip, or
# a removed chip still listed) and when a line was ADDED to the list compared
# with the base ref (FOOTER_CHIPS_BASE, default origin/main; an unresolvable
# ref, or a base without the file as in the PR that creates it, skips the
# growth check with a notice).
#
# Args (fixture testing): [repo root].
set -euo pipefail
export LC_ALL=C

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SCAN_ROOT="${1:-${ROOT_DIR}}"
TEMPLATE="web/ui/layouts/base.html"
LIST="scripts/ci/footer-chip-allowlist.txt"
BASE_REF="${FOOTER_CHIPS_BASE:-origin/main}"

WORK="$(mktemp -d)"
trap 'rm -rf "${WORK}"' EXIT

if [[ ! -f "${SCAN_ROOT}/${TEMPLATE}" || ! -f "${SCAN_ROOT}/${LIST}" ]]; then
  echo "❌ footer-chip guard: ${TEMPLATE} or ${LIST} missing" >&2
  exit 1
fi

{
  grep -oE 'class="sb-item sb-[A-Za-z0-9_-]+' "${SCAN_ROOT}/${TEMPLATE}" | sed -E 's/^class="sb-item //'
  grep -oE 'id="sb-[a-z0-9-]+-mount"' "${SCAN_ROOT}/${TEMPLATE}" | sed -E 's/^id="//; s/"$//'
} | sort -u >"${WORK}/found.txt"
grep -vE '^[[:space:]]*(#|$)' "${SCAN_ROOT}/${LIST}" | tr -d '\r' | sort -u >"${WORK}/listed.txt"

fail=0
new="$(comm -23 "${WORK}/found.txt" "${WORK}/listed.txt")"
gone="$(comm -13 "${WORK}/found.txt" "${WORK}/listed.txt")"
if [[ -n "${new}" ]]; then
  echo "❌ footer-chip guard: new status-bar chip(s) in ${TEMPLATE}:" >&2
  # shellcheck disable=SC2001
  sed 's/^/   /' <<<"${new}" >&2
  echo "   The footer is for state chips. An event notice must be raised through" >&2
  echo "   internal/notify (the notification centre, ADR-0193) instead of a new chip." >&2
  fail=1
fi
if [[ -n "${gone}" ]]; then
  echo "❌ footer-chip guard: listed in ${LIST} but no longer in ${TEMPLATE} (delete the line):" >&2
  # shellcheck disable=SC2001
  sed 's/^/   /' <<<"${gone}" >&2
  fail=1
fi

if git -C "${SCAN_ROOT}" rev-parse --verify --quiet "${BASE_REF}^{commit}" >/dev/null 2>&1; then
  if git -C "${SCAN_ROOT}" show "${BASE_REF}:${LIST}" >"${WORK}/base_raw.txt" 2>/dev/null; then
    grep -vE '^[[:space:]]*(#|$)' "${WORK}/base_raw.txt" | tr -d '\r' | sort -u >"${WORK}/base.txt"
    added="$(comm -13 "${WORK}/base.txt" "${WORK}/listed.txt")"
    if [[ -n "${added}" ]]; then
      echo "❌ footer-chip guard: ${LIST} may only shrink; line(s) added versus ${BASE_REF}:" >&2
      # shellcheck disable=SC2001
      sed 's/^/   /' <<<"${added}" >&2
      fail=1
    fi
  else
    echo "ℹ footer-chip guard: ${LIST} is not on ${BASE_REF} (the change that creates it) — growth check skipped"
  fi
else
  echo "ℹ footer-chip guard: base ref ${BASE_REF} not available — growth check skipped (CI fetches it)"
fi

if [[ ${fail} -ne 0 ]]; then
  exit 1
fi
echo "✓ footer-chip guard: $(wc -l <"${WORK}/found.txt" | tr -d ' ') status-bar chips, all listed, none added"
