# Plugin settings guidance: guide popover, QR and Paste (ut-docs#4667, ADR-0121 S6)

Status: an independent Fable review found 0 BLOCKING and 6 SHOULD-FIX
findings plus 3 nits. All fixed, each with a test. The fixes themselves are
not re-reviewed.

## What changed

A plugin setting can declare `guide` (text from the plugin's own locales),
`guide_url` (https only), `paste` (text or secret fields) and `notice`. The
settings page draws a **?** button that opens a non-modal popover with the
guide, a QR code of the URL and the host name, and a **Paste** button that
appears only where the Clipboard API can read.

## Review findings (all fixed)

1. A refused `navigator.clipboard.readText()` was swallowed, so Paste looked
   dead (Android WebView grants only camera and microphone). Now the button
   hides and a status line says to long-press and paste
   (`plugins.settings.paste_denied`).
2. An empty clipboard wiped the field. Now the text is trimmed and an empty
   result changes nothing.
3. The input was found with a selector built from the plugin's key, which
   breaks on quotes or backslashes. Now the script compares `el.name` within
   the field.
4. First use of the Popover API in `web/ui`: without it (older Android System
   WebView, Safari before macOS 14) the guide rendered inline and its buttons
   did nothing. Now the script feature-detects
   `'popover' in HTMLElement.prototype` and otherwise keeps the guide hidden
   and toggles it from ? and Close (Esc closes it).
5. The new-tab guide link was suppressed only under `UT_KIOSK=1`, which
   Android never sets. Now `guideLinksAllowed` also suppresses it on a pinned
   Android kiosk (`kiosk.KioskPinned()`) and in self-order mode; those tills
   show only the QR and the host.
6. Missing tests: hostile guide text (a locale value with `<script>` and
   quotes) renders escaped; `applyGuidance` drops `http:`, `javascript:`,
   `data:` and host-less URLs at render; `paste:true` on a non-text type has
   no button; guide on a choice field; the kiosk assertion now checks
   `!re.MatchString(kbody)`. New Playwright spec
   `plugin-settings-guidance-4667.spec.ts` with its own seed
   (`e2e/seed_guidance_plugin`) stubs the clipboard (missing, denied, empty,
   ok) and removes the Popover API for the fallback.

Nits: `SettingDecl` is looked up once per row; the popover id carries the
scope (`ps-guide-<key>-global|register`), so a key stored shop-wide and per
till never shares an id; the visible host is the ASCII (punycode) form via
`golang.org/x/net/idna`, so a look-alike Unicode domain cannot pass for a
familiar one.

Also fixed: the earlier work-in-progress commit broke three existing tests
(`TestPluginSettingsTabs_NoTabsManifestUnchanged`: a blank line per field
from the tools call; two AI image hint tests: an unused `ps-notice` class on
the notice paragraph). The call now trims its whitespace and the class is
gone, so a manifest without guidance renders byte-identical markup again.

## Evidence (TDD)

- Go, red: `go test -count=1 ./internal/pages/ -run 'TestGuidance|TestApplyGuidance|TestResolveSettingNotice'`
  gave 4 FAIL (popover id without scope, link on pinned and self-order tills,
  host not punycode). Green after the fix: 11/11 PASS.
- Playwright, red (the spec run against the old template, serial mode off so
  every test runs): `npx playwright test --project=default tests/plugin-settings-guidance-4667.spec.ts --workers=1`
  gave 4 failed (denied, empty, trimmed paste, no-Popover fallback) and 2
  passed (missing clipboard, native popover). Green after the fix: 6 passed
  (Chromium, macOS, local run).

Gates: `gofmt -l .` empty, `go build ./...`, `golangci-lint run ./...` 0
issues, and guard-i18n, guard-i18n-meta, guard-rtl-logical-css,
guard-help-topics, guard-no-native-confirm, guard-no-showmodal,
guard-core-neutral, guard-fixed-dates and guard-data-access all pass.

## Open item

The user manual screenshot of the popover is not regenerated: `make docs-shots`
must run on Linux (font pinning, see `e2e/README.md`).
