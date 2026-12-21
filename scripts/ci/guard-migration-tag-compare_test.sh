#!/usr/bin/env bash
#
# Regression test for guard-migration-tag-compare.sh (ut-docs#8162): runs the
# guard against a throwaway git repo (never the real tree) and proves each
# failure branch, the comment-only allowance, and a clean pass.
set -euo pipefail

REAL_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
GUARD="${REAL_ROOT}/scripts/ci/guard-migration-tag-compare.sh"
FAIL_COUNT=0

FX="$(mktemp -d)"
OUT="$(mktemp)"
# Invoked indirectly via `trap ... EXIT`, not a direct call -- shellcheck cannot see that (SC2317/SC2329 false positive).
# shellcheck disable=SC2317,SC2329
cleanup() {
  local status=$?
  rm -rf "${FX}" "${OUT}"
  exit "${status}"
}
trap cleanup EXIT

git_fx() { git -C "${FX}" -c user.email=t@example.invalid -c user.name=t "$@"; }

# Fresh repo: the "release tag" holds 001..003 plus a main branch tip.
reset_repo() {
  rm -rf "${FX}/.git" "${FX}/mig"
  git_fx init -q -b main
  mkdir -p "${FX}/mig"
  printf 'CREATE TABLE a (id INTEGER);\n' >"${FX}/mig/001_a.sql"
  printf -- '-- c\nCREATE TABLE b (id INTEGER);\n' >"${FX}/mig/002_b.sql"
  printf 'CREATE TABLE c (id INTEGER);\n' >"${FX}/mig/003_c.sql"
  git_fx add -A
  git_fx commit -q -m tag
  git_fx tag v1.0.0
  git_fx branch -q origin-main
}

run_guard() {
  MIGRATIONS_DIR=mig MIGRATION_REPO_ROOT="${FX}" MIGRATION_TAG_REF=v1.0.0 \
    MIGRATION_MAIN_REF=origin-main MIGRATION_NO_FETCH=1 bash "${GUARD}" >"${OUT}" 2>&1
}

expect_fail() {
  local label="$1" needle="$2"
  if run_guard; then
    echo "❌ FAIL: expected guard to reject ${label}, but it passed" >&2
    cat "${OUT}" >&2
    FAIL_COUNT=$((FAIL_COUNT + 1))
  elif ! grep -q -- "${needle}" "${OUT}"; then
    echo "❌ FAIL: ${label} rejected but output lacks '${needle}'" >&2
    cat "${OUT}" >&2
    FAIL_COUNT=$((FAIL_COUNT + 1))
  else
    echo "✓ guard correctly rejected ${label}"
  fi
}

expect_pass() {
  local label="$1"
  if run_guard; then
    echo "✓ guard correctly passed ${label}"
  else
    echo "❌ FAIL: expected guard to pass ${label}" >&2
    cat "${OUT}" >&2
    FAIL_COUNT=$((FAIL_COUNT + 1))
  fi
}

reset_repo
expect_pass "an unchanged tree"

printf 'CREATE TABLE d (id INTEGER);\n' >"${FX}/mig/004_d.sql"
expect_pass "a new migration above the tag's max"

printf -- '-- reworded comment\nCREATE TABLE b (id INTEGER);\n' >"${FX}/mig/002_b.sql"
expect_pass "a comment-only edit"

reset_repo
printf 'CREATE TABLE a (id INTEGER, x TEXT);\n' >"${FX}/mig/001_a.sql"
expect_fail "a statement edit of a shipped migration" "001_a.sql"

reset_repo
rm "${FX}/mig/003_c.sql"
expect_fail "a deleted shipped migration" "003_c.sql"

reset_repo
mv "${FX}/mig/003_c.sql" "${FX}/mig/003_renamed.sql"
expect_fail "a renamed shipped migration" "003_c.sql"

reset_repo
printf 'CREATE TABLE e (id INTEGER);\n' >"${FX}/mig/002_e.sql"
expect_fail "a new migration numbered at or below the tag's max" "002_e.sql"

