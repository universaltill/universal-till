# Fiscal / TSE provider menu tile, receipt wrap and wording

## What shipped
- Menu tile "Fiscal / TSE provider" (`/ui/settings/fiscal-provider`), predicate `signing_provider_choice` = manager gate AND `DE_TSE_PROVIDER_CHOICE_ENABLED` AND a market that lets a shop choose (the page's own 404 conditions), so the tile is never a dead end. Until now the page was reachable by address only.
- Receipt: every legal line wraps anywhere (`overflow-wrap`), so the 64-hex TSE serial no longer runs out of the card (seen on the Mac debug till, sales 7-8, fixed by sale 9).
- Receipt notice wording no longer says "security device": "Signing (TSE) not reachable or failed. This receipt was not signed." Neutral for cloud and hardware providers. English only (Weblate for other languages); key stays `review: legal`, owner/legal review of the English wording noted.
- #7925 label fix carried in the same branch (cashbox id label, help topics).

## Verification
- `TestAdminPage_FiscalProviderTileFollowsFlagAndMarket` (flag off, DE flag on, GB flag on); uislot row count 27 -> 28; menu/predicate registry tests pass.
- Driven on the Mac debug till: signed receipts render wrapped.

## Findings
- Accepted: the stale "Signing is failing" banner stays after a good sale until an owner sends a recovery receipt (by design).

Pre-flight: no new permission, no schema, no money code; English strings only; help topic updated.

## Tester + Reviewer (combined, 2026-12-10)

Scope: staged diff only; full gate already run by the orchestrator, not re-run. `guard-i18n.sh` and `guard-i18n-meta.sh` re-run: clean.

Checked in code:
- Tile predicate `signing_provider_choice` = `visible("settings")` AND `signingProviderFlagOn` AND `signingProviderMarket`; the page's `available()` guard (GET and `POST /api/settings/fiscal-provider`) uses the same two helpers plus `requirePage(..., "settings")`, so the tile can never open a 404/403. `menuCompositePredicates` entry present with base gate `settings`.
- Fragment wiring mirrors `/fiscal-register`: `IsFragmentSwap` -> `RenderContentFragment` + `writeAdminTreeOOB` (which no-ops for the /admin embed and in-page swaps); `fiscal_provider.html` defines `content`; plain GET still renders the full page. Joining `adminGroupOrder` makes the row fragment-capable automatically.
- No new en.json keys (3 changed values, meta entries already exist; `not_signed_notice` stays `review: legal`). No hardcoded strings, no real shop/person names, no secrets.
- Receipt CSS: `overflow-wrap: anywhere` is direction-neutral, so safe in RTL and long locales; it only adds break points.

Driven on the debug till (localhost:18081, flag on, DE), Chrome, 1400x864, light theme, English:
- `/admin`: Fiscal cluster lists "Fiscal register (Germany)", "Fiscal / TSE provider"; the row carries `hx-get` + `hx-target="#admin-panel"` + `hx-push-url`.
- Click: panel swapped in place (no page reload, JS marker survived), URL pushed to `/ui/settings/fiscal-provider`, highlight moved to the new row, one `#admin-tree`, no nested html/body/rail, no horizontal overflow.
- Plain GET `/ui/settings/fiscal-provider`: full standalone page, `?` help link to `/help/hardware-tse`.
- `/menu`: reached through the single Administration tile.
- Not looked at: dark theme, kiosk/10-inch size, RTL/fa and de locales, a flag-off or GB till (covered by `TestAdminPage_FiscalProviderTileFollowsFlagAndMarket`), the receipt wrap (not re-driven here; Dev drove it on sales 7-9). No buttons were pressed and no settings changed.

### Findings
- Medium, `web/help/en/hardware-tse.md:17`, `web/help/en/cloud-signing-connect.md:17,21`: the help says **Settings > Fiscal / TSE provider**, but the only way in is now **Menu > Administration > Fiscal / TSE provider** (there is no Settings entry). Stale path in the topic this change is meant to make reachable.
- Low, `web/locales/en.json` `settings.fiscal_connect.account_id.label/.invalid` + `web/help/en/cloud-signing-connect.md:17`: "CashBox id" and "Configuration > CashBoxes" are one vendor's terms on a screen and topic written as provider-neutral (the key's meta description still says the vendor is never named). Correct for the one cloud provider wired today; #7925 asked for provider-specific labels, so a second cloud provider will need its own key. Deferred.
- Low, no automated test for the fragment branch of the provider page (the admin test asserts the tile, not the htmx response). Covered by the driven check above. Deferred.

### Verdict
Approve after the Medium help-path fix (prose only, no re-test needed beyond the help guard).

### Deferred
- Provider-specific connect label/help when a second cloud signing provider lands (#7925 follow-up).
- Optional handler test: htmx GET `/ui/settings/fiscal-provider` returns the content block plus the OOB tree with the row `is-current`.
