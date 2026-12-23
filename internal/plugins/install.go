package plugins

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
)

// UninstallPlugin removes a plugin and its entries
func UninstallPlugin(ctx context.Context, db *sql.DB, pluginID string) error {
	repo := data.NewPluginRepo(db)
	// Read before the plugin is removed: its declared cloud snapshots that
	// are switched on now get a cloud delete (ADR-0270 section 5, ut-docs#8637).
	cloudOnNames := cloudSnapshotOnNames(ctx, db, pluginID)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback()

	// Foreign key constraints will cascade delete entries, settings, hooks, permissions
	if err := repo.DeletePlugin(ctx, tx, pluginID); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	forgetDenials(db, pluginID) // its permissions are gone (ut-docs#3945)

	// plugin_storage is namespaced KV without an FK — clear it explicitly.
	// EXCEPT the fiscal-register prefix (ADR-0072/ut-docs#1106 review finding
	// B1): this function is reachable not only from a deliberate operator
	// uninstall but also from fully automatic paths with no operator action
	// at all — sync-driven pruning of a plugin the primary no longer has
	// (pages.sync_admin.go) and a pinned-version-mismatch rollback
	// (pages.cloudsync_wire.go) both call UninstallPlugin. A legally-relevant
	// record (the §146a Abs. 4 AO till/TSE bookkeeping) must never be
	// destroyed by either, per migration 059's own "destroys nothing"
	// discipline (ADR-0042) and this product's standing "never silently
	// destroy data" principle. If the operator genuinely wants old AO
	// records purged, that is a separate, deliberate, explicit action this
	// card does not build.
	if err := repo.DeleteStorageExceptPrefix(ctx, pluginID, data.FiscalRegisterDEKeyPrefix); err != nil {
		logging.L().Warnf("failed to clear plugin storage: %v", err)
	}

	// Plugin-records rows (ut-docs#3697 review M1): queued records, the inbox
	// ledger and snapshots carry no FK to plugins either. Best-effort after
	// the commit, like plugin_storage above: an uninstall never fails on
	// them, and a main would answer a later push plugin_inactive anyway.
	audit := map[string]any{}
	if n, err := deletePluginRecords(ctx, db, pluginID); err != nil {
		logging.L().Warnf("failed to clear plugin records of %s: %v", pluginID, err)
	} else if n > 0 {
		audit["records_deleted"] = n
	}

	// Queued cloud snapshots (ut-docs#8637): no FK to plugins either. An
	// uninstall stops uploads at once and owes the cloud a delete for each
	// snapshot it may hold (ADR-0270 section 5).
	if err := data.NewCloudSnapshotRepo(db).DeleteForPlugin(ctx, pluginID, cloudOnNames, time.Now().UTC()); err != nil {
		logging.L().Warnf("failed to clear cloud snapshots of %s: %v", pluginID, err)
	}

	// Record uninstall event
	if err := repo.InsertAudit(ctx, nil, "plugin_uninstall", pluginID, audit, time.Now()); err != nil {
		logging.L().Warnf("failed to record uninstall audit: %v", err)
	}

	return nil
}

// deletePluginRecords drops the plugin's records rows in one transaction.
func deletePluginRecords(ctx context.Context, db *sql.DB, pluginID string) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	n, err := data.DeletePluginRecords(ctx, tx, pluginID)
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// ErrInvalidTrustLevel is returned when a manager asks for a level the till
// does not let a manager set.
var ErrInvalidTrustLevel = errors.New("invalid trust level")

// UpdatePluginTrustLevel changes the trust level of a plugin on a manager's
// say-so. "trusted" is the marketplace-only level (only the marketplace
// installer writes it), so a manager can vouch with "verified" (shown as
// "Trusted on this till") but never mint "trusted" (ut-docs#7056).
func UpdatePluginTrustLevel(ctx context.Context, db *sql.DB, pluginID, trustLevel string) error {
	repo := data.NewPluginRepo(db)
	validLevels := map[string]bool{
		"untrusted": true,
		"verified":  true,
		"revoked":   true,
	}

	if !validLevels[trustLevel] {
		return fmt.Errorf("%w: %s (must be untrusted, verified, or revoked)", ErrInvalidTrustLevel, trustLevel)
	}

	if err := repo.UpdatePluginTrust(ctx, nil, pluginID, trustLevel); err != nil {
		return err
	}

	// Audit the trust change
	if err := repo.InsertAudit(ctx, nil, "plugin_trust_change", pluginID, fmt.Sprintf("trust_level=%s", trustLevel), time.Now()); err != nil {
		logging.L().Warnf("failed to record trust change audit: %v", err)
	}

	return nil
}

