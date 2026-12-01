# Code review: main till handover, till half (ut-docs#7370; #7373 follow, #7374, #7375, #7376; ADR-0234)

Date: 2026-12-01. Branch `feat/7374-main-handover-till` (0e21017ba + this review's fixes).
Reviewer: combined Reviewer for the epic (records also in ut-cloud and ut-my-shop).
Model: **claude-opus-5-5** (Fable rate-limited until 2 Dec 04:00; owner allowed Opus). Independent second
read: a separate claude-opus-5-5 subagent given only the diffs and the rules (Dev was Sonnet 5.5). A first
Fable reviewer wrote failing tests and fixes but stopped at its usage limit before recording them; its
findings are reconstructed from its uncommitted diff, and each TDD claim was re-verified against the pre-fix
tree in a separate worktree (tests fail with the stated error) and on the fixed tree (pass).

## What shipped

The till follows the cloud's main-till designation (`internal/handover` Decide/ParseWire, `pages/main_handover.go`
`applyMainDesignation`) behind `tills.main_handover_enabled` (default off): designated replica promotes in
place, old main demotes in place keeping records and till id, others follow or wait. Till-side fiscal change
log (`fiscal_main_change` audit row), TSE guidance text for German fiscal tills, help topic section.

## Findings

| # | Severity | Finding | Fix | Test (red before, green after) |
|---|---|---|---|---|
| T1 | blocker | ut-docs#7369 root cause on the till: a till pairing into another shop under a new device id never proved the id it held, so the cloud could never release its main role, row and credential in the old shop. | `enroll.Pair` step 2 sends `release_old` = the rejoin proof for the old id (only with a usable approval key, only when the ids differ; an older cloud ignores the field). Cloud half: ut-cloud record C4. | `internal/enroll` `TestPairAsANewDeviceCarriesTheOldDevicesReleaseProof` (red: no `release_old`); `TestPairWithoutAUsableApprovalKeySendsNoReleaseProof` (guard) |
| T2 | major (security) | The cloud's `lan_address` was followed whatever it was: a public address would send the shop's sales and the till's sync bearer off the LAN, loopback would make a main follow itself. | `handover.IsLANAddr` (RFC 1918 / link-local IPv4 only); anything else keeps the designated id with no address (the till waits). | `internal/handover` `TestParseWireKeepsOnlyALANAddress` |
| T3 | major (fiscal) | A till promoted on the till (Local shops, dead main) was demoted again by the cloud's stale designation still naming the old main. | `sync.main_promoted_locally` mark: the stale designation is ignored; the mark clears when the cloud names this till or names any third device (newer owner decision, followed: never two mains). | `TestDecideNeverDemotesALocallyPromotedMain`; `pages` `TestMainHandover_LocallyPromotedMainIsNotDemotedByAStaleDesignation`, `TestMainHandover_LocallyPromotedMainFollowsALaterHandoverToAThirdTill` |
| T4 | minor (fiscal) | The local-promote change-log entry had an empty `old_till`. | Read the followed main (device id, else address) before the promotion clears the sync identity. | `TestSyncPromote_LocalShopLogsChangeAndShowsTSEGuidance` (old_till assertion) |
| T5 | major (legal) | `tills.handover.tse_guidance` promised "your fiskaly key moves to the new main till automatically" (not built; ADR-0234 section 8 sandbox only) and was shown even with the switch off. | Fiskaly sentence removed; guidance shown only with `tills.main_handover_enabled` on. Help topic says so. | same test (no "fiskaly"; switch off shows no note) |
| T6 | minor | `tills.handover.tse_guidance` had no `en.meta.json` entry. | Added (review: legal). | `scripts/ci/guard-i18n.sh` |

Independent-read findings on this repo that are deferred (see below): D1, D2, D6.

## Deferred (follow-up cards; the switch stays off until D1 and D2 are done)

- **D1 (major, blocks switching on):** follow/demote only rewrite `sync.primary_url`; no key pinning, no HMAC
  follow handshake (`handover.FollowerProof`/`MainProof` unused), old `sync.primary_cert_pin`/`primary_till_id`
  kept, a demoted main has no bearer for the new main (ADR-0234 section 5; tester-report 5.1, 5.2).
- **D2 (major, blocks switching on):** per-till switch vs cloud flag can disagree (two mains or none); needs a
  capability report at check-in that the cloud endpoint checks, or a shop-wide switch.
