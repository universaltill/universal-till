# Review — basket Price/Total headers never break mid-word (ut-docs#7790)

Pre-flight: till user-visible behaviour: basket Price/Total headers stay on one line (clipped with an ellipsis if a translation is too long); help prose: n/a (no described behaviour changed); docs-shots: regenerated (20 basket screenshots + manifest, Linux Playwright 1.61.1 image with the reference fonts, 240 passed, `guard-docs-shots.sh` passes); `reference/` page: n/a; `en.json`: no key added, `basket.col.price`/`basket.col.total` described in `web/i18n-meta/en.meta.json` (max_length 8), baseline lines removed; README: n/a; ADR: n/a; migration: none; signing/manifest mirrors: n/a; review record: here; follow-ups: none.

**Card:** universaltill/ut-docs#7790 (end-user report, German UI: "GESAMT" broke as "GESAM / T").
**PR:** universal-till#2879.

## Change
- `web/public/app.css`: `.basket th:nth-child(3/4)` no longer `overflow-wrap: anywhere`; letter-spacing 0, `.7rem`, start padding `.1rem` (end padding kept → still end-aligned with the amounts), `white-space: nowrap; overflow: hidden; text-overflow: ellipsis` so a longer word clips in its own cell and never overlaps the neighbour. Stale comment fixed.
- `web/ui/partials/basket.html`: `title` on both headers (full text).
- Tests: `web/basket_header_wrap_test.go` (static guard: no break-anywhere on any `.basket … th` rule; nowrap/overflow/ellipsis/overflow-wrap normal present); `e2e/tests/basket-header-wrap-7790.spec.ts` (rendered layout: de/tr/ar headers at 1280/1024/901/600/481/360 × ui_scale 1/1.5/2, LTR+RTL — one line, not clipped, no overlap; an overlong pair stays one line without overlap).

## Earlier review (Opus, cloud lane, on the first commit)
Findings 1–3 (headroom on DejaVu Sans + non-overlapping fallback + key max_length; real layout e2e; stale comment) fixed here. Nit 4 (headers `.7rem` vs `.75rem`) left as is — needs UX sign-off and is cosmetic.

## Independent review (Sonnet, this branch)
No important findings. Nits: guard should assert `overflow-wrap: normal` — fixed; unused `wraps` field in the spec — removed; `max_length` 8 vs 7 — kept at 8 (shipped ar "الإجمالي" is 8; longer clips gracefully); container-tier coverage not asserted explicitly — accepted (widths 600/481/360 cover the tiers); `title` only helps mouse users — accepted.

## Verified
`go test ./web/` green; `guard-i18n-meta.sh`, `run-docs-shots-guard.sh`, `guard-docs-shots_test.sh` green; regenerated `tr/sell.png` inspected: FİYAT/TOPLAM one line, end-aligned with the amounts. Local e2e could not boot (macOS Xcode licence not accepted); the spec runs in CI's `playwright` job.
