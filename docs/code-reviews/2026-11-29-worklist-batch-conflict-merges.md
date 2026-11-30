# Combined review: PR #2803 merge reconciliation + PR #2682 CI test rewrite (2026-11-29)

Reviewer: independent (Fable 5.2), code by Sonnet 5.5. Read-only review; nothing edited, committed or pushed.
Pre-flight: authors checked (all `Farsid Mirza <farsid@taskrunnertech.co.uk>`, AI only in `Co-Authored-By`); merge commits only (two parents, no rebase/force); no secrets, no shop names in the reviewed hunks; `go build ./...`, `go vet ./internal/pages/`, `gofmt -l`, `shellcheck` clean.

## What shipped

### PR #2803 (feat/2630-till-credheal, HELD) — merge commit 1c658964d
Main merged into the offboarding till branch. Conflicts reconciled in:
- `internal/pages/cloud_heal_chip.go`: main's one-tree hrefs (`/settings#pair-details`, `#settings-tills-shop`, `?need=join#settings-tills-add`, `#settings-tills-this`) + the PR's `healHrefData`, `store_deleted` date sentence, `store_purged`, `Button2`, `registerHealCheckAgain`. `healNeedsCode` and `?reconnect=1` dropped (ut-docs#7173: the code field is always visible).
- `internal/pages/cloud_heal_chip_test.go`: shop-deleted row = PR's "Download your data" with main's href.
- `internal/pages/demo_mode.go`: both sides' denied routes kept.
- `web/help/en/claim.md`: PR's deleted/purged bullets with main's "Shop and sync" names.

### PR #2682 (feat/6413-app-store-pipeline) — 414d5f9f7, f389dda7d, f5dad95d6
- `scripts/ci/app-store-submit-workflow_test.sh`: three early-exit pipes replaced by captured values + here-strings (pipefail guard).
- `scripts/ci/guard-store-private_test.sh`: conflict kept both blocks, main's msstore marker cases first, then the PR's App Store block.

## Findings

| # | Sev | Where | Finding | Status |
|---|-----|-------|---------|--------|
| 1 | Low | `scripts/ci/app-store-submit-workflow_test.sh:27-28` | Semantics changed in one edge: with zero `uses:` lines, `uses=""` becomes one empty line in the here-string, `grep -vq` matches it and the check prints "an action is not pinned to a SHA". The old pipe printed nothing. Reproduced on a copy with every `uses:` line removed. It fails closed (a false red, never a false green) and the real workflow has `uses:` lines. Fix if wanted: `[ -n "$uses" ] && grep -vqE ... <<<"$uses"`. | Accepted (fail-closed); optional follow-up |
| 2 | Low | `scripts/ci/app-store-submit-workflow_test.sh:31-33` | The rewritten secrets-in-`run:` check has no mutation case (pre-existing gap: also none for `chmod 600`, the `always()` key removal, `self-hosted`, `asc-submit`). A broken rewrite of that line would not have been caught by the test's own mutations. I verified it by hand: a copy with `${{ secrets.X }}` inside a `run: |` block prints "FAIL:secrets expanded inside run:". | Verified by hand; add `mut` cases as a follow-up |
| 3 | Low | `internal/pages/cloud_heal_chip.go:107-116` | `POST /api/cloud/heal/check-again` has no handler test (403 for a cashier, 303 for a manager) and no `sameOriginRequest` check. Not introduced by the merge (the PR's own gap). Risk is small: `canPerform(d, r, "settings")` gates it, the session cookie is SameSite=Lax, and `credheal.CheckAgain()` only pokes the engine in the `store_deleted` state. | Deferred to the PR's own tester/reviewer round |
| 4 | Nit | merge commits 1c658964d, 414d5f9f7 | Tagged `[no-review: record-only conflict merge]`, but 1c658964d carries a logic reconciliation (constants changed, helper deleted). This record is that review; the tag is inaccurate, not harmful. | Accepted |
| 5 | Nit | `internal/pages/cloud_heal_chip.go:15-16,118` | Comments still say "Tills > This till" / "Settings > Till registration" (main's wording, not the merge's). | Accepted |
| 6 | Nit | `scripts/ci/app-store-submit-workflow_test.sh:25-44` | `dflt`, `uses`, `runs`, `out` are globals, not `local`. Harmless in this script. | Accepted |
| 7 | Nit | `scripts/ci/guard-store-private_test.sh` (before "# --- App Store submit switch") | The blank line between the two blocks was lost in the merge. | Accepted |

No blocking finding.

## Verified

PR #2803:
- Diffed the four files against both parents (`git show --cc`, `git diff <parent> 1c658964d`). Against main the delta is exactly the PR's feature (hrefData, Button2/ButtonHref, store_deleted date, store_purged, check-again route, demo denial, two help bullets). Against the PR parent the delta is exactly main's renames/anchors.
- Main's behaviour survives: hrefs equal main's; `cloud_heal_surfaces_test.go` is byte-identical to main (code field always visible, never `<details>`); `/tills?tab=` redirect tests untouched.
- PR's behaviour survives: `store_purged` final with Download + Register as a new shop; `restorable_until` date only when in the future (`cloud_heal_offboarding_2630_test.go`); banner renders `or .ButtonHref .Href` and the check-again form (`web/ui/partials/tills_tab_this.html:18-19`).
- Authz not weakened: the banner (the only place the buttons render) is served by `GET /ui/tills/section/{id}`, gated `canPerform(..., "sync_management")`; the chip for a cashier has no href; check-again is gated `canPerform(..., "settings")`; demo mode needs allow AND not-deny, and `POST /api/cloud/heal/check-again` is in the deny map (and in no allow map), next to main's lan-access entries, none lost.
- No dead code: no reference to `healNeedsCode`, `reconnect=1` rendering or the old `/tills?tab=` hrefs remains outside redirect tests.
- `web/locales/en.json` and `web/i18n-meta/en.meta.json`: no duplicate key after the merge.
- `go build ./...` ok; `go vet ./internal/pages/` ok; `gofmt -l internal/pages/` empty; `go test ./internal/pages/ -run 'Heal|Demo|TillsThis|Settings_Heal|TillsTabs|CloudAuth'` ok; `go test ./internal/credheal/` ok.

PR #2682:
- `bash scripts/ci/app-store-submit-workflow_test.sh`: real file passes, all 7 mutations caught.
- Extra mutations run by hand against the extracted `check()` under `set -euo pipefail`: secrets in `run:` caught; dry_run false + `chmod 644` + `[self-hosted]` all reported in one pass (no early exit under pipefail); the unmodified file prints nothing.
- `dflt` check equals the old `grep -qx true`; the `runs` capture equals the old pipe.
- `shellcheck` on both test scripts: 0 issues (SC2016 directive is directly above the grep it covers). `scripts/ci/guard-pipefail-grep-q.sh`: ok.
- `bash scripts/ci/guard-store-private_test.sh`: all cases pass, including main's three new msstore marker cases and the PR's six App Store cases. Order is right: main's cases reuse the msstore tree state built just above them; the PR block starts with `reset_tree`. The App Store marker check in `guard-store-private.sh:283` uses the same card-exact form (`store-release:allow ${card}( |$)`) as main's tightened msstore check, so the merge left no weaker twin.

## Verdict

- PR #2803 merge 1c658964d: **PASS** (stays HELD for the owner; not merged).
- PR #2682 commits f389dda7d, f5dad95d6 and merge 414d5f9f7: **PASS**.

## Deferred

- Finding 1: guard the empty `uses` case (one line).
- Finding 2: add `mut` cases for secrets-in-run, chmod, always() removal, self-hosted.
- Finding 3: handler test for check-again (cashier 403 / manager 303).
- Full suites, docs-shots and e2e were not run here; the batch tester runs them.
