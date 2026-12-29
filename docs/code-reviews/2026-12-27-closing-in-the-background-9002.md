# The day closing goes on in the background, and cash movements are asked for again (ut-docs#9002)

- Independent review: approved by ad3a97d81f805be1e at `03cb6dfd1e7c1b0b87d24fae2540400e35d3954d`, by reading.
- Base: `73a1e9e6f5e6fede29ef3fc0e0222762418fa8e7` (0.47.0, PR 3209). For 0.48.0.
- Rests on ADR-0056 amendment 2 of 2026-12-27, which is **Proposed**. Until it is accepted the German plugin answers the asking in the sandbox only.

## What was wrong

- A day closing took the signing service 8.5 to 16 seconds. The till stopped waiting after 10, so two of three closings on 27 December showed as open until the repeat 15 minutes later.
- A cash movement was sent once. When its answer got lost, nobody asked for it. On Android the closing holds the one plugin call for such records, so a movement made meanwhile could run out of time before it was sent.

## What changed

- The closing is sent after the report, in the background, with up to 45 seconds. The page shows how it stands and refreshes itself: `GET /api/reports/eod/closing`. The answer says only open or confirmed.
- Closings and cash movements go out one after the other, in the order they happened. The time limit of a movement starts when it is its turn.
- A movement is saved before it is sent, and marked just before it goes out. Without an answer the till asks for the stored one (`cash_movement_ask`, contract 1.30.0) after 2 minutes, then every 15. The request has the first id, time and amount. The movement itself is never sent again, also not after a restart.
- How the asking ends, each with its own entry in the audit log: `recorded`; `missing` (the signer said twice, at least 15 minutes apart and not in the first 10 minutes, that it does not have it); `unanswered` (it cannot be asked for, or 7 days without an answer: the signer may have it or not); `not_sent` (the till stopped before it was sent; it is not sent later).
- One movement without an answer goes to the end of the list and holds back no other. The list belongs to its own till and is not in the admin copy.
- **Sales during a closing.** The signing service does one thing at a time. While a closing has no answer, and for at most 45 seconds after it was sent, a sale, a return or a cash movement waits up to 30 seconds instead of 10. The plugin runtime allows a signature 30 seconds; the till's own limit ends it after 10 at every other time. The cashier reads why (`GET /ui/fiscal/closing-wait`).
- If the 30 seconds pass, the sale is complete and declared as not signed, as before. The stored reason says that the service may have signed it later. The help tells the shop what to do.
- **The automatic day end waits for an open sale**, only where a signer takes records: at most 30 minutes, never past the end of the shop's own business day, and never past 23:59. The last limit is needed because the till keeps one close for each calendar day (ADR-0066, enforced in `ArchiveReport`): a close at 00:20 would take the place of the new day's own. A bar that closes at 02:00 still gets its 30 minutes. The waiting survives a restart on the same day.

## Limits

- A movement that never reached the service stays missing in its export.
- The till waits up to 10 seconds for a movement (30 during a closing) before the page goes on. This is so that a till that is switched off next has usually sent it.
- Cash moved during the closing counts for the next closing at the service. The help says so.
- A signature that comes after the till stopped waiting is not fetched. ADR-0056, Option S, asks the owner about that.
- When a closing fails at once, for example without a network, the longer wait still lasts 45 seconds. Up to three sales can then wait 30 seconds each before the till stops asking (circuit breaker).
- As before this change: a day closed by hand after midnight counts for the new calendar day, so the automatic close of that evening does not run.
- The self-order kiosk waits longer too, but does not show the line.
- Not run on Android. Its call limits are in a test.

## Tests

- `internal/pages/fiscal_record_wait_test.go`, written before the code; `internal/plugins` deadline test.
- The log buffer of a test helper was not safe for two goroutines; it is now.
- Sandbox, 27 December, plugin 0.21.0: three closings took 9 to 16 seconds and were recorded at the first try. Cash taken out while a closing was on its way was recorded right after it (6.5 seconds). A movement whose answer was missing got the first answer (one row in the export), and one that was never sent was written down as missing. The two open movements were put into the till's list by hand. Not run on Android.
- Review points K-1 to K-6 and the smaller ones: the tests were written first. 14 of them failed on empty stand-ins; the two for two sales behind each other, the close after the sale and the till without a signing service were green from the start and only guard. All are green now, also with the race check.
- Sandbox, 27 December: with till 0.47.0, 12 of 14 calls during a closing were answered in 9.4 to 9.8 seconds, and 2 cash movements passed the limit of 10 although the service recorded them. A sale behind two closings was declared as not signed and signed by the service 5 seconds later. With this branch and plugin 0.21.0: 6 sales, 3 returns and 3 cash movements behind one or two closings were all signed or recorded, after 7.4 to 16.3 seconds. A sale and a return sent at the same moment were both signed. The line showed each time, also above the open pay window (looked at in a browser, English, desktop size).
- Second review, L-1 to L-6: the browser no longer gives up after 30 seconds on the shift actions; the waiting ends before midnight; a movement whose "sent" mark could not be saved is not called "not sent"; the cashier's line starts for a return by hand too. The tests were red first. L-6 is accepted and named under Limits.

## After the join: the waiting line in the browser

- W-1 (found by the reviewer by reading): app.js removed the waiting line about 2.5 seconds after it appeared. It is marked `data-persist` now.
- Found by the browser run of that fix: after the first wait the quiet starter was removed too, so the next wait on the same page showed nothing. htmx lends the new element the old class while it swaps. Both starters carry `data-persist` now.
- Red before the fix: `TestFiscalClosing_StarterIsNoToast` and the new case in `e2e/tests/notice-persist-8142.spec.ts`. Checked in Chromium with the fiskaltrust sandbox: two waits on one page, behind one and behind two closings. The line stayed 5 to 11 seconds, went away with the closing, and came back at the second wait.
