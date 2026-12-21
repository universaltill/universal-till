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

- Before 2026-12-20 a removal only wrote a `shrinkage_events` row and an audit row, so the first draft of the hints said "Not charged, logged as ...". The owner then decided (2026-12-20) that Comp and Waste must take the item out of stock and Void must not (a void is an entry mistake: nothing left the shop). The hints, help and permission text now say exactly that.
- Stock change: `POSRepo.RecordShrinkageRemoval` (internal/data/shrinkage_repo.go) writes the shrinkage event and, for comp/waste on a stock-tracked catalogue item, ONE `stock_movements` row (type = the reason, quantity negative, `shrinkage_event_id` set, migration 164 (first written as 163; renumbered when main shipped 163_fiscal_sign_journal) with a unique partial index) in one transaction, through the sale path's own primitives (`UntrackedByKey`, `CurrentQtyBatch`, `RecordStockMovementsBatch`; variant wins over item). Called from `/api/pos/remove` and from the quantity-reduction branch of `/api/pos/line` (reduced qty). Void, untracked items and ad-hoc lines log the event only. A repeat with the same event id is a no-op.
- Negative stock: the sale path refuses a sale that would go negative; a removal must never be refused, so when the shop forbids negative stock the movement is clamped to what is on hand (none at 0); when allowed it goes negative like a sale.
- Not covered, said plainly: New Sale clearing a basket (cleared_baskets) does not move stock; sale modifiers/bundles/recipes have no stock of their own in the sale path, so there is nothing more to decrement; no item stock-history screen exists, the movement is in `stock_movements` and the audit log; paid-shop cloud sync carries on-hand stock levels in the catalog snapshot, not individual movements.
- Void = mis-ring or order change; Comp = item handed over free of charge (goodwill); Waste = spoiled, dropped or kitchen mistake (never reached a customer). Matches the constants' own comments.

## Docs-shots

No tracked screenshot opens the reason sheet (it is a closed `<dialog>` in every shot, and the CSS is scoped to `.shrinkage-reason`). The manifest was refreshed with `e2e/tests-docs/write-manifest.js` (two topic hashes and two surface hashes, 4 lines, no PNG touched). Not regenerated on Linux, so "no pixel moves" is argued, not measured.

## Verification

Author gate: gofmt clean, go build, go test of internal/pages, pos, httpx, manual, web (green), golangci-lint 0 issues; guards i18n, i18n-meta, rtl, help-topics/terms/drift/breadcrumbs, compliance, competitor, showmodal, mail, fixed-dates, private-links, docs-shots green; Playwright 203 passed (basket, shrinkage, popup, touch-target and rail specs plus the new spec). Screenshots (1280, 800, 360, RTL) were taken for the owner.

Independent combined Tester + Reviewer (fresh agent): no blockers. Medium: confirm the engine's line removal has no stock side effect before claiming it in help. Confirmed: `Service.RemoveLine` (internal/pos/service.go) touches only the in-memory basket, no stock or DB access. Low, fixed: Comp hint now says "logged as a comp" (the report names it Comp, not free). Low, left: the Void arrow is not mirrored in RTL (cosmetic); dark and monochrome themes were not rendered (white text on fixed colours, so contrast does not depend on the theme).

## Stock change: tester + reviewer (2026-12-20)

Fixed: a double tap on the same line now yields one event (event id = `remove:<LineKey>`, a twin request is a no-op); a failing stock write re-logs the event without a movement instead of losing the loss record; a replica never gates on stock it does not own (like its sales); `catalog.md` no longer says a comped/wasted tracked item can be deleted.
Left at that point (both closed in the next section): a replica's comp/waste reached only its local stock copy; no `stock.adjusted` event or linked-till nudge.

## Independent Fable review (2026-12-20)

Full record: `temp/fable-review-1220/shrinkage-3081.md` (outside the repo). 1 blocking, 4 should-fix, 8 nits. Each fix went red first.

- B1, blocking: migration 164 (then 163) was not replay-safe (`CREATE UNIQUE INDEX` without `IF NOT EXISTS`); `TestMigration034_UpgradesRealPre034Database` and `TestMigration034_FreshInstallHasSameShape` failed with "index ux_stock_movements_shrinkage_event already exists". Fixed with `IF NOT EXISTS`, checksum re-pinned (the migration was not on main yet).
- S1: a comp/waste on a joined till never reached the main till, and the next stock pull put it back. Fixed the way a sale's stock decrement travels: the push tick journals the till's comp/waste stock movements (`POST /api/sync/shrinkage-stock`, cursor `sync.shrinkage_stock_push_cursor` started at join, rewound by a main-till journal epoch, sent by a re-join replay); the main till applies each once by event id at the reporting register's location, never refused on stock, and the joined till's stock pull waits while one is unsent. Only the stock effect travels; `shrinkage_events` stay per-till. Red tests: `TestSyncPushTick_ReplicaCompAndWasteReachMainStockOnce`, `TestSyncShrinkageStockAPI_AuthValidationIdempotency`, `TestSyncPullTick_StockCorrections_SkippedWhileShrinkagePending`, `TestRejoinSendsUnsentCompWasteStockToTheNewMainTill`, `TestApplyReplicaIdentityStartsShrinkageStockPushCursorAtJoin`, `TestShrinkageStockCursorRewound_7598`.
- S2: no `stock.adjusted`, no nudge, no negative-stock Problem. Fixed: both the till where it happens and the main till applying a journaled one publish `stock.adjusted` (reason `comp`/`waste`), request a push / nudge linked tills, and raise the sale's negative-stock Problem on the till that owns stock. Red tests: `TestRemoveHandler_CompPublishesStockAdjustedAndRequestsPush`, `TestSyncShrinkageStockAPI_PublishesStockAdjusted`, `TestRemoveHandler_NegativeStockAfterWasteSurfacesProblem`.
- S3: a clamped removal (negative stock forbidden) left the report and the stock ledger apart with no trace. Fixed: a Problems warning. Red test: `TestRemoveHandler_ClampedRemovalSurfacesProblem`. A failed stock write already logs at Error level, which the Problems panel shows.
- S4: added the clamp, replica, weighed-quantity (`TestRecordShrinkageRemoval_WeighedQuantity`, green on first run: coverage, not a fix) and migration-replay coverage above.
- N3: the movement's audit row now names the reason and event (`TestRecordShrinkageRemoval_MovementAuditNamesReason`). N4: the `RecordStockMovementsBatch` comment names both callers.
- Left, said plainly: N1 (a repeated event id ignores a changed reason/quantity; LineKeys are UUIDs and a removed line does not come back), N2 (the reset archive does not carry `shrinkage_event_id`; archived rows come back unlinked, stock is unaffected), N5 (positional arguments), N7 (fixed colours; Void arrow not mirrored in RTL), N8 (the version follows v0.44.1, cut by the release agent).
