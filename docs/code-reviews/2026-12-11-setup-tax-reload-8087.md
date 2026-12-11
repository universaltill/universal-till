# Review: setup's tax auto-install loads the plugin off the request and off PluginMu (ut-docs#8087)

- **Date:** 2026-12-11
- **Card:** universaltill/ut-docs#8087 (follow-up of #7682, ADR-0172 §3/§4/§5)
- **Branch:** `fix/8087-setup-tax-reload-off-request` (PR universaltill/universal-till#2986)
- **Roles:** BA, Architect, Dev (Sonnet) in the first cycle, which stopped at its budget. The PR-sweep exception (#5153) finished it: Tester (Opus, separate agent), Reviewer round 1 (Opus), Dev fix pass (Sonnet), scoped re-verification (Opus), Dev fix pass 2 (Sonnet), orchestrator re-ran fix 2's red/green.
- **Pre-flight:** till user-visible behaviour: the `web/help` topic is n/a (the chip's states and wording are unchanged; only *when* "installing" ends changes). The docs-shots surface record was refreshed with no pixel change (`guard-docs-shots.sh` green). `reference/` n/a. `en.json` n/a (no new keys). ADR n/a (this implements ADR-0172 §3/§4). Manifest and host functions n/a (`Precompile`, `Loaded` and `ModulePath` are internal runtime APIs). README n/a. Cloud mirror n/a (no file in `cloud-mirror-files.txt`). Plugin signature verification untouched. Follow-ups → ut-docs#8092.

## What shipped
- The automatic tax install persists the plugin without the inline reload. `finishTaxPluginLoad` then does three steps:
  - `WasmRuntime.Precompile` compiles into the compile cache, bounded by the 5 s attempt ctx and holding neither `PluginMu` nor `w.mu`.
  - A warm `ReloadPlugins` runs on `context.WithoutCancel`.
  - "Done" only when the plugin is loaded, not broken **and** subscribed on the bus to every active hook event.
- A spent budget leaves the chip *installing*, with nothing marked broken; the retry tick finishes the load. A real load failure takes Sync's broken path, and the chip never says Installed.
- A restart with no network finishes an *installing* or *retrying* chip from local state (the chip status gains `ListingID`).
- The `warmCompileCache` refactor (`stagedCacheEntry` / `commitWarmEntryLocked`) is verified to behave the same.

## Findings
| # | Sev | Finding | Outcome |
|---|---|---|---|
| M1 | major | `ReloadPlugins` and the post-check ran on the spent setup ctx. `Manager.Reload` empties `Installed`/menus before its first ctx-checked query, and Sync could leave the tax plugin loaded with no `tax.rate.ask` subscription, so the next tick's `Loaded && !broken` said **Installed** (the fail-open of #2280/#2304). Tester found the same independently (its F1, by probe). | Fixed: pending if the ctx is done after Precompile; reload and post-check on `WithoutCancel`; `taxPluginRunning` also checks bus subscriptions. Tests `TestFinishTaxPluginLoad_CtxExpiredAfterPrecompileIsPendingNoReload` and `TestFinishTaxPluginLoad_LoadedButUnsubscribedIsNotDone`, re-verified red/green by the round-2 reviewer |
| m1 | minor | After a real load failure the chip went *retrying*, then `taxSpecSatisfiedLocally` (ignores `install_state`) dropped the spec and cleared the chip | Fixed: `taxLoadPending` covers `installing` and `retrying` with a `ListingID`, in both early branches; `TestTaxAutoInstall_BrokenPluginKeepsChipAndSpecAcrossTicks` re-verified red/green |
| m2 | minor | "switched off" comment but `IsActive` unchecked | Premise wrong (`ListInstalledPlugins` filters `is_active = 1`); guard added anyway with a regression test |
| R2-F1 | minor (round 2) | m1's fix made a broken tax plugin recompile and run a full `ReloadPlugins` (all subscribers reset, `PluginMu` write, `NudgeLink`) every 5 min, forever | Fixed: an already-broken row returns the failure with no compile/reload; the test asserts tick 2 adds no compile. Red/green re-run by the orchestrator: red `--- FAIL` on the pre-fix file, green after |
| R2-F3 | nit (round 2) | Fixture flake: the abandoned compile could read an `onCompile` hook stored later | Fixed: `releaseAndDrain` waits until parked compiles have passed the hook |
| m3 | minor (perf) | After a setup timeout the retry starts a second cold compile while the abandoned one runs | Deferred → ut-docs#8092 |
| R2-F2, F4, F5 | nit | No test for the `WithoutCancel` half; post-check outside `PluginMu`; bypass of `taxSpecSatisfiedLocally` while the listing record is inactive | Deferred → ut-docs#8092 |
| n1–n3 | nit | "compiled in parallel" log after Precompile; empty staging dir on cache-open failure; pages tests only use Precompile's shared-cache branch | Deferred → ut-docs#8092 |

Checked and fine (round 1):
- Signing and cache integrity: Precompile reads the verified installed module at the same path Sync loads, applies `codeLoadAllowed` (ADR-0194) and never executes it; cache entries are content-addressed (sha256 in the index).
- Lock ordering and commit under `w.mu`; no late commit or leak after an abandon.
- `MkdirAll` before `MkdirTemp`; no cwd-relative paths; repository pattern respected.

## Verification
- Tester: the key test is red on main's inline reload (`POST /api/setup still running 7s in; … (budget 5s)`) and green 3/3 with `-count=3`; every new test green 3/3. 9 mutations, 7 caught. One survivor is equivalent and led to M1. The other (M2b) is on the test-only shared-cache branch.
- `go test -race` on `internal/plugins` (Wasm/Precompile/cache/dry-ask set, 2285 s) and `internal/pages` (Setup/TaxAutoInstall/FinishTaxPluginLoad/BasePlugin set): ok, no data race, after each fix pass.
- gofmt, go build, go vet, golangci-lint (0 issues); guards data-access, i18n, core-neutral, fixed-dates, docs-shots pass. CI on the pre-fix head was fully green (incl. Playwright).
- No visual surface changed; no screenshots taken at any viewport, theme or locale.

## Verdict
Ship.
