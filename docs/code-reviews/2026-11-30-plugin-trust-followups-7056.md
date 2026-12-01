# Review: plugin trust follow-ups (ut-docs#7056)

- **Branch:** `fix/7056-plugin-trust-followups` (dev commit `ef039341`, merge of `main` `7a6b499f`, review fixes on top).
- **Author:** Sonnet build (routine `:41`, 2026-11-26). **Reviewer:** Opus 5.5, fresh context, independent of the author. **Tester:** separate Sonnet subagent.
- **Card:** follow-up of ut-docs#6554 (universal-till#2734).

## What shipped

- `trusted` is the marketplace-only trust level and keeps the **Verified** tag.
- The manager paths (file import with `trust_level`, `POST /api/plugins/trust`) refuse `trusted` with a 400 (`ErrInvalidTrustLevel`). The trust endpoint used to answer 500.
- `verified` is the manager-vouched level. Its tag is the new `plugins.trust.local` / `plugins.trust.local_hint` ("Trusted on this till"), English plus metadata only.
- `plugins.UpdateInfo` has snake_case json tags, so `GET /api/plugins/check-updates` follows the API rule.
- `web/help/en/plugins.md` describes the new tag.

## Verification

- **Tester:** the targeted `go test -run 'Trust|UpdateInfo|CheckUpdates|Import|InstalledTrust|PluginsPage'` passes in `internal/plugins` and `internal/pages`.
- **Mutations (each reverted afterwards):**
  - With `trusted` re-added to `validLevels`, `TestUpdatePluginTrustLevel` and `TestLegacyTrustLevel_UpdateAndValidation` fail.
  - With the json tag removed, `TestUpdateInfoJSONIsSnakeCase_7056` fails.
  - With `trusted` re-allowed on import, `TestImportFromFile_TrustLevelCheckIsWhatRefuses` fails.
- **Reviewer:** reverted the production change in a throwaway worktree, and all six new or changed tests failed.
- **Checks that pass:** `guard-i18n`, `guard-i18n-meta`, `guard-help-topics`, `guard-compliance-claims`, `guard-docs-shots`, gofmt and vet.
- **Docs-shots:** the manifest was refreshed with `write-manifest.js` (plugins topic hash and the `plugins_page.go` surface hash). No pixel changes:
  - The docs tills hold only bundled `system` plugins, and nothing seeds `verified`.
  - The store screens read the catalogue tier, which is unchanged.
- **Not done:** no driven run of the plugins page, so the new tag hasn't been seen rendered. It is covered by `installedTrustKeys` unit tests.

## Findings

| # | Sev | Where | Finding | Outcome |
|---|---|---|---|---|
| 1 | Low | `internal/plugins/install.go` | A manager can downgrade a marketplace `trusted` row through the API and can't get "Verified" back except by an update or reinstall from the store. | Accepted. This is by design: only the store grants Verified. It is label-only and API-only. |
| 2 | Low | `web/help/en/plugins.md` | "a manager can never give … Verified" overstates it, because rows imported as `trusted` before this fix keep the tag. | Fixed: now "can no longer". |
| 3 | Nit | `internal/plugins/importer.go` | The `TrustLevel` comment still listed `trusted`. | Fixed. |
| 4 | Nit | `internal/pages/plugin_api.go` | The 400 reuses the generic "Could not update the trust level" text. | Accepted. |
| 5 | Nit | `web/i18n-meta/en.meta.json` | `max_length` 24 is tight for translations of "Trusted on this till". | Fixed: now 32. |
| 6 | Nit (pre-existing) | `scripts/smoke-marketplace/main.go` | It decodes a top-level `updates`, but the handler wraps the list in `data`, so the smoke always sees 0 updates. | Deferred to a Backlog card (filed at close-out). |

Other points the reviewer confirmed:
- No production path can still write `trusted` except the marketplace installer, whose tier comes from the server-side `listingCatalogTier`.
- Every behaviour gate on the installed row compares only against `system`.
- `setup_shop_type_suggest.go`, `plugins_store_page.go` and `installer_marketplace.go` read the catalogue tier, not the installed row.
- The merge resolution in `install.go` keeps `main`'s records cleanup and the branch's narrowed levels.

**Accepted gap (owner, 2026-11-29):** rows already stored as `trusted` from an old manager import are not migrated. They can't be told apart from marketplace rows.

Pre-flight: help topic → updated (`web/help/en/plugins.md`, manifest refreshed, no pixel change); `en.json` key → updated (`en.meta.json`); reference page → n/a (no reference documents installed-plugin trust tags); README → n/a; ut-cloud mirrors → n/a (`UpdateInfo` is not mirrored, and no manifest field changed); follow-up → deferred to a Backlog card (smoke-marketplace `data` envelope).

**Verdict:** ship (after fixes 2, 3 and 5, which are applied).
