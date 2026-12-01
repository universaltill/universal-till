# Review: refund in-flight guard (ut-docs#7045)

Branch `fix/7045-refund-inflight-guard`. Built by Sonnet (2026-11-25 run + 2026-11-30 finish items);
independent review by Opus 5.5 (different model) on 2026-11-30.

## What shipped
- `POST /api/refund`: an in-memory in-flight guard keyed `(sale id, refund_attempt_id)`
  (`refundAttemptInFlight`, the `keyedInFlight` type from #6653), acquired after the fiscal gate and
  before the per-sale lock (#6742). A second submit of the same rendered form while the first runs gets
  409 `refund.error.in_progress` (localized) without the provider being asked. Released by `defer` on
  every return path, the PIN-prompt return included.
- Refund form: the Refund button is disabled during the POST (`hx-disabled-elt`, `hx-disinherit` so the
  quantity/total previews don't grey it).
- `refundAttemptIDFromForm` extracted (same bounds as before: ≤128 chars, never the reversal id space).
- Help: `payments.md` "Refunding a payment" and `sell.md` step 6; `docs/data-model.md`; new key
  `refund.error.in_progress` + meta (English only, ADR-0160).
- ADR-0136 Decision 9.8 clarification: ut-docs `docs/7045-adr0136-refused-states`.

## Findings
| # | Severity | Finding | Outcome |
|---|---|---|---|
| R1 | must-fix | Help said a resubmit "from another tab or device" is refused; each render mints a new attempt id, so only the same screen is guarded (`TestRefundInFlight_DifferentAttemptsBothSucceed` pins this). | Fixed: both topics now say another tab/device is not stopped and to check the receipt's returns. |
| R2 | nit | "sale's returns" vs "receipt's returns" wording. | Fixed: "receipt's returns" everywhere. |
| R3 | nit | No dedicated test for the PIN-prompt release path. | Accepted: `refund_elevation_bind_7134_test.go` (prompt → PIN with the same attempt id) passes with the guard in place. |
| R4 | nit | `sell` en markdown hash in `web/help/img/manifest.json` re-pinned by hand. | Accepted: prose-only; no screenshot shows the sentence; surface files refreshed with `update-docs-shots-surface-hash.sh`; `guard-docs-shots.sh` passes. Commit carries `Docs-Shots-Unchanged: true`. |
| D2 | nit (prior run) | `registerRefund` doc comment sat on the new helper. | Fixed. |

## Verification
- Reviewer: `go build ./...`, `go vet ./internal/pages/`, `go test ./internal/pages/ -run Refund -race -count=1` ok (534 s), no race.
- TDD re-verified by the reviewer in a separate worktree: acquire disabled → `SameAttemptPartialRefundAskedOnce`
  and `SameAttemptFullRefundGetsLocalizedConflict` fail ("second submit parked behind the sale lock");
  `defer release` removed → `ReleasedAfterDeclineAndBadInput` fails; restored → all 8 pass.
- Guards: docs-shots, help-topics, help-breadcrumbs, help-terms, i18n, i18n-meta, compliance-claims pass.
- 2026-11-25 Tester: Playwright 4/4 refund specs incl. `refund-inflight-7045.spec.ts`; UX gate PASS.

Pre-flight: till user-visible behaviour → `web/help/` payments + sell updated, docs-shots surface/hash
refreshed (no pixel change); `reference/` n/a (ADR-0136 carries the rule, amended in ut-docs);
README n/a (not stale); new `en.json` key → `en.meta.json` updated; amended ADR → ut-docs branch
(clarification line, no index change); follow-ups → ut-docs card filed at close-out.

## Deferred
- A 409 from `/api/refund` also raises the site-wide "Something went wrong" banner (`web/public/app.js`), pre-existing.
- "Sending refund…" text while Refund is disabled (needs a key).
- A stale form resubmitted after the first refund committed (back navigation) still refunds again (#2415 fresh key) — owner question.
- `till_restarted` refund legs say the money "was refunded", overstating an unknown outcome.

Verdict: ship.
