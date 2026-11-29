# Review: Android tablet as main till (LAN switch, keep-awake) + vendor-neutral TSE device driver (ut-docs#7327)

Target file: `docs/code-reviews/2026-11-29-android-lan-main-7327.md`.

Reviewer: Fable 5.2, the one combined Reviewer for streams A to E, independent of the five Dev agents and of
the Tester (running in parallel). Scope: `git diff origin/main` plus untracked files on
`feat/7327-android-lan-main` (61 tracked files, +6143/-87, plus `internal/lanandroid`, `internal/tseshell`,
`internal/pages/lan_access_tablet*.go`, the new Kotlin files and `android/app/src/debug/`). Read against
ADR-0228 (Decisions 1 to 7) and ADR-0229 (Decisions 1 to 6) including their Review sections, and the dev
notes A to E. Nothing was changed in the tree by this review; findings below are for the Dev to fix.

Pre-flight: till user-visible behaviour: help topic `web/help/en/multitill.md` updated, `make docs-shots`
NOT regenerated (finding N11), `android/README.md` updated but two older passages are now stale (N4), root
`README.md` n/a (no platform claim changed). New `en.json` keys: `en.meta.json` updated (40 keys, English
only). ADRs: 0228/0229 are in ut-docs PR #7344, n/a here. No migration, no plan/price, no plugin type.
Review record: this file. Follow-up cards: listed under "Deferred".

