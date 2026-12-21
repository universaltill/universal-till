# Review: plugin data retention fails closed when the manifests can't be read (ut-docs#7240, slice 1)

Date: 2026-12-11. Lane `lane:cloud-41`. BA + Architect: one Opus 5.5 agent, which read both role skills. Dev and the fix round: Sonnet 5.5. Independent review: Fable 5.2, two rounds. Round 2 was scoped to the fix, because round 1 found a high-risk (data-loss) issue. Tester: a separate Sonnet 5.5 agent.

Pre-flight:
- **Till user-visible behaviour:** the `web/help/en/plugins.md` Uninstall bullet is updated.
  - docs-shots: the `en/plugins` topic hash and the surface record are refreshed without regenerating any image. The topic's two shots (`plugins-store`, `plugins-listing`) don't show the uninstall dialog, the only place the new text renders. `guard-docs-shots.sh` passes.
  - The ut-docs reference is updated in its docs-first PR: `reference/plugin-host-functions.md` (Own database list) and `reference/plugin-manifest.md` (`retention` row).
  - README: n/a, no claim changes.
- **New `en.json` key:** `plugins.data.delete_now.retention_unknown`, with `en.meta.json` filled (`review: standard`, no placeholders). English only.
- **ADR:** n/a. ADR-0121 §8 already forbids deleting retained data; this closes a fail-open. The 2026-11-30 amendment's "the marker format does not change" was scoped to that amendment. The marker gains one optional field.
- **Manifest field, host function, ABI:** none.
- **Cloud mirror files** (`scripts/ci/cloud-mirror-files.txt`): none touched.
- **Migration:** none.
- **Supersession check:** `git log origin/main` since the branch point shows no commit touching `internal/plugins/plugin_data_lifecycle.go`, `install.go`, `internal/db/plugindb/manager.go` or the pages files in this diff.

## The bug

`retentionFromTree` read `retention.keep_years` from every `manifest.json` in the plugin's tree and **skipped** any manifest it couldn't read. `filepath.Glob` also swallows directory I/O errors.

So an unreadable or missing tree gave 0 years, and `UninstallRetained(id, 0, "")` wrote a marker with no `retain_until`. Data under a statutory keep period (a fiscal or staff logbook, for example) could then be deleted at once with "Delete data now", or purged by `Prune` after the 30-day soft-delete window.

The code tree is removed right after the uninstall, so the period could never be recomputed.

## What shipped

- **`internal/plugins/plugin_data_lifecycle.go`**
  - `retentionFromTree` now returns `(years, reasonKey, err)` and lists the tree with `os.ReadDir`/`Lstat` (`retentionManifestPaths`). It reports unreadable (wrapping `errRetentionUnreadable`) when any of these happens:
    - the root is missing, isn't a real directory, or can't be listed;
    - `versions/` exists but isn't a real directory or can't be listed;
    - a version dir is a symlink or can't be read;
    - a `manifest.json` isn't a regular file, can't be opened, or isn't valid JSON;
    - no manifest is found at all.
  - Dot-named temp dirs (`.store-*`, `.restore-*`) are skipped. Real version names must start with an alphanumeric (`pluginVersionPattern`).
  - One unreadable snapshot makes the whole result unknown: "longest wins" can't be worked out from a partial set.
  - A readable manifest with no `retention` block still gives 0 years.
  - `PluginRetention` also returns `unknown`.
- **`internal/plugins/install.go`:** on unreadable retention, `UninstallPluginTree` calls `UninstallRetentionUnknown`. It warns only when a data dir was actually held. All three uninstall callers (manual, cloud directive, retired layout) go through it.
  - **Decision:** the uninstall goes ahead rather than being refused. Refusing would trap a broken plugin installed and fail the cloud uninstall directive on every retry.
- **`internal/db/plugindb/manager.go`**
  - The marker gains `retention_unknown`, and `retain_until` is set to 9999-01-01, so an older till that ignores the field still holds the data.
  - `ErrRetentionUnknown` wraps `ErrRetained`, so existing `errors.Is` checks still answer 409.
  - `DeleteNow` refuses such data and `Prune` skips it.
  - `RemovedInfo.RetentionUnknown` is new.
  - `UninstallRetained` shares a new `uninstallWith` helper and behaves as before.
  - `Restore` (reinstall) brings the data back and drops the marker; the next uninstall reads the new manifests.
- **`internal/pages/plugin_api.go`**
  - Data status reports `retained` and `retention_unknown` with the reason and no `retain_until`.
  - For any retained data it now omits the contradictory "then deleted automatically" `message` and `purge_after` (review L3). No UI reads them.
  - Delete answers 409 with `data.retention_unknown: true` and writes no audit row.
- **`internal/pages/plugins_page.go`:** the uninstall dialog shows the new reason and no "Delete its saved data now" tick box.

