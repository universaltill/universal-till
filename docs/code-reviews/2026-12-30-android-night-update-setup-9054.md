# Review: Android night update step and kiosk start page (ut-docs#9054)

Independent review; the reviewer did not write the code. No blocker found in the code.

## Checked

- **Never in the way.** The step is one screen of the setup with "Later", also offline. Without the Android app, in the store build, on Android 11 or older and when nothing is missing, it is skipped. The notice sits in the page, is not a dialog, and shows only to a manager, never on the sale screen and not while a sale, order or payment is open. The kiosk pages have no place for it.
- **The install checks are the same.** Before a night install the Android app itself asks Android again for both permissions and checks the file and its signer. What the page believes only changes words and buttons.
- **The bridge.** `openAppInfo()` takes no argument and opens only this app's own page (or the app list). Like the two older buttons it ends screen pinning first; it gives a page nothing that `exitLockdown()` did not already give.
- **Additional tills do not need it.** With a main till set, the scheduler goes to the follow rule and returns before the Android night install. That rule needs an install that can replace itself, which Android is not. Joining a main till starts on the first setup screen, before this step.
- **Restart and return.** The step comes before anything is typed, so a restart by Android loses nothing. "Later" and finishing the setup are remembered on this till only. A till updated from 0.49.0 has no such mark and is asked once.

## Fixed in this review

- The help said to tap "The switch is grey?" after coming back. The steps are already open then, and the tap closed them.
- Added a browser test at 360 px, left to right and right to left, with words as long as German ones.
- The new setup browser test was missing from the exemption list of `guard-e2e-fixtures-import.sh`, so the CI `build` job would have failed. It drives the till that is never set up, like the keyboard test already on the list.

## Open

- The manual picture `self-order.png` (ar, en, fa, tr) shows the kiosk start page, and its spacing changed. It must be taken again with `make docs-shots`. Until then `guard-docs-shots.sh` fails, on purpose: the hashes were not refreshed by hand.
- The words Android shows ("App was denied access", "Allow restricted settings") come from the card's trial on an Android 16 tablet. This review did not use a tablet.
- The night install from 0.49.0 to 0.49.1 with no tap still has to be proven on a tablet.
