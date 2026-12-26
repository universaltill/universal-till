# Android: a long first start and "Try again" (2026-12-26)

Branch `fix/8855-android-first-start`, ut-docs#8855.

## What was wrong

- `mobile.Start` gave the server 30 seconds from the moment it was launched.
  Database work after an update ran inside those 30 seconds, so a slow phone
  got "Failed to start …" although nothing was broken.
- `TillService` kept that error until the process died. Only the on-reader app
  could try again.
- A release build showed an empty page while it started.

## What changed

- `internal/app`: `WithBootProgress` reports when a start works on the
  database, and each migration (`db.Options.Progress`, also from the copy that
  ADR-0257 migrates).
- `mobile`: the limit does not run during database work and starts in full at
  its end. There is deliberately no upper limit on the database work itself:
  cancelling it would only make the next start do it again. This also applies
  on iOS, which shares the code.
- `mobile`: a failed start may take 10 s to end; then `Start` reports the
  error anyway. A new `Start` waits 10 s for the old one and is refused while
  it still runs, so two never work on the same data folder.
- Android: `StartGate` owns the start state (one start at a time, a new try
  drops the old error). The start screen shows a plain line and the step, or
  the failure with "Try again". Coming back to the app after a failed start
  tries again, as on iOS. The on-reader app uses the same screen, so
  `reader_start_failed` is gone.

## Known and left

- An in-process restart ("Restart now") that fails still leaves the Android
  service believing the server is up. It was so before and is not part of
  this card.
- iOS shows its existing start text, without the step.

## Tests

- `mobile/mobile_start_wait_test.go`. Before the change: "Start after a slow
  migration: mobile: server did not become ready within 15s"; "gave up after
  407.5855ms, want at least 1.1s"; "Start did not return".
- `internal/db` `TestMigrateOnCopy_ReportsProgress`,
  `StartGateTest` (JVM).

Independent review: pending.
