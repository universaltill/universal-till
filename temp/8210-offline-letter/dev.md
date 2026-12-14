# Dev: ut-docs#8210 (offline letter for an unnumbered additional till)

## Files changed
- internal/data/tills_receipt_prefix.go: new `nextFreeTillNo(ctx, tx, used)` (hw, count, 1, every tillNoOf in use, +1); `EnrolTillPrefix` calls it, behaviour unchanged.
- internal/data/order_no_till_no_repo.go (new): `OrderNoTillNoKey`, `GrantOrderNoTillNo`, `learnedOrderTillNo`.
- internal/data/order_no_location_repo.go: `NextOfflineDisplayNo` D6 (own prefix n>=2, else stored number, else legacy `NextDisplayNo`; never "A").
- internal/pages/sync_order_no.go: handler keeps the caller row, grants, replies `till_no` when >0 (grant error logged, 200 kept); `remoteOrderNoAsk` stores `till_no` (2..9999) in `sync.order_no_till_no` when different.
- web/help/en/order-status.md: one sentence added (English only).
- Tests: internal/data/order_no_till_no_repo_test.go (new), internal/pages/sync_order_no_test.go (2 added).

## Tests and first failure
- TestNextOfflineDisplayNo_NoLearnedNumber_NeverA (5 prefixes): got "A1" (before fix).
- TestNextOfflineDisplayNo_LearnedNumberGivesLetter: got "A1", want E1.
- TestNextOfflineDisplayNo_TwoMPrefixTills_DifferentLetters, TestGrantOrderNoTillNo_* (Idempotent, NumberedTillGetsNone, EnrolAfterGrantSkipsIt, ConcurrentGrantsDistinct, ReceiptPrefixUnchanged): "not implemented" (stub). NextFreeAboveEverUsed/NeverReused first failed on my fixture (duplicate bearer_hash), fixed fixture, then passed with the implementation.
- NumberedPrefixUnaffected: passes before and after (regression guard).
- TestSyncOrderNo_ReplyCarriesTillNo: reply had no till_no. TestRemoteOrderNoAsk_StoresTillNo: stored "" want 6.

## Commands
- gofmt -l . : empty. go build ./... : ok. go vet ./internal/data/ ./internal/pages/ : ok.
- go test ./internal/data/... : ok (78s).
- go test ./internal/pages/... : sub-packages ok; `internal/pages` is very slow here (the default `go test ./internal/pages/...` run hit the 10m timeout twice, twice at unrelated tests in a sandbox where translate.universaltill.com is 403). Targeted `-run 'OrderNo|SyncPing|SyncSales'` ok (2s). See final line for the full -timeout 25m run.
- golangci-lint run ./internal/data/... ./internal/pages/... : 0 issues.
- guard-data-access, guard-i18n, guard-fixed-dates, guard-help-topics: all pass.

## Deviations
- BA test name `TestNextOfflineDisplayNo_NoLearnedNumber_NeverA` asserts the legacy block (equal to a twin DB's `NextDisplayNo`) rather than "digits only": for `R<4hex>-` and cloud-letter prefixes the legacy block is `<prefix><n>` (legacyPrefixedDisplayNo), existing behaviour, unique per till, not an "A". Design D6 says exactly "NextDisplayNo".
- Grant also takes MAX(last) of `order_till_no` rows as D4 says; done in GrantOrderNoTillNo after nextFreeTillNo (helper itself only covers hw/count/prefixes).
- No ut-docs reference page / review record edited (outside this repo; Reviewer step).
- FINAL: go test ./internal/pages/ -timeout 25m: ok (663s, slow only, no failures). Default 10m timeout is exceeded in this sandbox.
