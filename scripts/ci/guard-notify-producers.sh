#!/usr/bin/env bash
#
# Guard 3 of ut-docs#6386 (ADR-0193 decision 10): the notification store has
# one door. Three checks, allow-lists in scripts/ci/notify-producers.txt:
#   (a) SQL naming the notifications table (a Go string with INSERT/UPDATE/
#       DELETE/FROM and the word "notifications") lives only in the repository
#       files listed as `sql`;
#   (b) .Raise( in non-test Go files appears only in internal/notify and the
#       `producer` packages;
#   (c) the pre-139 table name cloud_notices appears only in `table` files and
#       docs/code-reviews/** (a leftover reader would query a table that no
#       longer exists).
# The legacy /notices check is NOT here: that slice is live until the
# centre-default-on card, which adds it.
#
# Args (fixture testing): [repo root].
set -euo pipefail
export LC_ALL=C

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SCAN_ROOT="${1:-${ROOT_DIR}}"
cd "${SCAN_ROOT}"
LIST="scripts/ci/notify-producers.txt"
[[ -f "${LIST}" ]] || { echo "❌ notify-producers guard: ${LIST} missing" >&2; exit 1; }

allowed() { sed -nE "s/^$1[[:space:]]+([^[:space:]#]+).*/\1/p" "${LIST}"; }
in_list() { # in_list <kind> <path> : exact file, or a directory prefix
  local kind="$1" path="$2" entry
  while IFS= read -r entry; do
    [[ "${path}" == "${entry}" || "${path}" == "${entry}"/* ]] && return 0
  done < <(allowed "${kind}")
  return 1
}

fail=0
GOFILES="$(git ls-files -co --exclude-standard -- 'internal/*.go' 'cmd/*.go' | grep -v '_test\.go$' || true)"

# Bulk grep once, then filter the hits through the allow-list (a per-file loop
# over the whole tree is minutes slow).
scan() { # scan <regex>  (stdin: file list)  -> "file:line:text" lines
  local re="$1" files
  files="$(cat)"
  [[ -n "${files}" ]] || return 0
  printf '%s\n' "${files}" | tr '\n' '\0' | xargs -0 grep -HnE "${re}" 2>/dev/null || true
}
filter_hits() { # filter_hits <kind> <dirmode>  (stdin: file:line:text)
  local kind="$1" mode="$2" line f key
  while IFS= read -r line; do
    f="${line%%:*}"
    key="${f}"
    [[ "${mode}" == dir ]] && key="$(dirname "${f}")"
    case "${f}" in internal/notify/*) [[ "${kind}" == producer ]] && continue ;; esac
    in_list "${kind}" "${key}" || echo "${line}"
  done
}

# (a) SQL on the notifications table
hits="$(scan '("|`).*(INSERT[[:space:]]+INTO|UPDATE|DELETE[[:space:]]+FROM|FROM|JOIN)[[:space:]]+notifications([^A-Za-z0-9_]|$)' <<<"${GOFILES}" | filter_hits sql file)"
if [[ -n "${hits}" ]]; then
  echo "❌ notify-producers guard (a): SQL on the notifications table outside the repository files:" >&2
  # shellcheck disable=SC2001
  sed 's/^/   /' <<<"${hits}" >&2
  fail=1
fi

# (b) Raise( callers
hits="$(scan '\.Raise\(' <<<"${GOFILES}" | filter_hits producer dir)"
if [[ -n "${hits}" ]]; then
  echo "❌ notify-producers guard (b): .Raise( outside internal/notify and the listed producers:" >&2
  # shellcheck disable=SC2001
  sed 's/^/   /' <<<"${hits}" >&2
  echo "   Add the package to ${LIST} in a reviewed change if it is a real producer." >&2
  fail=1
fi

# (c) the old table name
ALLFILES="$(git ls-files -co --exclude-standard -- internal cmd docs web scripts e2e | grep -vE '^(docs/code-reviews/|scripts/ci/guard-notify-producers|scripts/ci/notify-producers\.txt)' || true)"
hits="$(scan 'cloud_notices' <<<"${ALLFILES}" | filter_hits table file)"
if [[ -n "${hits}" ]]; then
  echo "❌ notify-producers guard (c): the pre-139 table name cloud_notices (it is notifications now):" >&2
  # shellcheck disable=SC2001
  sed 's/^/   /' <<<"${hits}" >&2
  fail=1
fi

if [[ ${fail} -ne 0 ]]; then
  exit 1
fi
echo "✓ notify-producers guard: one repository door, listed producers only, no cloud_notices leftovers"