reset_repo
git_fx checkout -q origin-main
printf 'CREATE TABLE m (id INTEGER);\n' >"${FX}/mig/004_main.sql"
git_fx add -A
git_fx commit -q -m main-adds-004
git_fx checkout -q -
git_fx checkout -q main
printf 'CREATE TABLE d (id INTEGER);\n' >"${FX}/mig/004_mine.sql"
expect_fail "a number collision with origin/main" "004_main.sql"

reset_repo
git_fx checkout -q origin-main
printf 'CREATE TABLE m (id INTEGER);\n' >"${FX}/mig/004_main.sql"
git_fx add -A
git_fx commit -q -m main-adds-004
git_fx checkout -q main
printf 'CREATE TABLE d (id INTEGER);\n' >"${FX}/mig/04_main.sql"
expect_fail "a zero-padded number collision with origin/main" "04_main.sql"

reset_repo
if MIGRATIONS_DIR=mig MIGRATION_REPO_ROOT="${FX}" MIGRATION_TAG_REF=nope \
  MIGRATION_MAIN_REF=origin-main MIGRATION_NO_FETCH=1 CI=true bash "${GUARD}" >"${OUT}" 2>&1; then
  echo "❌ FAIL: unresolvable tag in CI must fail closed" >&2
  FAIL_COUNT=$((FAIL_COUNT + 1))
else
  echo "✓ guard fails closed in CI when the tag cannot be resolved"
fi
if MIGRATIONS_DIR=mig MIGRATION_REPO_ROOT="${FX}" MIGRATION_TAG_REF=nope \
  MIGRATION_MAIN_REF=origin-main MIGRATION_NO_FETCH=1 CI='' bash "${GUARD}" >"${OUT}" 2>&1; then
  echo "✓ guard warns and exits 0 locally when the tag cannot be resolved"
else
  echo "❌ FAIL: unresolvable tag locally should only warn" >&2
  cat "${OUT}" >&2
  FAIL_COUNT=$((FAIL_COUNT + 1))
fi

# A tag whose tree has no migrations dir: must not read as "nothing shipped".
reset_repo
git_fx tag v0-empty "$(git_fx commit-tree "$(git_fx hash-object -t tree /dev/null)" -m empty)"
if MIGRATIONS_DIR=mig MIGRATION_REPO_ROOT="${FX}" MIGRATION_TAG_REF=v0-empty \
  MIGRATION_MAIN_REF=origin-main MIGRATION_NO_FETCH=1 bash "${GUARD}" >"${OUT}" 2>&1; then
  echo "❌ FAIL: an empty migrations listing at the tag must not pass" >&2
  FAIL_COUNT=$((FAIL_COUNT + 1))
else
  echo "✓ guard rejects an empty migrations listing instead of passing"
fi

# CI with a stale local origin/main and no reachable origin: the live tip
# cannot be fetched, so the guard must fail closed, not check the stale ref.
reset_repo
git_fx update-ref refs/remotes/origin/main HEAD
if MIGRATIONS_DIR=mig MIGRATION_REPO_ROOT="${FX}" MIGRATION_TAG_REF=v1.0.0 \
  CI=true bash "${GUARD}" >"${OUT}" 2>&1; then
  echo "❌ FAIL: an unfetchable origin/main in CI must fail closed" >&2
  cat "${OUT}" >&2
  FAIL_COUNT=$((FAIL_COUNT + 1))
else
  echo "✓ guard fails closed in CI when origin/main cannot be fetched"
fi

# The real tree, read-only: must pass (fetches the latest tag + origin/main).
if bash "${GUARD}" >"${OUT}" 2>&1; then
  echo "✓ guard passes on the real tree"
else
  echo "❌ FAIL: guard rejected the real tree" >&2
  cat "${OUT}" >&2
  FAIL_COUNT=$((FAIL_COUNT + 1))
fi

if [[ "${FAIL_COUNT}" -gt 0 ]]; then
  echo "❌ ${FAIL_COUNT} migration-tag-compare guard test(s) failed" >&2
  exit 1
fi
echo "✓ all migration-tag-compare guard tests passed"
