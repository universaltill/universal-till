# Review: held-order cancel refuses an order open in this basket before the PIN gate, and bounds its cross-till read (ut-docs#7142, lines 3 and 4)

Date: 2026-12-11. Lane `lane:cloud-41`. Built by Sonnet 5.5 (Dev). Reviewed by an Opus 5.5 subagent (a different model from the author). Tested by a separate Opus 5.5 Tester agent. BA (Sonnet) and Architect (Opus) notes were each written by their own agent.

Pre-flight: card #7142 sliced to lines 3 and 4 for budget. Line 1 (item count and total in the prompt, a new i18n key) and line 2 (claim only if `updated_at` is unchanged, which needs an optional `expected_updated_at` on the cross-till claim request, a `changed` result and a `cancelChanged` outcome that never falls back to the local copy) stay open on the card. Supersession check: no commit on `main` since the branch point (`8b89439ff`) touches `internal/pages/hold_api.go` or `web/help/en/open-orders.md`. No file in `scripts/ci/cloud-mirror-files.txt` changes.

## What shipped

- **Line 3, `POST /api/pos/held/cancel`:** an order that is open in this till's basket (`d.Engine.HeldOrigin().ID == id`, non-empty id) is refused with the existing `cancelFailed` answer (`open_orders.cancel.error.live`) **before** the `void_comp_waste` gate.
  - The refusal spends nothing: no prompt, no bound approval minted or consumed, no PIN check or lockout tick, and no call to the main till.
  - Managers get the same answer as before, just without the read.
  - The check in `cancelHeldSale` stays as defence in depth. It also covers the moment between this check and the cancel itself, since `HeldOrigin()` takes the engine lock.
- **Line 4:** the handler marks its context once with `withCrossTillHotPathTimeout` and rebinds `r`, as the held/table move handler does (ut-docs#2270).
  - The cashier's bound read (`heldSaleForResume`), the claim and the popup re-render each bound their own outbound call to 300 ms instead of 800 ms.
  - Each still falls back to local when the main till is slow or unreachable, so offline behaviour is unchanged.
  - The second mark inside `cancelHeldSale` is harmless: same key, value only.
- **Docs, same session:**
  - The help topic `web/help/en/open-orders.md` step 5 is updated (English only).
  - The ut-docs `reference/roles-and-permissions.md` #7096 bullet is updated (ut-docs PR on branch `docs/7142-held-cancel-before-pin`).
- No migration, no new i18n key, no ADR.

## Tests (red before green)

New file `internal/pages/held_cancel_7142_test.go`:

| Test | Red on the old handler | Green |
|---|---|---|
| `OpenInBasketRefusedBeforePrompt` (popup + page) | prompt rendered | live refusal, row kept, no audit, no `held-changed` |
| `OpenInBasketDoesNotSpendApprovalOrPIN` | first wrong-PIN post was not refused as live | correct PIN, then 5 wrong PINs (the lockout limit), all refused as live with zero calls to the main till. With the order out of the basket, the original approval still cancels, with one audit row naming the manager. |
| `BoundReadUnderHotPathTimeout` | prompt ~704 ms against a 700 ms primary (limit 600 ms) | prompt under 600 ms; the retry cancels locally |
| `EmptyIDStaysNotFound` (added in the fix round, review L2) | with `id != ""` removed: redirect `...error.live` | `hold.error.not_found`, no prompt |

Red/green was re-proven by the Reviewer with `go test -overlay` (no edit to the shared tree). L2 was proven by the orchestrator the same way.

## Findings

| # | Sev | Finding | Outcome |
|---|---|---|---|
| L1 | Low | If the main till answers in 300–800 ms, the cashier's bound read now times out and falls back to the local mirror. A prompt can then be shown and an approval spent on a cancel that is still refused ("main till unreachable" or "not found"). Before, the cashier got "not found" with no prompt. Slow answers also cause more "approval no longer matches" re-prompts. | **Accepted.** This is the trade-off card line 4 asks for, and resume and table move have behaved this way since #2270. A possible later rule: refuse a primary_synced copy before prompting when the main till did not answer. Noted on the card with line 2. |
| L2 | Low | No test for an empty id with a never-parked basket. Dropping `id != ""` failed no test. | **Fixed:** `EmptyIDStaysNotFound` (red without the check, green with it). |
| L3 | Low | The popup list redrawn after a cancel is also bounded to 300 ms, so on a slow main till it can briefly show the local list. | **Accepted:** same as the move handler; the list refreshes itself on `held-changed`. |
| N1 | Nit | The `withCrossTillHotPathTimeout` doc comment named only resume and move. | **Fixed.** |
| N2 | Nit | Help: "tap New Sale" should say it puts the order back on hold. | **Fixed.** |
| N3 | Nit | Help claimed "no PIN asked" for an order open on another till unconditionally. That holds only while the main till answers. | **Fixed** ("while the main till answers"). |
| N4 | Nit | Over-long line in `roles-and-permissions.md`. | **Fixed** (re-wrapped). |
| N5 | Nit | The timing test has about 300 ms of margin. | **Accepted:** stable at `-count=10` and at `-cpu 1`. If it flakes, compare against the primary's delay instead. |

The Reviewer's first two runs failed while the Tester was stash-mutating the same checkout at the same time. The file hash was then stable and every later run passed. A process note: mutation runs belong in an overlay or a worktree (#386).

## Verification

- `gofmt -l` is clean, and `go build ./...` and `go vet ./internal/pages` pass.
- `go test ./internal/pages -count=1` (full package) passes in 542 s.
- `-race` on the held, cancel, 7096, 7142 and hot-path tests passes, and `-run 7142 -count=10` passes.
- The help guards pass: help-topics, help-breadcrumbs, help-terms, compliance-claims, competitor-naming, i18n and no-showmodal.
- **Tester (Opus 5.5): PASS.**
  - It re-proved red and green with a stash.
  - Mutations killed: guard after the gate, no hot-path mark, `not_found` in place of `live`, guard deleted, and (on the updated code) `id != ""` dropped.
  - One mutation survives: keeping the mark but dropping `r = r.WithContext(ctx)`. The rebind only bounds the popup re-render's own read of the main till, and the timed tests use `view=page`. **Accepted gap:** the move handler uses the same pattern, and a latency test for the popup variant goes with line 2's slice.
- **Driven run:** Playwright `open-orders-cancel-3582`, `open-orders-row-geometry-2147` and `prompt-inflight-cancel-5288` against a freshly built till in headless Chromium: 10 passed.
  - The open-in-basket refusal itself was not driven. In a real flow, resuming an order claims its row, so "open here and still listed" needs a stale row, which needs fault injection. It is covered by the handler tests through the real mux.
  - No visual surface changed: the refusal reuses the existing toast and redirect.