- **D6 (minor):** a till promoted on the till without knowing the old main's device id treats the first
  designation it sees as the stale one; if the owner already named a third till before that check-in, this
  till stays main until the next change. Fix: remember the link_version seen at promotion and treat a higher
  one as newer.
- Till `fiscal_main_change` rows are not uploaded to the cloud (tester-report 5.3); section 4 count/sum guard
  and section 5 cloud-unreachable path not built (dev notes 3, 4).
- TSE guidance wording needs Skill(legal) + owner OK before Germany goes live (en.meta marks it `legal`).
- Pre-existing: `internal/plugins` hangs on clean main too (needs its own card); `cloudsync
  TestChannelOrderVendoredSchemaIsCurrent` compares against local sibling checkouts.

## Verification

- `go build ./...`; `go vet ./internal/handover ./internal/pages ./internal/enroll ./internal/cloudsync`: clean.
- `go test ./internal/handover ./internal/enroll`: ok. `go test -count=3 -run 'MainHandover|SyncPromote' ./internal/pages`: ok.
- `go test ./internal/pages` (full package, 30 min under load): one failure, `TestPluginJob_UnpolledCancelled_3908`
  ("a polled job was dropped"): passes alone, fails with `-count=5` on a clean `origin/main` worktree too, and
  the diff does not touch plugin jobs: pre-existing flake (follow-up card).
- `go test ./internal/cloudsync`: only the known `TestChannelOrderVendoredSchemaIsCurrent` (local sibling checkout).
- `gofmt -l internal/`: clean. `scripts/ci/guard-i18n.sh`, `guard-i18n-meta.sh`, `guard-data-access.sh`,
  `guard-help-topics.sh`, `guard-compliance-claims.sh`, `guard-fixed-dates.sh`, `guard-core-neutral.sh`: pass.
- docs-shots: the only `web/` changes are `web/help/en/multitill.md` (prose), `web/locales/en.json` (the
  guidance text, shown only after Promote on a German till with the switch on) and `en.meta.json`. No template
  or captured screen changed, so no docs-shots regeneration is needed; manifest not touched.

Pre-flight: help topic `web/help/en/multitill.md` updated; `en.meta.json` updated; docs-shots n/a (no captured
screen changed); reference/README n/a (feature dark); review record this file; follow-ups listed above.

Verdict: approve for push with the switch off (PR only; merge after the release cut as planned).

## Addendum: deadcode guard (local gate, same day)

`scripts/ci/guard-deadcode-baseline.sh` flagged new unreachable functions from this branch. Nothing calls them
yet and the guard forbids growing the baseline in the PR that adds the dead code
(`guard-deadcode-baseline-growth.sh`), so they were removed rather than baselined:

- `internal/handover`: `Action.String`, the HMAC helpers `mac`, `verify`, `FollowerProof`, `VerifyFollower`,
  `MainProof`, `VerifyMain` (with the `ut-follow-v1/*` labels and `TestProofBindsEveryField`). They belong to
  deferred **D1** (HMAC follow handshake). **D1 restores them from git history**: the commit before this
  addendum's commit (`git show <this commit>^:internal/handover/handover.go` and `handover_test.go`).
- `internal/cloudsync/checkin.go`: the `planCheckin` wrapper (no callers after the switch to
  `planCheckinWith`) is gone; `planCheckinWith` keeps the name.

Other gate failures: `guard-never-register` (`e2e/tests/keychoice-confirm-7171.spec.ts`, `ci.yml`) fails
identically on clean `origin/main`: pre-existing. `guard-docs-shots` is branch-caused (`web/help/en/multitill.md`
and `internal/pages` changed since the manifest was taken) and is NOT yet fixed: `make docs-shots` must run on
the pinned Linux fonts (macOS fails the font pin) and did not finish on the overloaded machine (webServer
timeouts). Regenerate the manifest with `make docs-shots` in the `ut-docs-shots` VM or CI-like Linux box before
push; the earlier statement above that no regeneration is needed is superseded.

