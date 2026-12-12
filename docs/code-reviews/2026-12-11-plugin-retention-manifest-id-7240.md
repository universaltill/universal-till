# Review: retention reads only this plugin's manifest (ut-docs#7240, slice 2, finding L2)

Date: 2026-12-11. Lane `lane:cloud-41`. Follows slice 1 (`2026-12-11-plugin-retention-fail-closed-7240.md`), whose finding L2 this fixes.

Pre-flight: `reference/plugin-host-functions.md` (ut-docs) "Unreadable retention" bullet updated in the docs-first PR. No ADR, manifest field, host function, ABI, mirror, i18n key, migration or UI change. No `web/help/` prose describes the unreadable conditions, so none changes.

## What changed

- `retentionFromTree` (`internal/plugins/plugin_data_lifecycle.go`) decodes `id` as well as `retention`. A manifest that decodes but whose `id` is not exactly the plugin id (`null`, `{}`, another plugin's manifest, no id, a case-only difference) is now unreadable: retention unknown, the data is held, never purged, delete-now refused. Before, it counted as "readable, 0 years".
- The foreign id is cut to 128 bytes in the error (review L1), so a 4 MiB id cannot become a 4 MiB Warn log line.
- Test fixtures that wrote manifests without the plugin's id now carry it; their retention values and assertions are unchanged.

## Review

Opus 5.5 (independent; Sonnet built it). Verdict: approve.

- It checked every writer of plugin trees for a legitimate id/dir mismatch that would hold data forever: importer and marketplace installer name the dir from the parsed `manifest.ID`; bundled refuses `m.ID != e.ID`; `versions/` snapshots and backup restores copy verbatim; `validatePluginID` allows lower case only and `ParseManifest` does not normalise. None found.
- Callers: `UninstallPluginTree` and `PluginRetention`, both already hold on error.
- L1 (Low): unbounded foreign id in the error. Fixed (cap at 128 bytes) with `TestRetentionFromTree_ForeignIDCappedInError`, red without the cap (100162-byte error), green with it.

## Verification

- TDD re-verified by the reviewer in a detached worktree: with only `plugin_data_lifecycle.go` reverted, `TestRetentionFromTree_ManifestMustBeThisPlugins` (14 subtests) and `ForeignManifestPoisonsOwn` fail; restored, all pass. String/number/bool/array bodies failed decode already.
- Tester (separate agent): PASS. Targeted `internal/plugins` (Retention/Retain/Uninstall/DataLifecycle/Removed/Prune) and `internal/pages` (Uninstall/PluginData) runs green. Three mutations of the check (removed; `EqualFold`; only when non-empty) each turn a test red. Fixture diff keeps intent.
- Not run locally: the full `internal/plugins`/`internal/pages` suites (10-minute timeout in this sandbox, in unrelated wasm/tax tests); CI runs them. No driven run: no UI or API shape changes, and the uninstall path's handling of an unreadable manifest is driven-tested in slice 1.

## Deferred (stay on ut-docs#7240)

- Tester gap: no test sends a foreign-id manifest through `UninstallPluginTree`; it is covered at `retentionFromTree`, the only place the decision is made.
- Read-only open/export of retained data; `latestRemoved` sees only the newest removed tree; owner decisions on releasing "retention unknown" data and the pre-uninstall wording (L5).
