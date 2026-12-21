# Review: reimport table manifest (ut-docs#8154, ADR-0257 decision 2, T5a)

Date: 2026-12-15. Epic ut-docs#8149. Built by Sonnet, Architect brief and independent review by Opus 5.5, Tester by a separate Sonnet agent.

Pre-flight: `docs/data-model.md` updated (new "Reimport manifest" section); `CLAUDE.md` updated (a new, renamed or dropped table also updates `reimport_manifest.go`); `web/help/` n/a (no shop-visible behaviour); `en.json` n/a (no strings); `reference/` in ut-docs n/a (ADR-0257 already describes the manifest, no conflict); README n/a; follow-ups → epic #8149 checklist lines (below).

## What changed

- New `internal/db/reimport_manifest.go`: all 174 tables of a freshly migrated database, each with a class (`immutable` 43, `secret` 11, `derived` 2, `mutable` the rest) and its integer minor-unit money columns. The slice order is parents-first (every foreign-key parent precedes its child; self-references in `categories`, `invoices`, `sale_lines`).
- Immutable: the previous 13 (`tax_codes`, `voucher_transactions` kept) plus `refund_attempts`, `refund_leg_choices`, `invoices`, `report_archive` (Z reports), `fiscal_receipt_evidence` and the other fiscal journals, `number_series`, `order_no_issued`, `reset_batches`, every `*_archive` table and `audit_log`. There is no separate tax-line table: tax evidence is `sale_lines`, `sale_charges`, `tax_codes`, `invoices`. `audit_log` and `order_no_issued` go beyond the card's list (tamper evidence; ADR-0259 number evidence).
- Secret: `card_reader_credentials`, `sessions`, `pending_pairings`, `customer_import_salt`, `customer_erasure_hashes`, `tills`, `users`, `settings`, `plugin_settings`, `plugin_storage`, `tables` (`guest_token` is a bearer token). Derived: `schema_migrations`, `schema_lineage` (kept from the build).
- `migrate_on_copy.go`: `immutableTables` and `keptFromBuild` are now derived from the manifest (one list); `reimport` copies in manifest order, then any table the manifest lacks alphabetically with the old behaviour. Order cannot change the result (foreign keys off, triggers dropped, one transaction). Per-class engine behaviour (secret/derived handling, money sums from the list) stays with T5b ut-docs#8155.
- Tests `internal/db/reimport_manifest_test.go`: completeness (missing table), stale entry, duplicates, valid class, parents-first via `PRAGMA foreign_key_list` with the self-reference set pinned, exact immutable set (literal), exact secret set, money columns exist and are INTEGER (with a not-money allowlist and reasons: basis points, flags, kind-dependent `sale_discounts.value`/`promotions.value`/`mirror_sale_discounts.value`), derived variables match the manifest, and an immutable round trip (a row in every immutable table in the source, a target-only row in every immutable table of the target, reimport, `verifyAgainst`, rows equal both ways, target-only rows gone).

## Review (Opus 5.5) — 0 High, 3 Medium, 6 Low

- M1 (Medium, documented + follow-up): a future migration that changes rows of an immutable table fails the candidate check, and the repair then restores the old rows verbatim, so the migration's fix would be lost silently. ADR-0257 already requires a reviewed named transform; `docs/data-model.md` now says so. Follow-up on epic #8149: the named-transform mechanism plus a CI check that a migration touching an immutable table ships one.
- M2 (Medium, accepted + documented): the "old-file column with no place in this build" stop now covers 30 more tables. The stop leaves the live file untouched (no data loss; the till stays on its current state), which is the ADR's intended behaviour. Pre-reset schemas could not be checked (shallow clone, no fixture); covered by T10a ut-docs#8161 (upgrade from release fixtures).
- M3 (Medium, fixed): the round trip could not tell strict from merge copy; it now seeds target-only rows. Mutation (strict path → `INSERT OR REPLACE`, no `DELETE`) fails the test (`foreign_key_check` 78 vs 39); reverted.
- L1 (fixed): immutable test was a floor; now the exact 43-table literal.
- L2 (accepted): `shifts`, `no_sale_events` and other live evidence tables stay mutable (not on the card's list; their archives are immutable). Follow-up line on #8149 to decide.
- L3 (fixed): `tables` classed secret.
- L4 (fixed): docs no longer claim the repair reads the money list today.
- L5 (fixed): money-name test runs over every class.
- L6 nits (fixed): no-op loop removed, `manifestLookup` moved to the test file, CLAUDE.md wording.

## Verification

- Tester (independent Sonnet): 14 of 15 mutants killed (drop table, stale entry, duplicate, parent/child swap, `sales`/`report_archive`/`audit_log` made mutable, money column removed, non-INTEGER money column, `perDay` column removed, hand-kept `immutableTables`/`keptFromBuild` literals, skipped copy of `payment_leg_journal`/`audit_log`). Survivor: "reimport ignores manifest order" — no test pins it because order cannot change the result with foreign keys off; accepted.
- Fresh migrated DB: of the 43 immutable tables only `tax_codes` (3 rows, already immutable) is seeded; none of the 30 newly immutable tables is seeded, rebuilt or had a column dropped by a shipped migration (reviewer checked every migration).
- `go test ./internal/db/...` passes (Dev 241 s, Reviewer 256 s, after the fix round again). `-race` on the touched tests (`Manifest|MigrateOnCopy|Reimport|Verify`) passes with no races; the full `-race` package run timed out in the sandbox in untouched tests (`TestImportBackupFileRefusals`, `TestRedactedJoinSnapshot_*`, different each run) — CI is the judge.
- gofmt, vet, golangci-lint `./internal/db/...` 0 issues; guard-data-access, guard-core-neutral, guard-fixed-dates, guard-i18n pass.

## Verdict

Approve after fixes. Card stopped at its minutes budget (Tester's slow `-race` runs); PR opened reviewed, card to Admin Review + `budget-exceeded` so a sweep merges it once CI is green (#5153).
