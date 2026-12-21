# Review: lost tender outcome decided on the till by request id (ut-docs#8076, ADR-0277)

Date: 2026-12-21. Branch `fix/8076-tender-checking-status`, draft PR universaltill/universal-till#3026, commit `b4b14d944` (merge of `origin/main` `599fe8ed4` + branch head `6a3a9e77`). Diff reviewed: `git diff 599fe8ed4 b4b14d944`, 15 files (the `2026-12-20-8493` record in `git diff origin/main` is only main moving on).

Reviewer: Claude Opus 5.5 (`claude-opus-5-5`), independent reviewer on a read-only detached worktree. Author: Claude Sonnet (Dev phase). Architect brief by Opus. Reviewed as a **money path, high risk**. Invariant checked: the till never says "did not go through, you can take payment again" for a tender that committed or could still run; every ambiguous case is `unknown`.

## What shipped
- `internal/pos/tender_request.go` (new): `TenderOutcome` (`recovered|none|unknown|pending`), the per-id record map (30 min retention, cap 256), `MarkTenderLegSent`, `TenderOutcomeFor` (ADR-0277 rows 1–8 under one `s.mu` hold; an unseen id is spent), `LegacyTenderOutcome` (never `none`).
- `internal/pos/service.go`: `TryBeginTenderFor(reqID, actor)` refuses a seen/spent id in the same critical section that claims the engine; `EndTender` closes the record; `BeginTenderCommit` sets `commitReached`. `last_sale.go`: `reqID` on `CompletedSale`, `recoverableLocked`.
- `internal/pages`: `validReqID` (`^[0-9a-f]{32}$`), the tender handler passes the id, `MarkTenderLegSent` before every `tapAuthorize`, `/ui/basket` sets `Cache-Control: no-store` + `X-UT-Tender-Outcome` before the body.
- `web/public/app.js`: request id per tender (`getRandomValues`), check state machine (deadline, per-read timeout, watchdog, R0–R4, id match), scans/taps and a second tender held while checking, split path refusal + id, two slots (`#payment-check`, `#tender-check-bar`, both `data-reusable`), `unknown` as `role=alert`.
- Strings (`en.json` 3 keys + `en.meta.json`), help `payments.md`, docs-shots surface hashes, e2e spec (14 tests).

## Findings

### High
None. I found no state where `TenderOutcomeFor` returns `none` and that request's tender committed or can still run. The check-and-spend (`TenderOutcomeFor` row 2) and the claim (`TryBeginTenderFor`) both run under `s.mu` in one critical section each. A spent or seen id is refused at the very top of `/api/pos/tender` (`pos_api.go:3017`), before the body read, any authorize, voucher reservation, journal write, stock or fiscal step. The cash, card/plugin, split, voucher and card-reader-form paths all enter through that one handler. The JSON API without the header gets `reqID ""`, records nothing and changes no behaviour. `commitReached` is set inside `BeginTenderCommit` before `CompleteSale`. `MarkTenderLegSent` runs before every `tapAuthorize`. `RecordCompletedSale` runs before the handler's deferred `EndTender`.

### Medium

