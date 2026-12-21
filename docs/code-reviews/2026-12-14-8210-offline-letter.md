# Review: offline order-number letter for an additional till with no numbered prefix (ut-docs#8210)

PR: universal-till#3055 · Branch `fix/8210-offline-letter-till-no` · ADR-0259 Decision 4.

## What shipped
- An additional till whose receipt prefix carries no till number ≥ 2 (`M<8hex>-`, cloud letter, `R<4hex>-`, `""`, `1-`) used offline letter **A**, which is the main till's, and two such tills could both print `A3`.
- The main till now grants such a till the next free till number when it asks for an order number (`POST /api/sync/order-no`): `number_series` kind `order_till_no`, one write-locked transaction, idempotent, high-water mark raised, never reused. The 200 reply carries `till_no` (2..9999); the till stores it in `sync.order_no_till_no`.
- `NextOfflineDisplayNo` takes its letter from the prefix number, then the learned number; with neither, the till's own plain-number block, never `A`.
- Round 2 (sweep, routine `:41`): the review's M1 and L1–L3 fixed (below), plus a test pinning the key name that `internal/db` deletes on join.

## Process
BA → Architect (Opus) → Dev (Sonnet) → Tester → review round 1 (Opus): APPROVE WITH FIXES, then the card hit its budget (Admin Review + `budget-exceeded`). The PR sweep (ut-docs#5153 exception) ran Dev round 2 (Sonnet) → Tester round 2 → review round 2 (Opus, worktree): **APPROVE**.

## Findings
| # | Sev | Finding | Status |
|---|---|---|---|
| M1 | medium | `EnrolTillPrefix`'s keep-requested-prefix path did not count `order_till_no` grants as used: a re-joining `T3-` till could keep 3 while another till held grant 3 (both letter C). | Fixed: requested numbers granted to any tills row are refused; `nextFreeTillNo` also floors above `MAX(last)` of the grants. Tests `TestEnrolTillPrefix_RequestedPrefixGrantedToOtherTillIsRefused`, `…_FreshTillSkipsLetterGrantedNumber`, `…_RequestedPrefixFreeStillKept`. |
| L1 | low | Every order-number ask took the SQLite write lock on the main till. | Fixed: read-only fast path (`orderNoTillNoKnown`) for a numbered prefix or a stored grant ≥ 2; the locked path re-checks. Tests `…_ReadOnlyFastPathNeedsNoWriteLock`, `…_FastPathIgnoresTillOneAndLowGrant`. |
| L2 | low | A learned number survived joining another shop's main till. | Fixed: `db.ApplyReplicaIdentity` deletes `sync.order_no_till_no` on join. Test `TestApplyReplicaIdentityDropsStaleOrderNoTillNo`; key name pinned by `TestOrderNoTillNoKeyMatchesReplicaJoinDelete` (round-2 nit 1). |
| L3 | low | Help sentence omitted the plain-number fallback before the first answer. | Fixed in `web/help/en/order-status.md`; docs-shots manifest hash re-pinned. |
| R2-n2 | nit | The `MAX(last)` read in `GrantOrderNoTillNo` is now redundant with `nextFreeTillNo`'s floor. | Accepted: one extra read on a rare path, harmless. |

## Extra verification
- Every new test was seen failing first (Dev); the Tester reverted each fix in isolation (6 mutations) and the matching test failed; the Opus reviewer independently reverted M1 and saw its test fail, then pass after restore.
- Round 1: the Opus reviewer reverted `NextOfflineDisplayNo` and saw `TestNextOfflineDisplayNo_NoLearnedNumber_NeverA` fail.
- Gate after the last code edit: `gofmt -l .` clean, `go build ./...`, `go vet`, `golangci-lint` (data/db/pages) 0 issues, `go test ./internal/data/... ./internal/db/...` and the full `./internal/pages/` suite pass; 235/238 build-job guards pass locally (shellcheck not installed; Windows signing steps n/a).
- Backend plus one help sentence: no UI surface changed, so no browser run.

Pre-flight: help topic `web/help/en/order-status.md` updated (+ docs-shots hash); reference page n/a (ADR-0259 D4 already states the rule); README n/a (no claim changed); en.json n/a (no new key); no migration (uses existing `number_series`/`settings`); follow-ups none.

## Verdict
APPROVE: merge when CI is green.
