# Review: shrinkage reason sheet icons and hints (2026-12-20)

Owner request: the "Why is this line being removed?" sheet showed three identical red text buttons, and "Comp" was not understood.

## What changed

- `web/ui/partials/basket.html`: each reason button now has an icon from the till's inline SVG set (`icon` template function, same `.btn-ico` idiom as the rest of the till): Void `rotate-ccw`, Comp `gift`, Waste `trash-2`. No new icon dependency; all three were already vendored in `internal/httpx/icons.go`. A one-line hint sits under each label. The accessible name stays the label (`aria-labelledby`), the hint is the description (`aria-describedby`), so assistive tech and existing role-name lookups keep working. The `.btn.danger` class stays so older specs still match.
- `web/public/app.css`: Void slate, Comp violet, Waste red (white text, all at least 4.5:1: 7.6, 7.1, 4.8), 44px minimum height, wrapping text, logical properties only (RTL mirrors), a visible focus ring.
- Keys `shrinkage.reason.{void,comp,waste}_hint` in `web/locales/en.json` with metadata (`review: standard`, `max_length: 80`) in `web/i18n-meta/en.meta.json`. English only.
- Help: `web/help/en/reports.md` (Shrinkage & Loss section) and `web/help/en/sell.md` (step 3) now say what each word means.
- Spec `e2e/tests/shrinkage-reason-icons-1220.spec.ts`; release note `web/release-notes/en/v0.44.2.md`.

## Hint wording checked against the code

Read `internal/pos/shrinkage_reason.go`, the `/api/pos/remove` handler in `internal/pages/pos_api.go`, `internal/data/shrinkage_repo.go`, and `docs/code-reviews/2026-09-19-void-comp-waste-shrinkage-1465.md`.

- A removal only writes a `shrinkage_events` row (reason, item, qty, value) and an audit row. No stock movement is written for any reason: stock moves only when a sale completes, and these lines were never sold.
- Therefore the requested hint for Waste ("Stock is written off") and for Void ("no stock lost") were not accurate: nothing writes stock off. The hints say what the code does: the line is not charged and is logged under its reason in the Shrinkage & Loss report. The help text states plainly that none of the three changes stock counts.
- Void = mis-ring or order change; Comp = item handed over free of charge (goodwill); Waste = spoiled, dropped or kitchen mistake (never reached a customer). Matches the constants' own comments.

## Docs-shots

No tracked screenshot opens the reason sheet (it is a closed `<dialog>` in every shot, and the CSS is scoped to `.shrinkage-reason`). The manifest was refreshed with `e2e/tests-docs/write-manifest.js` (two topic hashes and two surface hashes, 4 lines, no PNG touched). Not regenerated on Linux, so "no pixel moves" is argued, not measured.

## Verification

Author gate: gofmt clean, go build, go test of internal/pages, pos, httpx, manual, web (green), golangci-lint 0 issues; guards i18n, i18n-meta, rtl, help-topics/terms/drift/breadcrumbs, compliance, competitor, showmodal, mail, fixed-dates, private-links, docs-shots green; Playwright 203 passed (basket, shrinkage, popup, touch-target and rail specs plus the new spec). Screenshots (1280, 800, 360, RTL) were taken for the owner.

Independent combined Tester + Reviewer (fresh agent): no blockers. Medium: confirm the engine's line removal has no stock side effect before claiming it in help. Confirmed: `Service.RemoveLine` (internal/pos/service.go) touches only the in-memory basket, no stock or DB access. Low, fixed: Comp hint now says "logged as a comp" (the report names it Comp, not free). Low, left: the Void arrow is not mirrored in RTL (cosmetic); dark and monochrome themes were not rendered (white text on fixed colours, so contrast does not depend on the theme).
