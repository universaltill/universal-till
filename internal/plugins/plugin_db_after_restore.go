package plugins

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db/plugindb"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/paths"
)

// Plugin databases after a backup restore (ut-docs#7238, ADR-0121).
//
// A restore swaps in an older main database and (since ut-docs#3157) older
// plugin databases, while the plugin code on disk stays what it is. A plugin
// would then run against a schema it does not expect. An applied restore
// leaves a marker file next to the database (db.PluginDataMigratePendingPath);
// MigrateDataAfterRestore reads it once at boot, before any plugin loads, and
// brings each plugin's database to the schema of its installed version with
// the same rules as an upgrade (copy first, all pending migrations in one
// transaction).
//
// A plugin that cannot be brought there is HELD: not loaded, its data left
// exactly as restored, install_state 'broken' (WasmRuntime.Sync), the exact
// reason in the log. Nothing here can stop the till from starting.

// Why a plugin is held.
const (
	// restoreHoldNewer: the database has migrations the installed code does
	// not carry. Nothing is changed; a newer plugin version releases it.
	restoreHoldNewer = "newer"
	// restoreHoldFailed: a migration failed (the transaction rolled back, the
	// file is as restored). Tried again at the next boot.
	restoreHoldFailed = "failed"
	// restoreHoldUnreadable: the installed migrations, the manifest or the
	// database's ledger cannot be read or do not match.
	restoreHoldUnreadable = "unreadable"
)

// restoreMigrateTimeout bounds one plugin's check and migration at boot; a
// timeout holds that plugin (failed) and the next boot tries again.
const restoreMigrateTimeout = 2 * time.Minute

// restoreMarker is the marker file's content. A file that is empty or cannot
// be parsed means a full pass is owed (power cut after the create).
type restoreMarker struct {
	V int `json:"v"`
	// PassDone: every installed plugin was looked at once; only Held is
	// re-checked at later boots.
	PassDone bool `json:"pass_done,omitempty"`
	// Held maps plugin id to the reason it is held.
	Held map[string]string `json:"held,omitempty"`
}

// restoreHolds is the hold set of this process. Sync reads it; a successful
// install or upgrade of a held plugin releases its entry.
var restoreHolds = struct {
	mu         sync.Mutex
	held       map[string]string
	markerPath string
}{held: map[string]string{}}

// restoreHeld reports whether plugin id is held after a restore, and why.
func restoreHeld(id string) (reason string, held bool) {
	restoreHolds.mu.Lock()
	defer restoreHolds.mu.Unlock()
	reason, held = restoreHolds.held[id]
	return reason, held
}

// RestoreHeldNewer reports whether plugin id is held after a restore because
// its database is newer than its installed code (ut-docs#7612): only a newer
// plugin version can release that hold, so a re-fetch of the same version is
// wasted traffic. Held for any other reason, or not held: false.
func RestoreHeldNewer(id string) bool {
	reason, held := restoreHeld(id)
	return held && reason == restoreHoldNewer
}

// clearRestoreHold releases plugin id (its database now matches installed
// code) and rewrites the marker, removing it when the last hold is gone. It
// returns the reason the plugin was held for, so an undone install can put
// the hold back. A plugin that is not held costs one map lookup.
func clearRestoreHold(id string) (reason string, was bool) {
	restoreHolds.mu.Lock()
	defer restoreHolds.mu.Unlock()
	reason, was = restoreHolds.held[id]
	if !was {
		return "", false
	}
	delete(restoreHolds.held, id)
	persistRestoreHoldsLocked()
	return reason, true
}

// setRestoreHold holds plugin id again (an install that released it was
// undone) and rewrites the marker.
func setRestoreHold(id, reason string) {
	restoreHolds.mu.Lock()
	defer restoreHolds.mu.Unlock()
	restoreHolds.held[id] = reason
	persistRestoreHoldsLocked()
}

// persistRestoreHoldsLocked writes the hold set to the marker (pass done), or
// removes the marker when nothing is held. restoreHolds.mu is held.
func persistRestoreHoldsLocked() {
	p := restoreHolds.markerPath
	if p == "" {
		return
	}
	if len(restoreHolds.held) == 0 {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			logging.L().Warnf("[plugins] after restore: remove %s: %v", filepath.Base(p), err)
		}
		return
	}
	held := make(map[string]string, len(restoreHolds.held))
	for id, reason := range restoreHolds.held {
		held[id] = reason
	}
	if err := writeRestoreMarker(p, restoreMarker{V: 1, PassDone: true, Held: held}); err != nil {
		logging.L().Warnf("[plugins] after restore: write %s: %v", filepath.Base(p), err)
	}
}

