# Review: iOS share/print sheets, small-simulator smoke, xcode-27 job, zoom gaps (ut-docs#7448 #6652 #7446 #7453 #7449 #7451)

- **Cards**: #7448 (iOS smoke on iPhone SE 3rd gen + base iPad, sell-screen
  probe), #6652 (`simulator-xcode27` job on the hosted `xcode-27` image),
  #7446 (share sheet for exports), #7453 (print sheet), #7449 (Settings
  tree/tiles + six non-`<dialog>` overlays get the ADR-0122 zoom), #7451
  (`*-zoom-<n>` specs join the WebKit lane). Epics #3046 / #2939.
- **Author**: Dev on Sonnet 5.5 (two agents + one fix round). **Tester**: Opus
  5.5 (`temp/epic-ios/tester.md`, 4 defects, all fixed by the Dev fix round).
  **Reviewer**: Opus 5.5, one combined review for the batch (Fable unavailable;
  owner order). Different model from the author.
- **Dark launch**: #7446/#7453 behind the iOS build setting `UT_NATIVE_SHEETS`
  (default NO, Release pinned NO for it and `_INFO`, guarded by
  `guard-ios-tap-to-pay-default-off.sh`); #7449 behind the per-till setting
  `display.effects_zoom_extended` (default off, per-till by the
  `display.effects_` prefix, never synced).
- **Pre-flight**: help topic → n/a (both features dark; no shop-visible
  change while off except the honest "can't be saved from this app yet"
  notice on iOS blob exports, see below); `make docs-shots` → n/a; en.json →
  2 keys (`common.export.share_failed`, `common.export.unavailable_here`)
  with `en.meta.json` entries, English only; README (root) → n/a, `ios/README.md`
  updated (local opt-in for the switch); `reference/` → n/a; RTL → the only
  CSS is `background: transparent`; no new ADR (design.md).

## What was checked

- Full diff read (Swift shell, JS bridge callers, ut-motion observer,
  settings.html zoom hooks, Go switch, CI/workflow, guards, e2e config).
- **Bridge security.** `utShare`/`utPrint` exist only when the build switch is
  on (`NativeSheets.makeIfEnabled`), in the page world, with a reply channel.
  Both answer only the main frame whose security origin equals the web view's
  current page origin (scheme/host/port); print also refuses `/self-order`.
  The page's file name goes through `DownloadRule.safeFilename` (last path
  component, no `/ \ :` or control chars, no leading dot, 120 chars) into a
  fresh UUID directory under the app's tmp (`ShareTempStore`, never backed
  up, removed when the sheet closes, purged at launch): no path traversal.
  Payload capped at 50 MB before decoding. Print job name is a constant; no
  page string reaches a URL or a script (`shareFailed` is a fixed,
  argument-free script). Nothing leaves the device without the operator's tap
  in the system sheet.
- **Downloads.** Action/response `.download` is converted to `.cancel` +
  `webView.startDownload` (Tester-proven WebKit 27 gap); same data store, so
  only the till session cookie travels, and only to the till origin.
- **Switch off.** Swift: `sheets` is nil, every `sheets?.…` is a no-op —
  except the new response-policy delegate (finding 1, fixed). Go: shell
  signature and `<html>` unchanged while off
  (`TestShellSignature_ChangesOnlyWhenZoomExtendedIsOn`); setup.html loads
  ut-motion.js only `{{ if zoomext }}`. Always-rendered markup
  (`data-ut-overlay`, `data-ut-no-scrim`, `data-msg-share-failed`) is inert
  while off (Tester traced every overlay; scrim only follows `popupOpened`).
- **CLAUDE.md rules**: i18n keys + meta, no new `showModal`/native
  `confirm`/`alert`, no console leftovers, no physical-direction CSS, no
  inline handlers (guards green per Tester).
- **Smoke probe** compiled only under `DEBUG && targetEnvironment(simulator)`
  (pinned by `ios-start-path-guard_test.sh`); click selector passed as a JS
  argument, never concatenated.

## Findings

1. **important — fixed.** `TillWebView.swift` added a
   `decidePolicyFor navigationResponse` delegate that answered `.allow` for
   every response the sheets did not take, also with the switch OFF. WebKit's
   default without that delegate is `canShowMIMEType ? allow : ignore`; with
   `.allow` a non-displayable main-frame response (e.g. a backup
   `application/octet-stream` link) fails the provisional load with
   "cannot show content", which `mainFrameFailed` does not ignore, so the
   error bar would appear where today nothing happens: switch-off was not
   "today". Fix: fall through with
   `decisionHandler(navigationResponse.canShowMIMEType ? .allow : .cancel)`;
   `ios-native-sheets_test.sh` now pins that line and its self-test mutates it
   back to `.allow` (caught). Simulator Debug build with
   `UT_NATIVE_SHEETS=YES` compiles (`BUILD SUCCEEDED`).
2. **nit — fixed.** `guard-ios-tap-to-pay-default-off.sh` header listed rule 6
   before rule 5; reordered. Guard + self-test green.
3. **accepted.** The response path re-requests the attachment URL as a GET
   (`URLRequest(url:)`). Every POST endpoint that answers with an attachment
   (`/api/data/export`, `/api/reports/eod/range`,
   `/api/reports/archive/export`) is called via `fetch` → blob → `UT.saveFile`,
   never a form navigation, so no POST is replayed as a GET today.
4. **accepted.** `utShare`/link downloads are not refused on `/self-order`
   pages (print is). Those pages call neither and carry no download links;
   kiosk lock-down is tracked on #7455 (Guided Access).
5. **accepted.** `safeFilename` truncation at 120 chars can drop the
   extension of an absurdly long server name; server names are short and fixed.
6. **accepted, owner-visible.** With the sheets OFF, an iOS blob export now
   shows "Files can't be saved from this app yet. Nothing was exported."
   instead of the false "Downloaded" (UX-approved, ux.md U1). This is the one
   deliberate difference from today with the switch off.

## Extra verification (Reviewer)

- TDD re-check: removed `httpx.InitZoomExtended(...)` from
  `publishCachedSettings` → `TestPublishCachedSettings_PublishesZoomExtended`
  fails (`zoomext() = false after boot with the key set to true`); restored →
  passes.
- `go build ./...`, `go vet` (httpx, fxlevel, pages) clean; `internal/httpx`,
  `internal/fxlevel` green; targeted `internal/pages` run (zoom switch,
  overlay guards, cached-settings guard, salon golden, clear-on-close) green.
  The whole `internal/pages` package was not run locally (times out under
  machine load) — CI runs it.
- `ios-native-sheets_test.sh`, `guard-ios-tap-to-pay-default-off(_test).sh`
  green after the fixes.
- Not re-run by the Reviewer: Playwright (Tester: chromium full, WebKit zoom
  76/76, mutation-checked), 226 iOS unit tests, 4-device smoke (runs in ios-ci).

## Verdict

**Approve with fixes** (findings 1–2 fixed in this branch).

## Left for the owner

- Device check of the share and print sheets (iPhone + iPad, iOS 26 and 27)
  before `UT_NATIVE_SHEETS` is switched on for a release; then flip the
  Release pin in `ios/project.yml` and the guard.
- Device feel check of the extended zoom before `display.effects_zoom_extended`
  becomes the default.
- `simulator-xcode27` must be green on GitHub before it is made a required check.
