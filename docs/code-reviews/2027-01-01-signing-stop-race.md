# Signing device: work waiting when the service stops

Independent review of commit `087f54f8d` (base `7f3c1199b`), by an agent that did
not write it. Files: `internal/fiscal/signingdevice/` `service.go`, `call.go`,
`stop_race_test.go`, `stop_race_export_test.go`.

**Verdict: ship, as of `3040e60b7` (round 2, at the end).** Round 1, on
`087f54f8d`, said fix first, in the tests only: the cause and the code fix were
right, but one of the three new checks had no test that failed without it.

## Cause

Confirmed. `Refresh` looked at `started`, then took the card. A whole `Stop`
fits in between; the late poll then opened the card again and took the process
lock. With that gap widened by 0.3 ms and the new check removed,
`TestService_StopWaitsForCardUseInFlight` fails with the message seen on CI
("state after Stop = ready"). With the check it passes 500 times. The old code
without the widened gap passed 3000 times here, so the red run itself was not
repeated as it happened.

In a shop this could leave the process lock with the stopped service. The next
service (each start makes a new one) would then stay "in use".

## Findings

1. **Medium, test gap: the check in `Call` (`call.go:151`) is not tested.**
   `TestService_WorkQueuedBehindStopNeverReachesTheCard` still passes without it.
   The maintenance call in the same test is already waiting, so the sale gets
   "busy", which is also `not_ready`, before it reaches the card. The check
   matters: without it a waiting sale meets the closed card, the state after Stop
   becomes `no_card`, and "signing device failing since" is saved for a device
   that was switched off. Fix: a test of its own with only the sale waiting, that
   wants kind `device_not_found`, no failing mark and state off. Tried in a
   scratch copy: red without the check, green with it.
2. **Low, test timing (`stop_race_test.go:46`).** The order depends on 50 ms
   sleeps. If `Stop` is not waiting for the card after 50 ms on a very busy
   runner, the sale goes first and succeeds, and the test is red for no reason.
   200 runs under the race detector were green.
3. **Low, not from this change: restart of the same service object.** `started`
   does not tell one run from the next. A sale waiting across `Stop` and `Start`
   of one object is let through, meets a card that is not open yet, and gets
   `not_ready`. The program never does this: `ensureSigningDevice` makes a new
   service each time. `Start` also writes the process lock and `cancel` without
   holding the card, which is safe for the same reason. No change needed now.

## Checked, no problem

- **Remaining windows.** `Stop` clears `started` while it holds the card, so the
  second check holds until the card is released. `refreshLocked` has two callers,
  `Refresh` and `Maintenance`; both are covered by the check inside it. After
  start, the process lock is only touched by the holder of the card.
- **Wizard, unblock, counters, export.** All reach the card through
  `Maintenance`. `Reload` ends in `Refresh`.
- **Deadlocks.** `isStarted` takes `mu` for one read, and no caller holds `mu`.
  Poll, reload, sale, counters and export in loops against `Stop`, 60 rounds with
  the race detector: `Stop` always ended, the state was off, nothing was marked as
  failing after it, and a second service got the lock and was ready.
- **Answers to a sale.** A sale that waited behind `Stop` gets `not_ready` /
  `device_not_found`, the same class and kind as before. Only `retryable: false`
  is no longer sent, which matches the answer to a sale that comes after `Stop`.

## Each check removed in turn (scratch copy)

| Removed | New tests |
|---|---|
| `refreshLocked` | red |
| `Maintenance` | red |
| `Call` | **green** (finding 1) |
| all three | red |

Run: `go test -race -tags 'tsecryptovision tsesim' ./internal/fiscal/signingdevice/...`,
three times, green. Simulator only, no real card. Windows lock code not run.

## Round 2: `3040e60b7`

No open findings that need work.

- **Finding 1, fixed.** The sale has its own test. It wants `device_not_found`,
  state off and no failing mark.
- **Finding 2, fixed.** The test now holds the card itself and closes the service
  before it lets go, so no order can let the work through. Green 300 times with the
  pauses taken out. The pause only makes sure the work really waits; without it a
  test could pass on the first check alone, but never go red for no reason.
- **Finding 3** stays as it is; no change needed.
- **`closeHeld`** is the old end of `Stop`, moved without a change: same order,
  still run while holding the card, which is released after it. The loops against
  `Stop` from round 1 pass again.

| Removed (scratch copy) | Test that goes red |
|---|---|
| `refreshLocked` | `LatePollDoesNotReopenTheCardAfterStop` (state ready) |
| `Maintenance` | `MaintenanceQueuedBehindStopNeverReachesTheCard` |
| `Call` | `SaleQueuedBehindStopLeavesNoFailingMark` (state no_card) |

Run with the race detector: the package three times, the stop tests 200 times and
50 times on one CPU, all green. Still simulator only.
