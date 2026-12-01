# Review: epic #2848 batch — #7466 #7467 #7473 #7612 #7663

- **Branch**: `feat/2848-core-neutral-batch` (uncommitted at review time).
- **Reviewer**: combined independent Reviewer of batch f (Opus 5.5; code by a
  different agent). Inputs: dev notes, Tester report (PASS, 2 env failures
  from the stale sibling ut-docs contract copy).

## What shipped

- **#7466** core-neutral guard: 12 new vendor tokens; new finding kind
  "vendor package dir" (`dir|<dir>|segment`), satisfiable by a same-line
  marker on a Go file's `package` clause. Existing hits use same-line
  `// core-neutral:allow` markers (cryptovision → move card #7471; Shopify →
  grandfathered dialect, ADR-0164 §1 lists Shopify detection). `catimport/VERSION`
  0.7.1 → 0.7.2.
- **#7467** `shop.registers.v1` core view, class `view:registers`, data class
  `till_health`; repo method in `internal/data` (repository pattern kept);
  consent line `plugins.permissions.desc.view_registers` (en + meta only).
- **#7473** takeaway-rate overrides resolve the `tax.rate.ask` hook owner
  (`HookOwnerAnyState`, active preferred) instead of the tax-de id, per
  ADR-0129 §2. Disabled-holder warning (#531) kept.
- **#7612** a broken plugin held as 'newer' after a restore is not re-fetched
  while the offered version is not newer than the installed one.
- **#7663** `layout.salon.*` → `template.service.*` (en.json, meta, areas,
  service.json, settings tile id); `I18n.SetKeyAliases` (new → old) keeps
  installed language bundles translating for one release.

## Extra verification (TDD claims)

The Tester judged #7612 and #7663 red "by compile error only". Re-checked
inline here (revert → run → restore in one turn, diff stat identical after):

- #7612: kept the seam, disabled only the skip in `convergePluginSet` →
  `TestSyncPullTick_HeldNewerPluginNotRefetchedUntilNewerVersion` FAILS
  ("1 marketplace download(s), want none").
- #7663: kept `SetKeyAliases`, disabled only the old-key lookup in
  `resolveLocked` → `TestI18n_KeyAliasFallsBackToTheOldKeyPerLocale` and
  `TestRetiredLayoutKeyAliases` FAIL ("renders \"Services\"").

Both tests are behavioural; the compile failure was only because the seam is
part of the fix. Restored: both packages green.

## Findings

| # | Sev | Finding | Triage |
|---|-----|---------|--------|
| 1 | Medium | #7663 alias precedence: within a locale, the NEW key in any layer wins before the OLD key is tried, so a manager's shop override (translations page) saved under `layout.salon.*` is lost on upgrade wherever en.json/a bundle already has `template.service.*` (always for English). The shop layer is meant to win over everything. | **Dev, before push**: either rename the three keys in the stored shop overrides (new migration, checksum pinned), or in `resolveLocked` try `i.shop[loc][old]` when `i.shop[loc][key]` is absent, before the other layers; plus a test. Small. |
| 2 | Medium (process) | #7467 is docs-first per the card, but the `shop.registers.v1` section of ut-docs `reference/contracts/plugin-views.md` is not written (sibling repo). | Orchestrator: ut-docs PR before or with this merge; card not Done without it. |
| 3 | Low | #7466 vendor-dir rule: a vendor-named directory with no Go files directly in it (only sub-packages) cannot carry the package-clause marker, and the allow-list is shrink-only, so it could only be fixed by renaming. | Accepted (no such dir today; guard passes). Note on epic #2848. |
| 4 | Low | #7466 deviation (markers instead of dated allow-list lines; Shopify marked grandfathered without a move card). | Accepted: the allow-list is shrink-only against main, the marker is the CLAUDE.md-sanctioned exception, and ADR-0164 §1 grandfathers Shopify detection. |
| 5 | nit | #7612 the held message and the "broken, re-fetching" message share the once-key `plugin_sync.broken:<listing>`, so after a newer version releases the hold the re-fetch warning is not logged. | Accepted (log only). |
| 6 | nit | `HookOwnerAnyState` has no direct test in package data (covered through pages tests). | Accepted. |
| 7 | nit | `retiredLayoutKeyAliases` derives the namespace from `retiredLayoutPluginIDs[0]`; pinned by `TestRetiredLayoutKeyAliases`. | Accepted; drop with the alias next release. |
| 8 | env | `TestVendoredSchemaIsCurrent` / `TestChannelOrderVendoredSchemaIsCurrent` fail on the stale sibling ut-docs. | Not this diff; re-run after `sync-repos.sh`. |

Pre-flight: en.json keys → en.meta.json updated (English only); areas.json
updated; help n/a (settings tile renders the same text; the view is
plugin-facing); README + `docs/plugin_guidelines.md` updated for
`view:registers`; contract doc deferred → finding 2; catimport VERSION bumped;
no migration; review record added. Weblate must rename the three keys in
ut-translations (alias covers until then).

## Verdict

**APPROVE with one Dev fix before push** (finding 1, small). Finding 2 is a
ut-docs PR the orchestrator owns; the rest are accepted.
