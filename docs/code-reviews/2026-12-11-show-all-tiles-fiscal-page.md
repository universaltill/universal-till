# Show all Menu tiles, Fiscal / TSE provider page on by default, Kitchen stations for food service

Scope: three owner-reported gaps in v0.39.0. Developer + combined Tester/Reviewer notes (2026-12-11).

## A. Settings > Hidden menu tiles lists every tile
- New shop-wide setting `menu.user_hidden_keys` (the `menu.` prefix is shop-wide, synced through the main till; written with `saveShopSettings`, so an additional till writes through the main till and a refused or unreachable main till writes nothing locally, exactly as `menu.restored_keys`).
- `allMenuTileRows` lists every tile the viewer could have (core and plugin pages), with state Shown / Hidden by you / Hidden for your shop type. The six Administration-group tiles live inside the Administration tile and are not rows of their own.
- `POST /api/settings/menu/tile-hide` and `tile-show` (manager gate, `canPerform settings`). A tile a shop type or plugin hides is shown through the existing restored set; any other through the shop's own hidden set. The Settings tile can never be hidden (no button, refused if posted).
- The Menu renders without a user-hidden tile; its route stays reachable by URL. A manager sees an always-visible "Choose which tiles to show" link under the grid (a cashier does not).
- Both POSTs are denied in the demo (route classification test).
- Ported only item 13 of the 2026-12-07 debug build; nothing else from that worktree (the satellite-rule change contradicts ADR-0086 and was left out; the cloud tile had already shipped).
- Goldens: only `salon_golden/menu.html` changed (the new link, copied from the test's own output, diff is exactly the link line plus a blank line).
- e2e: `template-menu-service-legacy-6332` row locators scoped to `.menulayout-hidden-section` (the page now has a second table with the same key input); `template-matrix-6332` cafe row updated (see C).

## B. Fiscal / TSE provider page default ON
- `DE_TSE_PROVIDER_CHOICE_ENABLED` now defaults to true; `false`, `0`, `no`, `off` still turn it off. Same flag also feeds the unsigned-sales tile and the hardware-card boot wiring, which still need the build tag and the shop's provider choice, so nothing starts a card by itself.
- Tile predicate `signing_provider_choice` is unchanged otherwise: manager gate (`settings`) AND flag AND a market that lets the shop choose (`fiscal.SupportsSigningProviderChoice(store.country)`, today Germany). No plugin condition. So the tile appears for a manager when the shop's country is DE; a GB shop does not see it.
- Tests: `TestDETSEProviderChoiceDefaultsOn`; help topic `hardware-tse`, `pos.env.example`.

## C. Kitchen stations for a cafe
- `cafe` template had `/kitchen-stations: advanced` (tucked under More); now `essential`; the template version stays 1 (the generated Items-classes file pins it and the menu hides are derived live). `hospitality` (Restaurant or bar, extends cafe) already had it essential. Shop types offered by the wizard: retail, cafe, hospitality, service, market_stall, other. The tile stays manager-only (`settings` predicate) in every type.
- Now shown on the Menu: cafe, hospitality. Still tucked: retail, service, market stall, other (unchanged). Tested per type against the real Menu render (`TestKitchenStationsOnMenuPerShopType`) and the template tier (`content_test`).
- Existing shops: the Menu hides are derived from the shop's current template when the Menu is built, so an existing cafe shop gets the tile after updating and restarting, no re-apply needed. Apply-once seeds are unaffected; no version bump was needed for that.

## Not verified
- Not driven in a browser or on Android; the docs-shots screenshots are regenerated in the Linux container (see PR).