Run by the reviewer: `gofmt -l` clean on the touched packages; `go vet` on `lanandroid`, `lanaccess`,
`tseshell`, `fiscal/tse`, `mobile` and, with `-tags 'tsecryptovision tsesim'`, on `fiscal/tse/...` and
`tseshell`; guards `guard-compliance-claims`, `guard-i18n`, `guard-i18n-meta`, `guard-no-showmodal`,
`guard-no-native-confirm`, `guard-data-access`, `guard-tse-driver-tags`, `guard-core-neutral`,
`guard-help-topics`, `guard-rtl-logical-css`, `guard-fixed-dates`, `guard-gobind-skip`: all green.
`go build -tags 'release tsesim tsecryptovision' ./internal/fiscal/tse/...` fails to compile as intended.
Not run (Tester's job, and to stay off the tablet): the full Go suite, Gradle, e2e, any device run.

## Verdict

Changes requested. The bind + gate design holds: no path was found by which an unpaired or public peer gets
a byte while the switch is OFF, and the flip is fail-closed in both write orders. Eight findings should be
fixed (or explicitly accepted by the owner) before merge; I1 and I2 touch the security and availability
promises of ADR-0228 directly. The TSE code is dark and unwired, so I5 to I7 do not block shipping but must
not be carried into the wiring card unfixed.

## Findings: important

1. **I1, open: the one-time migration is keyed on the database, so a restored backup can turn an OFF tablet
   ON.** `internal/pages/lan_access_tablet.go:105-108` runs `lanAndroidMigrate` whenever
   `lan.access.migrated` is empty, and `:125-131` turns ON when there is no `sync.primary_url` and at least
   one till row. Scenario: a tablet on the new build is OFF (fresh, or the owner switched it off). Someone
   restores a backup taken on the old build (no `lan.access.migrated` row) from a main with paired tills. The
   restart after the restore sees "not migrated", writes database `on` AND the marker, and rebinds
   `0.0.0.0`. ADR-0228 Decision 2 promises "a restore never opens a tablet that was OFF"; the marker only
   protects against a restored `on`, not against a restored "never migrated". Same path on a read error:
   `done, _, _ := d.Settings.Get(...)` at `:105` drops the error, so a failed read of the flag also re-runs
   the migration (and `SyncPrimaryURL` returning "" on a read error makes a joined till look like a main).
   Fix direction: record "migrated" on the device as well (a second marker file in the data dir, written
   before the decision is applied), treat a read error as "do nothing, stay as the marker/db reconcile
   decides", and add a test "old backup restored onto a migrated OFF tablet stays OFF".
2. **I2, open (by reading, not reproduced): a restart requested during startup can be dropped, and it stops
   hardware plugins first.** `lanAndroidStartup`/`lanAndroidMigrate` call `lanRestart()` from
   `registerLANAccess`, i.e. inside `pages.Init`, before the server is ready (`lan_access_tablet.go:117-119`,
   `:142-144`). `procrestart` fires 1.5 s later and calls `mobile.restartInProcess`, which returns "restart
   requested but the till server is not running" when `inst == nil` (`mobile/mobile.go:415-419`); `inst` is
   only set after `waitUntilReady` returns (`mobile.go:283-285`). On a cold tablet where the rest of startup
   takes longer than 1.5 s (the 30 s ready budget exists because it does), the restart is logged as failed
   and never retried. Consequences: (a) the upgrade migration of the pilot main writes ON but stays bound to
   loopback until the app is next relaunched: the exact P1 the migration exists to avoid, while the keep-awake
   card and locks say ON; (b) a marker/database disagreement stays bound on `0.0.0.0` (the gate is closed, so
   not an exposure); (c) `procrestart`'s `beforeRestart` hook has already stopped the hardware plugins with no
   compensating restart. The unit tests swap `lanRestart` for a seam, so nothing covers the real path. Fix
   direction: do not use the delayed restart from startup; either decide the bind before the server starts
   (run the migration/reconcile against the opened database before `server.Start` and return a "rebind"
   result that `mobile.start` loops on), or have `restartInProcess` wait for an in-flight start.
3. **I3, open, owner decision needed: the shared `mobile` package applies all of this to iOS.**
   `mobile/mobile.go:260` sets `lanandroid.SetEnabled(true)` for every gomobile build. An iOS main gets the
   default-OFF bind, the migration and its restart on upgrade, copy that says "this tablet" and a help topic
   titled "Using an Android tablet as the main till". ADR-0228 decides this for Android only. In addition the
   keep-awake card is rendered whenever the switch is ON (`lan_access_tablet.go:332`, `:343-371`): on iOS no
   shell is registered, so it shows a permanent `role=alert` "Cannot check battery settings on this tablet"
   and an "Open battery settings" button that always fails. Fix direction: render the card only when a shell
   is registered (add `lanandroid.HasKeepAwake()`), and either scope the rules with a platform flag passed by
   the shell or record the iOS behaviour change in the ADR and the iOS release notes.
4. **I4, open, needs the device: the MulticastLock is now held only while the switch is ON.** Before this
   branch `TillService` took it in `onCreate` for every Android till; now `KeepAwakeController.setLanMode`
   (`SleepProtection.kt:117-127`) releases it when OFF. An Android till that is a satellite or an additional
   till is OFF by design, and it is the one that browses mDNS to find its main (first pairing by discovery,
   and re-finding a main whose address changed). On Wi-Fi drivers that filter multicast it will no longer
   receive the answers. ADR-0228 Decision 4 lists the lock as "existing"; "locks are released when OFF" was
   written about the wake and Wi-Fi locks. Fix direction: keep the multicast lock held while the service runs
   (as before), or hold it while a discovery browse is running; add it to the Tester's device list (Android
   satellite finds a Pi main by discovery with the switch OFF).
5. **I5, open: "the simulator can never run in a release build" is not enforced by anything a release build
   does.** `tse.ReleaseBuild` (`internal/fiscal/tse/build_release.go`) and both `release_guard.go` files key
   on a `release` build tag. No build definition sets it: `.goreleaser.yaml:50` and
   `.github/workflows/release.yml:177` build with `-tags desktop` only, and the gomobile AAR sets none. So in
   every shipped binary `ReleaseBuild` is false and the compile guard never triggers. What actually keeps the
   simulator out is that nobody passes `tsesim`; the guard that checks that
   (`scripts/ci/guard-tse-driver-tags.sh`) is not wired into `ci.yml`, and it skips any workflow line that
   contains `go test`, including `go test ... && go build -tags tsesim`. The German-live half is
   `RefuseSimulator(o.Live)` (`guard.go:9`, `sim/card.go:120`): the caller supplies `Live`; nothing reads
   `fiscal.system_of_record`. Fix direction: wire the guard and its `_test.sh` into `ci.yml` in this PR; make
   the guard also fail if no release build definition sets `release` (or drop the tag and invert it: the
   simulator compiles only with an explicit dev tag AND refuses unless a test binary or `UT_DEV` build stamp
   is present); make `sim.New` take the live check as a required function, not a bool default-false.
