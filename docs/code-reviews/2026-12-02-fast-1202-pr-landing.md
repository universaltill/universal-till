# Review: batch fast-1202, landing open PRs after merging origin/main (2026-12-02)

One combined review for the batch. The same record is placed in each repo
that gets a reviewed commit (universal-till #2870 and #2842, ut-infra #146).

## What shipped

Scope of this review: (a) every conflict resolution in the "Merge origin/main
into ..." commits, read with `git show --remerge-diff HEAD`, and (b) the
uncommitted non-conflict fixes. The feature content of each PR has its own
earlier review record and was not re-reviewed.

| PR | Merge commit | Resolution reviewed | Verdict |
|---|---|---|---|
| universal-till #2869 | 1a50bb7fb | `salon_golden/settings_nav.html`: main's file plus the branch's `g-layout-salon` to `g-template-service` rename (3 places); manifest surface entries refreshed for 6 Go files | APPROVE |
| universal-till #2854 | c3cceca9f | manifest `web/public/app.css` entry recomputed (both sides changed the file) | APPROVE (conflicts again with new main, see Deferred) |
| universal-till #2852 | 1fce477f4 | `TillService.kt`: `if (ReaderPolicy.registersTseShell()) tseShell.start()`; `en.json` / `en.meta.json` union; 3 manifest entries recomputed | APPROVE |
| universal-till #2846 | a3c37a7f1 | `internal/data/agent_settings.go`: `notices.enabled` keeps `NeedsAccountLinkOut`, main's `sync.user_change_nudge` row added | APPROVE |
| universal-till #2856 | 9cf20db8a | clean merge, nothing to resolve | APPROVE |
| universal-till #2870 | 8317ac261 + uncommitted | one manifest line (`internal/pages/sync_api.go`) | APPROVE |
| universal-till #2842 | 0bad9d202 + uncommitted | `e2e/playwright.config.ts` union; two regenerated goldens; manifest (fixed in review, F1) | APPROVE after F1 |
| universal-till #2844 | 8d12f8b2a | `web/public/app.css` both blocks kept, braces balanced; plugin PNGs and manifest taken from main | CHANGES (F2) |
| ut-my-shop #291 | 233078f | 10 `src/demo/messages/*.json`: conflict markers removed, both sides kept | APPROVE |
| ut-my-shop #293, #289 | 9d3259f, d626696 | clean merges | APPROVE |
| ut-infra #146 | 0a70a66 + uncommitted | `scripts/guard-play-signing.sh` header comment; expected-environments.json and fixtures | APPROVE after F3 |
| ut-admin-app #94 | 976aa18 | clean merge | APPROVE (2 commits behind main again) |

## Findings

**F1 (CONFIRMED, fixed) — #2842: the manifest resolution dropped the branch's
own surface entries.** The conflict in `web/help/img/manifest.json` was
resolved by taking main's file whole. The branch had refreshed 9 surface
entries for its own files (items rail, shop type preview, `items_demotion.go`
and others) and changed no PNG: the feature is off by default and
`TestItemsRail_SwitchOffIsByteIdenticalToMain` proves the default pages are
byte-identical to main. Taking main's manifest threw those entries away, so
`guard-docs-shots.sh` failed (rc=1, 8 changed + 1 added) and the PR could not
go green. Not a real screenshot staleness. Fix: ran
`scripts/ci/update-docs-shots-surface-hash.sh` (the documented path for a
change that alters no rendered pixel); 9 entries rewritten, no topic hash and
no PNG touched. After: `guard-docs-shots.sh` rc=0 (709 surface files),
`guard-docs-shots_test.sh` rc=0, `go test ./internal/pages -run TestItemsRail`
ok. The commit needs the `Docs-Shots-Unchanged: true` trailer.

**F2 (CONFIRMED, not fixable here) — #2844: screenshots of the plugins topic
are stale.** Main (f6b24c429, line icons) and the branch (92c202881) both
regenerated the 12 `plugins*.png`; the merge took main's, which do not show
the branch's plugin page changes, and the `en/plugins` topic markdown changed
too. `guard-docs-shots.sh` fails for a real reason (7 surface files + topic
`en/plugins`). The surface-hash script must NOT be used here: pixels do
change. Needs a real `make docs-shots` in the Linux reference environment
(the font pin cannot be met on macOS). The CSS resolution itself is correct.

**F3 (nit, fixed) — ut-infra #146: the `missing` fixture stopped isolating its
case.** With two more expected environments and `live-missing.json` left
untouched, the scenario reported three missing environments instead of one
(the test only greps for `missing play-internal`, so it still passed). Added
the two environments to `live-missing.json` and
`policies-missing/app-store-{upload,review}.json`; the scenario reports only
`missing play-internal` again. `check-github-environments_test.sh` 13/13 ok.

**F4 (PLAUSIBLE, accepted) — #2869, #2854, #2852: the manifest was
regenerated with `write-manifest.js` without a screenshot run.** That is the
escape hatch in effect, so each refreshed entry was read:
- #2869 (6 Go files, changed by the branch only): comments, a constant, a key
  alias map, a permission description row, and the settings group id rename
  whose English label is unchanged. No pixel in an English screenshot.
- #2854 (`app.css`): six `.reader-id-details` rules for a block no screenshot
  page shows by default.
- #2852 (`demo_mode.go`, `init.go`, `app.js`): route refusals, middleware and
  two early returns that only act on the on-reader app.
Only `surface_files` entries changed in all three; no topic hash, no shots
entry. Accepted.

**F5 (out of scope, pre-existing, security) — the live `app-store-upload`
environment is unprotected today.** `gh api
repos/universaltill/universal-till/environments/app-store-upload` (public
read) shows it was auto-created on 2026-11-30 with `can_admins_bypass: true`,
no protection rule and no deployment branch policy; `app-store-review`,
`play-internal`, `play-production` and `signing` do not exist yet, while
`ios-testflight.yml`, `app-store-submit.yml` and `play-publish.yml` on main
already name them. This is the exact hole `main.tf` describes (GitHub creates
an unprotected environment the first time a job names it). #146 does not
cause it; applying the `github-universal-till` root closes it. Needs a card
and the apply (Deferred).

No other finding: no duplicate key in any `en.json`, `en.meta.json` or
`manifest.json` of the 8 till worktrees (parsed with a duplicate-key hook);
my-shop #291 loses no key from either side and invents no value in any of
the 10 files; no real shop name, no secret literal in any reviewed change.

## Security read, ut-infra #146

- The two new rows in `expected-environments.json` are identical in shape to
  `play-internal`, `play-production`, `signing` and `msstore-submit`:
  `can_admins_bypass: false`, one required reviewer (the owner's numeric id,
  already public in this file), `branch:main` only, no tag policy. They match
  the `main.tf` table row for row; the test's "matches the Terraform roots"
  case proves it. Nothing is wider than the existing environments.
- The new fixture entries are byte-identical clones of the `msstore-submit`
  policy fixture and of each other across scenarios; the login is the
  placeholder `demo-owner`.
- What the change exposes: nothing new. No secret, no variable, no identity
  is added; the App Store Connect key stays a repository secret, so the
  environments add an owner approval and a main-only rule in front of the two
  iOS workflows and remove nothing.
- This root has no pipeline (`terraform.yml` excludes it; applied by hand
  with the owner's PAT). After the merge the daily
  `github-environments-drift` run will warn about the two environments until
  the root is applied (warn-only: `ENV_DRIFT_ENFORCE` is not set). Once
  applied, every `ios-testflight.yml` and `app-store-submit.yml` run waits
  for the owner's approval.
- The merge-conflict resolution is a comment only ("five" environments plus
  main's sentence about `release-signing.tf`); the pinned fragment below it
  lists the five rows and `guard-play-signing.sh` + `_test.sh` pass.

## Extra verification (run by the reviewer)

- #2869: resolved golden vs main = exactly the 3 renamed `data-cat` values;
  vs the branch = exactly main's one new `settings-user-sync` row.
- #2852: `TseShellController.start()` and `ReaderPolicy.registersTseShell()`
  exist; no caller of the old unguarded path remains in `TillService.kt`;
  `stop()` is safe when `start()` never ran. Gradle compile not run.
- #2870: `write-manifest.js` re-run is byte-identical to the uncommitted file
  (the line is generator output, not a hand edit); the branch's
  `sync_api.go` change is server-side enrolment logic, no rendered output;
  guard rc=0.
- #2842: goldens differ from the committed ones by the delivery strip,
  announce region and `delivery.js` lines that main's `base.html` now emits
  (lines 839, 905, 906); guard rc=1 before F1 and rc=0 after.
- #146: all 7 fixture scenarios run one by one, each prints only its own
  drift line; `guard-play-signing.sh` rc=0, `guard-play-signing_test.sh` rc=0.
- Tester's revert checks (`till-tester.md`) cover the fail-first proof for
  #2870, #2842 goldens and #146 expected-environments.json.

Reviewer note: this review was done by the combined Reviewer agent itself
(Fable), reading every resolution; no second different-model subagent was
spawned, because the feature diffs already carry their own independent
reviews and the scope here is merge resolutions and generated files.

Pre-flight: till user-visible behaviour n/a (no behaviour change in the
reviewed resolutions; #2844 help screenshots deferred, F2); `en.json` keys
updated with `en.meta.json` (#2852 union, both guards ok); my. demo messages
updated (#291, generator output); plan/price n/a; platform claim n/a; ADR
n/a; plugin type n/a; review record: this file.

## Verdict

APPROVE: universal-till #2869, #2854, #2852, #2846, #2856, #2870, #2842
(with F1), ut-my-shop #291, #293, #289, ut-infra #146 (with F3),
ut-admin-app #94. CHANGES: universal-till #2844 (F2).

## Deferred

- #2844: regenerate docs-shots in the Linux reference environment, then land.
- origin/main moved during the batch (universal-till #2876, ut-admin-app):
  every till branch is behind again and #2854 conflicts in
  `web/help/img/manifest.json`. #2876 changed `internal/pages/sync_api.go`,
  so after the next merge of main the manifest line of #2870 must be
  recomputed. No further update pushes just for being behind; resolve only a
  real conflict.
- F5: card for the unprotected live `app-store-upload` environment and the
  apply of `github-universal-till` (plan first, owner PAT root).

## Addendum (orchestrator, second main merge)

Main moved again (universal-till#2875, ADR-0238). Its `base.html` now renders
`<div id="shop-details-notice-mount" ...>` on every page, so
`TestItemsRail_SwitchOffIsByteIdenticalToMain` failed on all 4 subtests. The
diff from the committed goldens was exactly those 2 added lines in both
files, and that mount exists once in `origin/main:web/ui/layouts/base.html`.
Goldens were refreshed from the test's own output; same method as the
reviewed fix above. The test passes again and `guard-docs-shots` is rc=0.

## Addendum 2 (orchestrator): e2e port clash after the main merge

CI `playwright` failed: "http://127.0.0.1:8108/healthz is already used". The
branch's items-demotion till ran on `TEMPLATES_PORT + 2` = 8108, and main's
delivery till (`run-till-delivery.sh`, ut-docs#6988) now uses 8108 too. Fix:
`TEMPLATES_ITEMS_PORT` (env `UT_E2E_TEMPLATES_ITEMS_PORT`, default 8109, used
by no other launcher or fake). Verified: `npx playwright test --list
--project templates-items` lists the 15 tests, and every webServer url port in
the config is now unique. CONFIRMED finding, fixed.
