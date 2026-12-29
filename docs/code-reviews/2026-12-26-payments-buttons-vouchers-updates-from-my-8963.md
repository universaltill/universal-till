# Payment settings, quick buttons, vouchers and updates from my.

- **Card:** ut-docs#8963 (epic ut-docs#8966), groups 3, 7 and 8. Also ut-docs#3318, #3384, #2945.
- **ADR:** ut-docs ADR-0295 (Proposed).
- **Independent review:** a417dd10f0d999d01 read the non-test code at 2c084da6489e814302499557a5cfee91dce1cf80 and approved it; no tests were run by the reviewer.

## What changed

- `set_payment_settings`: preferred method, tips and fee hints, all or nothing. Report `payment_settings`.
- `set_sell_screen`, `generate_missing_skus`: the store calls behind the Designer's and the catalogue's own buttons.
- `delete_modifier_group` with `only_unused`: refused while an item or category offers the group. Without the field
  nothing changes, so an older cloud behaves as before.
- `start_update` (one till, device-targeted): only asks. The scheduler installs, behind the same gate as every other
  update. The message names no version and no address.
- Report `vouchers`: last four characters, amounts and state of the newest 200. Never the whole number (it is money to
  whoever knows it), never the holder; a number shorter than eight characters shows nothing.

## Points for the reviewer

- `autoUpdateTick`: `updateAsked` skips the window and the on/off switch, never `tillRestartBlocker`, `Supported()` or
  the test-build check. It is spent before the attempt, so a failure does not loop. It does not use up the nightly slot.
- A press is kept in memory only; a restart before the install forgets it.
- Names on sale lines are NOT reported and cannot be set: a new flow of staff names waits for the legal read.
- `payment_settings`, `vouchers` and `low_stock` are sent only while the cloud asks for them (`askedSetupReports`).
