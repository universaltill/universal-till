#!/usr/bin/env bash
#
# Migration numbers reach a branch in order, without a hole.
#
# A till applies only the migrations ABOVE its highest applied number
# (internal/db/db.go, migrate(): `if m.Version <= current { continue }`), and
# a file that later appears below that number is refused at start-up
# (verifyAppliedMigrations: "is below the applied watermark ... but was never
# recorded as applied"), which sends the till into the ADR-0257 repair. The
# nightly builds from main. So when several open pull requests each hold a
# number, number N must not reach main before every number below it: a till
# that took a nightly with 177 and without 173 to 176 would meet those four
# files below its watermark in the next build.
#
# The rule, checked on a pull request against the branch it merges into: with
# M the highest migration number of the base, the numbers this pull request
# adds are exactly M+1, M+2, ... with no hole. A pull request that holds a
# later number stays red here until the lower numbers are in its base; that is
# the point. A stacked pull request is compared with its own base branch.
#
# Complements guard-migration-version-collision.sh (no number twice in one
# tree) and guard-migration-tag-compare.sh (shipped files frozen; no number
# shared with a differently named file on origin/main).
#
# Not covered, by construction: a pull request that was green when it ran and
# whose base took the same number afterwards is only caught when its checks
# run again (the collision guard then fails on main).
#
# In CI the guard runs on pull requests only (a push has no base to compare
# with) and fails closed when the base cannot be resolved; locally it compares
# with origin/main and only warns when that is missing.
#
# Test overrides: MIGRATIONS_DIR, MIGRATION_REPO_ROOT (git root),
# MIGRATION_BASE_REF, MIGRATION_NO_FETCH=1.
set -euo pipefail

SCRIPT_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
REPO_ROOT="${MIGRATION_REPO_ROOT:-${SCRIPT_ROOT}}"
cd "${REPO_ROOT}"

MIGRATIONS_DIR="${MIGRATIONS_DIR:-internal/db/migrations}"
NO_FETCH="${MIGRATION_NO_FETCH:-}"
NAME="migration-order guard"

if [[ ! -d "${MIGRATIONS_DIR}" ]]; then
  echo "❌ ${NAME}: ${MIGRATIONS_DIR} does not exist (renamed or missing?)" >&2
  exit 1
fi

# --- which branch is the base ---
BASE_REF="${MIGRATION_BASE_REF:-}"
BASE_LABEL=""
if [[ -n "${BASE_REF}" ]]; then
  BASE_LABEL="${BASE_REF}"
elif [[ "${CI:-}" == "true" ]]; then
  if [[ "${GITHUB_EVENT_NAME:-}" != "pull_request" || -z "${GITHUB_BASE_REF:-}" ]]; then
    echo "✓ ${NAME}: only checked on a pull request (this run is '${GITHUB_EVENT_NAME:-unknown}'); nothing to compare"
    exit 0
  fi
  BASE_LABEL="${GITHUB_BASE_REF}"
  BASE_REF="origin/${GITHUB_BASE_REF}"
else
  BASE_LABEL="main"
  BASE_REF="origin/main"
fi

