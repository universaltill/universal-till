# Currency decimals after a restore in the phone app (ut-docs#8878)

## Problem

The decimals a shop uses for its currency are decided once and stored
(`store.currency_decimals_in_force`). The decision is also kept in memory, so
a settings fault while the till runs never changes it. The phone app restarts
the till inside the same process. After a restore, the decision made for the
replaced database was still in memory. It won over the sales in the restored
database and was stored there: "RWF:0" over sales written in hundredths.

Affected: v0.45.1 to v0.46.2, only where the till restarts in its own process,
and only for a currency whose decimals differ from what older builds used. A
desktop till starts a new process.

## Change

- `CheckCurrencyDecimalsAtStart` forgets the decision in memory before it reads
  the database. Nothing is served at that point. While the till runs the rule
  is unchanged: a fault keeps the decision in force.
- A database that already holds the wrong decision is reported, not repaired.
  The sign is a finished sale in that currency from before 2026-12-25 UTC, when
  no build with the stored decision existed, together with a decision for the
  new decimals. The sales since the restore follow the new decimals, so neither
  reading is right for all amounts.

## Limits

- A shop that stayed on an older build after 2026-12-25 and has no sale from
  before that day is not detected.
- A shop that kept two decimals, changed to another currency and then back is
  reported too. That is correct: its older amounts do show wrong.
- A sale made by a newer build on a device whose clock was before 2026-12-25
  gives a false report, at every start.
- After a change of currency the report stays open until the next start.
- There is no button that corrects the amounts (ut-docs#8934). Restoring the old backup again
  with this version reads it correctly, but the sales made since are not in it.

## Tests

Failed before the fix, pass with it:

- `TestProcrestart_RestoredBackupDecidesItsOwnCurrencyDecimals` (mobile): a real
  restore and restart inside one process;
- `TestCheckCurrencyDecimalsAtStart_ForgetsTheEarlierDatabase`;
- `TestCheckCurrencyDecimalsAtStart_FaultIsRefusedAfterAnEarlierDatabase`;
- `TestCheckCurrencyDecimalsAtStart_ReportsAStoredDecisionThatContradictsOldSales`;
- `TestHasSalesInCurrencyBefore`.

Not tried on a real phone.

## Review

First round on `bf8242a7ccb4b0b856139900e5405cabb7900162`: the decimals fix is
right, two medium findings in the report. Both fixed, tests first:

- the back office told the owner that nothing had to be done: the problem now
  has its own reason and next step;
- sales whose currency was stored as typed ("rwf", " RWF ") were not found: the
  comparison now ignores case and spaces.

Two low findings are listed under Limits.

Second round on `d80debb0e2da6fbeb3699b4693072448ae54fb9f`: both repairs right,
two more findings, both fixed:

- the owner's text said "a hundred times too large". For the currencies that
  went from two decimals to three (BHD, JOD, KWD, LYD, OMR, TND) older amounts
  show ten times too small. The texts now cover both, and the start test has a
  KWD case;
- the recorded checksum of `currency_decimals_in_force.go` in the help picture
  list was old. No picture changes: none is made with an affected currency.
