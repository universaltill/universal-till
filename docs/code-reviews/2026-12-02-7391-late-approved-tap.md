# Review: late-approved tap attempt at boot is listed as "Charged, no sale" (ut-docs#7391)

- Card: universaltill/ut-docs#7391 (complexity:medium, payments). It was split out of #7039 item 3.
- Lane: `lane:cloud-41`. Author: Sonnet (Dev subagent). Review: an independent Opus 5.5 subagent, a different model from the author. Tester: a separate Opus subagent.
- ADR: ADR-0136 gets a clarification and no new move (ut-docs branch `docs/7391-adr0136-approved-no-sale`).

## What shipped

At boot, a tap leg left `unknown` or `asked` whose `payment_attempts` row is `approved` with any reason other than `charged_no_sale` used to be warned as a plain "till restarted" row. That covers a late broker approval (usually `approved/not_confirmed`) and a manager override. Such a leg is now appended `warned` with a new reason, `tap_approved_no_sale`. It is then listed and settled through the existing charged-no-sale row: chip "Charged, no sale", one action "Charged — refund at the provider", "Not charged" refused (409), no broker call, and the attempt stamped `approved/charged_no_sale`. The audit records `context: approved_no_sale`.

- `internal/data/payment_leg_journal_repo.go`: `LegReasonTapApprovedNoSale`. `appendTx` accepts it only on unknown|asked -> warned.
- `internal/pages/leg_reconcile.go`: a new branch in `reconcileDoubtfulLeg`, under `tapLegInFlight`. `warnChargedTap` now takes the reason. Reversing and captured legs are unchanged.
- `internal/pages/leg_attention.go`: `isChargedNoSaleLeg` covers both reasons. That covers the card row, the PIN summary, `/api/pay/legs/resolve` and the JSON `/api/pay/attempts/attention/resolve`. There is a new `legRow.ApprovedNoSale` explain branch.
- `web/ui/partials/payment_attention.html`, `en.json` and `en.meta.json` get the new key `pay.attention.explain.approved_no_sale`, English only (ADR-0160).
- `web/help/en/payments.md` step 5 and `docs/data-model.md` are updated.

The design chose to decide at boot over choosing the wording at render time. A `reversing` tap leg with an approved attempt may already have been refunded, and a plain warned row cannot tell its origin. Boot knows the prior state and holds the guard.

## Findings

| # | Severity | Finding | Outcome |
|---|---|---|---|
| F1 | major | A tap whose best-effort `captured` journal write failed, and which the live tender then reversed, stays `asked` + `approved`. `journalReversal` silently drops `ErrLegJournalTransition` (asked -> reversing is not a move). Boot would then list it as "Charged: refund them", which is a double-refund risk. | **Fixed in copy here.** The explain line and the help say to check the payment at the provider and refund only if it is not already refunded. ADR-0136 9.5 says the same. **The journal fix is deferred to ut-docs#7698** (Backlog, p2). The path needs a failed best-effort write first. |
| F2 | minor | No test seeds `approved/not_confirmed`, which is the usual shape of a real late approval (`Mark` keeps the earlier reason). | Fixed: `not_confirmed` was added to the boot table and to the boot-to-settle table (mode `core_confirmed`). |
| F3 | minor | `docs/data-model.md` JSON-resolve paragraph named only `tap_charged_no_sale`. | Fixed. |
| F4 | minor | For a manager override, "The customer was charged" repeats the manager's claim. | Fixed by the F1 wording (check the provider first). |
| F5 | nit | `warnChargedTap` logged a concurrent change (`ErrLegJournalTransition`) at warn level. | Fixed: info level, mirroring `warnLeg`. |
| F6 | nit | The ADR "Clarified by" line was out of order. | Fixed: moved after the #7104 line. |