# --- resolve the base (live tip in CI) ---
# --depth=1 only in an already-shallow clone (the CI checkout): in a full
# clone it would write .git/shallow and truncate the developer's history.
if [[ -z "${NO_FETCH}" && "${BASE_REF}" == origin/* ]]; then
  if [[ "${CI:-}" == "true" ]] || ! git rev-parse -q --verify "${BASE_REF}^{commit}" >/dev/null; then
    DEPTH=()
    if [[ "$(git rev-parse --is-shallow-repository 2>/dev/null || true)" == "true" ]]; then
      DEPTH=(--depth=1)
    fi
    branch="${BASE_REF#origin/}"
    if ! git fetch -q ${DEPTH[@]+"${DEPTH[@]}"} --no-tags origin "+refs/heads/${branch}:refs/remotes/origin/${branch}" 2>/dev/null \
      && [[ "${CI:-}" == "true" ]]; then
      # A stale local copy of the base is not its live tip: fail closed in CI.
      BASE_REF=""
    fi
  fi
fi

if [[ -z "${BASE_REF}" ]] || ! git rev-parse -q --verify "${BASE_REF}^{commit}" >/dev/null; then
  if [[ "${CI:-}" == "true" ]]; then
    echo "❌ ${NAME}: cannot resolve the base branch ${BASE_LABEL} (CI fails closed)" >&2
    exit 1
  fi
  echo "⚠ ${NAME}: cannot resolve the base branch ${BASE_LABEL}; skipping locally" >&2
  exit 0
fi

TMP="$(mktemp -d)"
trap 'rm -rf "${TMP}"' EXIT

# --- the base's migrations and its highest number ---
git ls-tree --name-only "${BASE_REF}:${MIGRATIONS_DIR}" 2>/dev/null >"${TMP}/base_all" || true
grep '\.sql$' "${TMP}/base_all" >"${TMP}/base" || true
# An empty listing (wrong dir, unreadable tree) must not read as "highest is 0".
if [[ ! -s "${TMP}/base" ]]; then
  echo "❌ ${NAME}: no ${MIGRATIONS_DIR}/*.sql found at ${BASE_LABEL}" >&2
  exit 1
fi

base_max=0
while IFS= read -r n; do
  [[ "${n}" =~ ^([0-9]+)_ ]] || continue
  # base-10 (10#): "067" and "67" are the same number to the Go loader.
  v="$((10#${BASH_REMATCH[1]}))"
  if [[ "${v}" -gt "${base_max}" ]]; then base_max="${v}"; fi
done <"${TMP}/base"

# --- what this tree adds: a file name the base does not have ---
: >"${TMP}/added"
for f in "${MIGRATIONS_DIR}"/*.sql; do
  [[ -e "${f}" ]] || continue
  n="$(basename "${f}")"
  if grep -qxF -- "${n}" "${TMP}/base"; then continue; fi
  # A name without a leading number is the collision guard's finding.
  [[ "${n}" =~ ^([0-9]+)_ ]] || continue
  echo "$((10#${BASH_REMATCH[1]})) ${n}" >>"${TMP}/added"
done

if [[ ! -s "${TMP}/added" ]]; then
  echo "✓ ${NAME}: no new migration against ${BASE_LABEL} (highest ${base_max})"
  exit 0
fi

sort -n -o "${TMP}/added" "${TMP}/added"

FAILED=0
bad() { echo "❌ ${NAME}: $*" >&2; FAILED=1; }

expected=$((base_max + 1))
first=1
while read -r v n; do
  if [[ "${v}" -le "${base_max}" ]]; then
    bad "this pull request adds migration ${v} (${n}) at or below ${BASE_LABEL}'s highest ${base_max}; a till that already applied ${base_max} would never run it and would refuse to start on it. Renumber it to ${expected}."
    continue
  fi
  if [[ "${v}" -ne "${expected}" ]]; then
    if [[ "${first}" -eq 1 ]]; then
      bad "this pull request adds migration ${v} (${n}) while ${BASE_LABEL}'s highest is ${base_max}: the next number is ${expected}. Numbers ${expected} to $((v - 1)) must be in ${BASE_LABEL} first."
    else
      bad "this pull request adds migration ${v} (${n}) but not $((v - 1)): the numbers it adds must run on from ${expected} without a hole."
    fi
  fi
  first=0
  expected=$((v + 1))
done <"${TMP}/added"

if [[ "${FAILED}" -ne 0 ]]; then
  {
    echo "   Why: a till applies only numbers above its highest applied one (internal/db/db.go, migrate()),"
    echo "   and the nightly builds from main. A number that reaches main before a lower one leaves that"
    echo "   lower file below the watermark of every till that took the nightly; its next start goes into"
    echo "   the ADR-0257 repair instead of a plain migration."
    echo "   What to do: wait until the pull request that holds the lower numbers is merged and update this"
    echo "   branch, or ask the lead for the next free number and renumber (file name, the checksum pin in"
    echo "   internal/db/shipped_migrations_test.go, and every test that names the number)."
  } >&2
  exit 1
fi

count="$(wc -l <"${TMP}/added" | tr -d ' ')"
echo "✓ ${NAME}: ${count} new migration(s) run on from ${BASE_LABEL}'s highest ${base_max} without a hole"
