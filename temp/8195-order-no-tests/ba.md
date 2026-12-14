# BA — ut-docs#8195 order-number tests (ADR-0259)

Scope: `sales.display_no` only; receipt numbers untouched. Deliverable: Go tests only.
No e2e / two-process run needed: every case is reachable in-process (repo, `internal/pos`
CompleteSale with a stubbed `pos.RemoteOrderNo`, and `internal/pages` httptest main + replica deps,
which already exist as `newRemoteRig` / `newSyncSalesTestDeps` + `recordsPointAt`).

## Case map

| # | Case | Existing coverage (file:test) | Gap | New test (layer) |
|---|------|-------------------------------|-----|------------------|
| 1 | Main restart keeps the counter | `internal/data/order_no_location_repo_test.go:TestOrderNoInForce_DecisionSurvivesRestart` (gate only); counter persistence only proven for receipts (`number_series_test.go:TestNextReceiptNo_CounterPersistsAcrossRepoRestart`) | No test that the `loc:` counter and `order_no_issued` survive a restart | **A** repo |
| 2 | Two connected tills, one ascending sequence | `order_no_location_repo_test.go:TestIssueLocationDisplayNo_OneSortedSequenceAndIdempotent`, `..._ConcurrentAsksNeverShareANumber`, `TestOrderNoInForce_CapMidPeriodWaitsForClose` (main `AllocateOrderNo`=1 then route=2); `internal/pages/sync_order_no_test.go:TestRemoteOrderNoAsk_MainIssuesRetryIsStableOfflineIsLetter` (one replica over HTTP) | Never main-own sale and replica ask interleaved **over HTTP** | **D** handler (folded in, cheap) |
| 3 | Request retry returns same number | `TestIssueLocationDisplayNo_OneSortedSequenceAndIdempotent`, `..._ConcurrentAsksNeverShareANumber`, `TestRemoteOrderNoAsk_MainIssuesRetryIsStableOfflineIsLetter` | **Fully covered** (only post-restart retry missing -> in A) | none |
| 4 | Offline till uses its letter, never equals a plain number | `TestNextOfflineDisplayNo_LetterAndOwnCount`, `TestOrderNoLetter_Alphabet`, `order_no_till_no_repo_test.go:TestNextOfflineDisplayNo_NoLearnedNumber_NeverA`, `..._TwoMPrefixTills_DifferentLetters`, `..._LearnedNumberGivesLetter` | Repo level **fully covered**; not proven that CompleteSale actually stores the letter (see 9) | via **C** |
| 5 | Reconnect -> main numbers; offline numbers stay as issued | `TestRemoteOrderNoAsk_AsksAgainAfterContact` (back to remote); `internal/pos/sales_test.go:TestCompleteSale_UsesGivenDisplayNo_NeverReallocates` (generic "42") | No test that a letter-form sale replayed on the main till (journal path, `DisplayNo` given) is stored as `B1` and does not move/hold the main's plain sequence | **C** pos |
| 6 | Wrap at 999 and at 99 skipping held | `TestIssueLocationDisplayNo_WrapsAt999AndSkipsHeld` (999 + held open order); `TestNextOfflineDisplayNo_LetterAndOwnCount` (99 wrap, **no** held) | 99 wrap skipping an own held letter order; 999 skipping a held kiosk counter order `C-n` (D3 "plus held counter orders") | **B** repo |
| 7 | Day-close restart | `TestOrderNoInForce_SwitchOnRestartsAtOneUnderLifetime` (switch-on only); legacy block: `display_no_repo_test.go:TestNextDisplayNo_TradingPeriodResetsAtEODButLifetimeDoesNot` | No test for `loc:` sequence or offline lane restarting at a close under `trading_period_reset`, nor lifetime continuing | **B** repo |
| 8 | Switch-over capability gate | `TestOrderNoLocationEligible_OnlyWhenEveryTillReports`, `TestOrderNoInForce_CapMidPeriodWaitsForClose`, `..._StaysOnUntilNextClose`, `..._SwitchOnRestartsAtOneUnderLifetime`, `..._DecisionSurvivesRestart`, `..._AdditionalTillNeverLatches`; `TestOrderNoRoute_NotActiveUntilMainTillCloses`; `TestSyncPing_NoCapabilityHeaderClearsCaps` | **Fully covered** | none |
| 9 | Lost reply never fails the sale | `TestRemoteOrderNoAsk_NoSecondWaitAfterTimeout`, `..._5xxIsKnownDownUntilContact`, `..._SkipsWhileMainTillGone` (mode only) | Nothing calls `CompleteSale` with `RemoteOrderNo` set (grep: no pos test touches it); no test where the main **issued** then the reply was lost | **C** pos + **D** handler |

