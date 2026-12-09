# Reader: vh fallback for dvh page heights (2026-12-09)

Owner report: on the Stripe S710 the Payment and basket tab with 2 items could not scroll to the pay button.

Cause: the S710 WebView (Chromium 95) has no `dvh` unit. `body.sale-screen { height: 100dvh; overflow: hidden }` was dropped, so the body grew to its content (954px on a 700px screen) with scrolling off. Proven on the device over CDP: injecting `height:100vh` made `.pos-container` scroll and put the pay button at y=687 of 700.

Fix: a `vh` line before each page-height `dvh` rule that had none (body, sale-screen, basket/products caps, plugin frame, two dialogs, the OSK-height rules). Test: `TestSaleScreenHeightHasVhFallback`.

Verified on the device with 0.1.6-dev: 2 items, basket tab scrolls, "Pay £8.00" and Back to sale reachable; item tiles four per row.

Independent review (Opus, different model from the Sonnet build): approve after fixes. Fixed: Medium, `.next-steps-card` (sale screen, capped so Pay stays on screen) had no vh fallback, added and pinned in the test; Low, basket fallbacks dropped the 18.5rem floor, now `max(38vh, 18.5rem)` / `max(45vh, 18.5rem)`; Low, login-screen and tour-content fallbacks added; Blocker, docs-shots surface record refreshed with the repo script (no pixel change: the screenshot browser supports dvh, so the later dvh line still wins, and reader.css applies only under `body.on-reader`). Accepted: a generic "every dvh has a vh" test is a follow-up; kiosk-only and margin dvh uses left alone.

Pre-flight: CSS only, no new strings, no SQL, no file writes. Verdict: ship. Deferred: other `dvh` uses inside already-guarded blocks were left alone.

Also: Plugins page "Import from file" hidden on the reader (native file input text follows the device language; picker is declined). Test: TestReaderHidesPluginFileImport. Other file inputs (vouchers, catalogue import, backup, key file) not checked yet.
