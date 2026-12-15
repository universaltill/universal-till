# Tester - ut-docs#8195 order-number tests (PR universal-till#3064)

Branch `test/8195-order-no-tests` @ 91965c4c. Change is test-only (3 `*_test.go` files + temp notes).
No UI surface: no driven browser run, no screenshots taken; no visual surface was looked at.

## Verdict: PASS (one coverage note, below)

## 1. Mutation checks (independent)
Run in an isolated `git archive HEAD` copy (scratchpad) after M1, so the parallel
reviewer's test runs in the real tree were not exposed to mutated code. M1 ran in
the real tree (restored with `git checkout -- internal/data/order_no_location_repo.go`;
`git status --short` empty afterwards; real tree clean at the end).

| # | Product line broken | Test(s) | Result |
|---|---|---|---|
| M1 | `allocateOrderNo` stores the period as `""` instead of `boundary` (each allocation after a day close re-resets to 1) | new data tests (A, B) | **SURVIVED** the new data tests alone; killed at package level by `TestOrderNoInForce_CapMidPeriodWaitsForClose` (data), `TestRemoteOrderNoAsk_MainIssuesRetryIsStableOfflineIsLetter` and the new D (pages: "replica ask = 1 \"1\", want remote 2") |
| M2 | `order_no_issued` INSERT dropped | A (data) | FAIL: "retry of s2 after restart = 3, want the same 2" |
| M3 | held kiosk counter orders not collected (`if letter == ""` -> false) | B location wrap | FAIL: "number 2 = 1, want 2" |
| M4 | `CompleteSale` drops the ask outcome (`orderNoMode*0` = Legacy) | C (pos) | FAIL both rows: "display_no = 100, want B1", "= 1, want 7" |
| M5 | ask gets register id instead of sale id | C (pos) | FAIL: "ask got sale id reg1, want the returned sale id" |
| M6 | `/api/sync/order-no` route drops the sale id token (`""`) | D (pages) | FAIL: "lost sale's number = 5, want 4 (spent, not reissued)" |
| M7 | lost reply (`failedAsk`) returns Legacy instead of offline letters | D (pages) | FAIL: "lost reply: mode 0, want offline letter numbers" |
| M8 | `order_no_issued` INSERT dropped, seen through the pages test | D (pages) | FAIL: "lost sale's number = 5, want 4" |

Coverage note (non-blocking): `TestIssueLocationDisplayNo_DayClose` and the
"lane day close" subtest take only ONE number after the close, so they do not
pin that the 2nd number of the new day continues (2, B2) rather than re-resetting.
M1 is still caught by the package (existing data test + new D), so not a false
pass of the suite; optional hardening: assert s5 = "2" / next "B2" after the close.

## 2. Flakiness
- `go test ./internal/data -run 'RestartKeepsCounterAndToken|IssueLocationDisplayNo_DayClose|OrderNoHeldSkips_LaneAndCounter' -count=20` ok (3.5s)
- `go test ./internal/pos -run TestCompleteSale_StoresRemoteOrderNoOutcome -count=20` ok
- `go test ./internal/pages -run TestRemoteOrderNoAsk_SharedSequenceAcrossTillsAndLostReply -count=20` ok (5.5s)
- same with `-race -count=20` ok (42s), no race reports

## 3. Gate (CLAUDE.md "Before committing")
- `gofmt -l .` no output; `go build ./...` ok; `go vet` data/pos/pages ok
- `golangci-lint run ./...` 0 issues
- `go test ./...`: 164 packages ok incl. data (70s), pages (560s), pos; one FAIL:
  `internal/plugins` hit the default 10m package timeout (alarm fired while
  `TestHostHTTPRepeatSameRequestBothReachServer` had run 1s; machine shared with a
  parallel reviewer's test runs). Package untouched by this diff. Re-run with
  `-timeout 30m`: ok (1069s, slow on this shared machine, not a failure of this diff)
- Guards run (all exit 0): guard-fixed-dates.sh, guard-data-access.sh,
  guard-core-neutral.sh, guard-mail-addresses.sh, guard-kiosk-engine.sh,
  guard-i18n.sh, guard-sales-mirror-isolation.sh, guard-netaccess.sh,
  guard-pipefail-grep-q.sh, guard-private-repo-links.mjs (temp/*.md are new docs).
  Not run (cannot be affected by `*_test.go`-only changes): android/ios/help/
  migration/release/webkit guards; shellcheck (no shell changed).

## Housekeeping
No server started. No shared/live system touched. Mutation copy lives only in the
session scratchpad.
