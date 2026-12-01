package db

import (
	"os"
	"path/filepath"

	"github.com/universaltill/universal-till/internal/logging"
)

// pluginDataMigratePendingName is the marker an applied restore leaves next
// to the database (ut-docs#7238): each plugin's own SQLite file may now be
// older or newer than the plugin version the restored main database says is
// installed, so plugins.MigrateDataAfterRestore owes one pass over them at
// boot. Like restore-numbers-pending, the file (not a flag in memory) is
// what survives a crash; it sits outside the database, so it is in no backup.
//
// It is written for every applied restore, a LAN join and a restore finished
// by RecoverInterruptedRestore included, and it does not depend on the
// backup carrying plugin data: a backup made before ut-docs#3157 has none,
// and then the files on disk are the ones that do not match.
const pluginDataMigratePendingName = "restore-plugin-migrate.pending"

// PluginDataMigratePendingPath is where that marker lives for dbPath.
func PluginDataMigratePendingPath(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), pluginDataMigratePendingName)
}

// notePluginDataMigrate owes the pass (a full one: it replaces whatever an
// earlier restore left). Best effort: the restore itself already succeeded,
// so a marker that cannot be written is logged and boot goes on.
func notePluginDataMigrate(dbPath string) {
	if err := writePluginDataMigratePending(dbPath); err != nil {
		logging.L().Warnf("restore: could not record the owed plugin database migration: %v", err)
	}
}

func writePluginDataMigratePending(dbPath string) error {
	p := PluginDataMigratePendingPath(dbPath)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(`{"v":1}`); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
