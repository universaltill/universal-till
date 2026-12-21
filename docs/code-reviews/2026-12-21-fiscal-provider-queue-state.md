# Review: fiscal provider queue state (core), 2026-12-21

Epic ut-docs#7812, ut-docs#7924. Contract: ut-docs `reference/contracts/fiscal-sign-ask.md` 1.19.0.
Source: an unreviewed local wip from 2026-12-06 (two commits), brought onto main as a diff, not
merged, because its own review file held a local machine path. A 2026-12-06 review of that wip
(not committed) found and fixed: the `initial_operation_sent` state wrongly showed the warning,
and hostile reasons; both are covered by tests here.

## What ships
- `fiscal.provider.status.ask` answer: optional `queue_state` (`out_of_service` |
  `initial_operation_sent` | `ready`) and `queue_reason` (`[a-z0-9_]`, at most 40 bytes), cleaned
  on read and kept in the last-test record. Absent or unknown means the old behaviour.
- Connect page, passed test only: a "Signing queue" line; `out_of_service` reads "Signing service
  reachable, but the queue is not started" (never "accepted"), with the add-on's reason code
  verbatim in small text. `initial_operation_sent` is neutral, `ready` a tick.
- Flag off or a market without provider choice: "Not available on this till" instead of a bare
  not-found (#7924). The menu entry itself is the Fiscal / TSE tile already on main.
- Dropped from the wip: CashBox wording (on main via #2999), the Settings link (menu tile exists),
  the start-receipt "variant" texts (the plugin kept one start receipt).

## Independent review (Fable, 2026-12-21)
| # | Finding | Outcome |
|---|---|---|
| 1 | Docs branch HEAD still the wip text | Fixed: contract committed with the corrected text |
| 2 | Plugin leaves `queue_state` unset when the start receipt fails with HTTP/transport errors | Plugin side, filed as ut-docs#8606; contract changelog and help no longer claim this case |
| 3 | Core held a list of one vendor's reason codes and texts | Fixed: no list; the code is shown verbatim |
| 4 | Reason list did not match the plugin | Moot after 3 |
| 5 | Help said the reason is shown in words, start receipt always the cause | Fixed |
| 6 | Contradictory texts; one step still said "account id" | Fixed (reason texts gone; step says CashBox id) |
| 7 | Contract vs till: line only on a passed test; example lacks fields | Fixed in the contract |
| 10 | Escape test proved only the drop | Renamed and asserts neither form nor the reason label reaches the page |
| 12 | `role="alert"` inside a polite live region | Removed |
| 13, 14 | Meta descriptions copied; unavailable message wrong when the switch is off | Fixed |
| 8, 9, 15 | Plugin README and comments | Fixed in ut-plugin-tax-de |

## Security
Plugin strings are never rendered raw: state compared to constants, reason charset-limited then
auto-escaped by html/template. No secret in the new fields. Shown only on the owner's connect page.

## Tests
- Red (implementation files set back to main, new tests kept): `go test ./internal/pages -run
  "Queue|Unavailable|InitialOperation|ReasonCode|CashBoxId"` fails to build (QueueState,
  QueueReason undefined).
- Green: the same run passes; 73 tests in that selection, 0 failed; then the full gate.