// UninstallPluginTree is the whole uninstall every caller wants: the DB rows
// (UninstallPlugin) and then the plugin's files under pluginBaseDir/pluginID
// (the live per-version dirs and the versions/ snapshots). It holds the
// per-plugin lock that serializes Rollback and StoreVersion (ut-docs#3082),
// so an uninstall that races a rollback or a snapshot write waits for it
// instead of deleting the tree under it. File removal is best-effort — the
// DB is the source of truth — so only a DB failure is returned. The lock
// wait ignores ctx; it is bounded by one rollback (a copy plus one tx).
func UninstallPluginTree(ctx context.Context, db *sql.DB, pluginBaseDir, pluginID string) error {
	// Joined under pluginBaseDir and RemoveAll'd: "." or "" would be every
	// plugin's files (ut-docs#2891 M2).
	if err := validatePluginID(pluginID); err != nil {
		return err
	}
	defer lockPluginTree(pluginBaseDir, pluginID)()

	// The plugin's data is never deleted here (ut-docs#3157): it moves aside
	// for the soft-delete window and the manifest's retention.keep_years, and
	// is read from the manifest before the code tree goes. A failure stops the
	// uninstall with the rows and files untouched.
	// The shop's country at this moment picks the period from a
	// keep_years_by_country map; unreadable or unset means the longest.
	country, _, cerr := data.NewSettingsRepo(db).Get(ctx, data.StoreCountrySettingsKey)
	if cerr != nil {
		logging.L().Warnf("uninstall %s: shop country unreadable, keeping data for the longest retention period: %v", pluginID, cerr)
		country = ""
	}
	years, reason, rerr := retentionFromTree(pluginBaseDir, pluginID, country)
	var kerr error
	if rerr != nil {
		// Fail closed (ut-docs#7240): the code tree goes next, so retention can
		// never be recomputed. Hold the data with no end date; a reinstall
		// restores it. Refusing would trap broken plugins installed.
		var kept string
		kept, kerr = DataManager().UninstallRetentionUnknown(pluginID)
		if kerr == nil && kept != "" {
			logging.L().Warnf("uninstall %s: retention period unreadable, keeping its data with no end date (a reinstall restores it): %v", pluginID, rerr)
		} else if kerr == nil {
			logging.L().Debugf("uninstall %s: retention period unreadable, but the plugin holds no data: %v", pluginID, rerr)
		}
	} else {
		_, kerr = DataManager().UninstallRetained(pluginID, years, reason)
	}
	if kerr != nil {
		return fmt.Errorf("keep plugin data: %w", kerr)
	}

	if err := UninstallPlugin(ctx, db, pluginID); err != nil {
		// Still installed: put its data back where it was.
		if rerr := DataManager().Restore(pluginID); rerr != nil {
			logging.L().Warnf("failed to restore plugin data of %s after a failed uninstall: %v", pluginID, rerr)
		}
		return err
	}
	dir := filepath.Join(pluginBaseDir, pluginID)
	if err := os.RemoveAll(dir); err != nil {
		logging.L().Warnf("failed to remove plugin files %s: %v", dir, err)
	}
	return nil
}

// RemoveVersionDir removes one live per-version install dir
// (pluginBaseDir/pluginID/version) under the per-plugin lock, so a
// concurrent StoreVersion can't snapshot it half-deleted (ut-docs#3082).
func RemoveVersionDir(pluginBaseDir, pluginID, version string) error {
	if err := validatePluginID(pluginID); err != nil {
		return err
	}
	if err := validatePluginVersion(version); err != nil {
		return err
	}
	defer lockPluginTree(pluginBaseDir, pluginID)()
	return os.RemoveAll(filepath.Join(pluginBaseDir, pluginID, version))
}
