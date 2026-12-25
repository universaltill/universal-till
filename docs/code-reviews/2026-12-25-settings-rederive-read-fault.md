# Settings re-derive on a read fault; start refusal on screen (2026-12-25)

Branch `fix/currency-rederive-read-fault`, a follow-up to the ISO currency
change (`docs/code-reviews/2026-12-25-any-iso-currency.md`), found in its
second money review.

## What changed

1. **A settings re-derive whose read fails changes nothing.**
   `newRederiveSettings` (`internal/pages/init.go`) used the unchecked
   `common.LoadState`, which answers every setting's default on a read error.
   The re-derive runs after a replica drift pull, a cloud `set_setting`
   directive and the main till's write-through endpoint. One failed read put
   the whole runtime state on defaults until the next healthy re-derive: an
   RWF till showed 1500 francs as "£15.00" and would store a typed 1500 as
   150000. This fault was on main before the currency change. It now uses
   `common.LoadStateChecked` and returns on an error, as
   `applyEngineConfig` (`internal/pages/engine_config.go`) already does.
   This also closes the two-fault path on a till that keeps earlier decimals.
2. **The start refusal waits longer and is shown on the till.**
   - The wait for the settings store at start is 40 tries of 250 ms, about
     10 s: twice the main database's own lock wait (`busy_timeout(5000)`,
     `internal/db/db.go`). It was 4 tries, 1 s.
   - `pages.CheckCurrencyDecimalsAtStart` runs in the app's boot loop
     (`internal/app/app.go`) right after the database opens. An error
     (`pages.ErrCurrencyDecimalsUnknown`, text prefix `currency decimals:`)
     is classified as the new `recovery.KindCurrencyDecimals` and goes to the
     existing boot-failure screen, with its own message
     (`recovery.currency_decimals_unknown`) and the screen's retry. Before, it
     was `log.Fatalf` in `pages.Init`: a log line and a dead till.
   - `pages.Init` keeps a `log.Fatalf` backstop for a caller that skipped the
     boot-loop check.

## Tests

- `TestRederiveSettings_ReadFaultChangesNothing` (red first: "a re-derive
  with failing reads changed the state").
- `TestCheckCurrencyDecimalsAtStart_WaitsThenRefuses`,
  `TestClassify_CurrencyDecimalsRefusal`,
  `TestRun_CurrencyDecimalsRefusalReachesTheBootFailureScreen` (these three
  failed to build before the code).

## Risks for the reviewer

- A re-derive that is skipped leaves a pulled setting unapplied in memory
  until the next pull, directive or save. That is the lesser fault: before,
  every setting was replaced by its default.
- The boot-failure screen's message is English only until translated.
- The boot-failure screen was not driven in a browser in this change.
- No personal data, payment call, sign-in or public page is touched.

## Not done here

- Currency symbols of the shop's own, three-decimal currencies, and the
  currency lists in the cloud and in my. (separate work).

Independent review: pending.