6. **I6, open, reproduced: `tse.Secret` prints its bytes when it sits in an unexported field.**
   `secret.go:8-12` claims no verb can format the value. `fmt` cannot call `Format`/`String` through an
   unexported field, so it prints the raw `[]byte`. Probe (overlay test, not in the tree):
   `fmt.Sprintf("%v", NewTimeSync(nil, TimeSyncOptions{TimeAdminPIN: SecretFromString("12345678")}))` gives
   `&{<nil> {{[49 50 51 52 53 54 55 56]} ...`; `TimeSync.opt` (`timesync.go:33`) is exactly that shape, and
   any struct that keeps a `Secret` or a `TimeSyncOptions` in a lower-case field has it. One
   `log.Printf("%+v", ts)` writes the time-admin PIN to the log. Fix direction: hold the bytes behind a
   pointer to an unexported type whose own `Format` is reached (`type Secret struct{ p *secretBox }` prints an
   address, not the bytes), add the unexported-field case to `TestSecret_NeverFormatsOrLogsValue`, and give
   `TimeSync` a `String()`.
7. **I7, open (by reading): `TimeSync` reads device sleep as a clock jump and then never recovers.**
   `timesync.go:117-121` compares wall-clock delta with monotonic delta. Go's monotonic clock stops while the
   device is suspended (Linux/Android `CLOCK_MONOTONIC`, macOS likewise). After a tablet dozes or a laptop
   lid is closed for more than 10 minutes, `wall - mono > MaxForward`, `SyncNow` returns
   `KindClockImplausible` (a hard-gate state), `s.last` is not advanced, and every later tick fails the same
   way until the process restarts. Fix direction: on a forward gap, re-base instead of refusing when the wall
   time is still after the last signed time, or compare against a suspend-aware source; add a test with an
   injected clock.
8. **I8, open: the keep-awake bridge outlives the service, so locks can be taken on a destroyed service.**
   `TillService.onDestroy` releases the locks but never calls `Mobile.setKeepAwakeBridge(null)`
   (`TillService.kt:192-196`), and the start thread calls `setLanMode(Mobile.lanServerOn())` after
   `Mobile.start` returns (`:148`), which can take up to 30 s. Scenario: the service is destroyed while the
   start thread is still waiting; the thread (or a Go `SyncLanMode` during the teardown) then acquires the
   wake and Wi-Fi locks on the dead service's controller, and nothing releases them until the process dies.
   The Go global also pins the destroyed `Service`. Fix direction: clear the bridge first in `onDestroy`, and
   make `KeepAwakeController` refuse `setLanMode(true)` after `releaseAll()`.

## Findings: nit

- **N1.** `lanAndroidApply` bumps `lanPolicyGen` before the writes (`lan_access_tablet.go:151`). An `Accept`
  between the bump and the marker removal re-caches `true` for up to 2 s when turning OFF. The restart
  follows within 1.5 s, so this is a window, not a hole; bump after the writes too.
- **N2.** The close-to-open gap is remembered per `Driver` value (`cryptovision/driver.go:214-220`), not per
  card path, and the `WriteBlock` failure path (`:231-235`) closes the file without setting `closedAt`. A new
  `Driver` for the same card (for example after the in-process restart a LAN flip causes) opens with no gap,
  which the vendor says can block the card. Keep `closedAt` next to `owners`.
- **N3.** `WithAuth` (`auth.go:15`) holds nothing across login, call and logout. Two concurrent operations
  for the same user log each other out mid-call (fails closed, but as a spurious auth error), and `TimeSync.Run`
  plus a manual `SyncNow` can interleave. Serialise per device and user.
- **N4. Comments and docs that are now wrong.** `internal/lanaccess/lanaccess.go:1-15` (header: an allowed
  peer reaches "the normal routes ... on a Pi or Android main till"; says nothing of the Android policy);
  `mobile/mobile.go:11-12`, `:138-142` (Start doc: "binds every interface"), `:319` (`bindMovedError`:
  "other than 0.0.0.0"), `:806-818` and `:855-859`; `android/README.md:25-26` (binds all interfaces) and
  `:84`, `:477` (`com.universaltill.pos/...` commands no longer match a debug build, now
  `com.universaltill.pos.sbs`).
