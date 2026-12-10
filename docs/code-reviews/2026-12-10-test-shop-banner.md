# Code review: TEST (sandbox) shop banner on the till (ADR-0204, ut-docs#6739)

- Date: 2026-12-10
- Card: ut-docs#6739 (till side of ADR-0204, banner only)
- Author: Sonnet 5.5
- Tester + Reviewer: one combined independent pass (Sonnet 5.5, not the author's session), uncommitted worktree `feat/test-shop-chip`

## What shipped

- `internal/entitlement`: `KeyTestShop` (`entitlement.test_shop`), `TestShop()` reader, `Block.Test` raw field. Only a JSON boolean is cached; absent, null or a wrong type keeps the last value (a failed cloud read never flips a test shop to live).
- `internal/pages/test_shop_chip.go` + `web/ui/partials/test_shop_chip.html`: `GET /ui/test-shop-chip` renders the banner only when the cached flag is exactly `true`.
- `web/ui/layouts/base.html`: `#test-shop-banner-mount` above `<main>`, `hx-preserve`, polled every 60 s. Deliberately a banner, not a footer chip (ADR-0193 decision 11: footer list only shrinks).
- Route classification: `backgroundPollPaths` + `shellGetPaths` (auth middleware) and `demoAllowedRoutes`.
- CSS `.test-shop-banner` / `#test-shop-banner-mount:empty{display:none}`; i18n `test_mode.banner`, `test_mode.banner_title` (+ meta, areas); `plugin.secret.*` reworded from "my." to "your cloud account"; help topic `test-shop.md`; goldens (+1 mount line); docs-shots surface hashes refreshed via the escape-hatch script.

## Verification (Tester)

- `go build ./...`, `go vet` on the three packages, `go test ./internal/pages ./internal/auth ./internal/entitlement`: all pass (pages 361 s, auth 4.9 s, entitlement 0.7 s); also `guard-rtl-logical-css` and `guard-core-neutral` pass, `gofmt -l internal` clean.
- Guards pass: `guard-i18n`, `guard-i18n-meta`, `guard-notification-footer-chips`, `guard-docs-shots`, `guard-help-topics`, `guard-compliance-claims`, `guard-help-terms`, `guard-help-breadcrumbs`.
- Real run: binary built from the worktree, own temp data dir, `UT_AUTH=off`, port 18417, headless Chromium (Playwright from `e2e/node_modules`); flag set by writing `entitlement.test_shop` in the settings table. Killed afterwards.
  - Normal shop: endpoint returns 0 bytes; mount is `display:none`, height 0, no `.test-shop-banner` anywhere.
  - Test shop: banner on `/` (sale screen), `/menu`, `/settings`; 38 px bar, full content width beside the 80 px nav rail, no button/link inside (not dismissible), read as a shop owner: warning icon + words, white on violet, nothing clipped.
  - 1024x600: no page scroll (`scrollHeight == innerHeight`), status bar still at the bottom edge.
  - Boosted navigation (`/` to `/menu`): the mount node survived (`hx-preserve`), banner stayed.
  - Flag flipped to false then a poll: banner cleared (empty 200 swap works).
  - Chip request aborted (simulated outage): sale screen renders and barcode field works, mount stays empty. The banner can never block a sale.
  - RTL: `dir=rtl` banner still spans the content box; CSS uses logical properties only.
  - XSS: the partial uses `html/template`, text comes only from locale keys, never from request or flag values; nothing user-controlled is rendered.
  - Locales fa/ar/de: only `en.json` exists in the checkout (Weblate fills the rest), the keys fall back to English; the German render audit idea cannot be run until Weblate delivers the keys. Not looked at: dark theme, kiosk layout, long German/Persian text.
- Not driven: a real cloud check-in carrying `"test":true` (cloud side not in this change).
- Known unrelated failures: `internal/channelactions` and `internal/cloudsync` `TestVendoredSchema*` (ut-docs checkout on a different branch), `*_test.sh` self-tests using GNU sed on macOS.

## Findings

| # | Severity | Finding | Outcome |
|---|----------|---------|---------|
| 1 | Low | `internal/pages/test_shop_chip.go` header comment still says "persistent TEST chip in the status bar"; the file and route are named "chip" but it is a banner above the page. Misleading for the next reader. | Reword the comment (route name may stay) |
| 2 | Low | `base.html`: the new mount was inserted between the "Name your shop" comment block and its mount `#shop-name-notice-mount`, so that comment now documents the wrong element. | Move the new block above the shop-name comment |
| 3 | Low | The banner arrives after `load` (first poll), so on a test shop the sale screen content shifts down about 38 px once, shortly after page load (not on empty/normal shops, and not on boosted navigation thanks to `hx-preserve`). | Accepted: a one-off shift, never blocks a sale. Optional later: render the mount pre-filled server-side |
| 4 | Info | Colours `#fff` / `#7c3aed` are literals, not design tokens (contrast about 5.7:1, passes AA). | Accepted; swap for a token if one exists later |
| 5 | Info | ADR-0204 also lists the receipt line, customer display/kiosk strip and `test_mode` on till rows; this change is the till banner only. The code comments say so; the help text mentions "receipts are not valid receipts", which is true only once the receipt line ships. | Accepted: follow-up cards for receipt line and strip; make sure they exist before merge |
| 6 | Info | Test file test_shop_chip_test.go asserts the English words and the testid, not the title attribute or the mount in base.html; the golden diff covers the mount. | Accepted |

No security, offline-first, core-neutrality (no provider name in core), `showModal` or RTL issues found. Footer-chip-to-banner move is consistent with ADR-0204 ("persistent, non-dismissible TEST banner ... on the till") and ADR-0193 decision 11 (`guard-notification-footer-chips` passes, allowlist untouched).

Verdict: **approve after the two comment fixes (findings 1 and 2); both are comment-only.**

Pre-flight: help topic `test-shop.md` added; reference n/a; README n/a; en.json/en.meta.json keys added (English + meta only, ADR-0160); mirrors n/a; ADR-0204 followed; review record: this file. Deferred → ut-docs#8080: receipt line, customer display/kiosk strip, test_mode stamp.
