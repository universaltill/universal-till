package plugins

import (
	"context"
	"database/sql"
	"errors"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
)

// WarmInstalled compiles every active, not yet loaded wasm module of the
// installed plugins into the compile cache, holding no caller lock, so the
// Sync that follows (under PluginMu) only does cache hits (ut-docs#8091).
// It reads the rows Sync considers (a plugin held after a restore is
// skipped, as in Sync; Sync's manifest/event-gate refusals are not
// mirrored, so such a row may still be compiled). Errors are logged and never
// returned: Sync stays the one place that marks a plugin broken. It does
// nothing without a compile cache (interpreter builds, a cache gone bad).
// Calls are serialised by warmMu (never held with PluginMu or w.mu by a
// caller), so two concurrent reloads never compile the same cold module at
// once (Pi memory bound): the second waits, then hits the cache.
//
// Several first compiles run in parallel (warmCompileCache, ut-docs#3921);
// what that pass leaves (a single miss, a failure) is compiled one by one.
func (w *WasmRuntime) WarmInstalled(ctx context.Context, db *sql.DB) {
	if w == nil || db == nil {
		return
	}
	w.warmMu.Lock()
	defer w.warmMu.Unlock()
	w.mu.Lock()
	noCache := w.cacheDir == "" && !sharedTestCacheActive()
	w.mu.Unlock()
	if noCache {
		return
	}
	rows, err := data.NewPluginRepo(db).ListInstalledPlugins(ctx)
	if err != nil {
		logging.L().Warnf("wasm warm installed: list plugins: %v", err)
		return
	}
	rows = withoutCloudHosted(ctx, db, rows)
	w.warmCompileCache(rows)
	for _, row := range rows {
		if row.Runtime != "wasm" || !row.IsActive || w.Loaded(row.ID, row.Version) {
			continue
		}
		if _, held := restoreHeld(row.ID); held {
			continue
		}
		path := w.ModulePath(row.ID, row.Version, row.Entrypoint)
		if _, err := w.Precompile(ctx, row.ID, row.Version, path); err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return
			}
			logging.L().Warnf("wasm warm installed: %s@%s: %v", row.ID, row.Version, err)
		}
	}
}
