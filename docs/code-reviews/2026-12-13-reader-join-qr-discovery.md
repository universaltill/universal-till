# Review: reader join QR crash, discovery tab, restart, pay-row labels (2026-12-13)

Owner reports on the Stripe S710 DevKit (reader app 0.1.14, WebView Chromium 95, no Play services).

## Root cause
- QR crash: `web/ui/pages/setup.html` is a standalone page (not `base.html`); its `<body>` never got the `on-reader` class, so the guard in `web/public/qr-scan.js` (`usableNativeDetector`) did not fire and `getSupportedFormats()` bound the WebView's native detector, which kills the app without Play services. Fix: body class on setup.html, plus an Android defence (`ReaderPolicy.REMOVE_NATIVE_BARCODE_DETECTOR_JS` at document start via `WebViewCompat.addDocumentStartJavaScript`, and in `onPageStarted` for old WebViews).
- Discover tab: restored on both join forms; role stays additional-only (no satellite/main radio; `till_role.go` refusal unchanged). Reader opens on the code tab (see finding 1).
- Restart: server on the reader no longer schedules the in-process restart; it answers `host:true` and the page calls `UTReaderHost.restartApp()` (Kotlin: bounded `Mobile.stop()`, relaunch intent, kill). Without the bridge the page says to close and reopen. Exact cause of the silent in-process restart was not reproducible off-device.
- Pay row: built-in reader renders "Card reader" / "Built-in reader" / Ready, no "Needs internet", no provider/iPhone text, no "Could not check".

## Tests
Go: `TestJoinForms_ReaderOffersAdditionalWithDiscovery`, `TestSetupJoinForm_ReaderOffersAdditionalWithDiscovery` (incl. on-reader body class), `TestPairingRestart_ReaderLeavesTheRestartToTheHost`, `TestJoinSuccess_CallsReaderHostOrSaysCloseAndReopen`, `TestReaderPicker_BuiltInRowIsReadyWithShortLabels`. Playwright `reader-join-never-touches-native-detector-7093.spec.ts`. Kotlin `OnReaderPureTest` (not run, no Gradle here).
Tester confirmed 5 tests fail without the fix. 

## Reviewer findings (different model)
1. MUST: ADR-0235 D5/5a (accepted) says no discovery/MulticastLock on the reader; the owner order of 2026-12-13 restores discovery. The ADR needs an amendment in ut-docs (owner decision), and the reader manifest removes CHANGE_WIFI_MULTICAST_STATE so mDNS browse probably finds nothing (explains the single 'Test Cafe'). Mitigation here: reader defaults to the code tab. Not changed: manifest/permission (Stripe allowlist question).
2. Fixed: `Mobile.stop()` bounded to 8 s. 
3. Accepted: relaunch via startActivity then kill (foreground app); AlarmManager variant left as follow-up.
4. Accepted: bridge is DoS-only, loopback-confined WebView.
5. Accepted: built-in reader always Ready (payment failures surface through the not_ready flow).
6. Minor: indentation and en.meta description fixed. Weak string-match tests acknowledged.
Also reported only: `device_role_unconfirmed` for ~15 s after join is the cloud waiting for the reader's next check-in; not changed.