- **N5.** `TillService.sleepProtection()` sets `screenStaysOn = keepAwake.lanModeOn`: the screen row is
  asserted, not measured, so "Protected from sleep" can show while the till window is not in front. After a
  flip to OFF, `FLAG_KEEP_SCREEN_ON` stays set until the next resume (no timer is posted for "never",
  `MainActivity.kt:1078-1090`).
- **N6.** ADR-0228 Decision 4 says the notification text changes while the tablet serves other tills; it
  still shows `notification_running`. The `specialUse` subtype text is unchanged too (open item O-11, must
  be done before a Play build ships ON).
- **N7. Wording.** `settings.lan.android.status_off` "This tablet talks to nothing else on the network" is
  not true (cloud, printers, card readers); the help topic's "answers nothing" is the accurate phrase.
  `off_confirm_body` and `migrated_on` read "1 paired tills" / "1 other tills" for a count of one. The
  `migrated_off` notice ("no longer accepts other tills") is shown to a brand-new install. No forbidden
  compliance wording found in `en.json`, the help topic, the Kotlin README section or the TSE packages
  (`guard-compliance-claims` green; simulator outputs are marked `NOT SIGNED BY A REAL TSE`).
- **N8.** The new `check-aab.sh` permission check has no case in `check-aab_test.sh`.
- **N9.** The private-source rule admits any RFC 1918 source. Mobile carriers that hand out `10/8`
  addresses and VPN peers pass it. This is the ADR's stated residual for hotspot clients; say it for carrier
  NAT too in the ADR's threat table.
- **N10.** `TestLANAccess_CloudDirectiveCannotWriteTheLANKey` calls `rejectRemoteLANAccessWrite` directly.
  Deleting the three lines in `cloudsync_wire.go:1297-1299` leaves it green. Drive the `SetSetting` hook from
  `buildCloudHooks`.
