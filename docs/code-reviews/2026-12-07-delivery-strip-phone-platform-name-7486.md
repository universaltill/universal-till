# Review: delivery strip on phones + platform name fallback (ut-docs#7486, PR #2947)

- **Branch:** `fix/7486-delivery-strip-phone-platform-name`. Commit `0b111825` (fix) plus the fix-round commit that adds this record.
- **Card:** ut-docs#7486 (T3 till delivery UI, epic ut-docs#6988). The UI itself shipped in #2865 (record `2026-12-01-delivery-t2-t3-6988.md`). This PR fixes the two defects a Tester run on `main` found when the card was checked before closing.
- **Authors:** Dev agents on Sonnet 5.5 (fix and fix round). **Design:** Architect + UX pass on Opus 5.5. **Tester:** two independent Sonnet runs (on `main` before, then on the branch). **Reviewer:** Opus 5.5, fresh context, in a separate worktree. The orchestrator re-checked the fix round.

## What shipped

- **D1, phone strip (≤480px).** The sale toolbar's search and edit buttons are `position: fixed` at the top of the viewport. `#delivery-strip` and `#notices-strip` come before `.nav` in `#ut-page`, which pushed the bar about 285px down, so the icons drew over the strip. `#ut-page > .nav { order: -1 }` draws the bar first again. DOM and focus order are unchanged, and the wide side-rail layout is unaffected. The strip is a compact grid on phones:
  - title and countdown;
  - platform · order number (up to two lines) with Open (at least 44px);
  - Has note, Mute and "Tap to turn on sound" on an optional third row.

  The strip is 166px at 360x740 (it was 285px). At 1024x600 it is 140px (128 before), because Mute now wraps onto its own row.
- **D2, platform name.** `deliveryPlatformName(locale, origin, aggregator)` uses `origin_channel`, then `aggregator`, then the new key `delivery.platform.unknown` ("Delivery platform"). The strip, board card, KDS row and kitchen ticket never show the plugin key. On the ticket, a printer charset that can't encode the translation falls back to English. `DeliveryStripHead` now carries the aggregator.
- e2e seed order E2E-D105 (aggregator only). The `delivery` Playwright project covers 360 en/fa and 1024. Help topic `channel-orders`: one sentence on the phone strip and one on the generic label.

## Findings

| # | Sev | Where | Finding | Outcome |
|---|---|---|---|---|
| T1 | Important (Tester on `main`) | `app.css` phone block, `base.html` order | Strip overlapped by the fixed toolbar icons and 285px tall at 360 | **Fixed** (`0b111825`); Playwright: bar at y=0, no overlap, strip ≤ 25% of viewport |
| T2 | Important (Tester on `main`) | `internal/pages/delivery_ticket.go` `deliveryPlatformName` | Raw plugin key on strip, card, KDS and ticket | **Fixed** (`0b111825`); Go tests on card, strip and ticket bytes |
| R1 | Important | `app.css` ~9182 | No-deadline order ("Accept as soon as you can") made the 360 page scroll to 390px wide | **Fixed** in the fix round: the countdown cell wraps and only the time is nowrap. New e2e en/fa test, seen failing first (scrollWidth 390) |
| R2 | Important | `app.css` ~9184 | Order number never visible on the phone strip ("Delivery pl…") | **Fixed**: the platform line spans columns 1–3 and clamps at two lines. New e2e test asserts the number is shown and not clipped, seen failing first (scrollWidth 226 vs clientWidth 98). Has note moved to the secondary row so the strip stays at 166px (the reviewer's layout gave 196 > 185 budget) |
| R3 | Minor | geometry spec comment | Baseline for main said 120px; it is 128 | Fixed |
| R4 | Nit | `web/ui/layouts/base.html` | Comment no longer described the phone order and focus order | Fixed |
| C1 | Important (CI, `2dd919a1`) | `e2e/tests/delivery-board-geometry-6988.spec.ts` | The 360 height and no-deadline tests failed in CI (strip 217px > 185): the delivery till never reaches a cloud, so 10 min after boot (`cloudSyncStaleAfter`) the strip adds its "may not reach this till" row, and CI reaches the `delivery` project ~40 min in | **Fixed (test only)**: both geometry tests serve the strip without the silent row (route swap, as the no-deadline test already did), so the budget no longer depends on wall-clock. Reproduced locally by aging `last_checkin_at` (241px), 12/12 after. The other CI reds (dialogs-osk-5334, join-scan-qr-3428, phone-layout-sweep-3297, portrait-no-clip-3060) were listed as flaky (passed on retry) and do not reproduce on the branch. Silent-state strip height on phones → epic follow-up line |
| R5 | Nit | `internal/print/kitchen.go` | `ChannelTicketOrder.Platform` doc still mentioned the plugin fallback | Fixed |

Checked with no finding: `order:-1` is scoped to `#ut-page > .nav` at ≤480, and the self-order pages don't use that layout. No-delivery phone pages (`/`, `/items`, `/settings`, `/open-orders`, `/help`, en and fa) render byte-identical to a main build (Tester 2). Also clean: RTL logical CSS; i18n (one key plus meta, English only); SQL only in `internal/data`; no file writes or paths (`os.MkdirAll` / `paths.Data` N/A).

## Verification

- **TDD, re-verified by the reviewer:** with the `deliveryPlatformLabel` fix reverted, 3 pages tests FAIL; restored, they pass. Tester 2 independently reverted both fixes in a scratch copy: 4 pages tests fail, the data test fails to build, and the phone Playwright tests fail.
- **Fix round:** the Dev ran 4 new Playwright tests failing first, then the `delivery` project passed 12/12. The orchestrator read the CSS diff and looked at the 360 fa screenshot: bar on top, full "Delivery platform · #E2E-D101", mirrored.
- **Go checks:** `go build ./...`, `go vet`, `gofmt` pass. `go test` passes on `./internal/pages` (Delivery|Kitchen|ChannelOrder), `./internal/data` (Delivery|ChannelOrder), `./internal/print` and `./internal/auth`.
- **Guards:** i18n, i18n-meta, rtl-logical-css, help-topics and docs-shots pass.
- **docs-shots:** only the topic and surface hashes in `manifest.json` changed. No existing shot shows delivery UI. A full `make docs-shots` in this container changed only font anti-aliasing (visually identical), so no PNG is committed.

## Not verified

- Real touch hardware and a real kiosk-mode till (kiosk was emulated with `body.kiosk`).
- German and Persian text length: ut-translations has no `delivery.*` strings yet, so RTL was checked with English fallback text.
- A physical ticket print.

## Follow-ups (epic ut-docs#6988 checklist lines)

- Contract wording: a direct delivery adapter should send its own `origin_channel` slug (`sales-channel-v1.md` §14, wording only), and the demo-delivery plugin should send it.
- Phone strip in the silent state ("may not reach this till") is ~240px at 360x740 (~33%): consider folding the silent line into the compact grid.
- Kiosk 15px body review and the Pi kiosk autoplay flag (from the card body).

Pre-flight: help topic → updated (`web/help/en/channel-orders.md`); docs-shots → hashes updated, no PNG shows delivery UI (n/a); `en.json` key → updated with `en.meta.json`; reference/contract → deferred → epic ut-docs#6988 checklist line (origin_channel wording); README → n/a (no stale text); mirrors → n/a (no cloud-mirror file); follow-ups → epic checklist lines above.

**Verdict:** APPROVE (after fixes R1–R5, all applied).
