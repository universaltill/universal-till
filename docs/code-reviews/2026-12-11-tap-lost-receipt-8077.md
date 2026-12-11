# Review: a lost tender response on a tap sale re-shows its receipt (ut-docs#8077)

- **Date:** 2026-12-11
- **Card:** universaltill/ut-docs#8077 (R3 of the #6925 review, `2026-12-10-lost-tender-receipt-6925.md`)
- **Branch:** `test/8077-tap-lost-receipt`
- **Roles:** Dev (orchestrator, Opus; one test file, `[no-subagent: test-only, one file, no product change]`), Tester + Reviewer (separate Sonnet agent, independent of the author)
- **Pre-flight:** test-only change; help topic n/a (no behaviour change); en.json / en.meta.json n/a; `reference/` n/a; README n/a; cloud mirror n/a (no file in `cloud-mirror-files.txt`); docs-shots n/a; kiosk n/a (cashier engine only, ADR-0020).

## Finding: the card's premise does not hold
R3 said a response lost on the tap/card-pending paths is not recoverable. Those paths (`POST /pay/tap/check`, `POST /manager/pay/tap/resolve` in `internal/pages/tap_pending.go`) never commit a sale: they only `MarkTapPaid` the locked leg. The sale is always committed by the cashier's next `POST /api/pos/tender` (`completeTender`), and every HTML success exit of that handler goes through `writeTenderView`, which already records the recoverable view (`RecordCompletedSale`). So there are no tap-pending completion exits to change.

## What shipped
`internal/pages/tap_lost_receipt_8077_test.go` pins this:
- tap pending → check finds it paid → tender response dropped after commit → `/ui/basket` with `X-UT-Tender-Lost` re-shows that receipt with the notice;
- the same through a manager's approve (PIN step-up);
- nothing is recoverable while the tap is still pending; another user never gets the cashier's receipt.

## Verification
- Mutation (author, and separately the Reviewer): removing the `RecordCompletedSale` call in `writeTenderView` makes both new tests fail; restored byte-identical (sha256 checked).
- `go test ./internal/pages/ -run '_8077' -count=3` ok; `go test -race ./internal/pages/ -run '_8077|6925|TapCheck|TapResolve'` ok; `gofmt -l`, `go vet ./internal/pages/` clean; `guard-fixed-dates.sh`, `guard-kiosk-engine.sh` green.
- e2e: no new spec. With no behaviour change, the #6925 e2e (`tender-in-flight-gate-6909.spec.ts`) covers the same tender exit, and a browser has no way to drive a fake payment broker into a tap-pending state.

## Findings (Reviewer)
| # | Sev | Finding | Outcome |
|---|---|---|---|
| 1 | nit | Generic package-level helper `html2text` | Fixed: removed; the body is checked raw, as in the #6925 tests |
| 2 | nit | Negative "another user" check alone could pass trivially | Accepted: the positive assertion just before it rules that out |
| 3 | info | `/api/pos/tender` with `Accept: application/json` commits a sale but records no recoverable view | Accepted, not tap-specific: lost-response recovery is HTMX-only (`/ui/basket`), so no current client could use one |

Path survey (Reviewer): the only `pos.CompleteSale` callers are `completeTender` (cashier, recorded; kiosk, never recorded), refunds and the journal replay. `tap_attention.go` and `leg_attention.go` touch only the attempt and leg journals, and `tender_inflight.go` and the hold paths reset without a sale.

## Verdict
Ship (test-only).
