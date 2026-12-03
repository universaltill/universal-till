# Performance & Resilience Quickstart (008)

Target hardware: Raspberry Pi 4 (8GB) or equivalent mini PC. Adjust thresholds via env vars if your runner differs, but keep defaults for baseline checks.

## Thresholds (defaults)
- Sale completion: warn `4000ms`, fail `5000ms` (`UT_BENCHMARK_SALE_WARN_MS`, `UT_BENCHMARK_SALE_FAIL_MS`, legacy `UT_BENCHMARK_THRESHOLD_MS`).
- Micro interactions (lookup/cart add): warn `150ms`, fail `200ms` (`UT_BENCHMARK_INTERACT_WARN_MS`, `UT_BENCHMARK_INTERACT_FAIL_MS`).

## Sale benchmark (CI-backed)
```bash
# Runs in normal test suite; fails if average > fail threshold, logs warning if > warn
go test ./internal/pos -run TestSalePerformanceThresholds

# Optional benchmark mode for deeper sampling
go test -bench=BenchmarkCompleteSale -benchtime=10x ./internal/pos
# Override threshold
UT_BENCHMARK_SALE_FAIL_MS=4000 go test -bench=BenchmarkCompleteSale ./internal/pos
```

## Micro-interaction benchmark
```bash
go test ./internal/pos -run TestMicroInteractionLatency
# Override micro thresholds if needed
UT_BENCHMARK_INTERACT_FAIL_MS=250 go test ./internal/pos -run TestMicroInteractionLatency
```

## Gallery image cache (ut-docs#7101, ADR-0218)
The extra pictures of an item or variant gallery (position 2 on; the first
picture is `items/<id>/thumb.png`, written by the directive itself, never
evicted, never counted) are a bounded disk cache, `internal/galleryfetch`.
There is **no in-process image cache**: pictures are served from disk by the
static handler, the viewer reads a few `item_images` rows per request, and
nothing grows with the catalogue. Memory is only the fetcher's one decode.