Checked and found correct: refund legs never have an attempt row; reversing, captured and not-charged legs never reach the new branch; committed sales always settle their legs inside `CompleteSale`'s transaction; the branch runs under the guard; the journal rule is narrow; every consumer of the charged-no-sale reason was covered; the journal is till-local (never synced), so there is no ut-cloud mirror; and the CLAUDE.md rules hold (repository pattern, Money, i18n, no showModal or native confirm, RTL).

## Verification

- TDD was re-verified by the reviewer in a separate worktree.
  - With the journal rule removed: `reversing -> warned: <nil>, want refused`.
  - With `leg_reconcile.go` reverted: the updated 7027 test and all seven `_7391` boot, card, settle, JSON and gate tests fail (`Warned:1 TapChargedNoSale:0`, chip and form missing, 409).
  - Restored: all pass.
  - The Reversing and SecondBoot tests are regression guards.
- Dev mutation checks (journal rule, reconcile branch, template branch order) each turned a test red.
- `go build ./...`, `go vet ./internal/...` and `gofmt` are clean. `go test ./internal/pages/ ./internal/data/` passes (reviewer). After the review fixes, the `7391|7027|7028|7039|126` subsets pass again.
- Guards: i18n, i18n-meta, compliance-claims, competitor-naming, data-access, help-topics, help-drift, help-terms, help-breadcrumbs, no-showmodal, no-native-confirm, rtl-logical-css, core-neutral, mail-addresses, fixed-dates.
- Tester (separate Opus subagent): `go test -timeout 30m ./...` passed (146 packages). It strengthened four tests: the reversing leg must also render as a plain row; a vacuous "no Mark as handled" assert now checks the button text; settle checks `manager_resolved` and that the row leaves the list; the JSON route checks the stamp. It also added `TestApprovedNoSale_JournalFailureStaysListedRetryAlreadyStamped_7391` (AC7 for the new reason). Mutations M4–M6 each turn a test red.
- Real driven run: the till was built from the branch with a temp data dir, seeded with `test-7391-*` legs and attempts, and booted. Unknown and asked legs went to `warned/tap_approved_no_sale`; the reversing leg went to `warned/till_restarted`. A third boot appended nothing. On Settings → Payments, the "Charged — refund at the provider" + PIN flow settled the row (leg `resolved/manager_resolved`, attempt `approved/charged_no_sale`, one audit `context: approved_no_sale, mode: core_confirmed`). `not_charged` gave 409.
- Visual attestation: 1024×600, 390 and 360 light; 1024×600 dark; fa RTL at 1024 and 390; pseudo-German (~25% longer) at 1024 and 390; the PIN dialog. There is no overflow and only one action. NOT looked at: real German (no ut-translations checkout; the key is new, so English shows), ar, kiosk/touch hardware, WebKit, and dark at phone width. UX §7 gate: PASS.
- Tester nit fixed: the boot warn log now names the leg state and reason and cites #7391.
- The Tester's reorder suggestion for the explain line was not taken: the F1 hedge ("check the provider first") overrides the flat "the customer was charged".
- `-race`: a targeted run of the leg, tap, attention and attempt tests passes in both packages (Tester) with no race reported. The Tester's full-package race run found no data race but did not finish: `internal/pages` hit its 30m limit while a second race run was competing for the CPU, and an unrelated timing test in `internal/data` failed under `-race` (349ms against a 100ms limit). A full-package run after the review fixes was still going when this was committed. The PR's CI is the gate.

Pre-flight: help `web/help/en/payments.md` updated (no docs-shot shows this row, so no screenshot change); new `en.json` key with its `en.meta.json` entry, English only; `docs/data-model.md` updated; `reference/` n/a (no reference page lists leg reasons); README n/a (not stale); ADR-0136 clarified, with no new ADR and no index change; mirrors/ut-cloud n/a (the leg journal is never synced); follow-up deferred → ut-docs#7698.

Verdict: approve after fixes. F1-F6 are addressed, with the F1 journal fix deferred to ut-docs#7698.
