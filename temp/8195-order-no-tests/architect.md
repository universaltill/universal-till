# Architect — ut-docs#8195 order-number tests (ADR-0259)

**Placement:** `universal-till`, test files only, branch `test/8195-order-no-tests` (already checked out).
**No ADR needed:** tests of shipped behaviour; no new mechanism or decision.
**No product code changes in this card.** Budget about 40 minutes, 4 tests.

## Rules for Dev

- Test files only. Raw SQL is allowed in `*_test.go` (the data-access guard skips them), but in
  `internal/data` use the repo's own helpers (`openOrder`, `closeDay`, `storeSeries`,
  `setRestoreSetting`, `KioskCounterOrdersRepo.Create`). In `internal/pages`, read state through
  `data.*` repos, not SQL.
- No fixed dates within 60 days of 2026-12-14 in `*_test.go` (`guard-fixed-dates.sh`). Derive
  every time from `time.Now()`: `closeDay(t, dbx, n)`, `openOrder(..., time.Now().AddDate(0,0,-2))`.
- Money: amounts in `SaleInput` follow the existing `sales_test.go` pattern. Don't add new money
  arithmetic.
- `pos.RemoteOrderNo` is a package global: save it and restore it in `t.Cleanup`. No `t.Parallel()`.
- `gofmt -l .` must print nothing. Run `go test ./internal/data ./internal/pos ./internal/pages -run 'OrderNo|DisplayNo'`,
  then `go vet` on those packages, and `golangci-lint run ./...`.
- Don't add assertions that encode the two behaviours listed under "Bug suspicions" as correct.

## Tests

### A. Restart keeps counter and token — `internal/data/order_no_location_repo_test.go`
`TestIssueLocationDisplayNo_RestartKeepsCounterAndToken`
- `dbx := newPOSLifecycleTestDB(t)`; `setRestoreSetting(t, dbx, SaleDisplayNoSchemeKey, DisplayNoSchemeLifetimeNoReset)`.
- Call `dbx.repo.IssueLocationDisplayNo(ctx, nil, "s1", "")` and then the same for `"s2"`. Expect `1` and `2`.
- Simulate a restart with `fresh := NewPOSRepo(dbx.d.DB)`. This is the same pattern as
  `number_series_test.go:TestNextReceiptNo_CounterPersistsAcrossRepoRestart`.
- `fresh.IssueLocationDisplayNo(ctx, nil, "s2", "")` must return `"2"` (the token survived the restart).
  `"s3"` must then return `"3"` (the counter survived, and the retry spent no number).

### B. Day close and held skips — same file, two table tests
`TestIssueLocationDisplayNo_DayClose` (location sequence):
| case | scheme | steps | want |
|---|---|---|---|
| reset | default (do not set the key) | issue s1..s3 (1,2,3); `openOrder(t,dbx,"old","1",time.Now().AddDate(0,0,-2))`; `closeDay(t,dbx,1)`; issue s4 | `"1"`. The order held from before the close does not block 1. |
| lifetime | `DisplayNoSchemeLifetimeNoReset` | issue s1..s3; `closeDay(t,dbx,1)`; issue s4 | `"4"` |

`TestOrderNoHeldSkips_LaneAndCounter`:
| case | setup | want |
|---|---|---|
| lane day close | prefix `sync.receipt_prefix`=`2-`, default scheme; 5× `NextOfflineDisplayNo` (B1..B5); `closeDay(t,dbx,1)` | next is `"B1"` |
| lane wrap skips own held | prefix `2-`, lifetime; `storeSeries(ctx, dbx.d.DB, numberKindOrder, "lane", 98, "")`; `openOrder(...,"h","B1",time.Now())` | `"B99"`, then `"B2"` |
| plain held does not block lane | prefix `2-`, lifetime; lane at 98; `openOrder(...,"h","1",time.Now())` | `"B99"`, then `"B1"` |
| location wrap skips held counter order | lifetime; `storeSeries(..., "loc:", 998, "")`; `NewKioskCounterOrdersRepo(dbx.d.DB).Create(ctx, KioskCounterOrder{Status: KioskCounterOrderStatusHeld, Lines: []KioskCounterOrderLine{{Name:"Tea",Qty:1}}})`. First assert its `DisplayNo == "C-1"`; if `Create` needs `sync.receipt_prefix` (`display_no_repo_test.go:280` sets `1-`), set it. | `IssueLocationDisplayNo` gives `"999"`, then `"2"` |

Use a fresh `newPOSLifecycleTestDB(t)` for each row.

### C. CompleteSale stores the ask's outcome — `internal/pos/sales_test.go`
`TestCompleteSale_StoresRemoteOrderNoOutcome`, a table test with 2 rows. Copy the seed lines (loc1, itm1, inventory,
cash) from `TestCompleteSale_UsesGivenDisplayNo_NeverReallocates` (sales_test.go:233) and use `setupSaleDB(t)`.
- The stub records the `saleID` it is given and returns the row's `(mode, remote)`. Restore the original in `t.Cleanup`.
- Row offline: `INSERT INTO settings(key,value) VALUES('sync.receipt_prefix','2-')`. The stub returns
  `(data.OrderNoOffline, "")`. Want stored `display_no = "B1"` and no error.
