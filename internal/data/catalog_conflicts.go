package data

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"
)

// ut-docs#7452 (ADR-0162 §5): the till-local tally of uploaded catalogue
// changes the cloud answered "conflict" (its row replaced the till's edit).
// Two settings rows under the per-till cloudsync.* family, so they are never
// LAN-synced and are stripped from a join snapshot.
const (
	// CatalogConflictsUnseenKey holds the count not yet acknowledged.
	CatalogConflictsUnseenKey = "cloudsync.catalog.conflicts_unseen"
	// CatalogConflictLastAtKey holds the latest conflict, UTC RFC3339.
	CatalogConflictLastAtKey = "cloudsync.catalog.conflict_last_at"
)

// AddCatalogConflictsTx adds n to the unseen count and stamps at as the
// latest conflict, inside the caller's transaction (the one that applies
// the answers), so a rollback loses nothing and a retry counts nothing
// twice. n <= 0 writes nothing. No cache invalidation here: the caller owns
// the commit and these keys are never cached (invalidateCachedSetting only
// knows the barcode set); the clearing method below invalidates after its own
// commit.
func (r *SettingsRepo) AddCatalogConflictsTx(ctx context.Context, tx *sql.Tx, n int, at time.Time) error {
	if n <= 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO settings (key, value, updated_at)
VALUES (?, ?, ?)
ON CONFLICT(key) DO UPDATE SET
	value = CAST(CAST(settings.value AS INTEGER) + ? AS TEXT),
	updated_at = excluded.updated_at
`, CatalogConflictsUnseenKey, strconv.Itoa(n), time.Now().UTC(), n); err != nil {
		return settingsObs.wrapf("add_catalog_conflicts", "count catalog conflicts", err)
	}
	if err := upsertSettingTx(ctx, tx, CatalogConflictLastAtKey, at.UTC().Format(time.RFC3339)); err != nil {
		return settingsObs.wrapf("add_catalog_conflicts", "stamp catalog conflict", err)
	}
	return nil
}

// CatalogConflicts returns the unseen count and the time of the latest
// conflict (zero when none, or unparsable).
func (r *SettingsRepo) CatalogConflicts(ctx context.Context) (int, time.Time, error) {
	v, ok, err := r.Get(ctx, CatalogConflictsUnseenKey)
	if err != nil || !ok {
		return 0, time.Time{}, err
	}
	n, convErr := strconv.Atoi(strings.TrimSpace(v))
	if convErr != nil || n <= 0 {
		return 0, time.Time{}, nil
	}
	s, _, err := r.Get(ctx, CatalogConflictLastAtKey)
	if err != nil {
		return 0, time.Time{}, err
	}
	at, _ := time.Parse(time.RFC3339, strings.TrimSpace(s))
	return n, at, nil
}

// ClearCatalogConflicts removes both rows: the manager has seen the notice.
func (r *SettingsRepo) ClearCatalogConflicts(ctx context.Context) error {
	for _, k := range []string{CatalogConflictsUnseenKey, CatalogConflictLastAtKey} {
		if err := r.Delete(ctx, k); err != nil {
			return err
		}
	}
	return nil
}

// ClearCatalogConflictsIfLastAt is the chip's dismiss (S1): in ONE
// transaction it deletes both rows only when the stored latest-conflict stamp
// equals seenLastAt, the value the chip was drawn with. A newer conflict (a
// different stamp), a blank seenLastAt or nothing stored leaves both rows
// alone and returns false, so a manager never dismisses conflicts they did
// not see.
func (r *SettingsRepo) ClearCatalogConflictsIfLastAt(ctx context.Context, seenLastAt string) (bool, error) {
	seenLastAt = strings.TrimSpace(seenLastAt)
	if seenLastAt == "" {
		return false, nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, settingsObs.wrapf("clear_catalog_conflicts", "begin", err)
	}
	defer func() { _ = tx.Rollback() }()
	var stored string
	err = tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, CatalogConflictLastAtKey).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, settingsObs.wrapf("clear_catalog_conflicts", "read catalog conflict stamp", err)
	}
	if strings.TrimSpace(stored) != seenLastAt {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key IN (?, ?)`, CatalogConflictsUnseenKey, CatalogConflictLastAtKey); err != nil {
		return false, settingsObs.wrapf("clear_catalog_conflicts", "delete catalog conflicts", err)
	}
	if err := tx.Commit(); err != nil {
		return false, settingsObs.wrapf("clear_catalog_conflicts", "commit", err)
	}
	invalidateCachedSetting(r.db, CatalogConflictsUnseenKey)
	invalidateCachedSetting(r.db, CatalogConflictLastAtKey)
	return true, nil
}

// DismissCatalogNotice is the chip's dismiss for the handover and refused
// notices (ut-docs#7444): in ONE transaction it writes dismissedKey = seen
// only when the stored stamp at stampKey equals seen, the value the chip was
// drawn with. A newer stamp, a blank seen or nothing stored writes nothing
// and returns false, so a manager never hides a notice they did not see.
func (r *SettingsRepo) DismissCatalogNotice(ctx context.Context, dismissedKey, stampKey, seen string) (bool, error) {
	seen = strings.TrimSpace(seen)
	if seen == "" {
		return false, nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, settingsObs.wrapf("dismiss_catalog_notice", "begin", err)
	}
	defer func() { _ = tx.Rollback() }()
	var stored string
	err = tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, stampKey).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, settingsObs.wrapf("dismiss_catalog_notice", "read stamp", err)
	}
	if strings.TrimSpace(stored) != seen {
		return false, nil
	}
	if err := upsertSettingTx(ctx, tx, dismissedKey, seen); err != nil {
		return false, settingsObs.wrapf("dismiss_catalog_notice", "write dismissed", err)
	}
	if err := tx.Commit(); err != nil {
		return false, settingsObs.wrapf("dismiss_catalog_notice", "commit", err)
	}
	invalidateCachedSetting(r.db, dismissedKey)
	return true, nil
}