## Tests (red before green)

- `internal/db/plugindb/retention_unknown_7240_test.go` (5 tests). Red: compile failure, since `UninstallRetentionUnknown` didn't exist. They cover:
  - the marker holds the data forever;
  - Prune at year 9998 purges nothing;
  - `DeleteNow` is refused (`ErrRetentionUnknown` and `ErrRetained`);
  - `Restore` brings the data back;
  - an old marker without the field prunes after 30 days as before.
- `internal/plugins/retention_unreadable_7240_test.go`:
  - Table cases: not JSON, empty, symlinked manifest, manifest as a dir, chmod 000 (skipped as root), root is a symlink, tree missing, tree empty.
  - From the fix round: `versions/`, `versions/0.9.0/` and live `0.9.0/` at chmod 000 (skipped as root), and a dangling `versions` symlink.
  - Also: poison of "longest wins", temp dirs and stray entries ignored, `{}` manifest gives 0 years, `UninstallPluginTree` holds the data, `PluginRetention` reports unknown.
  - Red: on the old code these returned `err=nil`. The temp-dir case failed with "unexpected EOF".
- `internal/pages/plugin_data_unknown_7240_test.go` (3 tests: 409, status, dialog). Red: wrong text, no flag, not retained. The status test also failed with "message must be omitted".
- The fail-open assertion in `TestRetentionFromTree_LongestWins` (a `not json` snapshot ignored) was **removed**, not bent to pass. `plugins_page_uninstall_dialog_70_test.go`'s "free" fixture now has a `{}` manifest; with none it is correctly treated as unknown.

**Re-verified by the orchestrator:**
- I replaced `plugin_data_lifecycle.go` with the pre-fix-round version. `versions_is_a_dangling_symlink` and `TestRetentionFromTree_TempDirsAndStrayEntriesIgnored` then failed. After restoring the file, `TestRetentionFromTree_*` passes.
- The reviewer separately mutated `Prune`, `DeleteNow` and `RemovedInfo` (removing the `RetentionUnknown` checks): the plugindb tests failed.

## Review findings

**Round 1 (Fable 5.2): not ready.**

| # | Sev | Finding | Outcome |
|---|---|---|---|
| H1 | high | `filepath.Glob` swallowed directory I/O errors: a chmod-000 or dangling `versions/`, or an unreadable version dir, still gave `years=0 err=nil` (reproduced as uid 65534). On a failing disk, a fiscal plugin's data could be deleted at once. | **Fixed:** `os.ReadDir`/`Lstat` listing; 4 new cases. |
| L1 | low | Crash leftovers `.store-*` / `.restore-*` with a truncated manifest held data with no end date. | **Fixed:** dot-named dirs skipped. |
| L2 | low | Any decodable JSON (`null`, a foreign object) counts as "readable, 0 years". | **Deferred:** follow-up line on #7240 (check `id` matches). |
| L3 | low | The status endpoint returned "…then deleted automatically" next to "…will not delete it". | **Fixed.** |
| L4 | low | The warning was logged even when no data was kept. | **Fixed.** |
| L5 | low | The one key is also shown before uninstall, where "Install the plugin again…" reads oddly. | **Accepted:** owner's call, noted on the card. |

Two pre-existing items are out of scope and noted on the card:
- reinstall plus uninstall of a no-retention version releases a hold (accepted in the design);
- `latestRemoved` only sees the newest removed tree.

**Round 2 (Fable 5.2, scoped to the fix): ready to merge.**
- H1, L1, L3 and L4 are fixed.
- As uid 65534, all four H1 shapes and five more (root, manifest or version dir unreadable, a version dir symlinked to a real dir, `versions` as a file) now give an error.
- No false positives on eight normal tree shapes, including a read-only tree, an empty `versions/`, only a snapshot left, and stray `assets/` and `.DS_Store`.
- Info notes:
  - N1: any symlink under the root fails closed. The product never creates one.
  - N2: the chmod cases skip as root. The symlink and decode cases are the root-safe gate.

## Runs

- `gofmt -l .` is empty, `go build ./...` succeeds and `go vet` on the three packages is clean.
- `go test ./internal/db/plugindb/...` passes, and `go test ./internal/plugins/...` passes in full (Dev: about 1374 s on this box).
- `internal/pages`: the targeted plugin, uninstall and retention set passes. The full package timed out on this contended box, so CI's run on the PR is the full gate.
- Guards pass: i18n, i18n-meta, help-topics, docs-shots, data-access, fixed-dates, compliance-claims.

## Verdict

Approved after the fix round.

## Deferred, on ut-docs#7240

- L2 (a manifest's `id` must match).
- L5 wording.
- The read-only open and export of retained data (the card's next slice).
- An operator way to release "unknown" held data needs an owner or legal decision. Until then a reinstall is the only route.
