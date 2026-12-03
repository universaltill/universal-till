# Review: Items row demotion, dark (ut-docs#7429, epic ut-docs#6332)

Date: 2026-12-01. Reviewer = claude-opus-5-5 (Fable unavailable); Dev = Sonnet, Tester = Opus.
Independent combined Reviewer for the batch (#7429 till, #7430 ut-cloud/ut-docs).

## What shipped

- ADR-0190 amendment 6: a shop-type template may class `/modifiers` and
  `/catalog/option-sets` `advanced`; `/catalog`, `/categories`, `/inventory` are fixed
  (`uislot.FixedItems`). `retail` and `market_stall` class both rows; the other four none.
- `common.Deps.ItemsDemoted` (render-time predicate, writes nothing): switch
  `shop.items_demotion` = "1" (absent/other = off) + Active template + not fixed + no layout-plugin
  amendment + not in use (`data.ItemsUsageRepo.InUse`, one `EXISTS` query; fail-open: on any
  error every row counts as in use and stays visible).
- `itemsnav.ResolveRail`/`Rail.Fill`: main rows + native `<details class="items-more">`
  "More item tools (n)" fold-out with hint, open only when the current row is tucked. All five
  Items handlers (full page + OOB rails) pass the predicate.
- Shop-type preview: Items rows that move are listed under their own headings, core order.
- Validator: Items rows accept `common`/`advanced` only; rail stays non-demotable.
- i18n: 4 English keys + `en.meta.json`. CSS logical properties only. e2e project
  `templates-items` (own till with the switch seeded on) + AC26 in the matrix-flows spec.

## Findings

| # | Severity | Finding | Status |
|---|---|---|---|
| 1 | Minor (correctness of the preview) | The preview's `ItemsDiff.InUse` came from `ItemsInUse` only, but the Items page also keeps a row a layout plugin amends. With such a plugin installed the preview announced "Will move under More item tools" for a row that never moves. | **Fixed, test-first**: `TestItemsStayInMain_PluginAmendedRowStays` (red: method missing) → `Deps.ItemsStayInMain` (in-use + non-template plugin-amended rows) in `internal/pages/common/items_demotion.go`, used by `planShopTypeChange`. ADR text updated to match. |
| 2 | Nit | `display:flex` on `<details>` is ignored by older Chromium (pre content-slot); the fold-out then falls back to block layout without `gap`. Harmless visual degradation. | Accepted |
| 3 | Nit | A row tucked while a manager creates the first modifier group moves to the main list only on the next rail render (no OOB refresh after the create). Correct by design (derived at render). | Accepted |
| 4 | Info | Direct full-page GET `/modifiers` / `/catalog/option-sets` renders without the rail (pre-existing, unchanged); the "fold-out open + current" rule applies inside the Items shell. ADR wording narrowed to say so. | Doc fixed |

Checked and fine: switch-off path is byte-identical (goldens equal clean main, see below);
fail-open on settings read error and on usage query error; cashier 403 on all three routes,
switch on/off (`TestItemsDemotion_RoutesNeverDisabledAndCashier403`); Sell path never reads the
class (`items_demotion_sellpath_test.go`); SQL only in `internal/data`; no file writes, no paths;
no money; no stored state (satellite-safe, `TestItemsDemoted_WritesNothing`); i18n keys + meta
(max_length 40 on the label); RTL marker U+25C2 and logical properties; 44px summary matches the
existing `min-block-size: 44px` convention; generated registry/classes artefacts unchanged
(`cmd/gen-settings-registry` tests pass). The diff does not decide the open owner items
(my. never/rarely deny list in `cmd/gen-settings-registry/classes.go` untouched; market_stall
`settings-idle-lock` / `auth.idle_lock_minutes` untouched).

## Extra verification (reviewer, scratch worktrees, originals never mutated)

- `go build ./...`; `go vet` + tests of shoptemplate, uislot, itemsnav, common, data,
  cmd/gen-settings-registry: ok. `internal/pages -run 'ItemsRail|ItemsDemotion|ShopTypePreview|ShopType'`: ok.
- Revert→run→restore: fail-open inverted → `TestItemsDemoted_UsageErrorFailsOpen` FAIL;
  `open` attribute dropped → `TestItemsRail_DeepLinkOpensMoreAndMarksCurrent` FAIL; core-order sort
  removed → `TestShopTypePreview_ItemsRows` FAIL; in-use ignored → `TestItemsRail_InUseKeepsRow`
  FAIL. All green after restore.
- Switch-off byte identity: on a clean `HEAD` worktree carrying only
  `items_demotion_off_golden_test.go` + `testdata/items_demotion_off/`, both
  `TestItemsRail_SwitchOffIsByteIdenticalToMain` and `TestShopTypePreview_SwitchOffIsByteIdenticalToMain` pass.
- After fix 1: gofmt clean, golangci-lint 0 issues on internal/pages/...; guards data-access,
  i18n, rtl-logical-css ok; `scripts/ci/update-docs-shots-surface-hash.sh` re-run (manifest
  regenerated, not hand-edited), `guard-docs-shots.sh` ok.

Pre-flight: help topic `web/help/en/choose-shop-type.md` deferred to go-live (switch is dark, architect 3.11; go-live card needed); docs-shots n/a (no visible change with the switch off; commit needs `Docs-Shots-Unchanged: true`); reference page updated (ut-docs `reference/settings-templates-by-shop-type.md`); README n/a (no stale text); en.json keys have en.meta.json entries (updated); ADR amended (ADR-0190 amendment 6, index unchanged).

## Verdict

APPROVE (with fix 1 applied). Commit with the `Docs-Shots-Unchanged: true` trailer; merge after the ut-docs ADR change.

## Deferred

- Go-live: flip `ItemsDemotionOn` default (owner decision), help sentence + one docs-shot.
- The cashier browser e2e (`template-cashier-6332`) was not run by Tester (port held); Go coverage stands in.
