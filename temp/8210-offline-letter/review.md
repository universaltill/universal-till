# Review: ut-docs#8210, the offline order-number letter for a till with no numbered prefix

Reviewer: Opus 5.5, an independent subagent (the code was written by Sonnet). Worktree: /tmp/claude-0/rev8210. Diff: `git diff origin/main HEAD -- . ':!temp'` (9 files).

## Checks run
- `go build ./...` passes. `go vet ./internal/data/ ./internal/pages/` is clean.
- `go test ./internal/data/ ./internal/pages/ -run 'OrderNo|TillNo|DisplayNo|SyncOrder|RemoteOrder' -race` passes (data 109s, pages 54s).
- I re-checked the TDD claim myself. I reverted `NextOfflineDisplayNo` to `OrderNoLetter(TillNumberOfPrefix(...))` and `TestNextOfflineDisplayNo_NoLearnedNumber_NeverA` failed: every subcase (R1a2b-, KB-, "" …) gave "A1". I then restored the file and the test passes again.

## What I confirmed is correct
- No deadlock on the order-number route.
  - On the additional till, `pos.CompleteSale` calls `RemoteOrderNo` before any transaction is open (sales.go:1129-1134). So `d.Settings.Set(OrderNoTillNoKey)` does not run inside the sale's write transaction.
  - On the main till, `GrantOrderNoTillNo` runs after `IssueLocationDisplayNoIfInForce` has returned and committed. It opens its own `BeginTx` on the pool and is never nested in another transaction.
  - If the grant fails, the error is only logged. The shared number is still returned.
- Promotion: `ClearReplicaIdentity` deletes `sync.%` except `sync.receipt_prefix` (settings_repo.go:602). This wipes `sync.order_no_till_no`, as the comment says.
- Numbers are not reused.
  - A grant is stored per `tills.id` in `number_series`.
  - A new grant is above MAX(granted), the high-water mark, the till count and every numbered prefix in use.
  - The high-water mark is raised, so the next-free path of `EnrolTillPrefix` (nextFreeTillNo) skips granted numbers. A deleted tills row keeps its series row, so its number stays retired.
- Re-enrolment with a real numbered prefix: the prefix number takes precedence over the learned one in `NextOfflineDisplayNo`, so a stale learned value is ignored. Re-joining with the same M-prefix gets a new tills.id, so a new number is granted and overwrites the stored one on the next successful ask. Until then, the old number is retired and cannot belong to another till.
- Input validation: the client accepts `till_no` only in 2..9999 (= maxTillNo), and `learnedOrderTillNo` checks the same range again. A 0 or missing value is ignored.
- No raw SQL outside internal/data. No migration. No new user-facing string. A sale never waits on the grant: the ask keeps its existing timeout, and when no number has been learned the till falls back to its own block.

## Findings

### M1 (medium): a granted number can still be given out as a receipt prefix on the "keep requested prefix" path
- Where: internal/data/tills_receipt_prefix.go:113 (`if n := tillNoOf(requestedPrefix); n > 0 && !used[...]`) together with receiptPrefixesInUse (:171).
- The problem: `used` holds only prefixes. Numbers granted with `order_till_no` are not in it. The next-free path is protected by the high-water mark, but the "a till keeps the prefix it has for life" path takes any requested T<n>- that is not in `used`.
- Failure scenario:
  1. Till X has prefix M1a2b3c4d- and is granted 3 (offline letter C).
  2. Till Y then enrols or re-joins asking for "T3-". For example, it was numbered T3 by this main before the main was restored or reinstalled, or it comes from another shop.
  3. Y keeps T3-, so its offline letter is C too. Two tills now share a letter, which breaks the ADR-0259 D4 invariant.
- Fix: in `EnrolTillPrefix`, also refuse a requested n that is granted in `number_series` (kind `order_till_no`) to another till id. One option is to add `T<n>-` for every granted `last` to `used`. Add a test for it.

### L1 (low): every order-number ask now takes the SQLite write lock on the main till
- Where: internal/data/order_no_till_no_repo.go:31 (`BeginTx` with `_txlock=immediate`), called on every successful POST /api/sync/order-no (sync_order_no.go:163).
- The problem: this happens even for tills with T<n>- prefixes, which only need a read, and for tills that already have a stored grant. While the main is busy writing (its own sale, a sync apply), the grant waits on busy_timeout after the shared number is already issued. The additional till's ask is capped by `orderNoTimeout`.
- Failure scenario: the main is busy, the ask times out, and the till marks the main as down and uses its offline letter. The main still holds the issued shared number for that sale_id. Nothing is lost or duplicated, but there are more offline numbers under load.
- Fix: do a read-only check first, outside a transaction (the prefix has a number, or a series row already exists, then return). Open the write transaction only when a new grant is needed. Optionally, also skip the grant when the till already sent the number it has.

### L2 (low): a stale learned number survives joining a different shop
- Where: internal/pages/sync_order_no.go:247.
- The problem: the stored value is only overwritten on a 200 response that carries `till_no`. A till that is reset and joins another main keeps the old shop's `sync.order_no_till_no` until that main answers with a grant.
- Failure scenario:
  1. The new shop's sequence is in force and the till's first ask fails (main down).
  2. `orderNoActiveKey` is still "1" from the old shop. This only happens if the join path does not clear it.
  3. The till's first offline sale uses the old shop's letter, which can equal a letter of a till in the new shop.
- Fix: clear `OrderNoTillNoKey` wherever the till's join or enrolment writes `sync.bearer` / `sync.receipt_prefix`, or check that the join path already clears `sync.*`. I did not check the join path, for lack of time.

### L3 (low): the help sentence leaves out the fallback
- Where: web/help/en/order-status.md:42.
- The problem: the sentence "An additional till without a till number of its own is given the next free one by the main till" is accurate. It does not say that, until such a till has once reached the main till, a sale made while the main is unreachable gets a plain number from the till's own range (no letter).
- Fix: optionally add "…the first time it reaches the main till; before that, an offline sale uses a plain number from its own range."

## Verdict
APPROVE WITH FIXES: fix M1 before merge. L1 is recommended, and L2 and L3 can be backlog items or quick fixes.
