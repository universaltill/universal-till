# Review: re-show the receipt after a lost tender response (ut-docs#6925)

- **Date:** 2026-12-10
- **Card:** universaltill/ut-docs#6925 (follow-up of #6909)
- **Branch:** `fix/6925-lost-tender-receipt`
- **Roles:** BA + Architect (Opus), Dev (Sonnet), Tester (separate agent), UX gate, Reviewer (Opus, independent of the Sonnet author)
- **Pre-flight:** help topic `web/help/en/payments.md` updated (new "If the connection drops while paying" section); docs-shots n/a (no change to a captured page's default layout; the notice appears only after a dropped response); new en.json key `pos.tender.recovered_receipt` → `en.meta.json` updated (English only, ADR-0160); `reference/` n/a (no contract or settings change; behaviour is described in the help topic); README n/a; cloud mirror n/a (no file in `cloud-mirror-files.txt`); kiosk n/a by design (cashier engine only, ADR-0020).

## What shipped
- `internal/pos/last_sale.go` + `service.go`: an in-memory `lastSale` marker on the cashier engine, guarded by `s.mu`. `RecordCompletedSale` stores the exact `#basket` view the tender response carried, the actor and the post-reset `recomputeGen`; `RecoverCompletedSale(actor)` returns it only while no tender is in flight, within `LastSaleTTL` (5 min), the basket is unchanged since (same gen, no lines, no customer) and the actor matches. `TryBeginTender` clears it, so the marker always belongs to the latest tender.
- `internal/pages/pos_api.go`: after a successful `completeTender`, `r` is detached with `context.WithoutCancel`, so a client that already dropped still gets the full receipt rendered and recorded (before: the render degraded to the printer-warning view). `writeTenderView` records the view (cashier engine only).
- `internal/pages/basket_page.go`: `/ui/basket` with `X-UT-Tender-Lost: 1` returns the recorded receipt under one non-modal `role="status"` notice, `Cache-Control: no-store`; without the header (New customer, auto-reset, first paint) the live basket is unchanged.
- `web/public/app.js`: `utBasketResync(opts)` sends the header on the tender gate's lost/recheck re-reads and on the split-tender network error; a recovered receipt closes the Pay overlay and the split modal. `app.css`: notice uses ink text on the success tint (UX contrast rule).
- e2e `tender-in-flight-gate-6909.spec.ts`: overlay path, split path, aborted-before-server path.

## Findings
| # | Sev | Finding | Outcome |
|---|---|---|---|
| T1 | blocker (Tester) | `utBasketResync` read `opts` without declaring it: ReferenceError on every call, breaking #6909's resync too | Fixed by Dev (`function (opts)`); e2e 4/4 after |
| T2 | medium (Tester/UX) | Overlay path: Pay overlay stayed open over the recovered receipt with a red network alert | Fixed by Dev: `htmx:afterSettle` closes `#payment-overlay` when the recovered notice is present |
| R1 | nit | `ClearCompletedSale` had no caller | Fixed: removed (Reviewer) |
| R2 | low | The recovered view has no out-of-band journal update, so the recent-sales panel can lag until the next refresh | Accepted: the sale is in the Journal; the help text points there |
| R3 | low | A lost response on the tap-pending paths (`tap_pending.go`) is not recoverable: they claim the tender (clearing the marker) but do not record one | Accepted: falls back to the live (empty) basket, never to a wrong receipt; follow-up candidate |
| R4 | nit | Split path's `resynced.then` has no rejection handler | Accepted: a failed re-read leaves the modal with its network error, the correct state |

Checked and clean: wrong-receipt risks (another cashier → actor mismatch; a new sale → `TryBeginTender` clears; a basket edit, customer, reset or resume → gen/lines/customer check; tender still committing → `tenderInFlight` refusal); kiosk leakage (`KioskEngine.TryBeginTender` only clears; nothing records on it; `guard-kiosk-engine.sh` green); stored HTML is the server's own `html/template` output, the notice is escaped; no auto-print in the receipt partial, so re-showing never prints twice; the receipt's inline auto-reset script re-arms normally; `WithoutCancel` covers only synchronous post-commit reads/renders (no goroutine or timeout is started after it in the handler); one marker per engine, so memory is bounded to one receipt view; the JS `afterSettle` listener is registered once inside the IIFE (no leak).

## Verification
- Reviewer re-verified the TDD claim in the isolated worktree: removing the `WithoutCancel` line → `TestTender_CancelledClientStillRecordsRecoverableReceipt` fails ("want the real receipt "000000001" after a dropped client", recorded view is the degraded one); restored byte-identical → passes. Tester separately mutation-checked all seven recovery conditions (header, actor, TTL, gen/lines/customer, clear-on-tender, in-flight, WithoutCancel): each fails its named test.
- `go build ./...`, `go vet` (pos, pages), `go test -race ./internal/pos/...` ok, `go test ./internal/pages/ -run 'Tender|Basket|6925|Kiosk|Receipt'` ok, golangci-lint 0 issues on both packages, gofmt clean; guards kiosk-engine, i18n, rtl-logical-css green (Tester ran the full guard list).
- e2e (Tester, real till, Chromium): 4/4 — recovered receipt #000000002 with the notice after a dropped response; New customer returns to the empty live basket (no loop); a request aborted before the server keeps the line and shows no receipt; split modal closes. Screenshot: scratchpad `6925/recovered-receipt.png` (light theme, 1280x720, en). Not looked at: dark theme, 1024x600/phone, RTL, de.

## Deferred
- UX follow-up: while the till is still committing (tender in flight), the re-read returns the live basket and the Pay/split surface shows only "network error". Show a "Checking with the till…" line during the recheck loop, then either the receipt or "The payment was not saved. Try again." — avoids a cashier retrying a card on a sale about to commit. Backlog card.
- R3 (tap-pending paths recoverable) — Backlog card candidate.

## Verdict
Ship.
