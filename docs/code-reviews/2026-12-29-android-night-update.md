# Android: "Update and close" and updates at night

Branch `feat/android-update-and-close`. Written by Codex (GPT) and Claude; reviewed by a second Codex run (read only) and by Claude.

- Power panel: "Update and close" on Android uses the existing installer flow and the manager PIN. A till looks for a new version every hour.
- Night install (Android 12+, sideload build): the APK passes the same check as before a manager's tap, its SHA-256 is compared again while it is copied into the install session, and the session is committed only in the till's update window, after the shared idle check, at most once per night. A request for a tap is never shown at night: the session is dropped and the file stays for the manager.
- It runs only when Android lets the app open itself again ("Display over other apps", or device owner). Otherwise a shop could find a closed till in the morning.
- Settings shows which permission is missing.

Review finding: after a failed try the till waits for the next night. Kept on purpose: one try per night, so a bad download cannot loop.

Driven on an Android 16 emulator with a test signer and a local download server: allowed with the screen off (installed, open again one second later); not allowed (nothing installed); allowed later the same night (installed).

Not covered: additional Android tills still do not install by themselves; an open sale at that moment is covered by Go tests only.

## Addendum: shipped manifests and the setup page

- `android/app/golden/{arm64,armv7,universal}Debug-manifest.txt` change on purpose: the sideload builds gain the two receivers and the permissions `UPDATE_PACKAGES_WITHOUT_USER_ACTION` (night install) and `SYSTEM_ALERT_WINDOW` (reopen after it, granted by a person). The Play build's list is unchanged.
- The first-boot setup page on Android now has an install button. It uses the native installer without a PIN, because no manager exists yet; tried on a real tablet (test build 0.47.3 to 0.47.4). Reviewed by a separate Codex run on 2026-12-29 (below).

## Independent review of the whole change (2026-12-29)
One finding, fixed: the night tick could install an APK fetched earlier although the fresh check already knew a newer release,
and spend the day's slot on it. The till now tells Android the newest version; an older downloaded APK is not installed, the slot stays free
and the newer one is fetched. A version that cannot be read behaves as before.
Tests: `TestAndroidNightInstallTick_FreshNewerReleaseLeavesSlotFree`, `readyVersionMustBeAtLeastRequestedRelease`.

## On a real tablet with nobody touching it
Google Play Protect may show its own window during an install. In the unattended test (screen off, app locked) it opened, closed by itself
after one second, and the app was installed and open again 80 seconds later. Of three unattended tests one took an hour and
one failed at Android's own verification and left the old version working.

The fix itself was written by Codex and read by Claude.
