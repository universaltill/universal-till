# Sync now inside the 5 s floor (ut-docs#6977, review minor 3 of S1)

A manager's **Sync now** pressed within 5 s of another kicked check-in (a
press right after the last answer, a second tab, or Settings → Subscription
**Check now**, which share the floor) returned the unchanged chip at once
with no line, so the button looked dead.

## Change
- `internal/pages/cloud_sync_chip.go`: `checkinThrottled` now goes through
  `cloudSyncRideInFlight`. If `registration.last_checkin_at` is under a
  minute old, it adds no line, because the chip already says "Synced just
  now". Otherwise it waits for the check-in already kicked, bounded by
  `refreshEntitlementWait` (8 s):
  - answered → `HX-Trigger: ut-cloud-synced`, no line;
  - timeout → "Still trying — sales keep working offline".
  It sends no second kick, opens no modal and never blocks a sale.
- `internal/pages/subscription_ui.go`: the poll loop moves out of
  `operatorCheckinAndWait` into `waitCheckinChange` (behaviour-preserving
  refactor, now shared).
- Tests (`cloud_sync_chip_test.go`): the throttled press after an answer
  gives "Synced just now" with no line.
  `TestCloudSyncNow_ThrottledPressWaitsForInFlightCheckin` checks the
  trigger with no line, and `TestCloudSyncNow_ThrottledPressNoAnswerSaysStillTrying`
  checks the bounded wait and "Still trying". Both new tests failed with
  the new branch disabled and pass with it.
- No new strings. `status.cloud_sync.still_trying` is reused.

## Review (independent, Sonnet; author Opus)
Round 1, first take ("Syncing…" line): **should-fix, fixed.** "Syncing…" was
false in the most likely throttled case. A press right after an answered
sync, or after Check now, has nothing running, so the line stayed false
for up to 30 s, until the poll. The rework above replaces it. The help
sentence that said "Syncing…" was dropped. The existing help ("the time
updates within a few seconds") stays accurate. The meta description
reverted.
Round 2 (the fix only): approve.
- Minor, fixed: a failed settings read logs a warning, as in
  `operatorCheckinAndWait`.
- Minor, accepted: with a periodic check-in under 1 min old and a kick in
  flight, the press shows the chip unchanged, which reads "Synced just now"
  and is true. Rare and not misleading.
- Nice-to-have tests, not added: ctx cancel, an unparseable stamp and a
  settings read error.

## Tester (independent, Sonnet)
- Four mutants, all killed: shortcut removed, trigger dropped, timeout line
  emptied, compare inverted.
- `-race -count=3` on the CloudSync/CheckNow/Subscription/Checkin tests
  passes, and the full `go test ./internal/pages/...` passes (621 s).
- gofmt, build, vet and golangci-lint are clean (0 issues).
- guard-i18n, -i18n-meta, -help-topics, -help-drift, -no-showmodal,
  -no-native-confirm and -fixed-dates pass.
- docs-shots: the guard flagged the help-markdown change. The sentence was
  dropped, and the guard now passes. The surface record needed no refresh
  because the throttled path is not screenshotted.
- Offline-first: the wait is bounded by 8 s, and only an htmx status-chip
  request waits.
- Not driven against a real cloud: the chip needs an enrolled, paid main
  till. Unit level only, through the real mux.

Pre-flight: help n/a (existing `web/help/en/claim.md` text still accurate);
docs-shots n/a (no rendered change, guard green); en.json/meta n/a (no new
key, meta unchanged vs main); reference/README n/a.

Verdict: approve.
