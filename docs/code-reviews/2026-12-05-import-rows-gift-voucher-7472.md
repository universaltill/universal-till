# Review — gift_voucher item kind on import rows (ut-docs#7472, slice S1)

- **Date:** 2026-12-05
- **Branch:** `feat/7472-import-rows-gift-voucher` (+ ut-docs `docs/7472-import-rows-gift-voucher`)
- **Author:** Dev subagent (Sonnet); **Reviewer:** independent subagent (Opus), different model.
- **Complexity:** hard (card); this slice is one repo plus docs. Not money/tax/security in
  itself (no balances move), so one Opus round; no Fable round.

## What shipped

An import plugin's `import_rows_submit` rows could not say "this is a gift voucher", so an
import plugin lost what the core `.bkp` importer keeps. Slice S1 of #7472:

- `catimport.Row.ItemType` (`item_type`, `omitempty`): `standard` | `gift_voucher`; absent =
  `standard` on create, type unchanged on an existing item. `catimport/VERSION` 0.9.1 → 0.10.0
  (new exported name; CI tags on merge).
- `internal/catsync`: a voucher row creates an item with untracked stock, no stock movement,
  goods fields (stock, weight, age check, net quantity) ignored; price 0 allowed. New per-row
  issues `item_type_invalid` and `item_type_mismatch` — a row naming a different type than the
  item it matches is reported and nothing from it is applied (no link, no claim); the rest of
  the batch applies. Result, JSON counts and audit entry gain `gift_vouchers`. Preview and
  commit plan the same way. Re-runs are unchanged.
- The gift-voucher field rules move from the item editor (`pages/catalog/handlers.go`) to
  `catalogtypes.ApplyItemTypeRules`, now shared by the editor and catsync.
- `data.SyncItemState.ItemType`; result fragment shows a "Gift voucher" chip (existing key and
  class) and two new English issue strings with metadata.
- `RowFor`/`ToRows` still skip gift vouchers (ut-cloud calls them); doc comment only.
- Docs: help `catalog.md`, `catimport/README.md`; ut-docs ADR-0051 amendment,
  `reference/plugin-host-functions.md`, `plugin-manifest.md`, `universal-interchange-format.md`.

## Findings

| # | Sev | Finding | Outcome |
|---|---|---|---|
| M1 | medium | Branch was cut from a main one merge behind `catimport/v0.9.1`; merging conflicted on `VERSION` and resolving to 0.9.1 would ship without a bump. | Fixed: merged `origin/main` once, kept 0.10.0; `guard-catimport-version.sh origin/main` ✅ (0.10.0 over v0.9.1). |
| D1 | medium (Tester) | Docs-shots freshness guard failed: screenshots not regenerated. | Fixed: affected docs-shots regenerated. |
| L1 | low | Host-functions reference only said "ship after": a voucher row sent to an older till becomes a standard €0 item and then reports `item_type_mismatch` forever after the upgrade. | Fixed: authors are told to set `min_pos_version` (enforced in `manifest_verifier.go`). |
| L2 | low | Chip test would pass with the chip on the wrong row. | Fixed: asserts the chip follows the voucher's name. |
| L3 | low | No test for `gift_vouchers` in the API counts / audit entry. | Fixed: assertions added. |
| L4 | low | ADR-0051 rule 2 said only "a gift voucher row"; code also drops goods fields for an untyped row matching an existing voucher. | Fixed: wording widened. |
| L5 | low | Interchange-format table said absent = standard without the existing-item case. | Fixed. |

No findings: idempotency, mismatch partial writes, preview vs commit, links/claims, apply-failure
path, snake_case JSON, `catimport.Row` backward compatibility (ut-cloud pins an older catimport
and never decodes plugin rows), `RowFor`/`ToRows`, i18n keys/meta, raw SQL placement.

## Extra verification (Tester)

- 9 deliberate breaks (mismatch check, stock reset, count, goods-field drop, absent type on an
  existing voucher, invalid-type check, ItemType on create, template chip, editor helper call):
  each turned a test red; tree restored byte-identical.
- Real run with the real WASM importer at 1024×600: new 2, issues 2, one Gift voucher chip,
  invalid-type and mismatch texts shown; the matched standard item unchanged; the voucher has
  untracked stock and no movements even with the stock entity granted; re-run unchanged; JSON
  counts include `gift_vouchers`. Light theme, English only.
- Gate: gofmt, build, golangci-lint 0, shellcheck clean, 207 ci.yml build-job steps (only
  `play-upload_test` fails, also on base — environment). `go test -race` stopped at 60 min
  (catalogpull/db hit the 30-min timeout under race; data had 2 timing-only failures); every
  package passes without `-race`. CI runs the race gate.

Pre-flight: help topic updated (`catalog.md`) + docs-shots regenerated; `en.json` keys → `en.meta.json`
updated; amended ADR-0051 → `adr/README.md` index n/a (no status change), reference pages updated;
host-function contract unchanged (row field is additive) → mirrors n/a; README n/a (no claim
changed); follow-ups S2–S4 + ut-cloud catimport pin bump as lines on #7472.

## Verdict

Approve after fixes. Deferred (lines on ut-docs#7472, card stays open): S2 large till-side file
mode with row sink + archive members (ADR-0161/0164 amendment), S3 photo by archive member,
S4 `vouchers` entity with balances (owner: expired cards with value), ut-cloud catimport pin bump.
