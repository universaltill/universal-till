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

Pre-flight: help topic `web/help/en/payments.md` updated (L2 wording, UX S4–S6; matches the code after round 2) · docs-shots surface hash refreshed, no screenshot changes (new strings only in a lost-response state; `Docs-Shots-Unchanged: true`; `make docs-shots` not run by Dev or me) · `reference/` n/a (header is the till's own UI contract, documented in ADR-0277) · README n/a · `en.json` keys → `en.meta.json` updated (English only; no other locale holds these keys, so no stale translation) · ADR-0277 draft updated for M1/M2/S5 → `adr/README.md` index line present on the ut-docs branch (#8628), `guard-adr-index.sh` ok per Dev; no superseded ADR · follow-ups: R2-L1…R2-L4 below (fix in this PR or card, orchestrator's call) · e2e and UX device checks not re-run by me.

## Deferred
- Brief's out-of-scope list (kiosk `/api/self-order/checkout` lost response, proxy 5xx on the tender POST, lost refund response, persisting request records across restart). ADR-0277 §2 already flags that persisting the live basket must revisit row 2.

## Round 2 (scoped to the fixes)

Reviewer: Opus 5.5 (author Sonnet). Scope: fix commit `e48e99b09` on top of `b4b14d944` only (`git diff b4b14d944 e48e99b09`), read in a detached worktree of my own. Inputs: round 1 (M1–M3, L1–L4), Tester report (B1, B2, survivors), UX gate (B1, S1–S6), Dev fix notes, updated ADR-0277 draft.

### Evidence I ran
- `go build ./...`, `go vet ./internal/pos/ ./internal/pages/`, `gofmt -l internal/pos internal/pages`: clean.
- `TZ=UTC go test -race -count=3 ./internal/pos/ -run 'TenderOutcomeFor|TenderReqPruning|MarkTenderLegSent|LegacyTenderOutcome'`: ok. `TZ=UTC go test -count=1 ./internal/pos/`: ok (12.9 s).
- `TZ=UTC go test -count=1 ./internal/pages/ -run TestTenderOutcome_ -v`: 9/9 PASS, including `RefusedByEarlierTenderLock_8076` (it ran, it did not take its `t.Skip`) and `RefusedBeforeAnyProviderIsNone_8076`, the plain cash case that must still say `none`.
- Mutations (one at a time, each restored with `git checkout`, tree clean afterwards):

| Mutant | Killed by |
|---|---|
| M1 rule dropped (`none` when `len(lines)>0` only) | `TestTenderOutcomeFor_Table_8076`, 3 rows (`none` where `unknown` is expected); `TestTenderOutcome_RefusedByEarlierTenderLock_8076`, both the refused id and the unseen id |
| A spent id can be cap-evicted | `TestTenderReqPruning_SpentIdSurvivesNewerIds_8076` ("a late tender with a spent id ran after 256+ newer ids") |
| `canSpendLocked` guard removed | `TestTenderOutcomeFor_FullTableAnswersUnknownWithoutSpending_8076` ("full table: none, want unknown") |
| A running record can be cap-evicted (the Dev-edited Tester test) | `TestTenderReqPruning_NeverEvictsRunning_8076` ("the running tender's record was evicted") |
| Non-atomic claim (`Unlock; runtime.Gosched(); Lock` between the seen-check and the insert in `TryBeginTenderFor`) | `TestTenderOutcomeFor_ClaimVsSpendRace_8076` under `-race` at iteration 0. The old `SavedSaleNeverNone_Race` still passes on this mutant, as found in round 1, so the new test is the one doing the work. On the real code: `-race -count=5`, ok. |

