# Review: refund screen banner for an open refund leg (ut-docs#7047)

Date: 2026-12-13 · Lane: `lane:cloud-41` (routine `:41`) · Status: **round 1 done, fixes pending (stopped at card budget)**

## What the branch does
- `GET /refund/{receipt}` shows a status banner (`pos-notice error`, `role="status"`, `data-persist`, no modal, Refund button stays enabled) when the sale has an open refund leg in the payment leg journal:
  captured, or warned with reason `refund_no_return` → "This sale was already refunded to the customer."; any other warned leg → "An earlier refund of this sale is not confirmed."; asked/unknown → no new banner (the #7692 prefill notice stays).
- `POST /api/refund` still refuses with 409 while any refund leg is open (ADR-0136 D9.8, shipped in #2768); the text now matches the kind: `refund.error.other_refund_sent`, `refund.error.other_refund_unconfirmed`, `other_refund_open` unchanged for asked/unknown.
- One helper, `refundOpenLegKind`, drives both the banner and the 409 text.
- Help: `web/help/en/sell.md` step 6 and `web/help/en/payments.md` item 6. English keys + `en.meta.json` only.

## Phases
- BA, Architect (Opus), UX, Dev (Sonnet), Tester (Sonnet, independent), Reviewer (Opus 5.5, independent). Notes: `temp/7047-refund-banner/` (delete before merge).
- Tester: 17/17 mutants killed; gofmt/build/vet/golangci-lint clean; `go test ./... -count=1` ok; guards ok. Driven run of a real till binary with Playwright at 1024x600 and 390x844: banners in view without scrolling, no dialog, inline 409. Bounced once: a warned/`till_restarted` leg got the "already refunded" 409 text — fixed with the shared helper and a new key.

## Review round 1 (Opus 5.5) — verdict: approve with fixes
TDD claim re-verified in a separate worktree: stubbing `refundOpenLegKind` turns 7 tests red; restoring turns them green.

| # | Sev | Finding | State |
|---|---|---|---|
| L1 | low | With several open legs (legacy pre-7104 rows), the banner picks the oldest warned/captured leg while the POST picks the oldest leg of any kind: [asked A, captured B] gives the "repeat it" 409 under an "already refunded" banner; [asked A, warned B] shows the 7692 prefill next to the banner. Fix: most severe kind in the POST, hide the prefill when a banner shows, one mixed-leg test. | open |
| L2 | low | The "sent" text points to Payments needing attention, but a refund leg still `captured` is not on that list until it is warned. | open |
| L3 | low | `payments.md:171` repeats "while the row is listed". | open |
| N | nit | inline `style="font-weight:normal"` (class preferred); 7104 test picks its expected text from the case name; bare "sent"/"unconfirmed" strings (consts). | open |

Pre-flight: not walked yet — the card stopped at its budget before the fix round; the next lane walks `PREFLIGHT.md` after fixing L1–L3.

## Deferred
None beyond the open findings above.
