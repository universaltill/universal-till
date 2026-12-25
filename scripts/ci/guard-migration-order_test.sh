#!/usr/bin/env bash
#
# Regression test for guard-migration-order.sh: runs the guard against a
# throwaway git repo (never the real, embedded migrations tree) and proves
# each refusal, each clean pass, the fail-closed rule in CI, and that the
# real tree passes against its own HEAD.
set -euo pipefail

REAL_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
GUARD="${REAL_ROOT}/scripts/ci/guard-migration-order.sh"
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

# Fresh repo: the base branch (the PR's target) ends at migration 4.
reset_repo() {
  rm -rf "${FX}/.git" "${FX}/mig"
  git_fx init -q -b main
  mkdir -p "${FX}/mig"
  local n
  for n in 001_a 002_b 003_c 004_d; do
    printf 'CREATE TABLE t%s (id INTEGER);\n' "${n}" >"${FX}/mig/${n}.sql"
  done
  git_fx add -A
  git_fx commit -q -m base
  git_fx branch -q base
}

add() { printf 'CREATE TABLE x (id INTEGER);\n' >"${FX}/mig/$1"; }

run_guard() {
  MIGRATIONS_DIR=mig MIGRATION_REPO_ROOT="${FX}" MIGRATION_BASE_REF=base \
    MIGRATION_NO_FETCH=1 bash "${GUARD}" >"${OUT}" 2>&1
}

expect_fail() {
  local label="$1" needle="$2"
  if run_guard; then
    echo "❌ FAIL: expected guard to reject ${label}, but it passed" >&2
    cat "${OUT}" >&2
    FAIL_COUNT=$((FAIL_COUNT + 1))
  elif ! grep -qF -- "${needle}" "${OUT}"; then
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
expect_pass "a change that adds no migration"

add 005_e.sql
expect_pass "the next number after the base's highest"

add 006_f.sql
expect_pass "two new numbers in a row from the next one"

# The case that started this guard: 177 while main ends at 172.
reset_repo
add 009_late.sql
expect_fail "a number that skips the next one" "adds migration 9 (009_late.sql) while base's highest is 4: the next number is 5"

reset_repo
add 005_e.sql
add 007_g.sql
expect_fail "new numbers with a hole between them" "adds migration 7 (007_g.sql) but not 6"

reset_repo
add 003_under.sql
expect_fail "a new file at or below the base's highest" "adds migration 3 (003_under.sql) at or below base's highest 4"

reset_repo
add 5_short.sql
expect_pass "the next number written without leading zeros"

reset_repo
printf 'notes\n' >"${FX}/mig/README.md"
expect_pass "a file that is not a migration"

# An edit of a file the base already has is not a new number.
reset_repo
printf -- '-- reworded\nCREATE TABLE t004_d (id INTEGER);\n' >"${FX}/mig/004_d.sql"
expect_pass "an edit of a migration the base already has"

# The base moved on after the branch was cut: the branch's 005 is now a
# second 005 next to the base's own.
reset_repo
git_fx checkout -q base
add 005_base.sql
git_fx add -A
git_fx commit -q -m base-adds-005
git_fx checkout -q main
add 005_mine.sql
expect_fail "a number the base took in the meantime" "adds migration 5 (005_mine.sql) at or below base's highest 5"

reset_repo
if MIGRATIONS_DIR=mig MIGRATION_REPO_ROOT="${FX}" MIGRATION_BASE_REF=nope \
  MIGRATION_NO_FETCH=1 CI=true bash "${GUARD}" >"${OUT}" 2>&1; then
  echo "❌ FAIL: an unresolvable base in CI must fail closed" >&2
  FAIL_COUNT=$((FAIL_COUNT + 1))
else
  echo "✓ guard fails closed in CI when the base cannot be resolved"
fi
if MIGRATIONS_DIR=mig MIGRATION_REPO_ROOT="${FX}" MIGRATION_BASE_REF=nope \
  MIGRATION_NO_FETCH=1 CI='' bash "${GUARD}" >"${OUT}" 2>&1; then
  echo "✓ guard warns and exits 0 locally when the base cannot be resolved"
else
  echo "❌ FAIL: an unresolvable base locally should only warn" >&2
  cat "${OUT}" >&2
  FAIL_COUNT=$((FAIL_COUNT + 1))
fi

# A base whose tree has no migrations: must not read as "highest is 0".
reset_repo
git_fx branch -q empty "$(git_fx commit-tree "$(git_fx hash-object -t tree /dev/null)" -m empty)"
if MIGRATIONS_DIR=mig MIGRATION_REPO_ROOT="${FX}" MIGRATION_BASE_REF=empty \
  MIGRATION_NO_FETCH=1 bash "${GUARD}" >"${OUT}" 2>&1; then
  echo "❌ FAIL: an empty migrations listing at the base must not pass" >&2
  FAIL_COUNT=$((FAIL_COUNT + 1))
else
  echo "✓ guard rejects an empty migrations listing at the base"
fi

# A push to main in CI has no base to compare with: the guard says so and passes.
reset_repo
add 009_late.sql
if MIGRATIONS_DIR=mig MIGRATION_REPO_ROOT="${FX}" MIGRATION_NO_FETCH=1 CI=true \
  GITHUB_EVENT_NAME=push GITHUB_BASE_REF='' bash "${GUARD}" >"${OUT}" 2>&1 \
  && grep -qF "only checked on a pull request" "${OUT}"; then
  echo "✓ guard skips, and says so, on a CI run that is not a pull request"
else
  echo "❌ FAIL: a CI run that is not a pull request should skip with a message" >&2
  cat "${OUT}" >&2
  FAIL_COUNT=$((FAIL_COUNT + 1))
fi

# The real tree against its own HEAD: nothing new, so it passes.
if MIGRATION_BASE_REF=HEAD MIGRATION_NO_FETCH=1 bash "${GUARD}" >"${OUT}" 2>&1; then
  echo "✓ guard passes on the real tree against its own HEAD"
else
  echo "❌ FAIL: the real tree against its own HEAD should pass" >&2
  cat "${OUT}" >&2
  FAIL_COUNT=$((FAIL_COUNT + 1))
fi

if [[ "${FAIL_COUNT}" -ne 0 ]]; then
  echo "❌ guard-migration-order_test: ${FAIL_COUNT} case(s) failed" >&2
  exit 1
fi
echo "✓ guard-migration-order_test: all cases passed"