- **Fetch**: one background goroutine, one picture at a time (`gallery_file_state`
  `pending` -> `ready`): GET `catalog-images/{sha}` (11 MiB cap), decode bounded
  by `imaging.MaxPixels`, downscale to 1024 px, JPEG q82, temp file + rename.
  A failure waits 1, 2, 4 minutes; the third failure is `failed` until a new
  directive or a look at the picture online. "Cloud unreachable" counts no
  attempt (offline is not the picture's fault).
- **Memory floor**: off (not smaller) below 160 MiB of `MemAvailable` (one decode is
  about 48 MiB on top of the sell-screen cache's own 64 MiB floor); checked
  before every picture. Unreadable memory (not Linux) = no floor.
- **Disk budget**: `min(512 MiB, 10 % of the data volume's free bytes)`, probed at
  most once a minute; unreadable probe = a flat 256 MiB; off below the
  low-disk floor (`internal/diskspace`). Over budget the least recently used
  (`last_used_at`, written at most hourly per file) are evicted down to 90 %
  of it, and at most 500 extras per till; the row and alt text stay, the file
  goes, the state is `evicted`.
- **No sell-screen refresh**: `gallery_file_state` has no trigger, so a view, a
  touch or a state flip never bumps `sell_screen_version`.
- **Visibility**: log lines `gallery cache: on (budget N MiB, used N MiB)` /
  `off (low_disk|low_memory)` on a change, the status-bar chip
  (a pill of the catalog sync chip, `/ui/catalog-sync-chip`, managers) and Settings > Diagnostics > Pictures.

## Sell-screen tile cache (ut-docs#2501)
The cashier sell screen's tile fragments — `GET /ui/buttons` (outside the
Designer's `?mode=edit`) and the category popup `GET /ui/buttons/category?id=`
— are served from an in-memory cache of the rendered bytes
(`internal/ui/sellscreen_cache.go`, one cache per `common.Deps`,
`Deps.SellScreenCache()`). `GET /` inlines the same `/ui/buttons` fragment
into its first paint from the same cache entry (ut-docs#2989,
`saleGridFirstPaint`), falling back to the lazy `hx-get` placeholder only when
that render fails.
A hit costs one single-row SELECT instead of the whole catalog read + template
execution. Nothing else on any page has to know about it: every change is
picked up through the database's own counters.

- **Key**: route + its parameter (category id), request locale, the active
  currency code, `httpx.TranslationsVersion()` (a counter bumped on every
  translator swap + how often language-pack overlays / shop translation
  overrides were replaced),
  the session's `catalog_management` grant (lock badges), the browsing mode
  and the All-tab toggle.
- **Invalidation** — an entry is served only while all of these hold:
  1. `sync_admin_version.generation` (migration 023: triggers on every admin
     table — items, categories, shortcut_buttons, settings, modifiers,
     variants, barcodes, translation overrides, …) **and**
     `sell_screen_version.generation` (migration 042: triggers on
     `price_history` and `item_images`, which 023 does not cover) are
     unchanged. Both are read in one query (`data.SellScreenRepo.
     SellScreenVersion`) *before* rendering, so a write racing a render
     leaves the entry on the older version (one extra miss), never stale.
  2. The next `price_history` `starts_at`/`ends_at` (`NextPriceBoundary`,
     read *before* rendering, right after a cache miss) has not passed — a
     scheduled price goes live with no write.
  3. The entry is younger than 5 minutes — the safety net for inputs outside
     the database (an uploaded category/item image file arriving on disk).
- **Never cached** (still rendered and served, just not stored): edit mode,
  search, `/ui/buttons/all/more`, non-200 responses, a render where any
  catalog load or the template failed, a *degraded* render — any inner
  lookup of `LoadAllActive`/`LoadWith` that falls back instead of failing
  (hidden flags, barcodes, thumbnails, modifiers, variants, current prices,
  enabled barcode symbologies) — any request whose next-price-boundary read
  failed or whose boundary passed while it rendered, and any request where
  either counter row is missing or unreadable.
- **Memory bounds**: 4 MiB byte budget and 64 entries, LRU-evicted; an entry
  larger than the budget is never stored; on Linux, when `MemAvailable`
  (`/proc/meminfo`, re-read at most every 5 s) is below 64 MiB nothing is
  stored and the cache is emptied. Elsewhere the budget alone bounds it.
- **Fragment size** (ut-docs#2989): the sale screen's jiggle-mode edit
  badges are not rendered per tile — the grid carries one
  `<template id="tile-badges-tpl">` that `app.js`'s `utTileJiggle` clones
  into each cell on entering edit mode. The Designer (`?mode=edit`) still
  renders them per tile. The grid root carries `data-sell-version` (the
  `X-UT-Sell-Version` value) so `sell-screen-watch.js` can seed from the
  inline grid, which has no response header.
- A new sell-screen input must be covered by one of the two counters (a
  trigger in a new migration), by the key, or by the max age — otherwise
  tiles go stale. Benchmark:
  `go test ./internal/ui -run '^$' -bench 'BenchmarkButtonsList_'`.

## WASM plugin compile cache (ut-docs#3912)
Compiling a WASM plugin takes ~10 s per plugin on a Pi 4. The till keeps
wazero's compiled code in `<data dir>/wasm-cache`
(`internal/plugins/wasm_compile_cache.go`), so a restart reads it back
instead of recompiling (dev Mac, test guest: 14 s compile → 0.4 s hit).

- **Log**: one line per load —
  `wasm load <id>@<ver>: compiled|cache hit|compiled in parallel|compiled without cache in <dur>` —
  plus `wasm compile cache: on at …` / `off (…)` once, at the first compile
  (a till with no WASM plugin never creates the dir).
- **Bounded**: `index.json` maps each plugin to its entry; every plugin sync
  deletes entries no installed plugin uses (removed, old version; a disabled
  plugin keeps its entry so re-enabling it does not recompile),
  temp leftovers, and other wazero versions' dirs. A cache hit the index
  can't name skips that orphan sweep for the sync rather than risk a live
  entry.
- **Never breaks a plugin**: if wazero fails only because of the cache
  (corrupt entry, disk full, read-only), the module is compiled again
  without it, the cache is wiped and stays off until restart. A cache dir
  that can't be created means no cache, logged once.
- **Off on Android/iOS**: they run wazero's interpreter, which has no
  compiled code to cache.
- **Parallel first compile** (ut-docs#3921,
  `internal/plugins/wasm_compile_warm.go`): when two or more distinct
  modules miss the cache (first start after installs, updates or a wazero
  bump), they compile at once before the serial load — at most GOMAXPROCS
  at a time, fewer if 32× each module's size would pass half of
  `MemAvailable` (Linux). Each compile writes to its own staging cache dir
  (`wasm-cache/staging`, cleared when the cache opens), and its one entry is
  moved in and indexed under the runtime lock, so attribution and pruning
  stay exact. Any failure there just leaves that plugin to the serial path.
  Log: `wasm compile <id>@<ver>: compiled in <dur>`, one summary line, then
  `wasm load …: compiled in parallel`. linux/amd64, 4 cores, tax-uk
  (5.1 MiB): 3 modules 7.0 s → 2.75 s, 4 modules 10.0 s → 3.1 s; peak RSS
  +~110 MB per extra concurrent compile. Re-measure:
  `UT_WASM_COMPILE_MEASURE=<plugin.wasm> UT_WASM_COMPILE_N=3
  UT_WASM_COMPILE_WORKERS=1|0 go test ./internal/plugins -run
  TestWasmCompileWarm_Measure -v` (or `GOARCH=arm64 go test -c` for a Pi).

## Permission checks: one generation read per request (ut-docs#3935)
`AuthRepo.HasPermission` answers from an in-memory bitmask keyed on
`sync_admin_version.generation` (ut-docs#3166, ADR-0128 §6). The auth
middleware gives every signed-in request an empty permission snapshot
(`data.WithPermissionSnapshot`). The request's first check reads the
generation and keeps the bitmask. Every later check in that request — a
menu render makes about ten — answers with no query.

- **No time-based reuse.** The snapshot ends with the request, so a revoke
  applies on the next request.
- A grant or role write through `AuthRepo` empties the snapshot, so a check
  later in the same request reads again.
- With no generation row, every check falls back to the row lookup and
  nothing is kept.
- Test: `internal/data/auth_permission_snapshot_3935_test.go` counts the
  generation reads.

## Offline smoke (sale flow)
```bash
go run ./scripts/smoke-offline-sale/main.go               # uses ./data/smoke-offline-sale.db
go run ./scripts/smoke-offline-sale/main.go /tmp/smoke.db # custom path
```
- Fails on setup/flow errors; exits with warning code if duration exceeds 5000ms.

## Event dispatch rules (summary)
- Default: non-blocking plugin events with audit of outcomes; failures should not block core flow.
- Blocking events must be explicitly marked, wrapped in a transaction, and roll back on handler failure while emitting audit entries.

## CI behavior & semantics
- **Warnings**: Tests log warning to stdout but **exit 0** (pass). Warnings indicate potential regression; investigate before merge.
- **Failures**: Tests **exit 1** and **block PR merge**. Must fix code or justify threshold increase with hardware evidence.
- **Overrides**: Set env vars in GH Actions workflow to adjust for runner differences:
  ```yaml
  env:
    UT_BENCHMARK_SALE_FAIL_MS: 6000  # Slower CI runner
    UT_BENCHMARK_INTERACT_FAIL_MS: 250
  ```
- **Local dev**: Override thresholds without affecting CI defaults.

## CI expectations
- `go test ./...` runs both performance checks with defaults on GH runners.
- Treat warnings as regressions to investigate; failures must be fixed or thresholds justified for slower hardware with explicit env overrides.