- **N11.** `make docs-shots` not regenerated for the new help section (#324).

## Checked, no finding

- **Gate order.** `lanaccess.Wrap` sits under the TLS listener (`server.go:306-310`), so a refused peer never
  reaches the handshake. On Android the desktop policy and the pairing window are not consulted;
  `SetPolicy(nil)` is installed as well.
- **Private-source rule.** IPv6 and unparseable peers are refused; an IPv4-mapped IPv6 public address maps to
  its IPv4 form and is refused; zone suffixes are stripped; `100.64/10` is refused. The bind is
  `0.0.0.0` (IPv4 only). No code path in the change trusts `X-Forwarded-For` or `X-Real-IP`: `sourceOf` and
  the gate read the socket address only.
- **Marker and database.** ON writes database then marker, OFF removes marker then database; a crash between
  the two is OFF in both orders. Marker read: `Lstat` regular file, exact content, any error is OFF. Stored
  `auto`, missing, junk and read errors are OFF on Android. `SetMarker` creates the directory first and uses
  `paths.DataDir()`, never a cwd-relative path.
- **No key, no LAN peers.** The policy needs `lantls.Serving() != nil`. Plain-HTTP `pair-request` from a
  non-loopback source is refused before anything is stored.
- **Remote writes.** `set_setting` refuses the `lan.access` prefix first in the hook; `lan.access` is not in
  `allowedRemoteTillSettingKeys`; `PerTillSettingPrefixes` already excludes the prefix from till-to-till
  sync, which covers `.migrated` and `.notice`.
- **Handlers.** Flip, notice-dismiss and battery-settings need `sync_management` (403 otherwise) and sit
  outside the ADR-0157 LAN surface; the session cookie is `SameSite=Lax`, the same posture as the existing
  desktop control. A cashier gets the read-only row and no buttons. The confirmation is in-page
  (`role=dialog`, no `showModal`, no `window.confirm`); `hx-vals` only ever carries `on` or `off`. All text
  goes through `httpx.T` and `html.EscapeString`.
- **Repo rules.** No raw SQL outside `internal/data`; no migration; new keys have metadata; English only.
- **TSE driver.** One mutex per driver, one owner per card path per process; fail-closed kinds mark the
  driver broken until `Open`; PIN/PUK lengths checked before the wire; `WithAuth` never retries a login and
  logs out on every path; error `Detail` strings carry no secret. `tse` and `conformance` have no vendor
  code and build untagged; `tseshell` and `mobile` do not import the tagged packages.
- **Kotlin.** Receivers use `RECEIVER_NOT_EXPORTED` (system broadcasts still arrive); `TseShell.ENABLED` is
  a `const false` and nothing is registered while it is; no storage or USB permission added; the Play
  manifest removes `REQUEST_IGNORE_BATTERY_OPTIMIZATIONS`. Lock acquire and release are synchronised and
  tolerate a denied lock.
- **Licence.** The vendor MIT notice is in the three `fileio_*.go` files and in `THIRD-PARTY-NOTICES.md`,
  which also states that nothing ships before the O-5 review.

## TDD claims re-verified (sampled)

Method: the source hunk was reverted in a throwaway copy under `temp/android-main-till/rev-scratch/` and
compiled in with `go test -overlay`; the worktree was never edited.

| Test | Reverted hunk | Result |
|---|---|---|
| `TestPrivateSource` | `PrivateSource` accepts any parseable IP | fails: `[2001:db8::1]:1 = true want false` |
| `TestAndroidGate_OffRefusesEvenWithWindowAndDesktopPolicy`, `_OnRefusesPublicSource` | Android branch removed from `gated.Accept` | both fail |
| `TestGateOnLANServer_WithholdsAdvertisingWhileOff` | gate returns `inner` | fails: "OFF must not advertise" |
| `TestListenHost_MarkerDecidesTheBind` | `listenHost` always `0.0.0.0` | fails: "marker absent ... want loopback" |
| `TestLANAndroid_PlainHTTPPairRequestFromLANRefused` | `refusePlainLANOnTablet` returns false | fails: 200, want 403 |
| `TestSecret_NeverFormatsOrLogsValue` | `Format` removed | still green (covered by `String`/`GoString`); fails once those go too. It does not cover the unexported-field case (I6) |
| `TestLANAccess_CloudDirectiveCannotWriteTheLANKey` | helper returns nil | fails, but the test never reaches the hook wiring (N10) |

Not verified: the Kotlin tests (Dev C states they only ever failed as compile errors), the tagged
cryptovision/simulator suite, and everything that needs the tablet.

## Deferred (cards to file)

- ut-cloud: the connector's own deny-list test for `lan.access` (Dev A note).
- Security cards S-1 (pairing-code relay), S-2 (QR without the TLS pin), S-3 (desktop pairing code opens the
  gate in mode Never) from the ADR review: still unfiled.
- `ci.yml`: steps for the tagged TSE tests and `guard-tse-driver-tags` (part of I5 if not done in this PR).
- ADR-0228 O-11 (Play `specialUse` declaration text) and the notification text (N6).

## Fix round and final verdict (2026-11-29)

Tester (tester.md) found D1-D9; this review found I1-I8 and N1-N11. Round F fixed every
important finding (I1-I8) and D1-D4, D8, D9 with fail-first tests; details in the PR
description. Re-verified by the orchestrator after the round: gofmt clean, `go vet ./...` clean,
`go test` green for mobile, lanandroid, lanaccess, auth, logging, procrestart, discovery, app,
tseshell, and `-race -tags 'tsecryptovision tsesim'` for internal/fiscal/tse/....

Open, accepted: D5 (docs-shots must be regenerated on a Linux runner with the pinned fonts;
`guard-docs-shots` stays red until then); N3, N5, N6 (Play specialUse declaration text, ADR-0228
O-11); iOS keeps its previous behaviour (I3 resolved by an Android-only check). Not proven on
hardware: mobile-data refusal, battery/Doze survival, iMin port, real card.
Verdict: approved to merge as flagged-OFF code, hardware-gated; no compliance claims (ADR-0040).
Pre-flight: walked PREFLIGHT.md items for touched surfaces (i18n keys English + meta only, help topic updated, no modal/native confirm, data-access guard green).
