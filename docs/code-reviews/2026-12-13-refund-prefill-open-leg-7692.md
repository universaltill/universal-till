# Review: refund screen pre-fills an open refund (ut-docs#7692)

Date: 2026-12-13. Lane `lane:cloud-41`. Follow-up of ut-docs#7104 (review finding F2).

Pre-flight: no ADR (same journal + side-table pattern; key/digest format and the #7104 refusal rules unchanged). New append-only migration `150_refund_leg_choices.sql` (checksum pinned, table in `nonAdminTables`, `docs/data-model.md` entry), no card data (ADR-0127). Two new `en.json` keys with `en.meta.json` metadata, English only (ADR-0160). Help: `web/help/en/sell.md` step 6 and `web/help/en/payments.md` "Refunding a payment". No cloud mirror file touched.

## What changed

- `POST /api/refund`: right after `AskLeg` succeeds, the form's choices (per-line quantities keyed by `sale_lines.id`, method, chosen payment) are saved to `refund_leg_choices` keyed by the journal request id. Best-effort, outside the journal transaction: a failure is warn-logged and never fails a refund. First ask wins (`INSERT OR IGNORE`); `Save` also sweeps rows older than the journal's retention whose journal chain is gone.
- `GET /refund/{receipt}`: when the oldest open refund leg is **asked or unknown**, the form is pre-filled from that row (quantities, method, payment radio; an empty choice shows as "all", which allocates the same), `?line=N` is ignored, and a `role="status"` notice says why. A missing, unreadable or no-longer-fitting row shows a fallback notice with the journal's amount and method and pre-fills nothing. Captured/warned legs: no pre-fill, no notice (#7104's attempt-id reuse unchanged).
- `#refund-form` carries `autocomplete="off"` so a browser's form restore cannot change the key.

## Review

Opus 5.5, independent (Sonnet built it). Verdict: no high findings. It checked that a stored choice cannot produce a different key for an asked/unknown leg (lines enter the digest only through the amount; `returnedQtyByLine` and leg remainders change only when a return commits, which #7104 blocks while a leg is open), the `qty_<i>` → line id mapping, XSS of the Go-built notice (format string and both args escaped), the sweep SQL (fixed-width UTC text compare, never deletes an open chain's row) and that recording never blocks a refund.

- M1 (Medium): pre-fill/notice also fired for captured and warned legs, where an unchanged resubmit is refused (409), so the notice told the cashier to do something refused. **Fixed**: only asked/unknown. `TestRefundPage_WarnedOrCapturedLegGetsNoPrefillNoNotice_7692` — re-verified by the orchestrator: red with the state gate removed, green with it.
- M2 (Medium): captured leg after a committed return would pre-fill a choice hashing to a new key. **Fixed** by M1.
- L2: `autocomplete="off"` on the form. **Fixed** + test.
- L4: vacuous `qty_json` assertion, first-wins page test resubmitting the same form, no chosen-payment resubmit test. **Fixed** (exact `qty_json` check, different line set with the same total keeps the row, `TestRefundPage_ResubmitChosenLegKeepsKey_7692`).
- L5: unmatched notice wording ("a refund of %s by %s"). **Fixed**, same placeholders.
- L1 (deferred, Low): the best-effort save + sweep run before the provider call; under SQLite contention they can add up to the busy timeout of latency, never a failure.
- L3 (not a regression): an open leg whose key has no attempt id gets no notice.

## Verification

- Dev: tests written red first (repo round trip/first-wins/sweep, pre-fill, chosen leg, unchanged resubmit re-asks under one key at ask 2 with an identical provider payload, edit after pre-fill still 409, `?line=N` back after close, legacy/no-row fallback, choices-read failure renders 200, cash/refused write nothing). `go test` green for `internal/data`, `internal/db`, the whole `internal/pages`; guards i18n, i18n-meta, data-access, card-data-schema, help-topics, rtl-logical-css, fixed-dates green.
- Tester (separate agent): PASS. Four mutations (pre-fill off, Save off, `OR REPLACE`, sweep guard dropped) each turn tests red; tree byte-identical after restore. Driven run on the real till binary, Chromium at 1024x600 and 360px: prefilled and unmatched notices render, fields pre-filled, no modal, no focus steal, no horizontal scroll. **Emulated:** the unknown refund leg and its row were inserted with SQL (no payment plugin on a live e2e till); the real POST/AskLeg path is covered by the Go rig only. Not checked: de/RTL renders, real touch hardware, offline.
- UX observation (pre-existing): at 360px the quantity inputs sit behind each line's "More" button, so the pre-filled quantity is not visible until tapped.