- Row remote: the stub returns `(data.OrderNoRemote, "7")`. Want `"7"`.
- In both rows, assert that the stub's captured `saleID` equals the returned sale id (the sale id is the idempotency token).
- **Cut** from the BA plan: the Legacy row (nil stub is already the default path of every other pos test, and
  bug 1 below must not be blessed), and the main-side `B1` replay (the given `DisplayNo` path is
  `TestCompleteSale_UsesGivenDisplayNo_NeverReallocates`; with `DisplayNo` set, no allocation runs at all, sales.go:1132/1225).

### D. Two tills over HTTP and a lost reply — `internal/pages/sync_order_no_test.go`
`TestRemoteOrderNoAsk_SharedSequenceAcrossTillsAndLostReply`
Setup copies `TestRemoteOrderNoAsk_MainIssuesRetryIsStableOfflineIsLetter` (line 51): `newSyncSalesTestDeps`,
`registerSyncOrderNo(mux, mdp)`, `InsertTill(ctx,"Replica 1",hashBearer("token-abc"))`,
`RecordTillCapabilities(... data.OrderNoLocationCap ...)`, `closeMainDay(t, mdp, 1)`. Serve
`httptest.NewServer(front)`, where `front` is a handler with a `lost atomic.Bool`:
- `lost` false: call `mux.ServeHTTP(w, r)`.
- `lost` true: call `mux.ServeHTTP(httptest.NewRecorder(), r)` (the main **issues**), then wait on `<-r.Context().Done()`
  (the reply never arrives).

Replica side: `rdp := newRecordsReplicaDeps(t)`, `recordsPointAt(t, rdp, srv.URL)`,
`rdp.Settings.Set(ctx, orderNoTimeoutKey, "200")`, `gate := testAskGate(rdp)`, and `&http.Client{Timeout: 5*time.Second}`.
`main := data.NewPOSRepo(mdp.Db)`.
1. `main.AllocateOrderNo(ctx, nil, "main-1", "", data.OrderNoLegacy, "")` gives `"1"`. The replica ask for `"r-1"` gives
   `(OrderNoRemote,"2")`. `main-2` gives `"3"`. This is one ascending sequence across both tills.
2. `lost.Store(true)`. Ask `"r-lost"` and time it. Want `OrderNoOffline` (the replica learned "1" in step 1)
   in under 1s. The call returns a mode, never an error.
3. `main.IssueLocationDisplayNo(ctx, nil, "r-lost", "")` gives `"4"`. The number was spent on the main and the
   token stores it. This is a repo read, no SQL.
4. `lost.Store(false)`; `rdp.MarkMainContact(time.Now())`. Ask `"r-5"`: want `(OrderNoRemote,"5")`. The lost 4 is not
   handed out again.

## Bug suspicions (BA) — decisions

1. **Stale in-force flag leads to plain-number collision. REAL ADR-0259 D4 contradiction. File a follow-up.** No test in
   this card asserts the Legacy fallback for a capable, offline, already-switched shop. Card text:

   > **Title:** Order numbers: an offline additional till that missed the switch-on issues plain block numbers that collide with the main till's shared sequence (ADR-0259 D4)
   >
   > **Body:** `internal/pages/sync_order_no.go:198-203` (`remoteOrderNoAsk` → `offline()`) falls back to `OrderNoLegacy` (the till's own plain block, e.g. 101–199) whenever `sync.order_no_location` is not `"1"`. A capable additional till that last heard "0" (or nothing) before the main till's day close switched the shared sequence on, and is offline at its first sale after that close, keeps issuing plain block numbers while the main till issues plain 1–999. Both can show e.g. `105` on the same day. The same class of fault happens in `internal/data/order_no_location_repo.go:297` (`NextOfflineDisplayNo` with no prefix number and no learned till number → `NextDisplayNo`). ADR-0259 D4 says an offline number is a letter and "the letter and the plain numbers can never be equal". Fix options (Architect to choose): the main till's ping reply carries the in-force decision so the replica knows before its first sale; or a capable till with a letter uses its letter whenever offline (a letter never equals a block number, so this is also safe before the switch). Add a regression test in `internal/pages/sync_order_no_test.go`. Found by ut-docs#8195 BA.

2. **First read adopts the live state, so the sequence can start mid-day. NOT a new finding.** This is the deliberate
   upgrade-continuity choice recorded as ACCEPTED in `docs/code-reviews/2026-12-14-order-no-day-boundary-8188.md`
   (finding 2, follow-up on epic #8186; the same no-gate-row path covers a main till promoted mid-day). It is in tension with
   ADR-0259 D7/Q4 wording. Don't file a duplicate. The Scrum Master should confirm that the #8186 follow-up exists and that it names
   D7/Q4. Add no new test around it (the existing `TestOrderNoInForce_FirstReadAdoptsLiveState` stays as it is).

3. **Lane restarts only on the additional till's own close. NOT a contradiction.** `report_archive` is per till
   (`sync_admin_repo.go:562`) and every till runs its own close. ADR D4 says the lane restarts "at day close like
   the main sequence", which this satisfies. Row "lane day close" in test B pins it. No card.

## Out of scope
e2e and Playwright, receipt numbers, the cloud letter check (D8), display surfaces (`order_no_display_8190_test.go`), any product fix.
Review record: `docs/code-reviews/2026-12-14-order-no-tests-8195.md` (Reviewer step).