## Acceptance criteria (4 tests, ~40 min)

**A. `internal/data` — restart keeps counter and token** (`TestIssueLocationDisplayNo_RestartKeepsCounterAndToken`)
- Issue `s1`,`s2` (=1,2) on a file DB; build a fresh `NewPOSRepo` (or reopen the same file).
- `s3` gives `3`; re-asking `s2` gives `2` (no new number).

**B. `internal/data` — day close and held skips** (table or 2 small tests)
- `trading_period_reset` (default): `loc:` at 7 -> `closeDay` -> next is `1`; an open order from before the close does not block `1`.
- `lifetime_no_reset`: after a close the sequence continues (8).
- Offline lane (`sync.receipt_prefix=2-`): `B5` issued, close, next `B1`.
- Lane at 99 with an open own order `B1` -> `B99` then `B2`. A held plain `1` does not block `B1`.
- Location at 998 with a **held kiosk counter order `C-1`** (`KioskCounterOrderStatusHeld`) -> `999`, then `2`.

**C. `internal/pos` — CompleteSale with the ask outcome** (stub `pos.RemoteOrderNo`, restore in `t.Cleanup`)
- Stub returns `(OrderNoOffline,"")` on a till with prefix `2-` (and `sync.primary_url` set): sale succeeds, stored `display_no = "B1"`.
- Stub returns `(OrderNoRemote,"7")`: stored `7`.
- Stub returns `(OrderNoLegacy,"")` (lost reply before the till learned in-force): sale succeeds with its block number; no error path.
- Main-side replay: a sale given `DisplayNo:"B1"` is stored `B1`; the main's next own number (`AllocateOrderNo` in force) is unchanged by it.

**D. `internal/pages` — two tills over HTTP, lost reply** (on `newRemoteRig` / main deps)
- Main own `AllocateOrderNo` -> `1`; replica `remoteOrderNoAsk` -> `2`; main -> `3` (one ascending sequence across both).
- Lost reply: front handler lets the main issue (forward to mux) then blocks past `sync.order_no_timeout_ms=200`; ask returns `OrderNoOffline` within ~timeout, never an error; the main's `order_no_issued` has the sale (number spent, not reused).
- After `MarkMainContact` the next replica sale is remote and gets the **next** number (lost one not handed out again in that period).

Non-goals: e2e/Playwright, receipt numbers, cloud check (D8), display surfaces (already `order_no_display_8190_test.go`).

## Bug suspicions (report, don't fix)

1. **Stale "in force" flag on the additional till -> plain-number collision (medium).** `remoteOrderNoAsk` falls back to `OrderNoLegacy` (its plain block, e.g. 101..199) when `sync.order_no_location` is not yet `"1"`. A capable till that is offline from the close that switched the main on keeps issuing plain block numbers while the main issues plain 1..999 from the shared sequence; the two plain ranges overlap (e.g. both can show `105`). ADR D4: an offline number is a letter and "can never be equal" to a plain one. Test C's legacy case documents current behaviour; Architect/owner to decide.
2. **First read after upgrade switches on mid-day without restart (low).** `orderNoLocationInForce` with no gate row adopts the live state (`TestOrderNoInForce_FirstReadAdoptsLiveState` asserts continuation to 6). If a capable till's ping arrives at an upgraded main before its first read, the sequence turns on mid-day — ADR D7/Q4 say the switch is at a day close and the counter restarts at 1. Looks deliberate (upgrade continuity) but contradicts the ADR wording; needs an ADR note or a fix.
3. Lane day-close relies on the additional till's **own** `report_archive` eod rows (`allocateOrderNo` boundary). If an additional till's operators never run its own close, `B<n>` never restarts per day (only wraps at 99). Probably fine (tills close individually), worth confirming.
