# Migration-order guard (CI)

Date: 2026-12-25. Branch: `ci/migration-order-guard`.

## What changed

- `scripts/ci/guard-migration-order.sh`: on a pull request, the migrations it
  adds must be exactly the next numbers after the highest number of its base
  branch, without a hole. Any other shape fails with the number, the file, the
  base's highest number and the next free number.
- `scripts/ci/guard-migration-order_test.sh`: 15 cases in a throwaway git
  repository (never the embedded migrations tree).
- `.github/workflows/ci.yml`: both run in the `build` job, after the
  tag-compare guard.
- `CLAUDE.md`: one rule line.

## Why

`internal/db/db.go` `migrate()` applies only files above the highest applied
number, and `verifyAppliedMigrations` refuses a file that sits below that
number without a ledger row. On 2026-12-25 main ended at 172 while seven open
branches held 173 to 180. Proof run with two builds of the headless till from
main: build A with 177 added, build B with 173 to 176 added as well, same data
directory. The result is in the pull request text.

## Red first

Before the guard existed the test failed 13 of 15 cases, for example:

    ❌ FAIL: a number that skips the next one rejected but output lacks
    'adds migration 9 (009_late.sql) while base's highest is 4: the next number is 5'
    bash: .../scripts/ci/guard-migration-order.sh: No such file or directory

## Tests run

- `bash scripts/ci/guard-migration-order_test.sh`: all cases pass.
- `shellcheck` on both files: no finding.
- `guard-ci-tests-sandboxed.sh`, `guard-pipefail-grep-q.sh`,
  `guard-pr-concurrency.sh`: pass.
- The guard against real branches (base `origin/main`, highest 172): the
  branch with 173 and 174 passes; the branches with 175, 177 and 179 fail with
  the expected text.

Not run: the full CI job (it runs on the pull request).

## Risks for the reviewer

- Every open pull request that holds a number above 173 turns red in the
  `build` job on its next run and stays red until the lower numbers are in
  main. That is the intent, but it also hides other failures of that job
  behind this step until then (steps after a failed step do not run).
- A stacked pull request is compared with its own base branch, not with main.
  A child of a branch that is itself out of order passes; the parent is the
  one that fails.
- Not covered: a pull request that was green and whose base then took the same
  number is caught only when its checks run again (after the merge the
  collision guard fails on main). A rule "branch must be up to date before
  merge" would close that; it is a repository setting, not code.
- In CI the guard fetches the tip of the base branch (`--depth=1` in a shallow
  clone), as the tag-compare guard does. A failed fetch fails closed.

Independent review: pending.