Addendum review (Reviewer, Opus 5.5): APPROVED. Nothing still references the removed symbols (`go build ./...`
and `go vet` of handover/cloudsync/pages clean); no `handover.Action` is ever formatted, so dropping `String()`
changes no log output; the only `planCheckin` caller already used `planCheckinWith`, so flag-on and flag-off paths
are unchanged. `guard-deadcode-baseline.sh` passes; `go test ./internal/handover` (all 4 tests) and the
`MainHandover|SyncPromote|Checkin|Handover` run over cloudsync and pages pass. The docs-shots manifest stays open
before push, as stated above.

## Addendum: webkit-phone console flake (UI E2E run 46637051335)

CI `webkit-phone` failed `e2e/tests/phone-orders-cards-3357.spec.ts` 3/3 (first try + 2 retries) on
`watchConsole`: `XMLHttpRequest cannot load http://127.0.0.1:9092/ui/main-till-status due to access control
checks.`, `htmx:afterRequest`, `htmx:sendError`. Dev change (uncommitted): `watchConsole` in
`e2e/tests/helpers.ts` ignores exactly those three messages for 3 s after a navigation request; new spec
`e2e/tests/phone-console-nav-abort-poll.spec.ts`.

Root cause checked against the branch (Reviewer, Opus 5.5, skeptical pass):

- The branch diff vs `origin/main` (18 files) touches nothing on the spec's path: not `base.html`, not the
  `/ui/main-till-status` handler (`sync_primary_watch.go` / `replicaLinkView`), not `auth/middleware.go`,
  `/orders`, tender or the status-bar chips. Its runtime changes are the cloud check-in designation hook (no
  cloud in e2e) and the promote endpoint (not called).
- All three failure traces (artifact `playwright-report-webkit`): every `/ui/main-till-status` that reached the
  network answered **200 in 1-12 ms**, same origin, no redirect; `/orders` answered 200 in 48-92 ms. The two
  htmx console errors land 11-18 ms after the `GET /orders` navigation request starts, before its response: the
  old page's poll XHR is cancelled when the navigation starts. The cancelled XHR never shows in the network log.
- The ring-up flow takes about 5.0-5.5 s from the first poll to `goto('/orders')`, which is the same as the 5 s
  poll period, so the race is timing-only. Retries run the same timing, so three hits in a row are correlated,
  not independent. The same spec passed on main (run 46630967952) and on 6 other PR runs in the same hour
  (7.3-10.6 s; the failing run took 9.6-10.1 s), so the branch did not make the flow slower.
- Locally on this branch, without the helper change, `phone-orders-cards-3357` passes under WebKit. Its timing
  on this machine (1.1 s) does not hit the tick.

Conclusion: a pre-existing navigation-abort race, not caused by this branch. The helper change does not
hide a real bug in this PR.

Helper and spec:

- TDD re-verified inline: with `helpers.ts` reverted to HEAD, the new spec's first test **fails** under
  `playwright.webkit.config.ts` (`htmx:afterRequest`, `htmx:sendError`); restored, both tests pass. With the
  fix: WebKit 9/9 (`--repeat-each=3`, new spec + 3357), and Chromium `default` project 3/3 for the same specs.
- Narrowness: an exact message match, a bounded 3 s window, and the window only opens on a navigation
  request. The second test proves an unrelated `console.error` inside the window still fails.
- **Finding (minor, not blocking, follow-up):** the window is wider than "the old page being torn down":
  (a) it opens on any frame's navigation and also covers the first `goto` (the new page's own load-time
  requests); (b) the XHR regex accepts any URL, so in WebKit a real cross-origin CORS failure, or a same-origin
  network failure raising `htmx:sendError`, within 3 s of a navigation is not reported. Mitigation: the same
  phone specs also run in the Chromium `default` project, and Chromium reports such failures as "Access to
  XMLHttpRequest ... blocked by CORS policy" / "Failed to load resource: net::ERR_*" lines. Those lines are not
  exempt, so coverage holds there. Suggested tightening for Dev: only main-frame navigations
  (`r.frame() === page.mainFrame()`), and ignore the XHR line only when its URL is same-origin with
  `page.url()` (a same-origin XHR cannot fail an access-control check, so a cross-origin one is a real CORS
  bug). The Reviewer did not apply it: the code-edit hook needs the Dev role (ut-docs#2872).

Pre-flight: test-only change (e2e helper + spec); no product code, i18n, help or screenshots touched.

Verdict: **APPROVE** the helper + spec as a narrow test-harness fix for a pre-existing race. The tightening
above is optional and can land in this PR or as an epic checklist line.
