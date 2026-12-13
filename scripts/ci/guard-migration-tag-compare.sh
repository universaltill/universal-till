#!/usr/bin/env bash
#
# Shipped migrations are frozen against the last release tag (ADR-0100,
# ut-docs#8162): every internal/db/migrations/*.sql of the latest vX.Y.Z tag
# must exist in HEAD with the same filename and the same migrationChecksum
# (comment-only edits are fine); every migration new since the tag must be
# numbered above the tag's max; and no migration shares a version number with
# a differently named file on origin/main. Complements
# guard-migration-version-collision.sh (uniqueness inside HEAD) and
# TestShippedMigrationsUnchanged (pinned checksums).
#
# Fails closed in CI (CI=true) when the tag or origin/main cannot be
# resolved; locally it warns and skips that part.
#
# Test overrides: MIGRATIONS_DIR, MIGRATION_REPO_ROOT (git root),
# MIGRATION_TAG_REF, MIGRATION_MAIN_REF, MIGRATION_NO_FETCH=1.
set -euo pipefail

SCRIPT_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
REPO_ROOT="${MIGRATION_REPO_ROOT:-${SCRIPT_ROOT}}"
cd "${REPO_ROOT}"

MIGRATIONS_DIR="${MIGRATIONS_DIR:-internal/db/migrations}"
MAIN_REF="${MIGRATION_MAIN_REF:-origin/main}"
NO_FETCH="${MIGRATION_NO_FETCH:-}"
TAG_RE='^v[0-9]+\.[0-9]+\.[0-9]+$'
FAILED=0
TMP="$(mktemp -d)"
trap 'rm -rf "${TMP}"' EXIT

bad() { echo "❌ migration-tag-compare guard: $*" >&2; FAILED=1; }

# unresolved <what>: fail closed in CI, warn locally. Returns 0 always; the
# caller skips that part.
unresolved() {
  if [[ "${CI:-}" == "true" ]]; then
    bad "cannot resolve $1 (CI fails closed)"
  else
    echo "⚠ migration-tag-compare guard: cannot resolve $1; skipping that check locally" >&2
  fi
}

# names <ref>: filenames of the migrations tree at ref.
names() { git ls-tree --name-only "$1:${MIGRATIONS_DIR}" 2>/dev/null | grep '\.sql$' || true; }
ver() { [[ "$1" =~ ^([0-9]+)_ ]] && echo "$((10#${BASH_REMATCH[1]}))"; }

# --depth=1 only in an already-shallow clone (the CI checkout): in a full
# clone it would write .git/shallow and truncate the developer's history.
DEPTH=()
if [[ "$(git rev-parse --is-shallow-repository 2>/dev/null || true)" == "true" ]]; then
  DEPTH=(--depth=1)
fi

# --- resolve the latest release tag ---
# The remote is the truth (local tags go stale); local tags are the offline
# fallback outside CI only.
TAG_REF="${MIGRATION_TAG_REF:-}"
if [[ -z "${TAG_REF}" ]]; then
  latest=""
  if [[ -z "${NO_FETCH}" ]]; then
    latest="$(git ls-remote --tags --refs origin 'v*' 2>/dev/null | sed 's#.*refs/tags/##' | grep -E "${TAG_RE}" | sort -V | tail -1 || true)"
    if [[ -n "${latest}" ]] && ! git rev-parse -q --verify "refs/tags/${latest}^{commit}" >/dev/null; then
      git fetch -q ${DEPTH[@]+"${DEPTH[@]}"} --no-tags origin "refs/tags/${latest}:refs/tags/${latest}" || latest=""
    fi
  fi
  if [[ -z "${latest}" && "${CI:-}" != "true" ]]; then
    latest="$(git tag -l 'v*' | grep -E "${TAG_RE}" | sort -V | tail -1 || true)"
  fi
  TAG_REF="${latest}"
fi

# --- resolve origin/main (live tip) ---
if [[ -z "${NO_FETCH}" && "${MAIN_REF}" == "origin/main" ]]; then
  if [[ "${CI:-}" == "true" ]] || ! git rev-parse -q --verify "${MAIN_REF}^{commit}" >/dev/null; then
    if ! git fetch -q ${DEPTH[@]+"${DEPTH[@]}"} --no-tags origin +refs/heads/main:refs/remotes/origin/main 2>/dev/null \
      && [[ "${CI:-}" == "true" ]]; then
      # A stale local origin/main is not the live tip: fail closed in CI.
      MAIN_REF=""
    fi
  fi
