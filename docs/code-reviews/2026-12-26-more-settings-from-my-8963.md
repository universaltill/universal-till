# More till settings accepted from my.

- **Card:** ut-docs#8963 (epic ut-docs#8966), group 4: settings the till reports but my. could not change.
- **ADR:** ut-docs ADR-0295 (Proposed).
- **Independent review:** a417dd10f0d999d01 read the non-test code at 2c084da6489e814302499557a5cfee91dce1cf80 and approved it; no tests were run by the reviewer.

## What changed

- 23 registry keys are now remote-writable from till 0.47.0: what a receipt shows, end of day, start of the business
  day, ask who did it, cashiers add customers, delivery orders, old registers, voucher slip, backups, notification
  centre, currency display.
- `set_till_setting` may name one till (`device_id`). A shop-wide key is refused on an additional till
  (`till_settings.error.main_till_only`).
- A refusal carries a code (`till_settings.error.*`) that my. can translate.
- `eod_carry.go`: a schedule change that arrives after the new time has passed does not close the running day at once.
  Today keeps its old close (or gets none) and the new time counts from tomorrow.
- Unset entries report their default, so my. shows a value before the first change.

## Points for the reviewer

- `eodCarryFor`: the eight table cases, two changes on one day, and a trading day that ends after midnight.
- `carryEODChange` stores the carry before the setting and puts it back when the setting is not written.
- No path here deletes a sale, a report or an archive row. `backup.retention_days` removes old backup FILES after the
  next backup, never the newest; that rule is unchanged.
- Known limit: moving the close from 02:00 to 23:00 after today's close gives one longer period.

