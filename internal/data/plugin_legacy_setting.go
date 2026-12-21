package data

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// CopyLegacySetting is the one-time migration of a core settings key into a
// plugin's own setting (manifest `legacy_key`). Run inside the install
// transaction, after the plugin's settings were reconciled:
//   - copies only when the plugin's global row is absent, empty, or still holds
//     the manifest default (defaultJSON): the operator never set it;
//   - never overwrites another value, never deletes or changes the core key;
//   - an empty or missing core key does nothing.
//
// It reports whether a value was copied. The data layer names no key and no
// vendor: the manifest declares both. A secret-looking pair is refused by the
// manifest validator; the plain value is copied as a JSON string.
func (r *PluginRepo) CopyLegacySetting(ctx context.Context, tx *sql.Tx, pluginID, key, legacyKey, defaultJSON string) (bool, error) {
	if tx == nil || pluginID == "" || key == "" || legacyKey == "" {
		return false, nil
	}
	var legacy sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, legacyKey).Scan(&legacy); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	val := strings.TrimSpace(legacy.String)
	if !legacy.Valid || val == "" {
		return false, nil
	}
	var cur sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT value_json FROM plugin_settings WHERE plugin_id = ? AND key = ? AND scope = 'global' LIMIT 1`, pluginID, key).Scan(&cur)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if c := strings.TrimSpace(cur.String); cur.Valid && c != "" && c != `""` && c != "null" && c != strings.TrimSpace(defaultJSON) {
		return false, nil
	}
	b, _ := json.Marshal(val)
	changed, err := upsertPluginSettingTx(ctx, tx, pluginID, key, string(b), "global", nil)
	return changed, err
}
