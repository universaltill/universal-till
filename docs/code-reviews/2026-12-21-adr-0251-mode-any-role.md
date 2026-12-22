# Review: ADR-0251 till side, mode independent of role (dark) + Android pin once per kiosk entry, 2026-12-21

PR universal-till#3087, branch `feat/0251-mode-independent-of-role`. Cards: ut-docs#7999 (ADR-0251), #8002 (mode switch).
Rebuilt fresh on main from a local debug branch (not merged: debug-only, 13 conflicting files).

## What shipped
- Per-till switch `display.mode_any_role_enabled` (default off; only `1` turns it on; only `""`, `0`, `1` may be stored; read per call).
  With it on, `displayModeRoleRefusal` allows every role/mode at every door (device-profile handler, Settings upsert, cloud
  `set_setting`, kiosk PIN sign-in); no "Make this a satellite?" dialog; the role never changes. Off = the ut-docs#2781 /
  #4307 rules unchanged.
- Android: the kiosk entry (pin intent, ask-once, hand-off-once) is held per process in `KioskEntryState`, so a language
  change (Activity recreation) neither releases an accepted pin nor asks Android again. Only the current owner's real
  finish ends the entry.
- Help: `multitill`, `display`, `self-order`.

## Independent review (Fable, one round)
No BLOCKING. Five SHOULD-FIX, all fixed:

| # | Finding | Fix | Test |
|---|---|---|---|
| S1 | Comment, help and PR body said the cloud `set_setting` can flip the switch; ut-cloud sends `set_setting` to main tills only, so a joined till is switched at the till (Settings upsert). | Comment, help and PR body corrected; ut-docs#7357 commented (needs a targeted directive or the any-till list). | n/a (docs) |
| S2 | Writes not validated: `true`/`yes`/`on` would be stored and read as off. | Upsert and cloud `set_setting` refuse anything but `""`, `0`, `1`. | `TestUpsertModeAnyRole_OnlyZeroOrOneStored`, `TestCloudSetSettingModeAnyRole_OnlyZeroOrOneStored` (red 2/2, then green) |
| S3 | Help said "manager PIN to leave"; with the switch on any staff PIN takes a satellite back to Register. self-order topic had no pointer. | Help says a staff PIN; self-order steps point at the off-by-default change. The existing manager-PIN gap on main tills vs ADR-0251 section 2 filed as ut-docs#8613. | n/a (docs) |
| S4 | A late `onDestroy` of an older Activity could end the newer instance's kiosk entry and unpin a live kiosk. | `KioskEntryState` records the owning Activity in `onCreate`; only the current owner's real finish ends the entry. | `aLateDestroyOfTheOldInstanceDoesNotEndTheNewEntry` (red 1 failure with the owner check absent, then green) |
| S5 | Switch-on behaviour untested at three doors. | Tests added. | `TestKioskPINLogin_SwitchOnSatelliteCashierExitsToRegister`, `TestCloudSetSettingDisplayMode_SwitchOnAnyRoleAnyMode`, `TestUpsertDisplayMode_SwitchOnAnyRoleAnyMode` (red 3/3 with the switch read forced off, then green) |

NITs fixed: stale `auth_page.go` comments now say they apply while the switch is off; the Android test comment now states
recreate() gives isFinishing=false / isChangingConfigurations=true, with that case and the finishing+changing case both
tested. Follow-up filed: the cloud check-in reports a till in kiosk mode as role `kiosk` (ADR-0251 section 7), ut-docs#8614.

## Tests
- Go: 3 tests in the first round (red 3/3 with the switch read set aside, green 3/3), 5 more in the fix round (above).
- Android JVM: `KioskEntryStateTest` 5 tests + `KioskPinLogicTest`, 18 green; full `testArm64DebugUnitTest` green.

## Security / exposure
The switch only relaxes which mode a till may take; kiosk entry still needs the kiosk user's PIN or a manager on Device
profile, and the self-order isolation (ADR-0020) is untouched. Nothing new is exposed off the till. No secrets.
