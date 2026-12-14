# Tester: ut-docs#8210 (offline letter for an unnumbered additional till)

Verdict: **PASS** (no production bug found; Dev diff unchanged, md5 of `git diff` identical before/after).

## TDD re-verification / mutation check (each mutation applied to the working tree, target tests run, file restored)
| # | Mutation | Caught by |
|---|----------|-----------|
| M1 | revert D6 to old `TillNumberOfPrefix` letter | NoLearnedNumber_NeverA (all 5 prefixes), LearnedNumberGivesLetter, TwoMPrefixTills, (new) StoredGarbage |
| M2 | unlearned till falls back to letter "A" | NoLearnedNumber_NeverA (all 5), (new) StoredGarbage |
| M3 | ignore stored `sync.order_no_till_no` | LearnedNumberGivesLetter, TwoMPrefixTills |
| M4 | drop high-water bump | GrantOrderNoTillNo_NextFreeAboveEverUsed |
| M5 | drop idempotency (existing row) | GrantOrderNoTillNo_Idempotent |
| M6 | drop MAX(last) of granted rows | **survived Dev's suite** (redundant with the hw bump); killed by new HighWaterLoweredStillDistinct |
| M7 | grant numbered tills too | GrantOrderNoTillNo_NumberedTillGetsNone |
| M8 | drop maxTillNo cap | (new) MaxTillNoReached |
| M9 | drop 2..maxTillNo bound on stored value | (new) StoredGarbage/v_10000 |
| M10 | handler omits `till_no` | TestSyncOrderNo_ReplyCarriesTillNo |
| M11 | `remoteOrderNoAsk` doesn't store | TestRemoteOrderNoAsk_StoresTillNo |
| M12 | drop 2..9999 range check on reply | (new) OutOfRangeTillNoNotStored |
| M13 | grant error fails the reply (500) | (new) GrantFailureStill200 |

Note: test names `TestNextOfflineDisplayNo_*` don't match `-run OrderNo`; use `-run 'OrderNo|TillNo|DisplayNo'`.

## Tests added (Tester, untracked, keep or fold in at Review)
- internal/data/order_no_till_no_edge_test.go: StoredGarbageFallsBackToLegacy ("abc","1","0","-3","10000","","5x" -> legacy block; " 7 " -> G1), MaxTillNoReached (hw 9999 -> error, nothing written, hw unchanged; hw 9998 -> 9999 granted), UnknownTillErrors, FirstTillPrefixGetsGrant ("1-" and "" callers), HighWaterLoweredStillDistinct.
- internal/pages/sync_order_no_edge_test.go: GrantFailureStill200 (cap reached -> 200 with display_no, no till_no), OutOfRangeTillNoNotStored (1, 0, 10000, -4).

## Edge cases reviewed
- maxTillNo reached: grant errors, handler logs and still replies 200 (tested).
- Unknown till row: error (tested). Revoked/deleted till cannot reach the route (bearer auth via syncTill); its number_series row stays, so never reused (Dev's NeverReused).
- Garbage stored value: bounded by learnedOrderTillNo + n<2 check (tested).
- Concurrency: ConcurrentGrantsDistinct passes under -race (BeginTx = _txlock=immediate write lock).
- `number_series` kind `order_till_no` is not deleted by any reset path (only `order` loc:%, receipt, invoice deletes).
- Observation (not a bug): every successful order-no ask now opens one write tx on the main for the grant (read-only after the first grant). Fine at shop scale.

## Gate
- gofmt -l . : empty. go build ./... : ok. go vet internal/data internal/pages : ok.
- golangci-lint run ./internal/data/... ./internal/pages/... : 0 issues.
- go test -race targeted data (OrderNo|GrantOrderNo|EnrolTill|TillPrefix + new edge tests): ok.
- go test -race ./internal/pages/ -run 'OrderNo|SyncPing|SyncSales' (incl. new edge tests): ok.
- go test ./internal/data/... : ok (77.7s, includes the new edge tests). The full package under -race hit the default 10m timeout (panic while in the unrelated TestCashRefund_ShiftBreakdownMatchesEOD, which was simply running when time ran out: -race is ~8x slower here); the new and touched tests pass under -race in targeted runs.
- Full internal/pages not re-run (Dev's -timeout 25m run green; 11 min budget-wise not repeated).
- ci.yml build-job guards: 79 of 81 run locally pass (incl. data-access, i18n, i18n-meta, fixed-dates, help-topics, core-neutral). guard-cloud-mirror-link needs PR SHAs: `--check-list` ok and no file in cloud-mirror-files.txt touched. guard-shellcheck-version: no shellcheck binary in this sandbox (environment, not the change; no .sh changed).

## UI
No UI surface changed; no driven run needed. Read web/help/en/order-status.md: the new sentence ("An additional till without a till number of its own is given the next free one by the main till.") sits correctly after the "till 1 is A, till 2 is B" parenthesis and reads sensibly. Nit: it does not say that until the till has been given one it keeps its own range of 100 (optional). Translated topics (ar, de, fa, tr) not edited, as the rule requires; guard-help-drift only warns.