**M1: A tender refused because an earlier tender locked the basket reads `none` (Dev's open problem). Make it `unknown`. Fix before merge.**
- Where: `internal/pages/pos_api.go:618` returns `paymentOutcomeUnknownError` before the leg loop, so the record ends with no leg and no commit, which is row 8. Also `internal/pos/tender_request.go:89-94` (`noneOrUnknownLocked`).
- Scenario:
  1. Card tender A: the reader times out or the broker says processing, so `LockTender` is set and the card may be charged.
  2. The cashier tries cash tender B, which is refused at :618, and B's response is lost.
  3. The re-read says "The sale did not go through. You can take payment again." B did not run, but the customer may already have paid through A.
  4. The till will in fact refuse every other tender until A is resolved. Hidden case: an unseen-id re-read (row 2) while locked says the same.
- Rule: `none` also requires that the basket holds no unresolved earlier payment. The state is checked at decision time, under the same lock, so it covers every refusal reason and rows 2, 4 and 8 alike. The tap-check endpoint (`tap_pending.go:336`) is covered too.
- Exact change:
  ```go
  func (s *Service) noneOrUnknownLocked() TenderOutcome {
      if len(s.lines) > 0 && s.tenderLock == "" && s.pendingTender.IsZero() {
          return OutcomeNone
      }
      return OutcomeUnknown
  }
  ```
  Add table cases "8, refused while an earlier tender is locked → unknown" and "2, unseen id while locked → unknown". Add one handler test: a locked basket (the `CardLegThatWasNotConfirmed` setup), then a cash tender with id B → `unknown`. Add the row to the ADR-0277 §3 table ("an earlier payment on this basket is unresolved → unknown").

**M2: Cap eviction can drop a *spent* tombstone, so a late tender with that id runs after the till said `none`. The ADR also overstates the guarantee.**
- Where: `internal/pos/tender_request.go:63-85`, which evicts the oldest non-running record of any kind, tombstones included. ADR-0277, Consequences line 74 ("without any timing guess … however long the network held it").
- Scenario:
  1. The till answers `none` for id X, which spends X.
  2. More than 256 further ids are recorded within 30 min. Normal use never gets near that, but a buggy client loop or any session that can GET `/ui/basket` with `X-UT-Tender-Lost` and random ids can do it.
  3. X is evicted. The original POST then arrives late and is accepted and charged.
- The 30-min retention is also a timing bound: it is realistic, but it is a bound.
- Fix:
  - Cap-evict only non-spent ended records.
  - In row 2, if the map is at the cap and holds no evictable non-spent record, return `unknown` **without** spending. The rule becomes "no `none` unless the tombstone can be kept for the full retention".
  - Tombstones then age out only by retention, and the map stays at most cap + 1 running record.
  - Reword the ADR: "true for any late arrival within the 30-minute retention (about 26× the longest client check)".
  - Test: fill the map with 256 tombstones, then an unseen id with lines → `unknown`, and the first tombstone is still refused at claim.

**M3: The race test does not prove the invariant it is named for. The real race (re-read vs claim of the same id) is untested.**
- Where: `internal/pos/tender_request_test.go:240`. The reader starts after `TryBeginTenderFor`, so until `EndTender` it can only see `pending`, and after it only `recovered`. Dev's deviation 5 is real.
- Verified by mutation: I made the claim non-atomic (seen-check, `Unlock; Gosched; Lock`, then insert, in `service.go:2119`). **All 8076 tests in `internal/pos` still pass under `-race`.**
- A throwaway probe catches the same mutation on iteration 2 and passes on the real code. In the probe, the claim and `TenderOutcomeFor` for the same unseen id start together from a barrier, 2000 iterations, and the assertion is `!(claimed && sawNone)`.
- Fix: add that probe as a test, `TestTenderOutcomeFor_ClaimVsSpendRace_8076`. Keep the existing one, renamed or commented as "a committing tender never reads none/unknown once claimed".

### Low

**L1: `MarkTenderLegSent` is called on `d.Engine`, not on `completeTender`'s `engine` (`pos_api.go:726`).**
- The kiosk calls `completeTender(…, eng, …)` (`self_order_shop.go:766`). A kiosk leg therefore marks the *cashier* engine's current request as `legSent` when a cashier tender runs at the same moment.
- The cashier then gets a spurious `unknown`. That is safe but wrong.
- Fix: `engine.MarkTenderLegSent()`.

**L2: The help text and ADR say a card reader decides `unknown`, but the code marks every leg.**
- `legSent` is set for every leg, cash included, because every leg goes through `tapAuthorize`. Any tender that reached the authorize loop and then failed before commit (voucher reservation, abandon) reads `unknown`.
- That is the conservative side of the invariant, but `web/help/en/payments.md` ("no card reader was asked" / "a card reader was involved") and the en.meta description of `tender.check.unknown` describe it narrower.
- Fix: reword to "no payment was started" / "a payment was started". Or accept and note it in the ADR's Consequences.

**L3: The split path never clears the gate's `cur` on a resolved fetch (`app.js:861`).**
- Harmless today: the next `begin()` overwrites it, and `lost()` is only reached from the catch.
- Fix for symmetry with T2: an exported `utTenderAnswered()` that sets `cur=null`.

**L4 (accepted, by design): the outcome and the basket body are read under separate locks** (`basket_page.go:26-45`). The client re-checks the line count only for `none`, and the server already required lines. Recorded so nobody "optimises" the client check away.

### Previous findings 1–9 (2026-12-14), closure

| # | Status |
|---|---|
| 1 | closed: `data-reusable` on both slots (`index.html:367,640`); `TestPageStateNotices_CarryDataPersist_8142` passes; e2e ">3 s after a swap" exists |
| 2 | closed: one-lock server outcome header; client `none` needs header + receipt-less basket with the same line count; empty basket / no header → `unknown`. Residual: M1 |
| 3 | closed by request id + spend. Residual: M2 |
| 4 | closed: split refuses before fetch while `utTenderPending()`, which now includes `chk`; an htmx tender is refused while checking too |
| 5 | closed: `#tender-check-bar` outside the overlay; final verdict cleared on reopen, on dismiss and on the next tender |
| 6 | closed: `skipped` captured at afterRequest; a skipped swap re-reads |
| 7 | closed: 8 s per-read timeout, watchdog, 60 s give-up checked before each send |
| 8 | closed: `unknown` → `role=alert`, `aria-live=assertive`, `.error` |
| 9 | e2e tests exist (deadline → unknown, status bar clickable); not re-run by me |

### Verdict
**Approve with fixes.** M1, M2 and M3 must be fixed before merge. They are small, and they stay in `tender_request.go`, the tests and the ADR text. L1 is a one-word fix and belongs in the same pass. L2 and L3 can be fixed or accepted. The PR also stays draft until ADR-0277 is Accepted (owner question on #8076).

## Extra verification (run by the reviewer in its own worktree)
- `go build ./...`, `go vet ./internal/pos/ ./internal/pages/`: clean.
- `TZ=UTC go test -race -count=1 ./internal/pos/ -run '8076|LastSale|CompletedSale|TenderInFlight'`: ok.
- `TZ=UTC go test -count=1 ./internal/pages/ -run '8076|6925|8077|TenderInFlight|PageStateNotices|UnboundedRoutes'`: ok (15 top-level tests, incl. the 6 new 8076 handler tests).
- TDD re-verification by mutation (each reverted with `git checkout`, tree clean after):
  - drop `MarkTenderLegSent` in `pos_api.go` → `TestTenderOutcome_CardLegThatWasNotConfirmedIsUnknown_8076` fails (`"none", want "unknown"`). Real.
  - drop the seen-id refusal in `TryBeginTenderFor` → `TestTenderOutcomeFor_SpentIdRefusedAtClaim_8076` and `TestTenderOutcome_NoneSpendsIdAndLateTenderRefused_8076` fail. Real.
  - ignore `legSent` in row 7 → `TestTenderOutcomeFor_Table_8076` fails. Real.
  - make the claim non-atomic (unlock/relock between seen-check and insert) → **every existing test passes** (finding M3); a throwaway concurrent probe fails on iteration 2 and passes on the real code.
- Not run by me: Playwright e2e (Dev reports 42/42 across the 8076, 6909 and related pay specs; the Tester phase owns the driven run), `web/` guards (Dev reports them green except `guard-help-breadcrumbs`, left to CI), UX device checks (brief §4: 1024×600, 390 px, fa/RTL, `unknown` contrast) — not judged here.
- Client read-through: the header value is only compared against a fixed map (`OUTCOMES[o] === 1`, prototype keys rejected), all text goes in by `textContent` from `data-msg-*` → no injection; `finish` clears both timers; reads for a different id are ignored; a session switch reads `unknown` (row 3), an expired session's login page has no header → `unknown` after the deadline; `not-through` needs header `none` AND a receipt-less basket with the lost tender's line count.
- Consistency: ADR-0136 Decision 9 (the `unknown` text points to the Journal / Payments needing attention; no journal change), #8142 page-state notice rules (both slots `data-reusable`, test green), no SQL (repository pattern n/a), i18n via `T` + meta, no new modal. ADR-0277 is Proposed: the PR stays draft until the owner accepts it.

Pre-flight: help topic `web/help/en/payments.md` updated (L2 wording) · docs-shots surface hash refreshed, no screenshot changes (new elements hidden by default; `Docs-Shots-Unchanged: true`) · `reference/` n/a (header is the till's own UI contract, documented in ADR-0277) · README n/a · `en.json` keys → `en.meta.json` updated (English only) · new ADR-0277 → `adr/README.md` index line present on the ut-docs branch (#8628); no superseded ADR · follow-ups: none filed by the reviewer (M1–M3, L1 are fix-before-merge on this PR; the brief's out-of-scope items — kiosk lost checkout, proxy 5xx, refund lost response — are for the orchestrator to card if wanted) · e2e and UX device checks not re-run by me (see above).

## Deferred
- Brief's out-of-scope list (kiosk `/api/self-order/checkout` lost response, proxy 5xx on the tender POST, lost refund response, persisting request records across restart). ADR-0277 §2 already flags that persisting the live basket must revisit row 2.
