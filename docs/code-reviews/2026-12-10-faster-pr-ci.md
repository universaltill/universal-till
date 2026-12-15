# Code review: faster PR checks (ut-docs#8082)

- Date: 2026-12-10
- Card: ut-docs#8082
- Reviewer: independent pass (Opus 5.5), uncommitted worktree `ci/faster-pr-checks`

## What shipped

- `.github/workflows/e2e.yml`: `playwright` is a 4-way matrix (`--shard=N/4`, `fail-fast: false`, name `playwright (N/4)`, artifact `playwright-report-N`).
- `.github/workflows/ci.yml`: the ADR-0229 Decision 6 TSE build-tag step moves out of `build` into a new parallel job `tse-build-tags` (checkout, setup-go, same env, same commands, timeout 25).

## Verification

- `bash scripts/ci/ci-heavy-tests_test.sh`: all checks pass. `bash scripts/ci/guard-tse-driver-tags.sh`: pass.
- Moved step needs nothing from `build`: it uses only Go (no node; the one node-using pages test is outside its `-run` filter), no generated files, no binary. The `RUNNER_TEMP` cache dirs are created by Go on first use.
- No workflow, script or doc references the old step, the `playwright` job name or the `playwright-report` artifact of e2e.yml (ci.yml's `playwright-report` is a different job, `tests/e2e/`).
- `needs: build` jobs (ci.yml 1000, 1078, 1091, 1200, 1218) now start without waiting for the TSE tests; nothing needs those tests' output, and a TSE failure still fails the workflow.
- Shard listing (`--shard=N/4 --list`, CI=1): shards 1-3 hold only `default` files (595/607/575 tests); shard 4 holds 42 `default` files plus every static-server project (auth 28 files, diagnostics 7, templates 3, the rest 1 each). Playwright shards by file in project order, so no static-server project is split today.

## Findings

| # | Severity | Finding | Outcome |
|---|----------|---------|---------|
| 1 | Low (latent) | `e2e/playwright.config.ts` 30-76, 112-134: the `auth` and `diagnostics` projects depend on cross-file order on one till (`login.spec.ts` runs the first-boot wizard that the other 27 auth specs rely on; diagnostics' catalog specs must run before the registering specs). `--shard` cuts the ordered file list into contiguous parts, so these projects are safe only because they all fall in shard 4. If the static-server projects grow past about 25% of all tests (or default shrinks), the cut moves into `auth`. A shard would then start a fresh 8092 till without the wizard, and every auth spec in that shard would fail. | Accepted for now. Follow-up: a CI check that every static-server project lands in one shard, or merge them into one ordered project |
| 2 | Low | `e2e.yml` comment says the singleton-server rules "hold per shard". Each shard does get its own servers, but the ordering rule holds only because of the layout in finding 1. | Reword: "all static-server projects currently land in shard 4; splitting one breaks its file order" |
| 3 | Low | `ci.yml` `tse-build-tags`: the job keeps `GOMODCACHE`/`GOCACHE` under `runner.temp` but has no `actions/cache` step. The cache that setup-go restores (`~/go/pkg/mod`, `~/.cache/go-build`) is ignored, so every run downloads modules and compiles `-race` cold. `test-heavy` sets no env and uses setup-go's cache. | Fix: drop the two env lines, as `test-heavy` does. 25 min should still cover a cold run either way |
| 4 | Info | Shards 1-3 still boot every top-level `webServer` static till even though they run none of those projects' tests. This adds a little start-up time per shard and changes no results. | Accepted |

No security change: no new secrets or permissions, and the jobs keep the default token like `build`. The public ut-translations clone runs per shard, read-only, as before.

Verdict: **approve.** None of the findings breaks CI today. Fix 3 before merge (two lines). Fix 2 if convenient. Finding 1 becomes a follow-up card.

Pre-flight: help topic n/a (CI only); reference n/a; README n/a; en.json/en.meta.json n/a; mirrors/ADR n/a (ADR-0229 D6 step unchanged, only relocated); review record: this file. Deferred: shard-layout guard for static-server projects (finding 1).

## Addition after review: gate the macOS iOS jobs on a Linux job (ut-docs#8082)

`ios-ci`'s `simulator` (macos-26) and `simulator-xcode27` (xcode-27 preview image) queued for scarce macOS runners even on PRs that touch no iOS file, only to check out and skip. A new Linux `changes` job decides first; both macOS jobs have `needs: changes` and `if: needs.changes.outputs.ios == 'true'` and show as skipped otherwise. The path list moved into `scripts/ci/ios-changed-files.sh`, used by both the `changes` job and the unchanged in-job gate, so the definition cannot drift. Checked locally: shellcheck clean; the script returns RUN for `ios/`, `mobile/`, `scripts/ci/ios-*` and the can't-diff fallback, skip for `web/ui/` and `e2e.yml`; actionlint reports only the pre-existing unknown custom label `xcode-27`. NOT independently reviewed (added after the reviewer's pass, about 50 lines); the PR's own run exercises it: its iOS jobs must show skipped.

## Second round (same day, owner: "one commit near an hour is not acceptable")

Measured after round 1 on this PR: UI E2E 22 min (shards 9/12/16/21; shard 4 held every fixed-server project), ci 30 min (`build` 25 min). Round 2:

- `e2e.yml`: the `default` project (2108 tests) is split five ways (`--project=default --shard=N/5`, 416-427 tests each, verified by `--list`); every other project (14 projects, 255 tests, 49 files) runs together in one `fixed-server` job. The project names come from the config (`scripts/ci/e2e-fixed-projects.sh`, `--list --reporter=json`), so a new project cannot be dropped and none is ever split (this retires the layout risk of ut-docs#8083 for the shard split). Coverage: 2108 + 255 = 2363 = the full list.
- `ci.yml`: `Lint` and `Test` (+ marketplace `-v`) move out of `build` into parallel jobs `lint` and `test-rest` (Go only, nothing from `build`; `test-rest` also sets up node as `build` did). `scripts/ci/ci-heavy-tests_test.sh` (every excluded package runs elsewhere) and `guard-tse-driver-tags.sh` pass. Expected: UI E2E about 13-16 min, `build` about 15 min; `ci` is then bounded by the 19-minute `internal/plugins` leg of `test-heavy` (splitting that package is not done).
- Not independently reviewed (second round, about 70 changed lines on top of the reviewed change); verified locally as above, and the PR's own run is the proof.
