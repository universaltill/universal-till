# Code review: order numbers switch only at a day close; no wait while the main till is down (ut-docs#8188, 2026-12-14)

Branch `feat/8188-order-no-day-boundary`. This finishes ut-docs#8188. The core of the card (ADR-0259 decisions 1 to 4) shipped in PR #3043. Its review record, `2026-12-13-reader-sync-numbers-keypull-recovery.md`, deferred F11 and F12 and two gaps the BA phase found. This branch closes those. The code was written by Sonnet 5.5. Tester was Opus 5.5 in a separate subagent; independent review was Opus 5.5.

Pre-flight: review record (this file) updated. Docs-shots surface record refreshed (`Docs-Shots-Unchanged`: the ping handler renders nothing). `web/help/` n/a: no visible change; the `order-status` text, including F13, is ut-docs#8192. `reference/` n/a: ADR-0259 D7 and Q4 already describe this. `en.json` n/a: no new strings. Migration n/a: the decision is a `number_series` row. README n/a. Follow-ups: ut-docs#8210 (letter for an M-prefixed till, BA Found 1); epic #8186 checklist lines for the Settings field of `sync.order_no_timeout_ms` and the promoted-main case (review finding 2).

## What shipped

- **R1 (F12, ADR-0259 Decision 7 and Q4): the shared sequence never switches mid-day.**
  - The decision is stored as a `number_series` row: kind `order_no_gate`, `last` 0 or 1, `period` = the latest day-close boundary. It is latched at the first order-number read after each close, inside the caller's write transaction, on both the sale path and the LAN route.
  - Why a latch and not a hook on the close: `ArchiveReport` has no transaction to join, and only these two paths issue numbers, so the result is the same as deciding at the close.
  - Switching on deletes the `loc:` counter rows in the same transaction, so the count restarts at 1, also under `lifetime_no_reset`.
  - When no gate row exists yet (the first run of this build), the latch adopts the live state, so a shop already on the shared sequence is not switched off mid-day.
  - An additional till never latches anything.
  - The route uses `IssueLocationDisplayNoIfInForce`: one write transaction for the gate and the issue.
- **R2 (F11): no wait on every sale while the main till is known down.**
  - "Known down" means the status chip says the main till is gone (unreachable or rejoin), or the last ask failed and there has been no contact with the main till since.
  - While known down, the till sends no request and uses its letter number (or its own block if the shared sequence was never confirmed). It asks the link to reconnect at most every 5 s.
  - After any contact, the next sale asks the main till again.
- **Found 2:** an authenticated ping without the capability header records empty capabilities, so a till rolled back to an older build stops counting as capable.
- **Found 3:** a 200 from the order-number route counts as contact with the main till.

## Verification

- **TDD.** Each new test failed before the fix with the line recorded in the Dev notes. The reviewer re-ran the R1 mid-period test and both R2 tests themselves, with the fix reverted and then restored.
- **Tester.**
  - 17/17 mutants killed. One of them ("the chip check never says gone") survived the Dev suite and was killed only by the Tester's added test, `sync_order_no_realchip_test.go`: it runs the real gate on a paired replica, covers the unreachable chip, and a 5xx followed by contact.
  - `go test -timeout 20m ./...`: 164 packages ok. `internal/plugins` hit that limit while running beside lint, then passed on its own with `-timeout 45m`.
  - `golangci-lint`: 0 issues. 79 guards from the `build` job pass.
  - Three guards could not run locally: catimport-version, cloud-mirror-link and shellcheck-version. None of their inputs changed.
- **Not done.** No real two-till driven run: it needs LAN pairing, a day close and an outage, and is ut-docs#8195. The pages tests do send real HTTP between two separately migrated databases.

## Findings (independent review, Opus 5.5: APPROVE)

1. **Low, FIXED.** No test exercised the real "known down" check; the pages tests pinned it to false. The Tester's `sync_order_no_realchip_test.go` adds the paired-replica and unreachable cases.
2. **Low, ACCEPTED, follow-up on epic #8186.** A till promoted to main mid-day has no gate row, so it adopts the live state and could start at 1 mid-day. The old live gate behaved the same, so this is not a regression.
3. **Low, FIXED.** A latch can be committed half written on the not-in-force path. The comment now says this is safe because the next read repeats both steps.
4. **Low, ACCEPTED.** The gate is evaluated twice per main-till sale (`pos/sales.go:574` and `AllocateOrderNo`). These are cheap reads in the same transaction.
5. **Low, ACCEPTED.** A 200 marks contact in memory only. `gone()` is checked first, so this is enough.

Verdict: approve. Merge when CI is green.
