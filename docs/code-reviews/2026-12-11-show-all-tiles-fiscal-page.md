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

## Independent review follow-up (2026-12-11)

Reviewer verified: build/vet/gofmt, targeted tests, 8 guards, and 5 revert-checks fail as expected (menuTileProtected, cafe advanced, deChoice false, manager gate, menu filter). Driven run on :18097: an existing cafe shop created by the old binary gains Kitchen stations on the new build without a re-apply (the unbumped template version is fine, the ledger version is never compared); Settings, forged and oversized keys are refused; DE shows Fiscal/TSE and Unsigned sales, GB shows neither (404); 1024x600, 390px and fa RTL show no overflow; legacy-6332 5/5, matrix-6332 16/17 (F4).

| # | Sev | Finding | Fix |
|---|-----|---------|-----|
| F1 | medium | Only `/settings` was protected from Hide | `menuTileProtected` = `uislot.IsProtectedMenuKey` (ADR-0088 Decision E: Administration, fiscal register/device, Journal, Settings, Plugins, Help, Report an issue). Those rows read "Always shown", no button; tile-hide refuses them. Test per key. |
| F2 | medium | With the provider page on by default, unavailable provider cards gave no reason | Managed card says it is planned; cloud card says it needs the Germany tax plugin installed and enabled with signing permissions, with an "Open Plugins" link. New i18n keys (en + meta), no compliance claims; empty-state test. |
| F3 | low | Demo allowed the page but denied the POSTs | Demo renders the state list read-only, no Hide/Show buttons; test. |
| F4 | low | cafe/hospitality matrix lacked `/customers` | Added to both `hidden` lists in `template-matrix-6332.spec.ts`. |
| F5 | low | Table width not applied; old hidden section had no heading | `.menulayout-all-section table.table { display: table }`; new heading "Hidden by your shop type or a plugin". |
| F6 | low | hardware-tse help said the page is on the Menu | Says Menu > Administration. |

Left as is: the shop-type-renamed tile label is not shown in the list (it shows the core label; renaming stays visible on the amended-tiles section).

Not verified: Android, a real cashier PIN session in a browser, German long labels, a live main/additional till pair, the demo driven in a browser.

Info accepted: stale hidden keys are bounded; the synced value is parsed leniently like `menu.restored_keys`; CSRF protection is SameSite=Lax like the other settings POSTs; concurrent saves are last-write-wins.

## Owner decision: the provider page needs the signing plugin
- The Fiscal / TSE provider tile, page and its POSTs now answer on one condition set (`signingProviderAvailable`): the flag is on (default), AND the shop's market lets a shop choose (`fiscal.SupportsSigningProviderChoice`, from the obligations table; Germany today), AND a fiscal signing plugin is installed, enabled and loaded (an active owner of the `fiscal.sign.ask` extension point whose module is not marked broken). No plugin id and no country list in the predicate. Anything else: no tile, and the page and POSTs return 404.
- The "unsigned sales" tile keeps its own rule: manager AND (the same provider-choice condition OR this till already holds an unsigned sale), so a shop with unsigned sales can always reach the export.
- The unavailable cards stay honest for the installed case: the cloud card says the installed add-on does not offer the provider, or is not loaded, or its permissions are not granted, with a link to Plugins to check it.
- Tests: DE without a plugin has no tile and the page and POST return 404; DE with an enabled plugin shows the tile; the same plugin disabled shows none; flag off none; GB with the plugin none.
- Pages-package targeted tests only for this commit (full suite not re-run, owner debug-mode instruction).

## Finished on 2026-12-21 (leftovers ship)
- Commits 1 and 2 of this branch reached `main` earlier through a branch merge; only the owner-decision commit above (`signingProviderAvailable`) was still open. `origin/main` merged in: the provider and connect pages keep main's titled "Not available on this till" answer and use `signingProviderAvailable`; the queue-state connect tests from main are kept beside this branch's test.
- TDD re-checked on the merged tree: with the four implementation files taken from `origin/main`, `TestAdminPage_FiscalProviderTileFollowsFlagMarketAndSigner` ("DE shop without a signing plugin must not show the tile") and `TestFiscalProviderPage_404WithoutASigningPlugin` (GET 200, POST 303, want 404) fail; restored, both pass.
- Docs-shots: no rendered pixel changes (the docs till is not a German shop, so the provider tile is absent and the page answers 404 before and after); the `hardware-tse` topic hash and the surface record are refreshed without a capture.
- Open point for the owner (not changed here): `DE_TSE_PROVIDER_CHOICE_ENABLED` defaults to on in `internal/config/config.go` since this branch's first commit, while ADR-0226 Decision 10 (Accepted) still says default `false`. The ADR needs an amendment, or the default goes back to off.

### Independent review 2026-12-21 (Fable) and fixes
No blocking findings. Fixed, red first (each new or extended test failed against the previous commit, then passed):
- S3 (ADR-0226 Decision 6, "none" is a valid permanent state): `signingProviderAvailable` is now flag AND market AND (an enabled, not-broken `fiscal.sign.ask` owner OR a provider already chosen), so an owner whose add-on went away can still open the page and switch back to none. Red: `TestAdminPage_FiscalProviderTileFollowsFlagMarketAndSigner` ("a shop with a chosen provider keeps the tile") and `TestFiscalProviderPage_StaysReachableWhileAProviderIsChosen` (GET 404, want 200).
- S2: `POST /api/settings/fiscal-provider/signing` uses the same predicate (red: 303, want 404); the card page (`/ui/fiscal/device`) links to the provider page only where it answers (`TestFiscalDevicePage_ProviderLinkOnlyWhereThePageAnswers`, `tsecryptovision tsesim` tags; red: link shown). The card routes keep flag + market, so a shop whose add-on broke still reaches the card export.
- S1: the "not available" message names the add-on and the market; meta descriptions and comments updated; help topic and `pos.env.example` say a chosen provider keeps the page.
- S4: connect page GET and the broken-plugin case are pinned (`TestFiscalProviderPage_404WithoutASigningPlugin`, `TestFiscalProviderPage_404WithABrokenSigningPlugin`). N1-N4 fixed (comments, a discarded Scan error, env example).
- Not changed: N5 (the predicate runs twice per Menu render, about four small queries); satellites (ADR-0226 Decision 2, read-only view) now need the add-on enabled on that till too, unverified on a real satellite.
- Green: `go test ./internal/pages/ -run 'Fiscal|Signing|Admin|Menu|Connect|Unsigned'` and the same with `-tags 'tsecryptovision tsesim'`.

### CI follow-up 2026-12-21: German render audit

The German render audit failed on `/ui/settings/fiscal-provider` and its
Connect page: a German shop with no signing add-on now gets the "not
available" page, and its message had new English under an existing key,
which the audit treats as strict (a changed value never counts as overlay
lag). The message moved to a new key,
`settings.fiscal_provider.unavailable.needs_signer`, so the audit's
new-key rule defers it until Weblate adds the German text (ADR-0160
section 2). The old key is no longer used and was removed.
