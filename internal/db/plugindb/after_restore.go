package plugindb

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
)

// AppliedMigrations reports how many of the plugin's migrations its database
// has applied, without changing anything (ut-docs#7238: after a backup
// restore the database on disk may be older or newer than the installed
// plugin version). It first runs CheckCompatible and returns its error
// (ErrMigrationBehind: the database is newer than ms; ErrMigrationTampered).
// exists is false, with applied 0, when the plugin has no database file or
// an empty one; nothing is created.
//
// The read-only open repeats a few lines of CheckCompatible on purpose:
// upgrade.go is not edited by this change; a later card can fold the two.
func (m *Manager) AppliedMigrations(ctx context.Context, id string, ms []Migration) (applied int, exists bool, err error) {
	if err := m.CheckCompatible(ctx, id, ms); err != nil {
		return 0, false, err
	}
	unlock, err := m.lockIDCtx(ctx, id)
	if err != nil {
		return 0, false, err
	}
	defer unlock()
	if err := m.Close(id); err != nil {
		return 0, false, err
	}
	dir, err := m.safeDir(id, false)
	if err != nil {
		return 0, false, err
	}
	dbp := filepath.Join(dir, DBFileName)
	ok, err := regularOrMissing(dbp)
	if err != nil || !ok {
		return 0, false, err
	}
	if fi, err := os.Stat(dbp); err != nil {
		return 0, false, err
	} else if fi.Size() == 0 {
		return 0, false, nil
	}
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(2000)&_pragma=trusted_schema(0)&_pragma=query_only(1)", escapePath(dbp)))
	if err != nil {
		return 0, false, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name='_ut_migrations'`).Scan(&n); err != nil {
		return 0, false, err
	}
	if n == 0 {
		return 0, true, nil
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM _ut_migrations`).Scan(&applied); err != nil {
		return 0, false, err
	}
	return applied, true, nil
}
