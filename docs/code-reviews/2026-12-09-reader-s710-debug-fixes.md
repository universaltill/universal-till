# Review: on-reader app fixes found on the S710 DevKit (2026-12-09)

Part of ut-docs#7093 (ADR-0235). Found and verified on a real S710 (Android 10, WebView 95) with a debug build (`com.universaltill.pos.reader.sbs`, DevTools attached). Inline self-review; a fresh-agent review follows in the PR.

## What shipped
- **Stripe crash loop:** the reader's local till used port 8080's neighbour range that collided with Stripe's own server; it now defaults to 18480 and migrates a saved lower port (`mobile.go`, tests).
- **Old WebView (Chromium 95):** every `color-mix()` colour sits inside `@supports (color: color-mix(...))` with a plain colour kept in the rule (a `var()`-containing line is accepted at parse time and overrides a plain fallback, so a preceding fallback line does not work); `:has()` status-bar hiding gets a JS class twin (`sb-quiet`), pinned by `TestAppCSS_ColorMixOnlyInsideSupports` and `TestStatusbarQuiet_JSListMatchesCSSHasList`.
- **Sell screen:** status bar no longer sits over the pay bar; non-sale pages keep a one-row bar; the pay bar spans the row; a "Back to sale" button closes the pay sheet; tiles are 4 per row on the reader.
- **Kiosk:** `releaseKioskLock()` no-ops on the reader (fixes the endless "Launching" screen).
- **Item photo:** the in-page viewfinder (same remembered camera, Switch camera button) is used on the reader; Capture fills the upload field (JPEG verified on the device); the picker-only buttons are hidden on the reader.
- **Image picker:** the reader declines file choosers (`ReaderPolicy.allowsFilePicker`) instead of opening a gallery that never returns.
- **Camera barcode scan (ADR-0235 amended, ut-docs PR #8030):** CAMERA no longer removed or forbidden; microphone still denied; the scanner defaults to the back camera with a remembered "Switch camera" button (key `scan.camera.switch`), asks for 1920x1080 with continuous focus (the default 480x640 could not read a barcode), and uses the bundled decoder (the native `BarcodeDetector` needs Google Play services and its probe killed the app); `qr-scan.js` and the scan markup are served on the reader.

## Findings
- Fixed during the work: fallback line ordering for `color-mix`, first status-bar attempt, pay bar in the narrow grid column, native detector crash, back camera returning black frames (it was covered), 480x640 stream too small to decode.
- Accepted: the reader's first load is still about 8 s; the Stripe plugin label key shows raw until the plugin updates (cloud fix for plugin downloads merged as ut-cloud#1369).

## Verification
Gate: `go test ./...` fails only `TestVendoredSchemaIsCurrent` and `TestChannelOrderVendoredSchemaIsCurrent` (stale sibling checkout, not touched); the items-rail golden was regenerated because the item form gained the viewfinder switch; 17 macOS-only guard scripts fail identically on clean origin/main (BSD tools), CI is their check. Driven on the device: pay sheet, Back to sale, 4-column tiles, variant dialog, camera preview (front camera, mean brightness 108), no crash. Unit: `OnReaderPureTest` (camera allowed, microphone not), Go tests for the port and CSS/JS pins. The bundled decoder read a generated EAN-13 in 61 ms and a live full-HD frame decodes in about 220 ms; a real barcode held to the camera was not run.

Verdict: accepted pending CI. Pre-flight: i18n key `tender.back_to_sale` has English plus `en.meta.json`; no new strings otherwise.

## Also in this PR (main CI red since #2852, same fix as PR #2963)
`tools/gen-licenses/mobile.go` lists `stripeterminal-appsondevices` (+ `make licenses`), and `android/i18n/strings.meta.json` describes `reader_start_failed`. Both are needed for this PR's `build` job; they overlap #2963, whichever lands second merges trivially. Still red on main and not touched here: `guard-core-neutral.sh` (cryptovision lines, owner decision per #2963).
