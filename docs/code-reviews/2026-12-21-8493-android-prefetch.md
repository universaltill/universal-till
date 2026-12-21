# Till auto-update: Android downloads early (ut-docs#8493, slice 4)

Status: not reviewed yet. Draft PR.

Scope: the Android scheduler step only. Nothing changes in the Kotlin shell,
the install tap, or any other platform.

What changed:
- Before, an Android till asked its shell for the update APK only inside the
  install window (default 03:00 plus the till's offset), only with no sale
  open, and spent the day's slot doing it. A till that was off, or had the app
  closed, for that half hour waited a day.
- Now `androidPrefetchTick` asks at any time of day, also during a sale. The
  shell downloads through Android's download manager and verifies the APK; it
  touches neither the basket nor the screen. Nothing is installed: a manager
  still taps once ("Update v… ready — tap to install").
- The shell is idempotent (a repeat request while a download runs, or after the
  APK is verified, changes nothing), so Go only decides how often to ask: once
  per version, and again after 30 minutes (`androidPrefetchRetry`) so a failed
  download is retried the same day instead of the next night.
- A shell that is not answering (the app is not in front) records nothing, so
  the request goes out as soon as one answers.
- The old gates stay: auto-update on, not a replica (it follows its main till),
  not a "dev" build, not a store build, a newer release (confirmed with a fresh
  check before asking).
- The install window setting no longer affects Android. The window tests that
  pinned "asks only inside the window" are replaced by tests for the new rules.

Look hard at:
- The retry: Go cannot see whether the download finished, so it asks again every
  30 minutes while the app is open. Confirm the shell really does nothing when
  the APK is already verified (`downloadAndInstallUpdate(prefetch = true)`,
  `savedDownloadOutcome`), including its HEAD request on each ask.
- Downloading during a sale on a low-end tablet (not tested on a device).

Checks (Ubuntu in WSL2): the Android and auto-update tests of `pages` pass;
guards docs-shots, i18n, i18n-meta, help topics, breadcrumbs, terms, drift,
compliance and fixed-dates pass. Not run: the Android build and any device
test, golangci-lint.
