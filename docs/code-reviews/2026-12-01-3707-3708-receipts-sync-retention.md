# Review: GET /api/sync/receipts + sales.receipts.main.v1 (ut-docs#3707), keep_years_by_country (ut-docs#3708)

Date: 2026-12-01. Reviewer: Opus 5.5 (author Sonnet 5.5). Full record covering all four repos:
ut-docs `code-reviews/2026-12-01-3707-3708-receipts-sync-retention-by-country.md`.

## This repo

- Endpoint: bearer before flag (401 first), reader credentials refused, exact exempt entry, demo-denied, replica/flag-off 404, today only (400 otherwise), 500 rows / 256 KiB newest kept, no-store, audit row with counts only, pinned `sales.receipts.v1` row shape (no card, no customer; `cashier_id`/`till_id` ids included).
- Replica client: 2 s timeout, 512 KiB cap, one 30 s cache entry, no request while the flag is off, failures not cached, never on the sale path.
- Retention: validator (keys alpha-2 or `*`, values 0..keep_years, keep_years > 0, max 64), `resolveKeepYears`, country read at uninstall; `ManifestRetention.KeepYearsByCountry` is the LAST field, parity with ut-cloud verified (`TestCanonicalManifestMirrorsPOS` with POS_DIR = this branch).

## Finding fixed here (test first)

R1 (medium): a non-ISO `store.country` ("Germany", "de-DE", "49", "*") resolved to the map's `*` (6) instead of `keep_years` (10): under-retention for a German shop with a free-text country. New cases in `TestResolveKeepYears` failed `= 6, want 10`; fix `isAlpha2` guard in `resolveKeepYears`; green. Full `go test ./internal/plugins` ok (646 s), golangci-lint 0 issues, plugin realhost 8/8 against this branch.

## TDD claims re-verified (revert, run, restore)

Flag/replica gate removed -> `TestSyncReceipts_FlagOffIs404`/`_ReplicaIs404` fail; date check removed -> `TestSyncReceipts_OtherBusinessDatesAre400` fails; `reason` disabled swapped -> `TestSalesReceiptsMainView` fails. All restored and green.

Pre-flight: no core UI (help/docs-shots n/a; `web/help/img/manifest.json` hash only); no `en.json` key; manifest field mirrored in ut-cloud; README view list updated.

Verdict: approve. Deferred: admin switch for `sync.receipts_to_replicas` (ADR-0230); realhost test of the view on a real replica.
