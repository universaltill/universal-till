# Review: refund screen banner for an open refund leg (ut-docs#7047)

Date: 2026-12-13 · Lane: `lane:cloud-41` (routine `:41`) · Status: **round 2 approve (2026-12-23); L1–L3 fixed in 5d792a805**

## What the branch does
- `GET /refund/{receipt}` shows a status banner (`pos-notice error`, `role="status"`, `data-persist`, no modal, Refund button stays enabled) when the sale has an open refund leg in the payment leg journal:
  captured, or warned with reason `refund_no_return` → "This sale was already refunded to the customer."; any other warned leg → "An earlier refund of this sale is not confirmed."; asked/unknown → no new banner (the #7692 prefill notice stays).
- `POST /api/refund` still refuses with 409 while any refund leg is open (ADR-0136 D9.8, shipped in #2768); the text now matches the kind: `refund.error.other_refund_sent`, `refund.error.other_refund_unconfirmed`, `other_refund_open` unchanged for asked/unknown.
- One helper, `refundOpenLegKind`, drives both the banner and the 409 text.
- Help: `web/help/en/sell.md` step 6 and `web/help/en/payments.md` item 6. English keys + `en.meta.json` only.

## Phases
- BA, Architect (Opus), UX, Dev (Sonnet), Tester (Sonnet, independent), Reviewer (Opus 5.5, independent). Notes were in `temp/7047-refund-banner/`, removed in 5d792a805.
- Tester: 17/17 mutants killed; gofmt/build/vet/golangci-lint clean; `go test ./... -count=1` ok; guards ok. Driven run of a real till binary with Playwright at 1024x600 and 390x844: banners in view without scrolling, no dialog, inline 409. Bounced once: a warned/`till_restarted` leg got the "already refunded" 409 text — fixed with the shared helper and a new key.

## Review round 1 (Opus 5.5) — verdict: approve with fixes
TDD claim re-verified in a separate worktree: stubbing `refundOpenLegKind` turns 7 tests red; restoring turns them green.

| # | Sev | Finding | State |
|---|---|---|---|
| L1 | low | With several open legs (legacy pre-7104 rows), the banner picks the oldest warned/captured leg while the POST picks the oldest leg of any kind: [asked A, captured B] gives the "repeat it" 409 under an "already refunded" banner; [asked A, warned B] shows the 7692 prefill next to the banner. Fix: most severe kind in the POST, hide the prefill when a banner shows, one mixed-leg test. | fixed in 5d792a805, confirmed in round 2 |
| L2 | low | The "sent" text points to Payments needing attention, but a refund leg still `captured` is not on that list until it is warned. | fixed in 5d792a805, confirmed in round 2 |
| L3 | low | `payments.md:171` repeats "while the row is listed". | fixed in 5d792a805, confirmed in round 2 |
| N | nit | inline `style="font-weight:normal"` (class preferred); 7104 test picks its expected text from the case name; bare "sent"/"unconfirmed" strings (consts). | open |

Pre-flight: walked in round 2, see below.

## Deferred
None beyond the open findings above.

## Review round 2 (Opus 5.5, 2026-12-23) — verdict: approve

Scope: whether L1–L3 (fixed in merge commit `5d792a805`) are really fixed, the money angle, the pre-flight walk, and high-severity issues seen in passing. Not a full new round. Head `6760d1641` (main merged, includes main's `6b47fb7f8` method-name change).

| # | Sev | Finding | State |
|---|---|---|---|
| L1 | low | Fixed. `refundSevereOpenKind` ranks sent > unconfirmed > "" over the open legs. The banner uses it over all legs, and the POST uses it over the legs other than `legKey`. The 409 still fires exactly when some open leg's request id ≠ `legKey`, as before, so no refund that was allowed before is now blocked and none that was blocked is now allowed. A banner now hides the 7692 pre-fill. This is correct: with a more severe other leg open, re-asking the pre-filled leg would get a 409 anyway. | fixed, verified |
| L2 | low | Fixed. The `sent` banner and the `sent` 409 now say "check it with your payment provider" and "if this sale is listed … it is handled there". `en.meta.json` descriptions and `sell.md` say the same. The `unconfirmed` texts still point straight to Payments needing attention, which is right because warned legs are listed there. | fixed, verified |
| L3 | low | Fixed. In `payments.md` item 6 the duplicated "While the row is listed" now reads "Until then", which refers to **Mark as handled**. A resolved leg leaves `OpenRefundLegs`, so the warning really disappears at that point. | fixed |
| R2-1 | low | The review record is stale. Its status line still says "fixes pending", the L1–L3 rows still say `open`, and it points to `temp/7047-refund-banner/`, which `5d792a805` removed. Fix: set the L1–L3 rows to fixed, update the status line and drop the temp path when appending this section. | open (orchestrator) |
| R2-2 | nit | `other_refund_sent` is 251 of its 280-character `max_length`, which leaves little room for longer locales. Weblate enforces the limit, so translators will shorten it. | accepted |
| N | nit | Round 1 nit about inline `style="font-weight:normal"` is unchanged. Not a blocker. | accepted |

Money angle. No double refund and no wrongly blocked refund was found:
- The banner only advises. It never disables **Refund** and never says it is safe to refund. The server-side block (ADR-0136 D9.8) has the same semantics as before.
- An asked or unknown leg gets no banner but keeps the 7692 "not confirmed yet" notice. Re-asking it reuses the same request id, so the provider is not asked twice.
- A captured leg, or a warned leg with `refund_no_return`, shows "already refunded" on GET and gets the matching 409 on POST.
- If the journal read fails, GET shows no banner, but POST returns 503 `journal_unavailable` and sends nothing.
- Main's `6b47fb7f8` changes only display labels (`paymentMethodLabels` / `httpx.MethodLabel`). `legKey`, `RefundLegKey` and the leg-kind pick use the raw method id, so on the merged code the banner and the 409 still agree.
- Existing behaviour, not new: after **Mark as handled** the leg is resolved, so both the banner and the block go away while the till still shows the receipt as not returned. `payments.md` item 6 already tells the manager not to start a new refund.

Ran:
- `TZ=UTC go test ./internal/pages/ -run '7047|Refund' -count=1` on head: ok.
- L1 red→green, mutant (a): the POST takes the first other leg's kind, as before the fix. `TestRefund_MixedOpenLegs_BannerAnd409Agree_7047` failed: "want 409 other_refund_sent".
- L1 red→green, mutant (b): removed the `openBanner == ""` pre-fill guard. Same test failed: "prefill notice "refund-open-prefilled" next to the banner".
- L2 red→green: restored both `sent` strings in `en.json` from `83bf1f115`. `TestRefund_SentTextDoesNotPromiseListing_7047` failed.
- After each mutant: `git checkout -- .`, then `git status --short` was empty, and the baseline was green.
- `en.json` and `en.meta.json` parse, have no duplicate keys, and the 6 new strings fit their `max_length`.

Only read: the L3 help wording, the `sell.md` bullet, `OpenRefundLegs` (states asked/captured/unknown/warned, newest row per request), and the `6b47fb7f8` diff.

Pre-flight:
- Till user-visible behaviour: `web/help/en/sell.md` + `payments.md` updated. `make docs-shots`: n/a, because no captured screen has an open refund leg (`Docs-Shots-Unchanged: true`, manifest hashes refreshed). `reference/`: n/a, because no reference page describes the refund-screen texts (checked `payment-provider-contract.md`). README: n/a.
- New `en.json` keys: `en.meta.json` updated for all 6, English only (ADR-0160).
- Any change: review record present but stale (R2-1).
- Platform/plan/ADR/plugin/cloud-UI rows: n/a.

Not verified:
- The full `go test ./...`, build/vet/golangci-lint and guards were not run here (machine limits). CI on `6760d1641` was still running.
- No driven browser run of the banner on the merged code. Round 1's Tester run predates `5d792a805` and both main merges.
- No test checks the ranking when the order is [captured, warned] or [warned, captured]. This review checked that case only by reading the code.
- The `legJournalScanMax` cap on `OpenRefundLegs` was not tested. If a sale had more open legs than the cap, a more severe leg past it would be missed. Only legacy data could reach this.
