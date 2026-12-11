# Review: plugin installs compile the new module before taking PluginMu (ut-docs#8091)

Date: 2026-12-11. Lane `lane:cloud-41`. BA + Architect: one Opus 5.5 agent, which read both role skills. Dev and the fix round: Sonnet 5.5. Tester: a separate Opus 5.5 agent. Independent review: Opus 5.5 (different model from the Sonnet author), one round. Nothing here is money, tax, data loss or security, so no Fable round.

Pre-flight:
- **Till user-visible behaviour:** no screen, string or help topic changes. Pages no longer freeze while a plugin installs. No `web/help/` or docs-shots change; README: n/a.
- **New `en.json` key:** none.
- **ADR:** n/a. This is a lock-scope fix inside the existing compile cache (ut-docs#3921, #8087).
- **Manifest field, host function, ABI:** none.
- **Cloud mirror files** (`scripts/ci/cloud-mirror-files.txt`): none touched.
- **Migration:** none.
- **Supersession check:** `git log origin/main` since the branch point shows no commit touching `internal/pages/common/deps.go` or `internal/plugins/wasm_*` that fixes this; the card's issue is open and claimed by this lane.

## The bug

Every plugin install outside setup's tax auto-install (marketplace UI, cloud directives, the prompted tax tile) ends in `Deps.ReloadPlugins` → `Pm.Reload` → `WasmRuntime.Sync`. Sync compiled a new module while `ReloadPlugins` held `PluginMu` for writing. Page renders take `PluginMu.RLock` (`MenuSnapshot`, the `*AmendmentsSnapshot` readers). So a cold compile, about 10 s on a Pi 4, froze every page on the till until it ended.

## What shipped

- **`internal/plugins/wasm_warm_installed.go`**: new `WasmRuntime.WarmInstalled(ctx, db)`. It lists the installed plugins the way Sync does (`ListInstalledPlugins`, `withoutCloudHosted`, active `wasm` rows), skips rows held after a restore (`restoreHeld`), and runs the parallel `warmCompileCache` pass (ut-docs#3921) followed by `Precompile` for anything still not loaded. It holds no caller lock and only a runtime-level `warmMu` that serialises warm passes. Errors are logged, never returned, so Sync stays the one place that marks a module broken. It does nothing without a compile cache.
- **`internal/pages/common/deps.go`**: `ReloadPlugins` calls `WarmInstalled` before `PluginMu.Lock()`, on `context.WithoutCancel(ctx)`, and skips it when the caller's ctx is already done. Sync under the lock then gets cache hits.

## Findings (independent review, Opus 5.5)

- **M1 (medium), fixed:** `PluginMu` used to serialise compiles across reloads. Without it, two concurrent reloads (an install plus a cloud tick) could compile the same cold module twice at once, which `memoryBoundWorkers` does not account for: an out-of-memory risk on a Pi. Fix: `warmMu` serialises warm passes; it is never held together with `PluginMu` or `w.mu`, so renders stay unblocked. New unit test: two concurrent `WarmInstalled` calls compile the module once.
- **L1 (low), fixed:** with `WithoutCancel`, a caller whose ctx was already cancelled paid a full cold compile before `Reload` failed anyway. The warm step is now skipped when `ctx.Err() != nil`.
- **L2 (low), fixed:** `WarmInstalled` compiled rows Sync does not load (held after a restore). They are skipped now, and the comment no longer claims "exactly the rows Sync loads".
- **L3 (low), follow-up:** a module that keeps failing to compile is compiled twice per reload, and Sync's compile still runs under the lock. Pre-existing for the lock part. Recorded on ut-docs#8091 as a follow-up line (negative compile cache keyed on the module hash).
- **L4 (low), fixed:** on the 8091 test's failure path, cleanup cleared `BeforeCompileForTest` while the install goroutine was still in Sync. Cleanup now waits for the install to return first.

Outcome parity confirmed by the reviewer: same row set as Sync; no state writes; `codeLoadAllowed` (ADR-0194) is checked before every compile; `ReloadPlugins` returns no new errors; boot's parallel first compile is unaffected (Init calls Sync directly, and the later reload finds every module loaded).

## Tests

- **Done-when test** `internal/pages/plugin_install_reload_unblocked_8091_test.go`: a real signed guest is installed through `/api/plugins/install-from-marketplace`, the first compile is held via `BeforeCompileForTest`, and `MenuSnapshot` and `MenuAmendmentsSnapshot` must answer within 1 s; then the install must finish with 200 and the plugin loaded and not broken.
  - **Red/green (Tester, by hand):** with the `WarmInstalled` line commented out, it fails with "MenuSnapshot stalled behind the install's compile (PluginMu held while compiling)". Restored (diff byte-identical): green with `-count=5`, and green under `-race`.
- **Unit tests** `internal/plugins/wasm_warm_installed_test.go`: warm → Sync hits the cache; disabled, cloud-hosted and non-wasm rows are not compiled; no cache → no-op; concurrent passes compile once.
- **Race runs (Tester):** `go test -race ./internal/plugins/ -run 'WarmInstalled|Precompile|Warm'` ok (581 s); `go test -race ./internal/pages/ -run 'Install|Reload|8091|Plugin' -timeout 40m` ok (710 s, 764 pass, 0 races).
- **Guards:** data-access, fixed-dates, core-neutral, i18n, kiosk-engine, no-showmodal, plugin-menu-read, netaccess, mail-addresses, card-data-schema all exit 0; `gofmt -l` empty; golangci-lint 0 issues on the touched packages.
- No UI surface changed, so no browser run; the done-when test drives the real install route.
