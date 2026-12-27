# The day closing goes on in the background, and cash movements are asked for again (ut-docs#9002)

- Independent review: pending.
- Base: `e8fe444477d2fd61a70a9e48a07f5127cdbfe362` (joined branch of 0.47.0). For 0.48.0.
- Rests on ADR-0056 amendment 2 of 2026-12-27, which is **Proposed**. Until it is accepted the German plugin answers the asking in the sandbox only.

## What was wrong

- A day closing took the signing service 8.5 to 16 seconds. The till stopped waiting after 10, so two of three closings on 27 December showed as open until the repeat 15 minutes later.
- A cash movement was sent once. When its answer got lost, nobody asked for it. On Android the closing holds the one plugin call for such records, so a movement made meanwhile could run out of time before it was sent.

## What changed

- The closing is sent after the report, in the background, with up to 45 seconds. The page shows how it stands and refreshes itself: `GET /api/reports/eod/closing`. The answer says only open or confirmed.
- Closings and cash movements go out one after the other, in the order they happened. The time limit of a movement starts when it is its turn.
- A movement is saved before it is sent. Without an answer the till asks for the stored one (`cash_movement_ask`, contract 1.30.0) after 2 minutes, then every 15. The request has the first id, time and amount. The movement itself is never sent again, also not after a restart.
- "Not found" is believed once the movement is 10 minutes old. Then the audit log gets `fiscal_cash_movement_missing`, and nobody asks any more.
- A plugin that does not know the new kind sends nothing.

## Limits

- A movement that never reached the service stays missing in its export.
- The till waits up to 10 seconds for a movement before the page goes on, as before. This is so that a till that is switched off next has usually sent it.
- Cash moved during the closing counts for the next closing at the service. The help says so.

## Tests

- `internal/pages/fiscal_record_wait_test.go`, written before the code; `internal/plugins` deadline test.
- The log buffer of a test helper was not safe for two goroutines; it is now.
- Sandbox, 27 December, plugin 0.21.0: three closings took 9 to 16 seconds and were recorded at the first try. Cash taken out while a closing was on its way was recorded right after it (6.5 seconds). A movement whose answer was missing got the first answer (one row in the export), and one that was never sent was written down as missing. The two open movements were put into the till's list by hand. Not run on Android.