fi

fix="revert it and append a new NNN_*.sql numbered above the tag's max (ADR-0100, ut-docs#8162)"

# --- AC1 + AC2: compare against the tag ---
if [[ -z "${TAG_REF}" ]] || ! git rev-parse -q --verify "${TAG_REF}^{commit}" >/dev/null; then
  unresolved "the latest release tag"
else
  tag_names="$(names "${TAG_REF}")"
  # An empty listing (wrong dir, unreadable tree) must not pass as "nothing shipped".
  [[ -n "${tag_names}" ]] || bad "no ${MIGRATIONS_DIR}/*.sql found at ${TAG_REF}"
  max=0
  : >"${TMP}/changed"
  while IFS= read -r n; do
    [[ -n "${n}" ]] || continue
    v="$(ver "${n}" || true)"
    [[ -n "${v}" && "${v}" -gt "${max}" ]] && max="${v}"
    if [[ ! -f "${MIGRATIONS_DIR}/${n}" ]]; then
      bad "${n} (shipped in ${TAG_REF}) is missing or renamed in HEAD; ${fix}"
      continue
    fi
    git show "${TAG_REF}:${MIGRATIONS_DIR}/${n}" >"${TMP}/tag.sql"
    if ! cmp -s "${TMP}/tag.sql" "${MIGRATIONS_DIR}/${n}"; then
      echo "${n}" >>"${TMP}/changed"
    fi
  done <<<"${tag_names}"

  # Bytes differ: compare the real migrationChecksum (one Go implementation).
  while IFS= read -r n; do
    [[ -n "${n}" ]] || continue
    git show "${TAG_REF}:${MIGRATIONS_DIR}/${n}" >"${TMP}/tag.sql"
    sums="$(cd "${SCRIPT_ROOT}" && go run ./scripts/ci/migration-checksum "${TMP}/tag.sql" "${REPO_ROOT}/${MIGRATIONS_DIR}/${n}" | cut -d' ' -f1)"
    if [[ "$(sed -n 1p <<<"${sums}")" != "$(sed -n 2p <<<"${sums}")" ]]; then
      bad "${n} changed a statement since ${TAG_REF}; ${fix}"
    fi
  done <"${TMP}/changed"

  for f in "${MIGRATIONS_DIR}"/*.sql; do
    [[ -e "${f}" ]] || continue
    n="$(basename "${f}")"
    grep -qxF "${n}" <<<"${tag_names}" && continue
    v="$(ver "${n}" || true)"
    if [[ -n "${v}" && "${v}" -le "${max}" ]]; then
      bad "${n} is new since ${TAG_REF} but numbered ${v} <= the tag's max ${max}; ${fix}"
    fi
  done
fi

# --- AC3: no number collision with origin/main ---
if [[ -z "${MAIN_REF}" ]] || ! git rev-parse -q --verify "${MAIN_REF}^{commit}" >/dev/null; then
  unresolved "${MAIN_REF:-origin/main (fetch failed)}"
else
  main_names="$(names "${MAIN_REF}")"
  [[ -n "${main_names}" ]] || bad "no ${MIGRATIONS_DIR}/*.sql found at ${MAIN_REF}"
  # version -> main's filenames (newline-joined), built once: O(n + m).
  declare -A main_by_ver=()
  while IFS= read -r m; do
    [[ "${m}" =~ ^([0-9]+)_ ]] || continue
    mv_="$((10#${BASH_REMATCH[1]}))"
    main_by_ver[${mv_}]+="${m}"$'\n'
  done <<<"${main_names}"
  for f in "${MIGRATIONS_DIR}"/*.sql; do
    [[ -e "${f}" ]] || continue
    n="$(basename "${f}")"
    [[ "${n}" =~ ^([0-9]+)_ ]] || continue
    v="$((10#${BASH_REMATCH[1]}))"
    while IFS= read -r m; do
      [[ -n "${m}" && "${m}" != "${n}" ]] || continue
      bad "${n} shares version ${v} with ${m} on ${MAIN_REF}; renumber yours above main's max (ut-docs#8162)"
    done <<<"${main_by_ver[${v}]:-}"
  done
fi

if [[ "${FAILED}" -ne 0 ]]; then
  exit 1
fi
echo "✓ migration-tag-compare guard: ${MIGRATIONS_DIR} matches ${TAG_REF:-<no tag>} and has no number collision on ${MAIN_REF}"
