# Review: cloud-mirror link check on till PRs (ut-docs#7869, part b)

- Branch: `feat/7869-cloud-mirror-link` (universal-till; paired with ut-cloud and ut-docs branches of the same name)
- Card: ut-docs#7869 part (b). Part (a) is out of scope.
- Author: Sonnet (Dev). Reviewer: Opus 5.5, an independent subagent and a different model. Tester: Opus 5.5.

## What shipped

- `scripts/ci/cloud-mirror-files.txt` (new): the 28 till files ut-cloud mirrors, one `<path> <id>[,<id>...]` line each, sorted by path, ids sorted. ut-cloud's `internal/mirrorhint` test `TestTillMirrorListMatchesCatalogue` pins it to the cloud catalogue (`All`).
- `scripts/ci/guard-cloud-mirror-link.sh` (new):
  - `--check-list` checks the list: format, sorted and unique paths, sorted ids, and that each file exists.
  - `<BASE_SHA> <HEAD_SHA>` with the PR description in env `PR_BODY` (matched with grep only, never evaluated). It fails (exit 1) when `git diff --name-only --no-renames BASE...HEAD` touches a listed file and the description has neither a ut-cloud PR link (`ut-cloud#N`, `universaltill/ut-cloud#N` or the PR URL) nor a line `cloud-mirror:none <reason>`. A git or usage error exits 2.
- `scripts/ci/guard-cloud-mirror-link_test.sh` (new, sandboxed): 36 cases.
- `.github/workflows/cloud-mirror-link.yml` (new): `pull_request` opened/synchronize/reopened/edited, `ubuntu-latest`, `contents: read`, `persist-credentials: false`, `fetch-depth: 0`, per-PR concurrency, 5 min timeout. Body and SHAs reach the script through `env:` only.
- `ci.yml` build job: one step runs `--check-list` and the regression test.
- `CLAUDE.md`: a new "Cloud mirrors" section.

## Findings and resolution

| # | Sev | Finding | Resolution |
|---|---|---|---|
| N1 | Nit (Tester) | The CR stripping of the description was not pinned: removing it left the suite green. It only affects the echoed reason, because `\r` is whitespace for both regexes. | **Fixed:** new case `crlf escape` asserts the exact output line for a CRLF description. Seen red with the stripping removed (output ended in `\r`), green restored. |
| N2 | Nit (Tester) | The `unsorted ids` branch of `--check-list` was untested. | **Fixed:** new `list_case "unsorted ids"` (`b-id,a-id` on a real path). `list_case` now also asserts the output fragment, so each list case pins the branch that caught it. Seen red with the id-sort check disabled. |
| R1 | Low | The escape must start its line: `- cloud-mirror:none x` (Markdown bullet) or a backticked escape is rejected. | Accepted: strict on purpose (an escape needs to be deliberate), the failure message shows the exact line to add, and editing the description re-runs the check. |
| R2 | Low | `pull_request.base.sha` in an `edited` payload can be older than the base tip. If that commit was force-pushed away, `git diff` fails and the check exits 2 (red, with the git message). | Accepted: three-dot diff uses the merge base, so a moved base does not change the file list; a force-pushed base branch is rare and fails loudly, not silently. |
| R3 | Info | A link is not checked against GitHub (no token): any `ut-cloud#N`, even an unrelated one, passes. | Accepted: a stated non-goal of the card. The ut-cloud `manifest-contract-guard` still catches the drift itself. |

Checked and found sound: no `${{ }}` expression in a `run:` line; the description is never on a command line; fork PRs get a read-only token and no secrets; `--no-renames` lists a renamed-away mirrored file as deleted (so a rename is caught); the link regexes reject `ut-cloud/issues/N`, `#N`, `ut-cloud#0`, `ut-cloud-x#N`, `other/ut-cloud#N` and wrong case; stacked PRs (base not main) diff against their own base, which `fetch-depth: 0` fetches; `grep -q` reads a here-string, never a pipe.

## Extra verification (Reviewer)

- `bash scripts/ci/guard-cloud-mirror-link_test.sh`: 36 ok, 0 FAIL. `--check-list`: `list ok (28 files)`.
- `shellcheck scripts/ci/*.sh`: 0 issues. `guard-ci-tests-sandboxed.sh`, `guard-pipefail-grep-q.sh`: ok.
- `node scripts/ci/guard-private-repo-links.mjs`: ok. It scans only tracked files, so it was also run against a temporary index with the new yml/txt added (`git add -N` on a copy of the index): ok.
- All 195 `bash|node scripts/ci/...` steps of `ci.yml`, run with the new files in a temporary index: all pass except four that need the CI host (qemu for the two armv7 seccomp steps, a hosted runner for `fetch-bundled-plugins.sh`, Go 1.27 for `guard-deadcode-baseline.sh`). None of them reads these files.
- Mutations for the two new cases (in a throwaway clone): each turns the suite red.

## Tester mutation results (carried over)

14 mutations of the guard were tried. 12 were red before this review: escape never matches, escape without reason, always-matching link, link without left boundary, number 0/empty, issues URL accepted, `-M` instead of `--no-renames`, body `eval`'d, no file matched, path-sort check off, file-exists check off, git failure exit 1. The two survivors (CR stripping, id-sort) are closed by N1 and N2. A real run in a throwaway clone confirmed the exits for empty, linked, issue-link, bare-number, bare-escape, reasoned-escape and injection descriptions, and that no injected file was created.

## Verdict

**Approve.** No blocking findings; the two nits are fixed and re-verified; R1 to R3 are accepted.

## Deferred

- Live GitHub run (draft PR touching a listed file: red, then edit the description: green, A2/A3). This needs a push, so it is DevOps's job on the real PR.
- Merge order: this PR first; the ut-cloud PR's `manifest-contract-guard` stays red until it is on main.

Pre-flight: review record — updated (this file and the paired ut-cloud and ut-docs records); `CLAUDE.md` — updated; ut-docs reference/till-cloud-mirrors.md — updated in the paired ut-docs branch; both mirrors (till list + ut-cloud `internal/mirrorhint`) — updated; `web/help/` topic and docs-shots — n/a (CI-only, no user-visible behaviour); `README.md` — n/a (not stale); `en.json` / `en.meta.json` — n/a (no keys); ADR — n/a (follows the existing guard and mirror-pin pattern, per Architect); new plugin type / host function / manifest field — n/a; follow-up work — the live run above, tracked on ut-docs#7869.