- Throwaway probes (deleted afterwards). A leg-sent record followed by 256 re-reads of other ids, with and without a refused tender after them, then a re-read of the leg-sent id: `unknown` both times. The full-table rule also catches the evicted record (see R2-L3).
- Server timeouts (`internal/httpserver/timeouts.go`): `ReadHeaderTimeout` is 10 s. The claim runs as soon as the headers are read, before the body. So a tender POST reaches `TryBeginTenderFor` within seconds to a few minutes of being sent (TCP connect retries), not 30 minutes. `lastSaleClock()` is `time.Now()`, and `now.Sub(r.at)` uses the monotonic clock, so a wall-clock jump (NTP on a Pi with no RTC) does not age records early.
- PR state: `gh pr view 3026` shows `mergeStateStatus: DIRTY` and no checks reported. The branch conflicts with `main`, so CI has not run on `e48e99b09` (#2016). Playwright and UX device checks were not re-run by me; for those I rely on the Dev's 24/24 + 45/45 local runs.

### Closure of the items in the brief
1. **M1 / Tester B1: closed.** `noneOrUnknownLocked` (`internal/pos/tender_request.go:106-111`) now requires `tenderLock == ""` and an empty `pendingTender`. It is the one function behind rows 2, 4 and 8. I checked other routes to `none` while an earlier payment is unresolved:
   - *A leg on a different request id:* any possibly-charged leg ends in `LockTender` (`pos_api.go:822`), which is covered. A leg that ends without a lock (decline, tap cancelled, tap start failed, journal unavailable) had a definite "not charged" result, so `none` for a later id is true.
   - *Tap-check path* (`tap_pending.go:336`): it takes the claim with no id, so a re-read during it is `pending`. It then either settles the lock (decline, so `none` is true) or completes the sale (the basket is reset, so `unknown`/`recovered`).
   - *Voucher leg:* a voucher refusal or reservation failure runs before or inside the authorize loop. Captured legs are reversed by the defer, or kept under a lock.
   - *Kiosk:* separate engine, no request id, never recorded.

   I found no remaining path. `LockTender` and `SettleTender` set and clear `tenderLock` and `pendingTender` together, so the two halves of the condition cannot disagree.
2. **M2: closed, and the code matches the ADR.**
   - A spent id is never cap-evicted (`:75`).
   - A running record is never evicted.
   - A full table with nothing evictable answers `unknown` and spends nothing (`:126-128`). The test proves the id is still claimable afterwards.
   - **Possible new failure mode:** a looping client can fill the table with 256 spent ids within 30 minutes. After that, every lost response reads `unknown` (the safe direction) until they age out.
   - Real tenders are never locked out: `TryBeginTenderFor` does not consult `canSpendLocked`. It inserts and prunes, and the table may exceed the cap by the one running record (plus `keepID`).
   - Memory stays bounded at 256 spent records plus 1 running record.
   - A spent id cannot outlive 30 minutes: retention prunes every non-running record, spent ones included (`:66-69`). Expiry at 30 minutes is safe in practice because of the 10 s header timeout and the 68 s client horizon above.
   - ADR line 37 and Consequences line 77 now state the retention bound honestly and match the code.
3. **M3: closed.** The test really starts the claim and the check-and-spend for the same unseen id together from a barrier, and I repeated the mutation myself (table above). Note: proof that it fails depends on `-race` scheduling plus the mutation's `Gosched`. Without `-race` a narrower non-atomic window may survive more often. That is acceptable, because the current code holds `s.mu` across the whole claim.
4. **Edited Tester test: still a real test.** The fillers are ended, unanswered records stamped `lastSaleClock()+1`, so the running `reqA` is the oldest record in the table. Any eviction rule that does not skip running records evicts it first. My mutant confirms this. The original fillers (spent) could no longer be evicted under M2, so the edit was needed and keeps the test's intent.
5. **L1, L3 and the new header rule.**
   - L1 is closed: `engine.MarkTenderLegSent()` at `pos_api.go:726`. There is still no kiosk-overlap test, which was accepted.
   - L3 is closed: `utTenderAnswered` exists. See R2-L2 for its placement.
   - The new rule (`app.js:1921-1928`) applies only to resyncs that carry `X-UT-Tender-Lost`. The till sets `X-UT-Tender-Outcome` on every lost re-read before any body (`basket_page.go:25-41`), including the legacy and `recovered` paths. So a real answer is always swapped, and the recovered receipt is never blocked.
   - A missing header can only come from a login, proxy or captive page. The basket on screen then stays the pre-tender one, and the verdict ends as `unknown` ("look in the Journal").
   - A stale basket left on screen after a real committed sale cannot cause a second charge: the next tender is built from the engine's (empty) basket, and the next basket request repaints it.
6. **UX S5: done as specified, with one side effect (R2-L1).**
   - Opening Pay clears only `not-through` (`app.js:2437`). `not-through` cannot follow into the next sale, because opening Pay clears it.
   - It is set only when the basket's line count matches the line count at the time of the lost tender (`judge`). After that, it can only go stale over a basket the cashier changes by hand (UX N3, which was accepted).
   - `unknown`, however, is now cleared only by ✕ or `begin()`. It survives New customer and shows in the next customer's Pay window.
7. **Strings: done.**
   - `not-through` appears only after the server says `none` and the line count matches.
   - `unknown` appears after the server says `unknown`, after an unconfirmable `none` or `recovered`, or after the 60 s give-up.
   - The new strings exist only in `en.json`, and no other locale has the keys. `en.meta.json` is reworded, and the lengths fit (43/90, 101/110).
   - The help text quotes both strings exactly and describes the reopen behaviour as the code does it.
   - The old strings remain only in this record's own round-1 text.
8. **New risk on the tender path: none found at medium or above.** `canSpendLocked` is O(256) under `s.mu` on re-reads only, not on the tender POST. The S1 `held` flag is cleared only in `release()` when `!pending()`, so it cannot leak across tenders. The S2 opacity rule does not disable the buttons and does not block pointer events, so the gate still sees the tap.

### Round 2 findings
**High:** none. **Medium:** none.

**R2-L1 (low): an `unknown` verdict follows the cashier into the next sale.**
- Where: `web/public/app.js:2437` (S5) and `:1973`. Only `begin()` or ✕ ends it.
- Scenario:
  1. A lost tender ends in `unknown`.
  2. The cashier finds the sale in the Journal and taps New customer.
  3. They scan the next customer's items and open Pay.
  4. The Pay window says "The till cannot tell if this sale was paid…" about a sale that has had no tender.
- Safe direction: no money is lost, but the line is false for the new sale and teaches cashiers to ignore it.
- Fix: also end a final verdict at the explicit sale boundary the page already watches (`/api/pos/reset`, see `app.js:4842`), e.g. `endFinalVerdict()` there. Do not clear on line count, because the committed-sale case shows an empty basket while `unknown` is exactly right.
- Add an e2e: unknown → New customer → scan → open Pay → no check line.

**R2-L2 (low): the split path marks the tender answered before its body is read.**
- Where: `web/public/app.js:878`, then `await response.text()` at about `:889`.
- Scenario: the headers arrive and the body is lost. The catch calls `utTenderLost()` with `cur` already `null`. The re-read goes out with no id, so the legacy path answers `pending`/`recovered`/`unknown` and never `none`.
- Effect: safe, and a recovered receipt still shows, but a refused split tender loses its exact `none`.
- Fix: call `utTenderAnswered()` after `response.text()` resolves.

**R2-L3 (low, hardening): the cap can still evict a committed or leg-sent record.**
- Where: `tender_request.go:75`, `:96`. A re-read of that id then falls to row 2.
- Probes show the full-table rule turns that into `unknown`. Reaching `none` needs a flood that fills the table about 30 minutes before a real leg-sent or committed tender, then expires during that tender's 68 s re-read window. Even then:
  - a leg-sent record without a lock is a definite "not charged", so `none` is true;
  - a committed record needs new lines on the reset basket.
- Fix (optional): treat `commitReached || legSent` like `spent` in both predicates. Then only row-8 records are evictable, and those answer row 2 exactly as row 8 would.

**R2-L4 (low, ADR text).**
- ADR-0277 Consequences, line 81: "never `none` or `unknown` for a tender that commits" contradicts rows 3 and 6, which allow `unknown`. It should read "never `none`".
- Line 80 "bounded at 256 entries" is really 256 plus the running record. Make it "about 256".

**Process (not a code finding):** the PR is `DIRTY`, so no CI has run on `e48e99b09`. Merge `main` into the branch once (no rebase), then let the full CI run, including the Playwright shard 4 that failed on the third-party apt 403. The PR stays draft until ADR-0277 is Accepted (owner question on #8076).

### Round 2 verdict
**Approve.**
- M1, M2 and M3 (Tester B1) are closed with tests that I proved fail on the mutation.
- UX B1 / Tester B2 is closed (CSS rule plus a mutation-checked e2e, per the Dev; I did not re-run the e2e).
- R2-L1…L4 are low:
  - R2-L1 and R2-L2 are one-line client fixes, best done in this PR.
  - R2-L3 and R2-L4 can be done here or carded.
- Merge is still gated on: the conflict with `main` resolved, CI green on the merged head, and ADR-0277 Accepted.
