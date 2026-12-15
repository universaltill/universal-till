# Review: plugin settings batch (ut-docs#6967), universal-till, 2026-12-01

Reviewer: Claude Opus 5.5, the one combined Reviewer of the batch (Fable unavailable until 2 Dec 04:00). Authors:
Claude Sonnet 5.5 (Dev A/B/C and two fix agents), so the review ran on a different model as the reviewer skill requires.
Cards: ut-docs #7433, #7438, #7434 (+ #6982 items 1-3), #7435, #7437, #7512. Epic #6967 / #4023.
Full cross-repo findings list: the batch's review-notes (copied in the Findings section below for this repo).

## This repo
What shipped: #7433 till side (`base_origin` in the v2 plaintext, equal-ver/other-origin conflict inside the write
transaction, 11-case shared vector), #7435 (`ManifestSetting.NotifyOnChange` + validation on both install paths,
`internal/pluginchangenotice`, banner on Plugins and a plugin's settings page, dismiss, audit), #7437 typed-secret upgrade
test. No till-side finding; the open majors M1/M2 are cloud-side. Merge this before ut-cloud. docs-shots regenerate on
Linux CI. Fix agent commit 687d57840 (python3-made edits) read line by line: correct.

**Verdict (universal-till): go.**

Pre-flight: till user-visible behaviour -> `web/help/en/plugins.md` updated, `make docs-shots` deferred to Linux CI
(surface hash refreshed with the repo script), contracts updated; new en.json keys -> `en.meta.json` updated; my. UI -> 10
ut-cloud locales updated (3 keys + inbox kind, English-only list) and my. help topic `plugin-settings` en/de/tr added + index
re-pinned; amended ADR-0214 -> guard-adr-index green, reference pages (shop-config-v1 1.1.0, till-plugin-settings 1.1.0,
plugin-manifest.md) updated; manifest field `notify_on_change` -> both mirrors (till ManifestSetting, cloud CanonicalSetting
+ pkg/manifest.Setting) + plugin-manifest.md, ADR-0002 taxonomy n/a (no new type), host functions n/a; plan/price n/a;
platform claim n/a; follow-ups as cards (#7580 N6, #7581 N7, #7582 N8).

## Findings (whole batch)


**M1 (major, ut-cloud `internal/shopconfig/ingest.go:110-116` + `status.go:96`): a stacked my. edit during a till
collision leaves the record holding the refused cloud value; the next save silently overwrites the till's own edit.**
Scenario (reproduced, test kept at `temp/epic-plugin-settings/review-repro-m1_test.go.txt`): record `merchant_code` ver 3
(till). Owner saves MC-43 (base 3 till -> ver 4 cloud, directive d1). Before the till checks in, the owner saves again MC-44
(base 4 cloud -> ver 5 cloud, d2). Meanwhile the till edited the field itself: ver 4 till (MC-99). The till refuses d1
(`3 < 4`) and d2 (equal ver 4, origin cloud != till), both `conflict`. Its report (ver 4, till) is ignored because the
record is at ver 5. Result: GET /config shows value MC-44, origin cloud, state `failed` (reason conflict), **no conflict
block**; the till's MC-99 never reaches the record. The owner presses Save again (base 5 cloud) -> directive ver 6 base 5;
the till (local 4) applies it -> MC-99 is overwritten without the owner ever being shown it. Exactly what #7433 is for.
Fix (architect to confirm the shape, then TDD): when the newest main-till directive of a field is `failed` with result
`conflict` and the till reports `origin: till`, `ver >= 2`, below the record's ver over a cloud-origin row, adopt the
till's row (value, origin till, **its ver**; guarded update `WHERE ver = cur.Ver AND origin = cloud`; revision reason
`till_report`; the refused edits stay as revisions = "mine"). Then `Check` must also refuse `base_ver > latest.Ver`
(a page that saw the now-withdrawn ver 5 must get 409, not pass). `FieldStatus` then shows `conflict` (origin till +
failed conflict) and the conflict block shows mine = the newest refused revision. Tests: the repro above turned into
`TestStackedEditDuringTillCollision_ShowsConflictNeverOverwrites` (red now), plus `TestCheck_BaseAboveLatestConflicts`.
Contract: shop-config-v1 section 5 ingest paragraph + section 7 state definition.

