# Dev note - ut-docs#8195 order-number tests (ADR-0259)

Test files only, no product changes.

## Files and tests
- internal/data/order_no_location_repo_test.go
  - A TestIssueLocationDisplayNo_RestartKeepsCounterAndToken
  - B TestIssueLocationDisplayNo_DayClose (reset, lifetime)
  - B TestOrderNoHeldSkips_LaneAndCounter (lane day close, lane wrap skips own held, plain held does not block lane, location wrap skips held counter order)
- internal/pos/sales_test.go
  - C TestCompleteSale_StoresRemoteOrderNoOutcome (offline B1, remote 7, sale id passed to the ask). The shared sale schema has no settings table, so the offline row creates one in the test.
- internal/pages/sync_order_no_test.go
  - D TestRemoteOrderNoAsk_SharedSequenceAcrossTillsAndLostReply

## Mutation checks (product line broken, test failed, restored)
- Held numbers ignored in the skip loop: B held-skips FAIL
- Skip loop off-by-one (last + i + 1): A and B FAIL
- Day-close period reset dropped: B DayClose reset and lane day close FAIL
- Day-close "since" filter dropped (old held blocks 1): B DayClose FAIL
- Held counter orders not collected: B location wrap FAIL
- order_no_issued token lookup disabled: A FAIL
- order_no_issued insert broken: D FAIL (lost number reissued)
- CompleteSale passes a different id to the ask: C FAIL
- allocateDisplayNoForSale ignores mode/remote: C both rows FAIL
- Equivalent mutant (lane querying counter orders) is not detectable: a letter never parses a C-n number.

## Results
gofmt clean, go vet clean, golangci-lint 0 issues, guard-fixed-dates ok.
go test ./internal/data ./internal/pos ./internal/pages all ok.
No test asserts the Legacy fallback of bug 1 (follow-up card to be filed by the orchestrator).
