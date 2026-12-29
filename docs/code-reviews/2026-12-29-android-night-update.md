# Android: "Update and close" and updates at night

Branch `feat/android-update-and-close`. Written by Codex (GPT) and Claude; reviewed by a second Codex run (read only) and by Claude.

- Power panel: "Update and close" on Android uses the existing installer flow and the manager PIN. A till looks for a new version every hour.
- Night install (Android 12+, sideload build): the APK passes the same check as before a manager's tap, its SHA-256 is compared again while it is copied into the install session, and the session is committed only in the till's update window, after the shared idle check, at most once per night. A request for a tap is never shown at night: the session is dropped and the file stays for the manager.
- It runs only when Android lets the app open itself again ("Display over other apps", or device owner). Otherwise a shop could find a closed till in the morning.
- Settings shows which permission is missing.

Review finding: after a failed try the till waits for the next night. Kept on purpose: one try per night, so a bad download cannot loop.

Driven on an Android 16 emulator with a test signer and a local download server: allowed with the screen off (installed, open again one second later); not allowed (nothing installed); allowed later the same night (installed).

Not covered: additional Android tills still do not install by themselves; an open sale at that moment is covered by Go tests only.