// writeRestoreMarker replaces the marker atomically (temp file, sync,
// rename): a power cut leaves the old or the new content, never half.
func writeRestoreMarker(path string, mk restoreMarker) error {
	raw, err := json.Marshal(mk)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// MigrateDataAfterRestore runs the owed pass when markerPath exists and does
// nothing (one stat) when it does not. Call it at boot after bundled plugin
// code is on disk and before plugins.Init: no plugin is loaded, so no plugin
// database is open. It returns nothing and recovers from a panic: whatever
// happens to a plugin's data, the till starts and sells. A pass that did not
// finish leaves the marker, so the next boot runs it again (a plugin already
// migrated is a no-op).
func MigrateDataAfterRestore(ctx context.Context, db *sql.DB, markerPath string) {
	defer func() {
		if r := recover(); r != nil {
			logging.L().Errorf("[plugins] after restore: plugin database pass panicked, boot continues: %v\n%s", r, debug.Stack())
		}
	}()
	migrateDataAfterRestore(ctx, db, DataManager(), markerPath)
}

// migrateDataAfterRestore is the pass; it returns how many plugins it looked
// at (0 on a normal boot).
func migrateDataAfterRestore(ctx context.Context, db *sql.DB, mgr *plugindb.Manager, markerPath string) (processed int) {
	raw, err := os.ReadFile(markerPath)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	var mk restoreMarker
	if err != nil || json.Unmarshal(raw, &mk) != nil || mk.V != 1 {
		mk = restoreMarker{} // unreadable or cut short: the full pass is owed
	}
	rows, err := data.NewPluginRepo(db).ListManagedPlugins(ctx)
	if err != nil {
		logging.L().Errorf("[plugins] after restore: list plugins: %v (the pass is owed again at the next start)", err)
		return 0
	}
	held := map[string]string{}
	for _, row := range rows {
		if row.Runtime != "wasm" {
			continue
		}
		if mk.PassDone {
			if _, was := mk.Held[row.ID]; !was {
				continue
			}
		}
		if ctx.Err() != nil {
			// Shutting down mid-pass: leave the marker as it was.
			logging.L().Warnf("[plugins] after restore: stopped before %s: %v (the pass is owed again at the next start)", row.ID, ctx.Err())
			return processed
		}
		processed++
		if reason := migrateOneAfterRestoreGuarded(ctx, mgr, row); reason != "" {
			held[row.ID] = reason
		}
	}
	restoreHolds.mu.Lock()
	restoreHolds.held = held
	restoreHolds.markerPath = markerPath
	persistRestoreHoldsLocked()
	restoreHolds.mu.Unlock()
	if len(held) > 0 {
		logging.L().Errorf("[plugins] after restore: %d plugin(s) held, not loaded, data untouched: %s", len(held), strings.Join(sortedKeys(held), ", "))
	} else if processed > 0 {
		logging.L().Infof("[plugins] after restore: plugin databases checked (%d plugin(s))", processed)
	}
	return processed
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// migrateOneAfterRestoreGuarded is migrateOneAfterRestore with a deadline
// and a recover: one plugin's panic holds that plugin and the pass goes on.
func migrateOneAfterRestoreGuarded(ctx context.Context, mgr *plugindb.Manager, row data.ManagedPluginRow) (reason string) {
	defer func() {
		if r := recover(); r != nil {
			logging.L().Errorf("[plugins] after restore: plugin %s: panic, plugin held: %v\n%s", row.ID, r, debug.Stack())
			reason = restoreHoldFailed
		}
	}()
	cctx, cancel := context.WithTimeout(ctx, restoreMigrateTimeout)
	defer cancel()
	return migrateOneAfterRestore(cctx, mgr, row)
}

// migrateOneAfterRestore checks and, when needed, migrates one plugin's
// database. It returns "" when the plugin may load, or the hold reason.
func migrateOneAfterRestore(ctx context.Context, mgr *plugindb.Manager, row data.ManagedPluginRow) string {
	id := row.ID
	if err := validatePluginID(id); err != nil {
		logging.L().Warnf("[plugins] after restore: skip plugin row %q: %v", id, err)
		return ""
	}
	// Same "stays under the base" check as InstalledManifest: id and version
	// come from the restored database.
	base := filepath.Clean(paths.Plugins())
	codeDir := filepath.Join(base, id, row.Version)
	if codeDir == base || !strings.HasPrefix(codeDir, base+string(os.PathSeparator)) {
		logging.L().Errorf("[plugins] after restore: plugin %s v%s resolves outside the plugin dir; plugin held", id, row.Version)
		return restoreHoldUnreadable
	}
	f, err := os.Open(filepath.Join(codeDir, "manifest.json"))
	if errors.Is(err, os.ErrNotExist) {
		logging.L().Infof("[plugins] after restore: plugin %s v%s has no code on this till yet; the install step migrates its database", id, row.Version)
		return ""
	}
	if err != nil {
		logging.L().Errorf("[plugins] after restore: plugin %s: open manifest: %v; plugin held", id, err)
		return restoreHoldUnreadable
	}
	m, err := ParseManifest(f)
	_ = f.Close()
	if err != nil || m.ID != id {
		logging.L().Errorf("[plugins] after restore: plugin %s: installed manifest unreadable or for another plugin (%v); plugin held", id, err)
		return restoreHoldUnreadable
	}
	if m.DB == nil || !m.RunsOnTill() {
		return "" // no database of its own: nothing is created
	}
	// The migrations come from the installed code tree, digest-verified at
	// install (the trust prepareDataForRollback uses); the symlink check on
	// their path is applied again inside loadInstallMigrations.
	migs, err := loadInstallMigrations(m, codeDir)
	if err != nil {
		logging.L().Errorf("[plugins] after restore: plugin %s: %v; not loaded, data untouched", id, err)
		return restoreHoldUnreadable
	}
	// No live database: the existing reinstall rule brings kept data back
	// (live data is never overwritten, nothing is merged).
	if _, err := os.Lstat(filepath.Join(paths.Data("plugin-data"), id, plugindb.DBFileName)); errors.Is(err, os.ErrNotExist) {
		if err := restoreRemovedDataForInstall(mgr, id, ""); err != nil {
			logging.L().Errorf("[plugins] after restore: plugin %s: bring kept data back: %v; plugin held", id, err)
			return restoreHoldFailed
		}
	}
	applied, exists, err := mgr.AppliedMigrations(ctx, id, migs)
	switch {
	case errors.Is(err, plugindb.ErrMigrationBehind):
		logging.L().Errorf("[plugins] after restore: plugin %s: its database is newer than the installed version %s after the restore; not loaded, data untouched. Install a newer version of the plugin. (%v)", id, row.Version, err)
		return restoreHoldNewer
	case err != nil:
		logging.L().Errorf("[plugins] after restore: plugin %s: its database cannot be checked against the installed version %s: %v; not loaded, data untouched", id, row.Version, err)
		return restoreHoldUnreadable
	}
	if exists && applied == len(migs) {
		return "" // already at the installed schema: no copy, no write
	}
	// The pre-upgrade copy is .pre-upgrade/restored.db ("restored" cannot be
	// a real version: those are semver). All pending migrations run in one
	// transaction, so on error the rows and ledger are as restored (the file is
	// not byte-identical: opening it may switch the journal mode to WAL);
	// there is no later step to undo for, so the Upgrade handle is dropped.
	if _, err := mgr.MigrateForInstall(ctx, id, "restored", m.Version, plugindb.Options{
		QuotaBytes: int64(m.EffectiveLimits(runtime.GOOS).StorageMB) << 20,
		Migrations: migs,
		KeepYears:  retentionYears(m),
	}); err != nil {
		logging.L().Errorf("[plugins] after restore: plugin %s: database migration to version %s failed: %v; not loaded, data untouched", id, m.Version, err)
		return restoreHoldFailed
	}
	logging.L().Infof("[plugins] after restore: plugin %s: database migrated from %d to %d migration(s)", id, applied, len(migs))
	return ""
}

// restoreHoldLogLine is what Sync logs for a held plugin.
func restoreHoldLogLine(id, version, reason string) string {
	switch reason {
	case restoreHoldNewer:
		return fmt.Sprintf("plugin %s: its database is newer than the installed version %s after the restore; not loaded, data untouched. Install a newer version of the plugin.", id, version)
	case restoreHoldFailed:
		return fmt.Sprintf("plugin %s: its database could not be migrated to the installed version %s after the restore; not loaded, data untouched. It is tried again at the next start.", id, version)
	default:
		return fmt.Sprintf("plugin %s: its database or its migrations could not be read for the installed version %s after the restore; not loaded, data untouched. Reinstall the plugin.", id, version)
	}
}
