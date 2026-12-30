# Universal Till — Android

The Android till app (ADR-0023, `ut-docs`; spec `specs/013-mobile-shared-core`):
the exact same Go server as the desktop/CLI build (`internal/app.Run`,
via the `mobile` package), embedded in-process in a real Android app —
no rewrite, no second plugin host.

## Architecture

- `../mobile` (Go) is bound into `app/libs/unitill-mobile.aar` via
  `gomobile bind` — an Android library containing the Go server
  cross-compiled for all 4 ABIs, plus generated Java bindings
  (`mobile.Mobile.start/stop/isRunning`).
- `TillService` (a foreground `Service`) starts/stops the server and
  survives `MainActivity` being destroyed and recreated — a screen
  rotation does **not** restart the till (verified: same process, same
  port, same server instance across rotation).
- `MainActivity` binds to `TillService` and points a `WebView` at
  whichever loopback address it reports — the same "start, wait, then
  show a window" shape `cmd/unitill-desktop/desktop.go` uses, minus the
  child-process spawn (mobile apps can't do that).
- Cleartext HTTP is allowed **only** to `127.0.0.1`
  (`network_security_config.xml`), which keeps the app from accepting
  cleartext to anything else it might ever talk to. The embedded server
  itself binds **loopback only by default** (ADR-0228, ut-docs#7327); when
  the owner turns on Settings > Tills & devices > "Allow other tills on this
  network" it binds **all** interfaces (`0.0.0.0`, ut-docs#1256) behind the
  private-network connection gate, so an Android till is then LAN-reachable
  — discoverable and pairable as a primary by other
  tills, behind the same ADR-0033 discovery + approve-to-pair +
  per-till bearer-token boundary the Linux/Pi **service** till (the bare
  `unitill-pos` binary) already ships — NOT `cmd/unitill-desktop`'s WebView
  shell, which stays loopback-only like this app always has. That
  doesn't change what the config must permit: Network Security Config
  governs only the app's own outbound Java/WebView-layer cleartext calls,
  and the WebView still only ever loads `127.0.0.1`; inbound connections
  to the Go server's socket (and the Go server's own outbound LAN calls)
  go through the Go runtime directly, outside Network Security Config.

## Prerequisites

- Android SDK + NDK (`brew install --cask android-commandlinetools`,
  then `sdkmanager` for a platform, build-tools, and the NDK
  `app/build.gradle.kts` pins (`ndkVersion`, currently
  `"ndk;28.2.13676358"` — without it AGP cannot strip libs or extract the
  play bundle's native symbols, ut-docs#6935) — see
  `ut-docs/adr/0023-android-ios-till-strategy.md` for the other
  versions this was built/verified against).
- `gomobile`/`gobind` on `PATH` (`go install
  golang.org/x/mobile/cmd/gomobile@latest` — `golang.org/x/mobile` is
  already a tool dependency in `../go.mod`, so no extra `go get` is
  needed in this repo).
- `ANDROID_HOME`/`ANDROID_SDK_ROOT` set (persisted in `~/.zprofile` on
  the machine this was set up on).

## Build

```sh
./gradlew assembleArm64Debug          # most devices (64-bit ARM)
./gradlew testArm64DebugUnitTest      # JVM unit tests (src/test), no device
```

The app has one product flavor per device ABI (ut-docs#1541, dimension
`abi`): `arm64`, `armv7` and `universal` (both). Every task name carries the
flavor — `assemble{Arm64,Armv7,Universal}{Debug,Release}`, output under
`app/build/outputs/apk/<flavor>/<buildType>/`.

The `generateAar` Gradle task runs `gomobile bind` automatically as
part of `preBuild` — `app/libs/unitill-mobile.aar` is a build artifact,
never committed (see `.gitignore`), always regenerated from Go source.
It's deliberately never treated as up-to-date/skippable: `internal/app
.Run` (what `./mobile` wraps) transitively imports far more of
`internal/*` than Gradle's file-based staleness tracking could express
correctly, so this always re-runs rather than risk silently packaging a
stale `.aar` (a real gap independent review caught and this fixes).

## Run on an emulator

```sh
# One-time: install the emulator + a system image, create an AVD
sdkmanager "emulator" "system-images;android-36;google_apis;arm64-v8a"   # arm64 host; use x86_64 on Intel Macs
avdmanager create avd -n unitill-test -k "system-images;android-36;google_apis;arm64-v8a" -d pixel_6

# Boot + install + launch
emulator -avd unitill-test &
adb install -r app/build/outputs/apk/arm64/debug/app-arm64-debug.apk
adb shell am start -n com.universaltill.pos/.MainActivity   # a debug build is com.universaltill.pos.sbs/com.universaltill.pos.MainActivity (side by side, ut-docs#7327)
```

## Verified working (2026-07-25/26)

Live-verified end-to-end against a real built APK on a real (emulated)
Android device, not just "it compiles" — including a full pass AFTER
independent review's 4 findings were fixed, not just before:

- Real APK installs and launches; the embedded Go server genuinely
  boots (`GoLog: Universal Till POS starting...` in `adb logcat`),
  binds a real loopback port, and the setup wizard's actual first
  screen (language picker, ar/en/fa/tr) renders correctly in the
  WebView.
- Real interactivity: tapping through the wizard (language → country
  step) works — a genuine touch → WebView → server round trip, not a
  static render.
- **The foreground-service fix genuinely matters**: verified via a real
  screen rotation that the server process/PID and listening port are
  identical before and after (no restart).
- **The `configChanges` fix genuinely matters too**: with it, a rotation
  produces no new `onCreate`/WebView-reload at all (confirmed via
  logcat — no second "listening on" line, meaning the Activity itself
  wasn't recreated, not just that the server survived); the layout
  correctly reflows to landscape via ordinary view resizing.
- **The `webView.destroy()` fix verified via a real exit path**:
  backing out of the Activity twice produces no crash (`adb logcat`
  clean of any `FATAL`/`AndroidRuntime` exception for this app), and
  `TillService` correctly keeps the process running afterward (by
  design — a real POS terminal isn't "done" just because its screen
  isn't shown).
- **`generateAar`'s `outputs.upToDateWhen { false }` fix verified**: the
  rebuild after applying all 4 fixes shows `> Task :app:generateAar`
  actually executing (not `UP-TO-DATE`), confirming it reruns every
  time as intended.
- `TillService`'s `android:exported="false"` verified for real, not just
  declared: `adb shell am stopservice` against it was rejected by the
  OS itself ("Permission Denial: ... not exported") — confirms external
  processes genuinely cannot reach it, exactly as intended.
- Real launcher icon (from `web/public/assets/logo/unitill-logo.svg`) and a
  proper Android notification-permission flow (best-effort — the
  service runs regardless of whether it's granted).
  The `mipmap-*/ic_launcher*.png` files are **generated, not authored** —
  regenerate them with `./android/generate-launcher-icons.sh` whenever the
  canonical mark changes, rather than editing the rasters by hand.

## Signing & release (done 2026-07-26)

Self-signed APK, direct sideload distribution — no Google Play involvement
(Farshid's choice, matching this app's "no Google contact" posture
everywhere else). `.github/workflows/release.yml`'s `android-app` job
builds, signs, and attaches `unitill-pos_<version>_android-arm64.apk`,
`unitill-pos_<version>_android-armv7.apk` and the universal
`unitill-pos_<version>_android.apk` (plus a `*-latest.apk` copy of each, see
"Per-ABI packages" below) to every GitHub release automatically, alongside the desktop builds; the site's
`/download` page picks it up with zero code changes needed (same live
GitHub Releases API mechanism the other platforms already use).

- Signing key: a 4096-bit RSA key, self-signed, `keytool`-generated,
  valid until 2053. **Two durable copies exist** — Azure Key Vault
  (`kv-unitill-dev`, secrets `android-release-keystore-base64` /
  `android-release-keystore-password` / `android-release-keystore-alias`)
  and this repo's GitHub Actions secrets (`ANDROID_KEYSTORE_BASE64` /
  `ANDROID_KEYSTORE_PASSWORD` / `ANDROID_KEY_ALIAS`, the ones CI actually
  reads). **Losing this key is effectively unrecoverable**: Android
  refuses to install an update signed with a different key over an
  existing install, so every future release must be signed with this
  exact key or every user who installed a prior release would need to
  uninstall and reinstall from scratch. Deliberately NOT Terraform-managed
  (a keystore isn't something `random_password` can generate, and
  `unitill-infra`'s apply flow is manual/gated) — the Key Vault copy is a
  plain secret, set directly, for disaster recovery only.
- `android/app/build.gradle.kts`: a release build stays **unsigned**
  (not silently debug-signed) unless `ANDROID_KEYSTORE_PATH`/
  `ANDROID_KEYSTORE_PASSWORD`/`ANDROID_KEY_ALIAS` are all set — loud
  failure (can't install) over a quiet trust gap. `versionCode`/
  `versionName` are overridable via `-P` Gradle properties; CI derives
  `versionCode` deterministically from the release's semver tag
  (`MAJOR*10000 + MINOR*100 + PATCH`) so it always strictly increases,
  which Android's package manager requires to treat a new APK as an
  upgrade (true for sideloading too, not just Play).
- **In-app update signer pin (ADR-0179, ut-docs#5436).** The shell installs a
  downloaded update only if it is this app's package, newer, and signed by a
  certificate whose SHA-256 digest is in `app/apk-signer-sha256.txt`
  (compiled into `BuildConfig.APK_SIGNER_SHA256S`; the build fails on a
  malformed or missing file). `-PutApkSignerPins=<comma list>` overrides it for
  driven tests with a test key; an empty value builds dormant (package and
  version checks only, logged `not pinned`). `release.yml` fails when a built
  APK's signer is not in the file, or when the APK does not carry the digest in
  its dex (built dormant). The check runs on a private copy in `filesDir/updates/`
  that is also what the installer reads (no swap between check and install). On
  API 28+ a signer whose rotation lineage contains a pinned key is accepted; API
  24 to 27 see the old key, so keep the old digest while they exist. Never
  advise uninstalling to recover: it deletes local data. A fork replaces the file
  with its own digest; see `RELEASING.md`. A refusal is also reported to the
  fleet roster (ut-docs#5446): `MainActivity` calls
  `Mobile.reportAndroidUpdateRefused(<class>)`, raising the keyed problem
  `androidupdate.refused` on the heartbeat problems feed (class only, never the
  digest or package name) until `Mobile.reportAndroidUpdateAccepted()` after a
  later APK passes. Classes (`UpdateLogic.RefuseClass`, mirrored by Go's
  `internal/androidupdate`): `unreadable_apk`, `wrong_package`, `not_newer`,
  `signer_unreadable`, `multiple_signers`, `signer_not_pinned`, `check_error`.
- Live-verified: a real signed release APK installed and launched on the
  emulator, and upgrading an existing install with a newer signed build
  (same key) succeeded with no uninstall needed.

## Per-ABI packages and the in-app update (ut-docs#1541, ut-docs#4312)

- **One APK per ABI.** The universal APK was 150 MB: both ABIs' 73–75 MB
  `libgojni.so`, stored uncompressed. Now each flavor carries only its own ABI
  and `packaging.jniLibs.useLegacyPackaging = true` deflates the library
  (Android extracts it at install, ~75 MB on disk). Measured 2026-10-14
  (unsigned release): arm64 38.3 MB, armv7 38.4 MB, universal 73.9 MB.
- **versionCode** = `base*10 + {universal 0, armv7 1, arm64 2}`, where CI's
  base is `MAJOR*1000000 + MINOR*1000 + PATCH`. Above every earlier release
  (v0.34.1 was 34001), and arm64 outranks the other two of the same release.
- **Update URL per flavor** (`BuildConfig.UPDATE_APK_URL`):
  `unitill-pos-android-arm64-latest.apk`, `…-armv7-latest.apk`, and the
  legacy `unitill-pos-android-latest.apk` for universal — the name every
  v0.34.x till has baked in, so it stays the universal build. A till on the
  universal build moves to its own ABI's package, picked from the fixed
  compile-time table by `Build.SUPPORTED_ABIS[0]` (`UpdateLogic.updateApkUrl`).
  `installUpdate()` still takes no argument. `scripts/ci/guard-android-abi-packages.sh`
  keeps the flavors, the compression and release.yml's published names in step.
  The base of those names is the Gradle property `updateApkUrlBase` (default
  our GitHub `releases/latest/download/`; `-PupdateApkUrlBase=https://…/`
  overrides it; an empty or malformed value fails the build, never a fallback
  to ours). `release.yml` passes
  `https://github.com/$GITHUB_REPOSITORY/releases/latest/download/`, or the
  repository variable `UT_ANDROID_UPDATE_APK_URL_BASE` for a non-GitHub
  mirror, and fails if an APK's dex does not carry it (ut-docs#5271).
- **Reliable update flow.** One shared page flow (`web/public/android-update.js`)
  for the status chip, the Settings form and the check-for-updates button. In
  `MainActivity`: the DownloadManager id is kept (SharedPreferences
  `in_app_update`), so a repeat tap only re-reports; a complete APK is
  installed instead of downloaded again when its size matches the server's
  Content-Length (HEAD), it parses and it is newer than the running build; a
  download fails on a 3-minute stall or a 60-minute cap; state goes to the
  page as `window.utAndroidUpdate({state, percent, error})` and to logcat as
  `update: …` lines (`adb logcat -s MainActivity`).
- **What a night install needs (ut-docs#9054).** `AndroidKiosk.nightUpdateState()`
  says `needs_reopen`, `needs_install`, `ready` or `unsupported` ("" in the Play
  build). The first setup, a one-time notice and Settings show it and open the
  right Android page (`openReopenSettings`, `openInstallPermissionSettings`,
  `openAppInfo` for "Allow restricted settings"). Only a person can flip the switch.
- **Nightly pre-download (ut-docs#6551).** `SelfUpdateActivity` registers
  `Mobile.setUpdateBridge` in `onResume` and clears it in `onPause` (sideload
  only; the Play flavour has inert stubs). Go's nightly scheduler calls it
  when an update is available and no basket is open: the shell downloads the
  APK and runs the same ADR-0179 check, keeps the file as the verified ready
  copy (`ready_version_code` / `ready_length` in `in_app_update`; the
  `download_mode=prefetch` flag survives an Activity recreate so a finished
  prefetch never installs) and reports `downloaded` to the page
  (`AndroidKiosk.updateReady()` lets a freshly loaded page ask). It never
  launches the installer, releases the kiosk lock or asks for the install
  permission; a manager's tap re-copies and re-verifies the file first
  (`UpdateLogic.afterCheck`, `UpdateLogic.prefetchReady`). Not run on a
  device yet (TECLAST P50T / Fire OS follow-up).
- **Verified on the API 36 emulator** (2026-10-14, a test build pointing at a
  throttled local server, not the real tablet): progress 0→94 % reported to the
  page, a repeat call mid-download logged "already in progress" and did not
  restart, the installer's "Do you want to update this app?" opened, a second
  call after completion reused the file (HEAD only, no GET), and a server that
  stopped sending ended as `failed` on the page and in logcat. The 3-minute
  stall path itself is covered by `UpdateLogicTest` (DownloadManager gave up
  first on the emulator, reason 1008).

## Kiosk lock-down (ut-docs#1254, corrected by ut-docs#1508)

What's implemented now, all in `MainActivity`:

- **Screen-pinning Lock Task** (`startLockTask()`) engages ONLY while the
  WebView is showing a `/self-order*` page — never for ordinary till use
  (the sale screen, the setup wizard, `/login`, `/settings`). Product
  owner's rule (ut-docs#1508, verbatim in spirit): "for the till, we can
  only hide the bottom OS menu but let it go to the OS. Only it cannot go
  to the OS if it is on the self-ordering mode." `onPageFinished` decides,
  from which page class navigation just landed on, whether to engage or
  release the pin; the resulting intent is recorded in `kioskPinned`, and
  `onResume` only ever RE-ASSERTS that state on a foreground return —
  never decides one of its own (defense in depth — all calls are
  idempotent). **ut-docs#8000 tightens this:** the pin is requested only
  when the Go side says a manager can unpin it (`Mobile.kioskPinReady()`:
  setup finished and an active manager/admin has a PIN; any read error
  means "not ready"), so a fresh or half-set-up till shows `/self-order`
  unpinned. It is requested once per kiosk entry (`KioskPinLogic`): moving
  between self-order pages or resuming never re-prompts an unanswered or
  declined request, and `onResume` re-asserts only a pin that was
  confirmed. A release (any other page, `exitLockdown`, remote unlock)
  ends the entry, so the next self-order landing asks again. The red
  "not active" banner is tappable (one explicit retry per tap) and says
  how to leave. Once the pin is confirmed a toast says the same, once per
  entry. Staff can always leave through the native escape: touch and hold
  the physical top-right corner (96 dp) for 3 seconds. It opens
  `/login?next=kiosk`, so a staff PIN is still required and a customer
  gets no exit; it works over a broken page because it lives in
  `dispatchTouchEvent`. That split matters both ways: a resume can't pin a till
  that wasn't pinned (the ut-docs#1508 bug), and it can't drop a genuine
  self-order pin that no manager PIN has released (independent review:
  deriving the resume decision from the *current URL* instead would have
  unpinned a kiosk parked on the `/login` prompt — one tap from the
  self-order screen's 🔒 exit link — as soon as the screen blinked off
  and on). Home and Recents are blocked only while actually pinned.
  **Before this ticket**, the pin engaged unconditionally on every screen
  including the pre-enrollment setup wizard — which is how the product
  owner got bricked on 2026-09-03: the wizard hit a bare JSON error page
  (ut-docs#1507, a *deliberate* `guard-page-http-error.sh` exception —
  the wizard has no operator layout to render an escape link into) with
  Home/Recents both blocked by a pin that should never have engaged
  there. The physical-button route was dropped (ut-docs#1513); the
  **remote unlock** is below.
- **Remote unlock from my. (ut-docs#3466, ADR-0142).** The shop owner (or
  staff admin), with step-up, sends a device-targeted `kiosk_unlock`
  directive. The Go cloudsync loop receives it — not the WebView, so a
  broken self-order page does not matter — and the till refuses it unless
  its own `display.mode` is `self_order`. Go then calls the gomobile
  `mobile.KioskBridge` that `MainActivity` registers in `onResume` and
  clears in `onPause` (`RemoteUnlockBridge`; not the JS `KioskBridge`).
  On the UI thread it releases the pin as `exitLockdown()` does, opens a
  **release window** and loads `/login`. While the window is open,
  `onPageFinished` does not re-pin on `/self-order*`; it closes on the
  first navigation outside `/login`, `/settings*` and `/self-order*`, or
  after 15 minutes, and the next `/self-order` load pins again. With the
  Activity backgrounded there is no bridge and my. shows `no_shell`.
  `engageKioskLock`/`releaseKioskLock` push the intended pin state to Go
  (`Mobile.setKioskPinned`), reported on check-in as `kiosk_pinned`.
  Instrumented test: `app/src/androidTest/.../RemoteKioskUnlockTest.kt`
  (`./gradlew connectedArm64DebugAndroidTest`, needs a set-up till).
- **Immersive full-screen** (androidx `WindowInsetsControllerCompat`)
  hides the status and navigation bars as a cosmetic second layer,
  **in every mode, self-order or not** — a swipe reveals them
  transiently and they auto-hide again. This is what "hide the bottom OS
  menu but let it go to the OS" means in ordinary till mode: the bar is
  hidden, but nothing (no Lock Task) stops the operator reaching it.
- **Navigation is confined to the till's own loopback origin**
  (`WebViewClient.shouldOverrideUrlLoading`) — a link this app doesn't
  control the far end of can't navigate this WebView off-origin. This
  isn't only kiosk hygiene: the exit bridge below (`addJavascriptInterface`)
  is only safe to expose because of it.
- **Off-origin `http(s)` links go to the system browser instead**
  (`MainActivity.openInSystemBrowser`, ut-docs#1647) — as a separate task
  (`FLAG_ACTIVITY_NEW_TASK`), leaving the WebView on the POS screen it was
  already showing. Blocking alone was the whole behaviour until this
  landed, and `shouldOverrideUrlLoading` returning `true` means "handled",
  so every external link in the till UI (`/my-reports`'s "View on GitHub",
  the catalog/inventory "open primary" banners) was **silently dead** on
  Android — the product owner hit this on a real tablet. Only `http` and
  `https` are forwarded: `Intent.ACTION_VIEW` resolves whatever app claims
  a scheme, so passing an arbitrary one through would turn any link on any
  page into an app-launch primitive. **Main-frame navigations only** — this
  callback also fires for subframes, so without that test one off-origin
  `<iframe>` anywhere in the till UI (or in a plugin-rendered page) would
  spawn a browser on every page load, over the live sale screen. There is
  deliberately **no kiosk release** here — Lock Task silently refuses a non-allowlisted activity,
  so this is a no-op in a pinned self-order session, which is correct:
  dropping the pin for an untrusted external URL would be a kiosk escape
  reachable from page content. Nothing is lost in practice, because every
  page carrying an external link is manager-gated and unreachable from the
  self-order kiosk. Guarded by `scripts/ci/guard-android-external-links.sh`.
  macOS has behaved this way since it shipped
  (`cmd/unitill-desktop/webkit_darwin.go`); Linux/Windows are unverified —
  ut-docs#1649.
- **Exit from self-order = the server's own existing "exit to OS" escape
  hatch, no native-side auth.** `/api/settings/exit-to-os`
  (`internal/pages/settings_page.go`, ut-docs#1099) already does a live
  manager-PIN check server-side, and is reachable from both `/settings`
  (a signed-in operator) and `/login` (a fully anonymous, un-signed-in
  kiosk screen — the self-order case). It's issued as a plain `fetch()`
  from the page's own JS, not a top-level navigation, so it isn't
  observable via WebView navigation at all — `login.html`/`settings.html`
  call `window.AndroidKiosk.exitLockdown()` directly on a successful
  response instead (`MainActivity.KioskBridge`, exposed via
  `addJavascriptInterface` — safe only because `shouldOverrideUrlLoading`
  confines this WebView's navigation to the till's own loopback host; an
  earlier draft of this card claimed safety from the WebView "only ever"
  loading loopback content, which was false — an ungated in-page link
  (`my_reports.html`'s GitHub issue link) could otherwise navigate this
  same WebView, and the bridge, to an untrusted origin). **Since
  ut-docs#1508**, `/login`/`/settings` are already unpinned on arrival
  whenever the till wasn't self-order-pinned to begin with (ordinary till
  use never pins at all) — `exitLockdown()` still matters for the one
  case that needs it: releasing a **genuine self-order pin** on the way
  into a manager PIN prompt reached from the self-order screen itself.
  That pin deliberately SURVIVES the navigation to `/login`/`/settings`
  (`onPageFinished` leaves the lock state alone on those two page
  classes) and every background/foreground cycle, until either the PIN
  goes in or navigation lands somewhere outside self-order — otherwise
  merely tapping the 🔒 exit link would be the escape the PIN exists to
  gate.

**Known limitation, by design of the mode itself:** without Device Owner
provisioning, Lock Task is standard Android *screen-pinning*, and a user
can still exit via Android's documented unpin gesture — **long-press Back
+ Overview together on 3-button navigation, or swipe up and hold on
gesture navigation** (review finding: an earlier draft of this doc named
only the 3-button gesture, which is wrong on the gesture-nav default most
current devices, including the TECLAST P50T test rig, actually ship with).
This is a real, weaker mode — deliberately shipped anyway because it
fixes the reported bug (previously the app was exitable like any normal
app) with zero device provisioning required.

**Worse than that, in fact (ut-docs#1281/#1639): on an unprovisioned
device the pin can fail to engage AT ALL, and it looks exactly like a
locked kiosk when it does.** `startLockTask()` only *requests* the pin —
Android answers with a system confirmation dialog
("App is pinned — touch & hold Back and Overview to unpin… No, thanks /
Got it") that this app cannot see, dismiss, or pre-answer. Measured on the
TECLAST P50T test rig: four consecutive cold launches into self-order
mode all sat at `lockTaskModeState=NONE` for 12s+ with the dialog
unanswered, and tapping "No, thanks" leaves it `NONE` forever. Immersive
mode (the hidden status/nav bars) succeeds independently of the pin, so
an unpinned kiosk is **visually indistinguishable** from a pinned one —
from that state, one press of Home reaches the Android launcher (every
app on the device: Chrome, Files, Settings, whatever else is installed)
with the unanswered dialog still sitting on top of it.

**What ut-docs#1639 adds on top of the above** (still all in
`MainActivity`, still screen-pinning only — this does not change which
mode engages, only whether the app tells the truth about it):
- `verifyPinEngaged()`, first scheduled a few seconds after every
  `engageKioskLock()` call, reads `ActivityManager.getLockTaskModeState()`
  directly rather than trusting `startLockTask()` having returned. **It
  then re-arms itself every 3s**, for as long as a pin is intended and only
  between `onResume` and `onPause`, so both late answers and later losses of
  the pin are noticed. The lifecycle bound is enforced by `schedulePinCheck`
  refusing to arm at all outside that window — cancelling in `onPause` is
  NOT sufficient on its own, because `onPageFinished` has no lifecycle
  gating and this app never pauses the WebView's JS timers, so the
  self-order idle reload goes on re-entering `engageKioskLock()` while the
  Activity is stopped (independent review, ut-docs#1639).
- `onWindowFocusChanged(hasFocus)` re-reads the same state as soon as the
  app gets input focus back, as an opportunistic fast path on top of that
  poll. It is deliberately asymmetric: regaining focus can clear a
  warning, but only raises one for a pin that was previously **confirmed**
  and has since gone (the documented unpin gesture) — focus can also come
  back while the request is merely still unanswered, and that is the
  repeating check's call to make, not this one's.
  **No Activity-level lock-task callback exists** to use instead
  (independent review, ut-docs#1639: an earlier draft of this fix
  overrode a non-existent `Activity.onLockTaskModeChanged(int)` — the
  platform's only lock-task callbacks are
  `DeviceAdminReceiver.onLockTaskModeEntering/Exiting`, which need the
  Device Owner provisioning below).

  **Why the poll exists, and why focus alone was not enough.** The first
  version of this fix made `onWindowFocusChanged` the mechanism that
  cleared the banner, on the documented reasoning that Android's pinning
  confirmation is a system window taking focus without pausing the
  Activity — so dismissing it must hand focus back. On the P50T that does
  not produce a usable read. Re-verifying this card on real hardware
  (v0.12.7): tapping **Got it** pinned the app — Android's own "App
  pinned" toast, `mLockTaskModeState=PINNED` — and the banner stayed up
  across three runs, with neither of that callback's logging branches
  reached. The build that was measured could not say whether no focus event
  arrived at all or one arrived before the OS had committed the lock-task
  state, because its "not answered yet" branch logged nothing. That branch
  now logs at debug level, and **that settled it on the device: the
  callback does not fire at all when the pinning dialog is dismissed.** The
  same build emits that debug line reliably for a genuine focus return
  (sleep/wake with the dialog still up) and emitted nothing at all when
  "Got it" was tapped — an absent event, not an early read. Either way the
  state was read once, at the wrong moment, and never again. Nothing else re-read it, so a correctly
  pinned till went on displaying *"Kiosk lock is not active — this device
  is not secured"*; measured still up 120s after the grant, with the
  banner's only escape being an unrelated accident: `self_order.html`'s
  idle-reset reload re-running `engageKioskLock()` through
  `onPageFinished`. That reload is opt-**out** — `kiosk.idle_reset_seconds`
  defaults to 60 and only `0` disables it — so relying on it would not even
  have been a rare configuration. The 120s figure holds because the
  reload's timer restarts on every `pointerdown`/`keydown`/`touchstart`,
  and that run tapped the screen every 20s to keep it from firing; an idle
  kiosk would have had the banner cleared for it at 60s, by a mechanism
  with nothing to do with pinning that a shop can switch off.
  A permanent false alarm is the same defect as a missing one — staff
  who see "not secured" on a secured till stop reading the banner. Since
  the platform offers no callback here without Device Owner, re-reading
  on a timer is the only mechanism actually available.
- Either path logs the outcome (`Log.w`/`Log.i`, tag `MainActivity`) —
  before this fix, `logcat` showed nothing at all for a failed pin.
- When the pin is intended (self-order) but not confirmed, a red banner
  (`R.string.kiosk_pin_not_engaged`, translated en/fa/tr/ar) appears above
  the WebView — a status banner, not a modal, so the kiosk stays fully
  usable underneath. It clears within one poll interval of the OS
  confirming the pin, and comes back within one poll interval of the pin
  being lost again.
- **Not fixed, because it cannot be from app code**: the confirmation
  dialog itself, or getting it answered automatically. The banner and log
  line are detection and disclosure, not a stronger lock — **Device Owner
  provisioning (below) is still the only way to get a pin that cannot be
  declined**.

**Backup and phone-to-phone transfer (ut-docs#6915):** `allowBackup` stays
`false`, and `res/xml/data_extraction_rules.xml` (Android 12+) plus
`res/xml/backup_rules.xml` (API 24-30) still exclude `secrets/` and `tls/` from
cloud backup and device transfer, so a transferred install is detected as
restored (`internal/enroll/restored.go`); `scripts/ci/guard-android-backup-rules.sh` keeps them.

**Scaffolded but NOT active:** `TillDeviceAdminReceiver` +
`res/xml/device_admin_receiver.xml` + the manifest `<receiver>` exist so
this app *could* later be provisioned as **Device Owner**, which
upgrades `startLockTask()` to full lock-task mode — no user-exit
gesture at all (`MainActivity.engageKioskLock` already detects
`isDeviceOwnerApp` at runtime and calls `setLockTaskPackages` first
when true; nothing else changes). **Known consequence, not yet mitigated:**
`setLockTaskPackages` allowlists ONLY this app's own package, so under
true Device Owner lock-task the Plugins page's "Import from file" side-load
(the document-picker `Intent` `MainActivity.fileChooserLauncher` launches)
will be blocked — the picker app itself isn't in the allowlist. Worth
allowlisting the device's documents provider too, or accepting the gap,
before actually provisioning a shop device this way; not addressed here
since Device Owner mode itself isn't active on any real device yet.
Provisioning is a manual, physical, one-time step on a device with no
accounts —
`adb shell dpm set-device-owner com.universaltill.pos/.TillDeviceAdminReceiver` (a release or sideload build; a debug build
is `com.universaltill.pos.sbs`),
or QR provisioning at factory reset — never attempted from code, and
not attempted in this session (no device available).

**Verification status:** none of this could be verified against a real
device or the Android SDK/emulator in the session that wrote it (neither
was available, and no download path existed). Real-hardware verification
on the actual TECLAST P50T test rig — per the ticket's own acceptance
criteria — is a required follow-up, tracked as its own board card.
Manual checklist for whoever does it:

1. Install the APK, launch it — confirm the app does **NOT** pin itself
   (no "screen is pinned" toast/hint) but the status/nav bars ARE
   hidden. Press Home — it must work normally, returning to the
   launcher; relaunch the app and confirm it comes back to the sale
   screen, still unpinned. This is the ut-docs#1508 behavior change:
   ordinary till use is never pinned.
2. If the till is mid-setup (first boot, before enrollment), drive the
   wizard through a step that fails (e.g. disconnect network briefly on
   a step that calls out) — confirm the resulting error page, even if
   it's a bare/unstyled one, still leaves Home/Recents reachable. This
   is the concrete incident ut-docs#1508 reports: a wizard error page
   used to be an unrecoverable dead end because the pin was on.
3. From the sale screen, switch this device to **Self-order kiosk**
   (Settings → Display → device profile, manager PIN) and confirm that
   once the screen lands on `/self-order`, the app now pins itself (the
   "screen is pinned" hint) and the status/nav bars are hidden.
4. With the self-order screen pinned, press Home and open Recents —
   both must be no-ops; the notification shade must not open (a swipe
   from the top may transiently show the status bar, which then
   auto-hides — expected immersive behavior, not a failure).
   (ut-docs#8000, owner device step, not run in CI) Before setup is
   finished or a manager PIN exists, opening `/self-order` must show no
   pin dialog. After both exist: entering kiosk shows ONE system dialog,
   then the hand-off toast; answer "Got it", and separately "No thanks",
   and navigate start, shop, back: no repeat dialog; tap the red banner
   and the dialog returns. Change language, reboot, and leave via the
   3-second top-right hold, via 🔒, and via Back+Overview.
5. Perform the documented unpin gesture (long-press Back + Overview on
   3-button nav, or swipe-up-and-hold on gesture nav — check which
   navigation mode the device is actually using) — confirm it *does*
   unpin. That is the known screen-pinning limitation above, not a bug;
   note whether it matters for the pilot shop.
6. Re-pin (repeat step 3), then tap the self-order screen's 🔒 manager
   entry point into `/login` **without** entering a PIN — confirm the
   app is STILL pinned there (Home/Recents still no-ops), then press the
   power button to blank the screen and wake it again and confirm it is
   still pinned afterwards. This is the independent-review case: the
   `/login` prompt is one tap from the customer-facing screen, so if a
   screen blink released the pin, the PIN gate would be decorative.
   Let the kiosk idle-reset timer run out too — it must bounce back to
   `/self-order`, still pinned.
7. Now enter a correct manager PIN on that same `/login` prompt —
   confirm the success message appears AND the app unpins/bars return
   (the JS→native bridge firing, not just the server-side call
   succeeding), landing on a manager screen that is itself NOT pinned.
8. From that manager screen, switch the device profile back to
   **Register** and confirm the sale screen loads unpinned, with no
   stray pin left over from the self-order session.
9. Background/foreground the app at each of the states above (Home,
   then relaunch) and confirm `onResume` re-asserts exactly the pin
   state that state was in — pinned on `/self-order` and on a `/login`
   reached from it, unpinned everywhere else — without crashing.
10. From My Reports (`/my-reports`), tap the "View on GitHub" link —
    confirm **both halves** (ut-docs#1647): the issue opens in the device's
    browser app, as a separate task, AND the till's own WebView is still on
    `/my-reports` behind it (it must never navigate to github.com itself —
    that restriction is what keeps `window.AndroidKiosk` away from a page
    this app didn't author). Checking only that the WebView stayed put is
    what let the "tapping it does nothing" bug ship: both outcomes look
    identical from the till's side of the screen.

**ut-docs#1639 verification status:** items 1-10 above were run for real
on the TECLAST P50T (ut-docs#1281) and confirmed the pin-detection gap
this section now describes. The detection/log/banner code added for
ut-docs#1639 itself could **not** be compiled or run in the session that
wrote it (same constraint as ut-docs#1508's own review — no Android
SDK/NDK/emulator in that session; see
`docs/code-reviews/2026-09-03-kiosk-pin-self-order-only-1508.md`'s
"Verified beyond automated tests" for the accepted precedent) — verified
instead by close reading against the actual AOSP
`android/app/Activity.java` source and documented `ActivityManager`
semantics, plus this file's own existing patterns. (That reading is not a
formality: it is how the independent review found the first draft's
`onLockTaskModeChanged` override, which would not have compiled and which
**no PR check in this repo would have caught** — nothing in `ci.yml`
builds the Gradle project; only `release.yml`'s `android-app` job does,
i.e. the failure would have surfaced as a broken release.) **Required
follow-up on real hardware**, whoever has the TECLAST P50T next:

11. Repeat step 3 (enter self-order) and tap **"No, thanks"** on the
    pinning confirmation the instant it appears — confirm the red
    `kiosk_pin_not_engaged` banner appears above the WebView within
    ~3 seconds, and `adb logcat -s MainActivity` shows the
    `lockTaskModeState=NONE` warning line.
12. Repeat step 3 and tap **"Got it"** (or just wait) so the pin actually
    engages — confirm the banner never appears (or appears then clears
    within ~3s) and logcat shows the "confirmed engaged" line instead.
13. Repeat step 3 but leave the pinning confirmation sitting unanswered
    for ~10 seconds (longer than the 3s delay), then tap **"Got it"** —
    confirm the banner appears at ~3s and then **clears on its own** the
    moment the dialog is dismissed, without needing to leave and re-enter
    self-order. This is the `onWindowFocusChanged` re-check; it is the
    one behaviour that has no automated coverage of any kind.
14. From a genuinely pinned self-order screen (step 12), perform the
    documented unpin gesture, then bring the app back to the foreground
    (power off/on, or Recents) — confirm the banner is up, and that the
    logcat line says `DROPPED`, not `NOT engaged`. Note in the ticket
    whether the banner appeared *without* that foreground round-trip:
    Android gives the app no callback for a pin dropping, so a device
    that does not change window focus on unpin will not show it until
    something else re-checks (a resume, or the next `/self-order`
    navigation). That gap is expected, and is what a Device-Owner pin
    (which cannot be unpinned at all) would remove.

**ut-docs#3466 (remote unlock) device check** — not yet run on hardware;
the session that wrote it had no Android SDK:

15. With the till in self-order mode and pinned, on a page broken on
    purpose (e.g. `/self-order/__broken__`), send **Unlock kiosk** from
    my. — within one check-in (about 2.5 minutes) confirm the pin drops,
    the bars return and the WebView shows `/login`; my. shows `applied`.
16. Without signing in, go back to `/self-order` — confirm it stays
    unpinned for up to 15 minutes, then pins again on the next
    `/self-order` load after that.
17. Background the app (Home) and send **Unlock kiosk** again — confirm
    my. shows `failed` / `no_shell` and nothing changes on the till.

## Item photo: the system camera (ut-docs#5190)

A file input with `capture` and image types (the catalog's **Take a Photo**)
opens the system camera, not the document picker: `onShowFileChooser` checks
`CaptureLogic.wantsCamera`, asks `CAMERA` on first use only, and launches
`TakePicture` into a file under the private cache `captures/` directory. The
camera app reaches it through `CaptureFileProvider` (authority
`<applicationId>.captures`, `res/xml/file_paths_captures.xml`: that one
directory, nothing else; separate from the update provider). The page gets the
content Uri like any picked file. Permission refused or no camera app: the
document picker, so the field is never dead. Captures older than an hour are
swept on the next shot. The page uses this path whenever `window.AndroidKiosk`
exists; desktop browsers keep the in-page viewfinder (#1472).

## Camera, microphone and screenshots (ut-docs#1435)

Two gaps in the bug-report panel (🐞) on Android, both in `MainActivity`:

- **Screenshots** — Android's WebView implements no `getDisplayMedia` at
  all, so the panel's screenshot button (a one-frame display capture on
  every other platform) could only ever show "not available here".
  `KioskBridge.captureScreenshot()` is a second `window.AndroidKiosk`
  bridge method: a synchronous native capture of the WebView's current
  content, returned as a `data:image/png;base64,...` URL (`""` on any
  failure — nothing ever throws across the bridge). `PixelCopy` of the
  Activity window, clipped to the WebView's own bounds, on API 26+;
  `View.draw` onto a software canvas on API 24-25. The bridge method
  runs on a WebView background thread and blocks on a `CountDownLatch`
  (5 s timeout) for the UI-thread copy, then encodes the PNG on that
  background thread — keeping the Android UI thread free, though the
  call is still synchronous from the page's own JS, so the panel itself
  is unresponsive for the (normally sub-second) capture. See the
  bridge method's own KDoc for the corrected version of this claim.
  `bugreport_panel.html` prefers this bridge whenever it exists and
  falls through to its unchanged `getDisplayMedia` branches otherwise.
  Exposure is safe on the same grounds as `exitLockdown` — navigation
  is confined to the till's own origin, so the only thing capturable is
  the page the operator is already looking at.
- **Microphone (and camera) for `getUserMedia`** — a plain WebView's
  `WebChromeClient.onPermissionRequest` default is an unconditional
  `deny()`, and the app declared no CAMERA/RECORD_AUDIO permission, so
  the panel's voice note was silently refused on every Android till
  (the panel's own "mic error" text, never an OS prompt). Now
  `onPermissionRequest` grants — **only for the till's own loopback
  authority, failing closed while it is unknown**, mirroring
  `shouldOverrideUrlLoading` — after checking/requesting the real Android
  runtime permissions via a `RequestMultiplePermissions` launcher, holding
  the `PermissionRequest` across the dialog and resolving it with exactly
  the subset the OS actually granted. Requested lazily, only when a page
  starts a capture; never at boot (unlike `POST_NOTIFICATIONS`). The
  manifest declares `CAMERA`, `RECORD_AUDIO`, `MODIFY_AUDIO_SETTINGS`, and
  deliberately **no** `<uses-feature android.hardware.camera>` — a till
  without a camera must stay installable.

**Not in this change (follow-up cards):** screen *recording* on Android
(needs MediaProjection + a `mediaProjection` foreground service — the
panel still says "not available here" for it), and the catalog page's
in-page camera viewfinder (the `CAMERA` half of the plumbing above is
wired but has no first consumer yet).

**Verification status:** as with the kiosk work above, not compiled or
run against a device/SDK in the session that wrote it. The panel-side
wiring IS driven for real by `e2e/tests/android-screenshot-bridge-1435.spec.ts`
(a stubbed `window.AndroidKiosk`, both bridge outcomes, and the desktop
path proven untouched). Manual checklist for the TECLAST P50T:

1. Open 🐞 on the sale screen, press "Take screenshot" — a thumbnail
   of the sale screen must appear within a second, with no OS prompt.
   Press it several times; remove one with ✕. Save the report and confirm
   the image is attached under My Reports.
2. Press "🎤 Record voice note" for the first time — Android's own
   microphone permission dialog must appear (this is the FIRST time the
   app has ever asked; it must not have asked at launch). Allow it:
   recording starts, stop it, the preview plays.
3. Press it again — no dialog this time, recording starts immediately.
4. Revoke the microphone permission under Settings → Apps → Universal
   Till → Permissions, return to the till and press record again — the
   dialog (or, after a "don't ask again", the panel's mic-error text) must
   appear; the app must not crash and the till underneath must keep
   working.
5. Confirm the "Record screen" button still reads "not available here"
   — expected until the MediaProjection follow-up lands.

## Diagnosing a page that "refreshes" by itself (ut-docs#2788)

Every whole-page reload on the till leaves a reason in two places, so an
on-device capture names the cause instead of "it flashed":

- **Native side (logcat, tag `MainActivity`).** Every line that starts
  `reload:` is a reload the Android wrapper did or caused:
  `reload: till service ready, loading root (… was /path)` (first load, or
  the embedded server restarted), `reload: bluetooth …` (the Bluetooth
  prompts), `reload: back to till from the error bar`,
  `reload: app locale -> xx, activity will be recreated`, and the pair
  `reload: activity destroyed (…)` / `reload: activity recreated
  (savedInstanceState present)` when Android rebuilt the Activity.
  `config change handled in-process, no reload (…)` is the good case: a
  rotation, Bluetooth scanner/keyboard reconnect (`keyboard`,
  `navigation`) or night-mode/dock change (`uiMode`) that the manifest's
  `configChanges` absorbed. `scripts/ci/guard-android-config-changes.sh`
  keeps that list complete.
- **Page side (till log; on Android also logcat tag `GoLog`).** The next
  page load after a reload posts to `POST /api/diag/reload-reason`, which
  logs `page reload: reason="…" path="/…" nav="reload|navigate|…"`
  (at most 30 lines a minute). Reasons: `settings-<form>` (a Settings
  save), `plugin-action:<api path>`, `plugin-import`, `plugin-store:<action>`,
  `plugin-permissions:<action>`, `plugin-install`, `plugin-manual-import`,
  `bluetooth-paired` / `bluetooth-forgotten`, `barcode-backfill-done`,
  `update-restarted` / `update-manual-retry` (and `setup-update-…`),
  `refresh-region-fallback`, `shell-fallback:signature|no-shell` (a
  navigation to a page of a different shell, e.g. after a self-update),
  `hx-refresh:<request path>` / `hx-redirect:<request path>` (the server
  told htmx to reload/redirect; a `:poll` suffix means a background
  `every Ns` poll asked, not the operator), `idle-lock` (the idle
  auto-lock timer sent the till to /login), and **`unattributed`** — a
  reload nobody announced (a native WebView reload, pull-to-refresh, F5).
  An Activity recreate or a TillService restart loads "/" into a FRESH
  WebView (nav type `navigate`, empty sessionStorage), so those two leave
  **no** `page reload:` line in the till log — only the logcat `reload:`
  lines name them; capture with adb. The self-order kiosk pages
  (`self_order.html`, `self_order_shop.html`) are standalone and
  auth-exempt, so their deliberate idle-reset reloads are not reported
  either.
  The browser console shows the same reason as `[reload] …`.
- **Expired session.** A background htmx request without a session logs
  `auth: htmx request "/path" without a session -> HX-Redirect "/login"`.

Capture: `adb logcat -s MainActivity GoLog` while reproducing, plus the
till log. A `reload: activity recreated` with no `config change handled`
line before it points at a configuration change the manifest still
doesn't declare.

## Cloud credential self-heal on resume (ut-docs#7097, ADR-0222)

The heal itself lives in the Go core (`internal/credheal`); no Kotlin sends the
till's cloud credential. `MainActivity.onResume` calls `Mobile.resume()` (at
most every 30 s, `ForegroundThrottle`): the engine asks the cloud once and
renews a rejected credential in the background, or runs an overdue wake. It is
non-blocking, a no-op until the server is up, and never restarts the server.
`TillService` is a foreground service, so the engine's own timers keep running
in the background; the resume call only shortens the wait. A phone restored
from a backup has no approval key (`secrets/` is excluded from backup), so it
shows "Reconnect with a code" instead.
Device checks: `docs/phones-self-heal-device-tests.md`.

## Screen stays on (ut-docs#5620)

Nothing used to set `FLAG_KEEP_SCREEN_ON`, so the till followed the tablet's
OS display timeout (seconds) in every mode. `MainActivity` now holds the flag
from `onResume` to `onPause`, and drops it after an idle window
(`ScreenAwakeLogic`: 0/15/30/60/120/240/480 minutes, default 120, touch
re-arms it) so the OS can sleep an abandoned till. The choice is per device
(SharedPreferences `screen_awake`), set from Settings -> Display via the
`AndroidKiosk.get/setScreenAwakeMinutes` bridge (`web/public/screen-awake.js`).
Kiosk lock-task mode does not change it. Not covered: a screen turned off with
the power button, or Doze while the app is backgrounded.

## Printing (ut-docs#6153)

Android System WebView ignores `window.print()`, so the app exposes
`window.AndroidKiosk.print()`. It takes no argument and opens Android's
system print dialog for the page the WebView is showing (the receipt and the
print-only voucher slip are laid out by their `@media print` CSS). The web
side calls it through `UT.print` (`web/public/inline-actions.js`), the till's
only print entry point; every other shell keeps `window.print()`.

- Printers come from Android's print services (Mopria/IPP, vendor plugins);
  "Save as PDF" is always there. ESC/POS receipt printers keep using the
  hardware path (ADR-0023), not this dialog.
- One dialog at a time: a second tap while one is open returns `false`
  (cleared when the framework calls `onFinish`, or after two minutes).
- Refused (returns `false`, nothing printed, never unpins) while the kiosk
  lock is engaged (`kioskPinned` or lock-task mode). Only `/self-order*`
  pages engage the lock and none of them prints. Under device-owner lock-task
  the print spooler is not allowlisted and would be refused silently; under
  screen pinning its "Add printer" path leads to Settings and the Play Store.
  Do not add the spooler to `setLockTaskPackages`.
- A refusal (including a 451 from the print POST) prints nothing; the web
  never falls through to the no-op `window.print()` once the bridge exists.
- Verified by the Gradle build and `PrintLogicTest` in CI only; the real
  dialog and the lock-task behaviour need a device or emulator check.

## Install channel (ut-docs#6388, ADR-0194)

The till core behaves differently per install channel: `sideload | play |
appstore | direct`. On `play` and `appstore` it offers no plan purchase, no
claim link or QR, and no self-update. The channel is a build constant:
`BuildConfig.INSTALL_CHANNEL` (app/build.gradle.kts) is handed to Go once by
`TillService.kt` with `Mobile.setInstallChannel(...)` BEFORE `Mobile.start`.
Nothing at runtime (settings, env, a synced directive, a request) can change
it, and the first call wins.

- Today's three `abi` flavors are the GitHub-release APK, so the default is
  `sideload`.
- A store flavor (the planned `play` one, #6409) MUST set its own
  `INSTALL_CHANNEL` in its flavor block; `-PinstallChannel=<name>` overrides
  it for a CI build.
- A value outside the four names becomes `appstore` in Gradle, and the Go
  side stores any unknown or missing value as `appstore` too: the build
  fails closed. The shared `.aar` has no linker stamp, so a shell that never
  calls `setInstallChannel` is treated as `appstore`.
- Signing is untouched by this setting.

## Google Play flavor (ut-docs#6409, ADR-0194)

A fourth product flavor, `play`, in the same `abi` dimension, produces the
Google Play **App Bundle**: `./gradlew bundlePlayRelease -PinstallChannel=play`
-> `app/build/outputs/bundle/playRelease/app-play-release.aab`.

| | sideload (`arm64`/`armv7`/`universal`) | `play` |
|---|---|---|
| versionCode | base*10 + 2 / 1 / 0 | base*10 + **5** |
| `INSTALL_CHANNEL` | `-PinstallChannel` (default `sideload`) | hard-wired `play` |
| `REQUEST_INSTALL_PACKAGES`, update FileProvider | yes (`src/sideload/AndroidManifest.xml`) | **absent** |
| install with no tap (ut-docs#8494: `PackageInstaller` session, `USER_ACTION_NOT_REQUIRED`, `UPDATE_PACKAGES_WITHOUT_USER_ACTION`) | sideload only | **never**; `src/play/AndroidManifest.xml` removes it |
| self-update code (`UpdateLogic`, `SelfUpdateActivity`, signer pins) | `src/sideload` | none; `src/play` has an inert stub |
| signing | release key (`ANDROID_KEYSTORE_*`) | **upload** key (`ANDROID_UPLOAD_KEYSTORE_PATH/_PASSWORD`, `ANDROID_UPLOAD_KEY_ALIAS`), a different key; Play App Signing re-signs with the app key (#6395) |
| ABIs | one each / both | arm64-v8a + armeabi-v7a (64-bit always present) |

Without the upload env vars the bundle is built unsigned (offline/CI check).
Language splits are off: the app switches language in-app, so every language
must ship in the base module. `targetSdk` is 36.

Consumption-only UI (no plan purchase, no link-out, claim code as plain text)
is decided in Go from the channel (`internal/buildinfo.Channel`); the shell only
hands `play` over once (TillService). Nothing in the play bundle can install
packages.

**Who updates which build.** The sideload APK updates itself; from ut-docs#8494
it does so with no tap on Android 12 and later. That is for the sideload build
ONLY. The Play build is updated by Google Play and by nothing else: it must
never install, update or remove a package itself, in any form. Three checks
enforce it:

1. `scripts/ci/guard-android-play-no-self-update.sh` (every PR, no SDK): no
   install API or permission (`PackageInstaller`, `ACTION_INSTALL_PACKAGE`,
   the APK MIME type, `USER_ACTION_NOT_REQUIRED`, `REQUEST_INSTALL_PACKAGES`,
   `UPDATE_PACKAGES_WITHOUT_USER_ACTION`, `INSTALL_PACKAGES`,
   `DELETE_PACKAGES`) in any source set except `src/sideload` and the test
   sets; `src/play/AndroidManifest.xml` removes the four permissions;
   `build.gradle.kts` wires `src/sideload` into `arm64`, `armv7` and
   `universal` only. New install code goes in `src/sideload`, behind the
   `SelfUpdateActivity` seam that `src/play` stubs.
2. `PlayBuildHasNoSelfUpdateTest` (`./gradlew testPlayReleaseUnitTest`): the
   update classes are not on the play classpath, and the same scan of
   `src/main` + `src/play`.
3. `scripts/check-aab.sh` on the built bundle: its merged manifest declares
   none of the four permissions and no update FileProvider.

Verify any bundle with `scripts/check-aab.sh <file.aab> [--allow-unsigned]
[--expect-version-code N] [--expect-cert-sha256 HEX]` (needs aapt2 from the
SDK build-tools, plus the JDK's jarsigner/keytool; uses `BUNDLETOOL_JAR` for
the manifest when set). The `PlayBuildHasNoSelfUpdateTest` unit test
(`./gradlew testPlayReleaseUnitTest`) keeps the update code out of the flavor.
The sideload-only tests live in `src/testSideload`.

The play bundle ships native debug symbols (`ndk.debugSymbolLevel = "SYMBOL_TABLE"`,
NDK pinned to `28.2.13676358`; `check-aab.sh` fails a bundle without them), and CI
asserts the sideload merged manifest still declares `REQUEST_INSTALL_PACKAGES`
(`scripts/ci/check-android-sideload-install-permission.sh`).

## Tap to Pay (Stripe Terminal, off by default) (ut-docs#3048, ADR-0125)

Tap to Pay on the phone's own NFC, with the Stripe Terminal Android SDK. It is a
**compile-time flag, default off, honoured by the `arm64` flavor only**:

```sh
./gradlew -PtapToPay=true assembleArm64Debug     # real adapter + SDK (debug = Stripe's simulated reader)
./gradlew assembleArm64Debug                     # normal build: stub, no SDK
```

| Build | SDK on classpath | Manifest additions | devicepay bridge (Go) | Kotlin |
|---|---|---|---|---|
| `armv7`, `universal` (any property) | no | none | never registered | 2.0.21 |
| `arm64` without the flag (every `release.yml` build) | no | none | never registered | 2.0.21 |
| `arm64` with `-PtapToPay=true` | yes (`stripeterminal-core` + `-taptopay` 6.0.0) | NFC, location, SDK permissions | registered | 2.3.21 |

There is no runtime, page or remote switch. `release.yml` never passes the flag;
`scripts/ci/guard-android-tap-to-pay-flag.sh` fails any workflow other than
`android-ci.yml` (compile and JVM tests only) that does, until an owner-signed card
adds `android/tap-to-pay-release-approved.txt`. `android-ci.yml` proves the shipped
flavors carry no `com/stripe/stripeterminal` class and no Tap to Pay manifest entries
(`check-android-stripe-sdk.sh`, `guard-android-manifest-features.sh ... shipped`), and
compiles + unit-tests the real adapter with the flag on.

**Spike results (2026-11-16, Stripe Terminal Android 6.0.0):**
- Kotlin: the SDK is compiled with Kotlin 2.3 and pulls `kotlin-stdlib` 2.3.x, which the
  app's 2.0.21 compiler cannot read. A flag-on build therefore uses Kotlin 2.3.21 (chosen
  in `settings.gradle.kts` only when `-PtapToPay=true`); all other builds keep 2.0.21.
  `kotlinOptions.jvmTarget` is a hard error on 2.3, so the build uses the
  `kotlin { compilerOptions }` DSL (same JVM 17 target).
- minSdk: the SDK AARs declare 26 (app: 24). The overlay manifest uses
  `tools:overrideLibrary`; this is safe only because every SDK touch is behind
  `SDK_INT >= 33` (`TillApplication`, `TapToPayPlatform.create`).
- Manifest: the SDK adds Bluetooth, `ACCESS_COARSE_LOCATION`, `READ_PHONE_STATE`, NFC, USB
  features (all `required=false` except the permissions) and a separate `:stripetaptopay`
  process (the SDK starts a second `Application` there, so `TillApplication` returns early
  in it). The overlay replaces `ACCESS_FINE_LOCATION` (the main manifest caps it at API 30)
  and keeps NFC/telephony features optional so Play never derives `required="true"`.
- arm64 debug APK size: 45.3 MB without the SDK, 87.0 MB with it (+41.7 MB, mostly the SDK's native libraries; debug APKs, not release-measured; shipped builds are unaffected while the flag is off).

**Device minimums (Stripe docs, fetched 2026-11-16):** Android 13+, ARM, NFC, not rooted,
locked bootloader, security patch under 12 months, Google Mobile Services with the Play
Store, hardware keystore >= 100, Developer options off, location permission and
location services on. Emulators, the TECLAST tablet (Developer options on, no NFC recorded),
the iMin Falcon 1 (Android 11) and Fire tablets cannot take a live tap: the page sees
`supported:false` and renders nothing. Whether a *sideloaded* self-signed APK passes
Stripe's attestation is **unverified** (no Google approval step is documented; checklist D12).

**Code layout** (`com.universaltill.pos.tap`): `TapToPayCapability` (pure device rules),
`DevicepayCodec` (the JSON that crosses the gomobile boundary, strict in and out),
`DevicepayBridgeCore` (the Kotlin `internal/devicepay` Bridge: `Capabilities`/`Collect`/
`Cancel`/`Setup`/`ShowEducation`, plus the `Resolver`), `GoDevicepayBridge` (the thin
`mobile.TapToPayBridge`/`TapToPayResolver` adapter), `TapToPayFlow` (one payment: collect
window 18 s, hard deadline 24 s, never `declined` on a timer once confirm began, late results
kept), `TapToPayEngine` (single-flight, persisted pending/paid records), `TapToPayShell`
(registers the bridge while the Activity is started). Interfaces `Reader`, `CloudApi`,
`PendingStore`, `Scheduler` have fakes in `src/test`.
`src/ttpStub` (no-op) and `src/ttpReal` (`StripeTerminalReader`, `TillApplication`,
manifest overlay) are chosen by the flag. Cloud calls go through Go
(`Mobile.tapToPayCloud("stripe", op, body)` -> `internal/paybroker.Call`, the one forwarder
shared with iOS): the device credential and the op allow-list stay in Go. Ops used:
`connection_token` (`{secret}`), `onboarding_status` (`{onboarded, charges_enabled,
location_id}`), `session_create` (`{client_secret, amount_minor, currency}`). The cloud
creates the PaymentIntent; `StripeTerminalReader` retrieves it by client secret and
collects only on a fresh `requires_payment_method` intent of exactly this amount. Same
decision table as iOS for an intent the cloud returns for a retried key: `succeeded` (matching
amount) is reported approved without collecting; `processing`/`requires_capture`/
`requires_confirmation`/unrecognised status, a mismatch on a moved intent, or a failed read-back
is `pending` with an unresolved record (never declined, never collected, never recreated);
a `canceled` intent is declined `intent_canceled`: a new attempt needs a NEW idempotency
key. A reader connect that never finishes (discovery that ends with nothing, a connect that
never calls back) is aborted after 45 s (`ConnectAttempt`).

**No page API (ut-docs#6533).** The path is plugin -> `internal/devicepay` (Go) -> this
bridge -> Stripe Terminal, exactly as on iOS: the amount, currency and idempotency key are
the till's own sale as Go sends them (`devicepay.Request`), never anything the web page
supplies. The old `window.AndroidTapToPay` WebMessage bridge, its origin lock and its
message protocol are gone: no `addWebMessageListener`, no `addJavascriptInterface`, so there
is no origin to lock. The shell registers the bridge with Go (`Mobile.setTapToPayBridge`,
`setTapToPayResolver`) in `onStart` and clears it in `onStop` (not `onPause`: Stripe's tap
screen pauses the Activity mid-payment). Results use the main branch vocabulary:
`approved` (always with a provider transaction id), `declined`, `cancelled`, and `pending`
for anything unsure (an unknown outcome is never declined, #6439). The verdict is advisory:
a sale is recorded only when the payment plugin verifies the PaymentIntent server-side.
`Setup` (manager-gated by its Go caller) asks for the location permission, shows the
education text, opens the NFC or location settings screen when one is off, and connects the
reader. `resolve_unknown` is `devicepay.ResolveUnknown`: Go refuses anyone who is not a
manager (`ReasonForbidden`) before the app is reached; the app then drops that key's
unresolved record, which unblocks other baskets (until then they are declined
`unknown_pending`; the same key is `pending/outcome_unknown`). Repeating a paid key returns
the stored approval and never charges again; the same key with another amount is
`key_mismatch`. No card data is in any message; amounts are 1..9,999,999 minor units.

### Local signed flag-on APK for a device test (owner only)

For a sideload test on an NFC Android 13+ phone (the TECLAST P50T has no NFC),
`android/scripts/build-tap-to-pay-apk.sh [versionName]` builds a signed `arm64` release APK
with `-PtapToPay=true`. Set `ANDROID_KEYSTORE_PATH`, `ANDROID_KEYSTORE_PASSWORD` and
`ANDROID_KEY_ALIAS` (the release key; the keystore stays outside the repo, nothing is
written or echoed). It exits 2 before building if one is missing, then:

```sh
android/scripts/build-tap-to-pay-apk.sh 0.0.0-ttp    # optional UT_TTP_OUT=<dir> copies the APK
```

It runs `guard-android-tap-to-pay-flag.sh`, builds, checks the manifest (`REQUEST_INSTALL_PACKAGES`,
`NFC`, the update FileProvider), runs `apksigner verify` and requires exactly one signer whose
SHA-256 is in `app/apk-signer-sha256.txt`, then prints the APK path and its SHA-256. Its test is
`android/scripts/build-tap-to-pay-apk_test.sh` (stubs, no SDK or keystore).

This is **not a release**: `release.yml` stays flag-off, the approval marker is owner-only
(ADR-0125 Amendment 1), there is no store path (ADR-0198), and the script never uploads or
tags. Whether Stripe's attestation accepts a sideloaded build is still unverified (D12 above).

## Reader mode: this phone as the card reader for a main till (ut-docs#6538, ADR-0198 §6, dark)

`-PreaderMode=true` (default OFF, and it needs `-PtapToPay=true`: the collect runs on the Tap to Pay engine) enables
`ReaderActivity`, a second launcher entry that runs in its own process (`:reader`): it never starts the till's Go server
and stores no shop data. Package `com.universaltill.pos.reader`: `ReaderPairing` (TLS-only pair request, the code the
manager compares), `SpkiPin` (trust exactly the pinned key; the bearer is never sent to another certificate),
`ReaderLink` (WebSocket to `wss://<main>/api/sync/link`), `ReaderSession` (frames, one collect at a time, 30 s link-loss
drop), `ReaderCloudApi` + `EnginePayments` (the SDK's connection token comes from the main over the link, the
PaymentIntent is the one the main created). Frame fixtures are shared with Go: `internal/fleetlink/testdata/reader_*.json`.
The bearer and pin live in the Android Keystore (AES-GCM); no card data is read, stored or logged (ADR-0127).

## On-reader app: the till on the Stripe Reader S700/S710 (ut-docs#7093, ADR-0235, dark)

A separate flavor `reader` (package `com.universaltill.pos.reader`, debug `...reader.sbs`; arm64, minSdk 29,
versionCode base*10+6, channel hard-wired `reader`). It is deployed by Stripe's Dashboard (Apps on Devices), never by
`release.yml` (`scripts/ci/guard-android-reader-flag.sh`; publishing needs `android/reader-release-approved.txt`).

- The flavor exists only when the Gradle invocation names a reader task (`assembleReaderDebug`, `testReaderDebugUnitTest`,
  `assembleReaderRelease`) or passes `-PreaderApp=true` (IDE sync). Only then does `settings.gradle.kts` lift Kotlin to
  2.3.21 (Stripe Terminal 6.0.0 metadata, as for `-PtapToPay=true`); every shipped build keeps 2.0.21 and has no reader
  variant.
- Payment: `onreader/AppsOnDevicesReader` (a `Reader` with `handsOffUi = true`) over the `AppsOnDevicesClient` seam; the
  only SDK file is `src/readerReal/.../StripeAppsOnDevicesClient.kt` (+ `ReaderApplication`). Same engine, flow, decision
  table (`tap/IntentDecision`) and devicepay bridge as Tap to Pay. The bridge stays registered while the Stripe Reader app
  is in front (ADR-0235 D7); a stop with no live payment still refuses `not_foreground`.
- Shell: `onreader/OnReaderShell` installs Go's per-process `ut_shell` cookie before the first load, intercepts
  `/reader/open/<name>` (Go checks the manager, then one of four fixed `stripe://settings/...` constants opens), pings
  `window.utReaderResume()` on start, and Back never leaves the app. `onreader/ReaderPolicy` switches off what the reader
  manifest no longer permits (wake/Wi-Fi/multicast locks, LAN mode, camera/mic, notification prompt, kiosk pinning,
  Bluetooth, TSE shell). A start failure (including Go not reporting channel `reader`) shows "tap to try again".
- Tests: `./gradlew assembleReaderDebug testReaderDebugUnitTest` (JVM: `src/testReader` FakeAppsOnDevices decision table,
  `src/test/.../tap/HandoffGateTest`, `src/test/.../onreader/OnReaderPureTest`). CI also runs
  `check-android-reader-manifest.sh` (Stripe permission allowlist `app/reader-permission-allowlist.txt`),
  `check-android-stripe-sdk.sh present-reader` and `check-android-apk-size.sh`.
- Not proven without the DevKit (blocked:env): everything the SDK, the Stripe Reader app and the S710 OS do; the owner
  checklist is the #7093 test sheet.

## Not yet done

- Screen recording in the bug-report panel on Android (MediaProjection)
  and an in-page camera viewfinder for catalog photos — both split out of
  ut-docs#1435 as their own cards; see that section above.

- Physical hardware integrations (printer/scanner/card reader) — the
  `runtime:"go"` process-spawning plugin type doesn't port to mobile at
  all (ADR-0023 §2); needs native adapters, not attempted here.
- A "stop the till" affordance in the UI itself (today the service just
  keeps running once started, matching a real POS terminal's actual
  requirement — but there's no in-app way to deliberately stop it yet
  short of force-stopping the app from Android's own app settings).
- A Play Store listing (deliberately not pursued — see "Signing &
  release" above).

## Main till keep-awake (ut-docs#7327, ADR-0228 Decision 4)

Only active while the shop's LAN setting is ON (this tablet is the main till).
OFF holds nothing and costs no battery. `KeepAwake.kt` / `SleepProtection.kt`.

- **Locks.** `TillService.setLanMode(true)` takes a partial CPU `WakeLock`, a
  `WifiLock` (`WIFI_MODE_FULL_HIGH_PERF` on every level) and the mDNS
  `MulticastLock`; `setLanMode(false)` and `onDestroy` release all three. A
  denied lock never stops the others or blocks pairing. Called by the Go
  bridge after `Mobile.start` and again after every service restart (the
  state is not stored on the Android side).
- **Screen stays on.** From Android 14 no Wi-Fi lock is documented to hold
  with the screen off, so while ON the till window keeps the screen on
  whatever the screen-awake setting says (`ScreenAwakeLogic.effectiveMinutes`).
  Real behaviour is unproven until the device gates pass; nothing here claims it.
- **Battery optimisation.** Play build: no `REQUEST_IGNORE_BATTERY_OPTIMIZATIONS`
  (removed in `src/play`, refused by `scripts/check-aab.sh`); the button opens
  `ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS`. Sideload / iMin builds
  declare it and fire the one-tap `ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS`
  prompt. `KeepAwake.batteryIntent()` picks by whether the manifest declares it.
- **No boot receiver.** After a restart or power cut the till stays down until
  someone opens the app (O-12, default off).
- **Status.** `TillService.sleepProtection()` returns Protected / Not fully
  protected: N to fix / Cannot check (never "Protected" while a check is
  unknown); `diagnosticsLine()` is the one diagnostics line.

What to tell the shop (wording per the UX spec, English keys
`settings.lan_access.android.keep_awake.*`): keep the charger plugged in; do
not switch the screen off with the power button; let the app run in the
background ("Unrestricted" / "Don't optimise" for Universal Till); stay on the
shop's Wi-Fi and turn off any Wi-Fi saving mode; open the till again after the
tablet restarts. On an iMin tablet also allow auto-start and background
activity (exact wording to be confirmed on the device).

Tests: `./gradlew :app:testArm64DebugUnitTest --tests '*SleepProtection*'
--tests '*KeepAwake*' --tests '*ScreenAwake*'` (JVM, fakes only).
