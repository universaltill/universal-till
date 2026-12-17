#!/usr/bin/env bash
#
# Guard (provider framework, owner 2026-12-16): till core carries no provider
# code. A `core-neutral:allow` comment that names a payment provider
# (stripe|sumup|teya, case-insensitive) must cite the card that removes it
# (`#NNNN`, `ut-docs#NNNN`) on the same line. The ones that predate this guard
# are counted per file in provider-allow-baseline.txt; a file may only go down.
#
# Args (fixture testing): [repo root] [baseline file].
set -euo pipefail
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
ROOT="${1:-${ROOT_DIR}}"
BASELINE="${2:-${ROOT_DIR}/scripts/ci/provider-allow-baseline.txt}"
fail=0
declare -A allowed
while IFS='|' read -r path n; do
  case "${path}" in ''|'#'*) continue ;; esac
  allowed["${path}"]="${n}"
done <"${BASELINE}"

while IFS= read -r f; do
  rel="${f#"${ROOT}"/}"
  # lines naming a provider next to an allow marker, without a card number
  count=$(grep -iE 'core-neutral:allow' "${f}" | grep -iE 'stripe|sumup|teya' | grep -cvE '#[0-9]{2,}' || true)
  max="${allowed[${rel}]:-0}"
  if [ "${count}" -gt "${max}" ]; then
    echo "❌ ${rel}: ${count} core-neutral:allow line(s) naming a payment provider without a card number (baseline ${max}). Cite the card that removes it (#NNNN) on the line, or move the code to its plugin." >&2
    fail=1
  fi
done < <(find "${ROOT}/internal" "${ROOT}/cmd" "${ROOT}/mobile" -name '*.go' ! -name '*_test.go' 2>/dev/null)
exit "${fail}"