**M2 (major, ut-cloud `internal/shopconfig/publish.go:273` KeepConflict): "Keep the till's value" fails with 404
`no_conflict` while the refused edit's directive is still pending, although GET /config already reports `conflict` and
my. opens the conflict view on load.** Reproduced (`review-repro-m2_test.go.txt`): ingest till ver 3, my. edit -> ver 4
(pending), till reports its own ver 4 -> state `conflict` with a mine block; POST /config/conflict/keep {ver 4} -> 404.
This is the most common conflict moment (the till's report arrives before or with the refusal), so the primary action of
the new view errors. Fix: KeepConflict also accepts the newest **pending** directive of that entity whose payload ver
matches: mark it `failed` + result `conflict_kept` with the same predicate style as the existing supersede (bookkeeping,
no link_version bump; keep the writer count comment in `internal/data/link_version_test.go` accurate). A pending
directive the till never gets is the right meaning of "keep the till's value". Test:
`TestAppShopConfig_KeepWhilePendingCancelsTheDirective` (204, directive failed/conflict_kept, nothing new queued, state
applied, audit row). Contract `shop-config-v1.md` keep-route row: "the newest failed (result conflict) or pending
directive...".

### Fixed by the Reviewer
- **m1 (minor, ut-my-shop `src/components/PluginSettingsPage.tsx:348`)**: keep posted the field's ver (the till row)
  instead of the refused edit's ver (`conflict.mine.ver`); when the till is ahead of the refused edit the keep answered
  `no_conflict`. TDD: new test in `PluginSettingsConflictLoad.test.tsx` red (`ver` 6 vs 4), fix, green; lint + typecheck
  green. Commit 0007b61.

### Accepted / nits (no action needed for merge)
- n1 (nit, ut-cloud `internal/api/app_endpoints_setting_notice.go:37`, tester N5): a manifest with a literal English
  label (not a locale key) mails the setting key instead of the label. Cosmetic; fold into N8 (#7582).
- n2 (nit, ut-cloud `internal/downloads/locales_backfill.go` runFrom): a release whose stored manifest no longer parses
  gets its `settings_locales` cleared; approved manifests always parse, so theoretical.
- n3 (accepted deviation): #6982 item 2 (`tillSettingValues` counts an untyped credential-named key as a secret) changes
  the flag-off read-only view: a value is no longer shown for such a key. Security-improving, designed (architect 3.7).
- n4 (accepted deviation): tax-de ships en + de only (manifest declares no tr); tr via Weblate.
- n5 (pre-merge step): `claims.PluginSettingBaseOriginMinTillVersion` and `manifest.NotifyOnChangeMinPOSVersion` are
  PROVISIONAL "0.36.8" (latest tag v0.36.7): set both from `git -C universal-till tag --contains <till merge sha>` before
  the cloud PR merges. Merge order: ut-docs -> universal-till -> ut-cloud -> ut-my-shop; tax-de any time.
- n6 (note): the universal-till checkout is a shallow clone, so `git log origin/main..HEAD` lists main commits
  (acf0f2b9e, 685daaa6b, d50262cf1) that are on main; the merge base (5002c9dd9) and the 28-file diff are right.

### Verified
- Secrets: no value in logs, responses, audit rows, mails, notices, conflict payloads or vectors (conflict block only for
  `StoresValue` fields, never secret or `SecretLikeKey`; keep audit = `<field>|<ver>`; mail body reads plugin/setting/at
  only, bounded by `cleanMailValue`; till audit `{keys, origin, ver?}`; my. never draws a secret's conflict, canary test).
  Secrets stay write-only in my.
- #7433 rules: cloud `Check`, `staleSecret`, till apply check (inside the write tx), ingest equal-ver adoption (`ver >= 2`,
  guarded), status `>=`, failed-conflict, conflict_kept; `base_origin` required from base_ver >= 1 (plain, core, undo,
  DELETE); directive carries the editor's origin, never for restore/first write; floor gate on plain and secret plugin
  writes (old main till -> 409 `till_cannot_report_conflicts`); old cloud + new till keeps the legacy rule (vector case).
- Dev B's ReconcileTillReport predicate deviation (`VerLT OR (VerEQ AND state != changed_on_till)` instead of the
  architect's `VerLTE AND StateNEQ`) is correct: the architect's form would refuse a later till ver on a row already
  `changed_on_till`. Mutating to the architect's form turns `TestReconcileTillReport_EqualVerKeptSecretDeletesCopy` red.
- Flag-off: ingest, reconcile, keep, conflict block, v2 schema block, mail, backfill are all behind the flag (routes 404,
  `ingestShopConfig` returns early, backfill started only when on); O4 sweeper is the one delete-only exception.
- Manifest mirror: `NotifyOnChange` appended at the end of `ManifestSetting` / `CanonicalSetting` / `pkg/manifest.Setting`
  (`omitempty`), validation identical on both sides (global scope, not list/map, never in fields[]), upload floor.
- Vectors byte-identical: plugin-secret-v1.json sha256 c6e3a2d8... in ut-docs/ut-cloud/universal-till;
  plugin-settings-schema-v2.json sha256 b2f5c5a9... in ut-docs/ut-cloud/ut-my-shop.
- Authz: keep route manager (+ `rulesFor` owner_only/role), viewer 403 tested; secret writes owner + step-up unchanged;
  till dismiss `plugin_management`, demo-denied.
- python3-made edits (till 687d57840, cloud 2456446f) read line by line: correct, gofmt clean, surface hash via the
  repo script, link_version writer count 3 justified (KeepConflict relabels a failed directive the till never sees).
- Mutation re-verification by the Reviewer (temporary edit, run, `git checkout --`, green again):
  1. till: equal-ver origin clause off -> `TestApply_EqualVerOtherOriginConflict_InTx` + `TestApply_SharedVectorsV2` RED.
  2. till: `local >= 1` dropped -> `TestApply_LocalVerZeroNeverComparesOrigin` RED (tester N1 fixed).
  3. cloud: ingest `equalTill` off -> `TestIngest_EqualVerTillOriginOverCloudRowAdoptsTillValue`, `_Idempotent` RED.
  4. cloud: `baseOriginCapable` -> true -> `TestAppPluginSetting_TillBelowFloorRefused` RED.
  5. cloud: Reconcile equal-ver guard off / architect predicate -> `TestReconcileTillReport_EqualVerKeptSecretDeletesCopy` RED.
