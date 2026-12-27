package data

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/secrets"
)

type PluginRepo struct {
	db *sql.DB
	// onSettingsChanged, if set, is invoked after a successful, actually-
	// changed write from UpsertPluginSetting/UpsertPluginSettingScoped/
	// MergeAdditiveJSONMapSetting. internal/data cannot import
	// internal/plugins (import cycle — plugins imports data), so this hook
	// is how a caller that CAN see the event bus (internal/pages,
	// internal/plugins) wires generation invalidation, with the bump itself
	// now inside the writer instead of duplicated at every call site
	// (ut-docs#1941). Attaching the hook is still a per-construction-site
	// opt-in — scripts/ci/guard-plugin-settings-bump.sh enforces that every
	// production caller of these three methods does it, retargeted from
	// checking for a same-file BumpGeneration() call to checking for a
	// same-file OnSettingsChanged( wiring.
	onSettingsChanged func()
}

func NewPluginRepo(db *sql.DB) *PluginRepo {
	return &PluginRepo{db: db}
}

// OnSettingsChanged attaches fn to be called after every plugin-settings
// write through this repo that actually changed a stored value (see the
// onSettingsChanged field). Chainable so a call site can construct and wire
// in one expression: data.NewPluginRepo(db).OnSettingsChanged(bump). Set
// this once, right after construction, before the repo is shared with any
// concurrent caller — it is a plain unsynchronized field, not safe to
// attach to a repo instance already in use.
func (r *PluginRepo) OnSettingsChanged(fn func()) *PluginRepo {
	r.onSettingsChanged = fn
	return r
}

var pluginObs = newRepoObservability("plugin")

// Plugin install lifecycle states as stored in plugins.install_state (the
// column comment in 001_init.sql lists installed|disabled|broken|installing|
// uninstalling). Only the two that code branches on across packages are
// named; 'broken' means the row is registered but the plugin's on-disk
// binary could not be loaded (ut-docs#368 — the state a join snapshot's
// row-without-bytes lands in until the sync loop re-fetches the files).
const (
	PluginStateInstalled = "installed"
	PluginStateBroken    = "broken"
	// PluginStateRevoked: the marketplace revocation check turned this
	// version off (ut-docs#5660). Re-enabling leaves it set.
	PluginStateRevoked = "revoked"
)

// InstallPlugin seeds a bare plugin row (id + default install_state) with no
// manifest metadata. No production caller — a real install goes through
// UpsertPluginManifest instead, which carries the full manifest (name,
// version, entrypoint, trust level, …) an actually-installed plugin needs.
// This narrower primitive stays as a deliberate test-fixture helper: seven
// `internal/data` test files use it to seed a minimal plugin row without
// constructing a full ManifestRow (found while burning down ut-docs#1566's
// `internal/data` baseline entries).
func (r *PluginRepo) InstallPlugin(ctx context.Context, tx *sql.Tx, id string) error {
	var err error
	done := pluginObs.trace("install_plugin")
	defer func() { done(err) }()
	exec := r.executor(tx)
	_, err = exec.ExecContext(ctx, `
INSERT INTO plugins (
    id, name, version, install_state, description,
    author, website, entrypoint, runtime,
    installed_from_url, installed_sha256, is_active,
    trust_level, installed_at, updated_at, install_id
)
SELECT
    pc.id, pc.name, pc.version, 'installed', pc.description,
    pc.author, pc.website, pc.entrypoint, pc.runtime,
    pc.package_url, pc.sha256, 1,
    'trusted', ?, ?, lower(hex(randomblob(16)))
FROM plugin_catalog pc
WHERE pc.id = ?
ON CONFLICT(id) DO UPDATE SET
    version = excluded.version,
    install_state = 'installed',
    description = excluded.description,
    author = excluded.author,
    website = excluded.website,
    entrypoint = excluded.entrypoint,
    runtime = excluded.runtime,
    installed_from_url = excluded.installed_from_url,
    installed_sha256 = excluded.installed_sha256,
    is_active = 1,
    trust_level = 'trusted',
    updated_at = excluded.updated_at
`, time.Now().UTC().Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339), id)
	if err != nil {
		return pluginObs.wrapf("install_plugin", "install plugin %s", err, id)
	}
	return nil
}

// UpsertPluginManifest persists/updates plugin metadata from a manifest.
func (r *PluginRepo) UpsertPluginManifest(ctx context.Context, tx *sql.Tx, manifest ManifestRow) error {
	exec := r.executor(tx)
	// ADR-0200: the previous version, read in the same transaction, tells an
	// install from an update from a re-install of the same version.
	prevVersion, hadPrev := pluginVersionOf(ctx, exec, manifest.ID)
	_, err := exec.ExecContext(ctx, `
INSERT INTO plugins (
    id, name, version, install_state, description,
    author, website, entrypoint, runtime,
    installed_from_url, installed_sha256, is_active,
    trust_level, installed_at, updated_at, install_id
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, lower(hex(randomblob(16))))
ON CONFLICT(id) DO UPDATE SET
    name = excluded.name,
    version = excluded.version,
    install_state = excluded.install_state,
    description = excluded.description,
    author = excluded.author,
    website = excluded.website,
    entrypoint = excluded.entrypoint,
    runtime = excluded.runtime,
    installed_from_url = excluded.installed_from_url,
    installed_sha256 = excluded.installed_sha256,
    is_active = 1,
    trust_level = excluded.trust_level,
    updated_at = excluded.updated_at
`, manifest.ID, manifest.Name, manifest.Version, manifest.InstallState, manifest.Description, manifest.Author, manifest.Website, manifest.Entrypoint, manifest.Runtime, manifest.PackageURL, manifest.SHA256, manifest.TrustLevel, manifest.InstalledAt, manifest.UpdatedAt)
	if err != nil {
		return pluginObs.wrapf("upsert_manifest", "upsert plugin %s", err, manifest.ID)
	}
	// Built-in (system) plugins seed on every boot and are not the shop's
	// choice: no event. Written in the same transaction, so a rolled-back
	// install leaves none.
	if manifest.TrustLevel != "system" {
		switch {
		case !hadPrev:
			recordPluginEvent(ctx, exec, manifest.ID, ChangeActionInstall, "", manifest.Version)
		case prevVersion != manifest.Version:
			recordPluginEvent(ctx, exec, manifest.ID, ChangeActionUpdate, prevVersion, manifest.Version)
		}
	}
	return nil
}

// InstalledVersion is the version of an installed plugin, hadPrev=false when it
// has no row (read inside tx, before the manifest is written).
func (r *PluginRepo) InstalledVersion(ctx context.Context, tx *sql.Tx, id string) (version string, hadPrev bool) {
	return pluginVersionOf(ctx, r.executor(tx), id)
}

// pluginVersionOf reads an installed plugin's version and reports whether the
// row exists.
func pluginVersionOf(ctx context.Context, exec executor, id string) (string, bool) {
	var v string
	if err := exec.QueryRowContext(ctx, `SELECT version FROM plugins WHERE id = ?`, id).Scan(&v); err != nil {
		return "", false
	}
	return v, true
}

// pluginRowOf is pluginVersionOf plus the trust level.
func pluginRowOf(ctx context.Context, exec executor, id string) (version, trust string, ok bool) {
	if err := exec.QueryRowContext(ctx, `SELECT version, trust_level FROM plugins WHERE id = ?`, id).Scan(&version, &trust); err != nil {
		return "", "", false
	}
	return version, trust, true
}

func recordPluginEvent(ctx context.Context, exec executor, id, action, from, to string) {
	recordChangeEvent(ctx, exec, ChangeEvent{Kind: ChangeKindPlugin, PluginID: id, Action: action, From: from, To: to})
}

// DeletePlugin removes a plugin and cascades related data via FK.
func (r *PluginRepo) DeletePlugin(ctx context.Context, tx *sql.Tx, pluginID string) error {
	exec := r.executor(tx)
	prevVersion, trust, hadPrev := pluginRowOf(ctx, exec, pluginID)
	if _, err := exec.ExecContext(ctx, `DELETE FROM plugins WHERE id = ?`, pluginID); err != nil {
		return pluginObs.wrap("delete_plugin", err)
	}
	if hadPrev && trust != "system" { // ADR-0200: built-ins record nothing
		recordPluginEvent(ctx, exec, pluginID, ChangeActionRemove, prevVersion, "")
		// The row and its settings are gone now; this entry is what tells a
		// later install that it is not the first one (FirstInstall).
		if _, err := exec.ExecContext(ctx, `
INSERT INTO audit_log (id, entity_type, entity_id, action, data_json, created_at) VALUES (?, 'plugin', ?, ?, '{}', ?)`,
			uuid.NewString(), pluginID, AuditPluginRemoved, time.Now().UTC().Format(time.RFC3339)); err != nil {
			return pluginObs.wrap("delete_plugin", err)
		}
	}
	return nil
}

// UpdatePluginTrust sets the trust level and updated_at.
func (r *PluginRepo) UpdatePluginTrust(ctx context.Context, tx *sql.Tx, pluginID, trustLevel string) error {
	_, err := r.executor(tx).ExecContext(ctx, `
UPDATE plugins
SET trust_level = ?, updated_at = ?
WHERE id = ?
`, trustLevel, time.Now().UTC().Format(time.RFC3339), pluginID)
	if err != nil {
		return pluginObs.wrapf("update_trust", "update trust %s", err, pluginID)
	}
	return nil
}

// PluginTrustSetByHand reports whether a manager ever set the plugin's trust
// level by hand (plugins.UpdatePluginTrustLevel audits each change as
// "plugin_trust_change"). A level set by hand is never re-derived.
func (r *PluginRepo) PluginTrustSetByHand(ctx context.Context, pluginID string) (bool, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `
SELECT COUNT(1) FROM audit_log
WHERE entity_type = 'plugin' AND entity_id = ? AND action = 'plugin_trust_change'
`, pluginID).Scan(&n)
	if err != nil {
		return false, pluginObs.wrap("plugin_trust_set_by_hand", err)
	}
	return n > 0, nil
}

// InsertAudit writes an audit row for plugins.
func (r *PluginRepo) InsertAudit(ctx context.Context, tx *sql.Tx, action, pluginID string, payload any, ts time.Time) error {
	data, _ := json.Marshal(payload)
	exec := r.executor(tx)
	_, err := exec.ExecContext(ctx, `
INSERT INTO audit_log (id, actor_id, entity_type, entity_id, action, data_json, created_at)
VALUES (?, NULL, 'plugin', ?, ?, ?, ?)
`, uuid.NewString(), pluginID, action, string(data), ts.UTC().Format(time.RFC3339))
	if err != nil {
		return pluginObs.wrapf("audit", "audit %s", err, action)
	}
	return nil
}

// InsertAuditRaw allows callers to log arbitrary audit rows with a custom entity type.
func (r *PluginRepo) InsertAuditRaw(ctx context.Context, tx *sql.Tx, action, entityType, entityID string, payload any, ts time.Time) error {
	data, _ := json.Marshal(payload)
	exec := r.executor(tx)
	_, err := exec.ExecContext(ctx, `
INSERT INTO audit_log (id, actor_id, entity_type, entity_id, action, data_json, created_at)
VALUES (?, NULL, ?, ?, ?, ?, ?)
`, uuid.NewString(), entityType, entityID, action, string(data), ts.UTC().Format(time.RFC3339))
	if err != nil {
		return pluginObs.wrapf("audit_raw", "audit %s", err, action)
	}
	return nil
}

// UpdatePluginVersion updates plugin version/entrypoint/state.
func (r *PluginRepo) UpdatePluginVersion(ctx context.Context, tx *sql.Tx, pluginID, version, entrypoint string, installState string) error {
	exec := r.executor(tx)
	prevVersion, trust, hadPrev := pluginRowOf(ctx, exec, pluginID)
	_, err := exec.ExecContext(ctx, `
UPDATE plugins 
SET version = ?, entrypoint = ?, updated_at = ?, install_state = ?
WHERE id = ?
`, version, entrypoint, time.Now().UTC().Format(time.RFC3339), installState, pluginID)
	if err != nil {
		return pluginObs.wrapf("update_version", "update version %s", err, pluginID)
	}
	if hadPrev && trust != "system" && prevVersion != version { // ADR-0200 (a rollback is an update)
		recordPluginEvent(ctx, exec, pluginID, ChangeActionUpdate, prevVersion, version)
	}
	return nil
}

// ReplacePluginEntries replaces entries for a plugin (used on rollback/install).
func (r *PluginRepo) ReplacePluginEntries(ctx context.Context, tx *sql.Tx, pluginID string, entries []PluginEntryRow) error {
	exec := r.executor(tx)
	if _, err := exec.ExecContext(ctx, `DELETE FROM plugin_entries WHERE plugin_id = ?`, pluginID); err != nil {
		return pluginObs.wrap("delete_entries", err)
	}
	if len(entries) == 0 {
		return nil
	}
	stmt, err := exec.PrepareContext(ctx, `
INSERT INTO plugin_entries (
    id, plugin_id, type, key, label, icon_path, sort_order, is_active,
    parent_page_key, menu_group, route, target_action, trigger_event,
    config_json, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?)
`)
	if err != nil {
		return pluginObs.wrap("prepare_entries", err)
	}
	defer stmt.Close()
	now := time.Now().UTC().Format(time.RFC3339)
	for _, e := range entries {
		if e.ID == "" {
			e.ID = uuid.NewString()
		}
		if _, err := stmt.ExecContext(ctx, e.ID, pluginID, e.Type, e.Key, e.Label, e.IconPath, e.SortOrder, e.ParentPageKey, e.MenuGroup, e.Route, e.TargetAction, e.TriggerEvent, e.ConfigJSON, now, now); err != nil {
			return pluginObs.wrap("insert_entry", err)
		}
	}
	return nil
}

// InsertPluginSettings upserts plugin settings.
// ReconcilePluginSettings aligns a plugin's settings rows with its manifest
// on install/upgrade WITHOUT losing operator-configured values:
//   - a declared key with no row gets its default inserted;
//   - a declared key whose row sits in a different scope keeps its value but
//     moves to the manifest's scope (e.g. a per-till reader id that used to
//     be declared global);
//   - duplicate rows for one key collapse to the best candidate — a value
//     differing from the default beats the default, then newer beats older.
//     (Dupes came from the previous upsert: its conflict target included
//     scope_id, which is NULL here, and SQLite treats NULLs as distinct, so
//     every upgrade inserted another default row.)
//   - keys the manifest no longer declares are removed.
func (r *PluginRepo) ReconcilePluginSettings(ctx context.Context, tx *sql.Tx, pluginID string, declared []PluginSettingRow) error {
	exec := r.executor(tx)
	rows, err := exec.QueryContext(ctx, `
SELECT id, key, value_json, scope, updated_at FROM plugin_settings WHERE plugin_id = ?`, pluginID)
	if err != nil {
		return pluginObs.wrap("reconcile_settings", err)
	}
	type existing struct{ id, key, valueJSON, scope, updatedAt string }
	var have []existing
	for rows.Next() {
		var e existing
		if err := rows.Scan(&e.id, &e.key, &e.valueJSON, &e.scope, &e.updatedAt); err != nil {
			rows.Close()
			return pluginObs.wrap("reconcile_settings", err)
		}
		have = append(have, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return pluginObs.wrap("reconcile_settings", err)
	}

	declaredByKey := make(map[string]PluginSettingRow, len(declared))
	for _, d := range declared {
		declaredByKey[d.Key] = d
	}
	byKey := map[string][]existing{}
	for _, e := range have {
		byKey[e.key] = append(byKey[e.key], e)
	}

	del := func(id string) error {
		_, err := exec.ExecContext(ctx, `DELETE FROM plugin_settings WHERE id = ?`, id)
		return err
	}
	for key, es := range byKey {
		d, ok := declaredByKey[key]
		if !ok {
			for _, e := range es {
				if err := del(e.id); err != nil {
					return pluginObs.wrap("reconcile_settings", err)
				}
			}
			continue
		}
		// Best candidate: a configured (non-default) value wins over the
		// default; ties break to the latest write. Both stored timestamp
		// formats (RFC3339 and SQLite datetime) compare correctly as strings
		// on the date part.
		best := es[0]
		for _, e := range es[1:] {
			bc, ec := best.valueJSON != d.ValueJSON, e.valueJSON != d.ValueJSON
			if (ec && !bc) || (ec == bc && e.updatedAt > best.updatedAt) {
				best = e
			}
		}
		for _, e := range es {
			if e.id != best.id {
				if err := del(e.id); err != nil {
					return pluginObs.wrap("reconcile_settings", err)
				}
			}
		}
		if best.scope != d.Scope {
			if _, err := exec.ExecContext(ctx, `
UPDATE plugin_settings SET scope = ?, scope_id = NULL, updated_at = ? WHERE id = ?`,
				d.Scope, time.Now().UTC().Format(time.RFC3339), best.id); err != nil {
				return pluginObs.wrap("reconcile_settings", err)
			}
		}
		// ut-docs#1752 (follow-up from #1746): #1746 only stops a NEW default
		// row from landing in cleartext — a row that already existed before
		// that fix shipped, still sitting on its cleartext manifest default,
		// was never rewritten here and stayed unsealed forever across every
		// future reconcile. Give it a one-time reseal through the same seam,
		// independent of the scope update above (scope_id is left alone here
		// on purpose — resealing must never clobber a register-scoped row's
		// scope_id when scope itself hasn't changed).
		if !secrets.IsSealed(best.valueJSON) {
			sealedValue, sealErr := sealSettingValue(ctx, key, best.valueJSON, d.DeclaredSecret)
			if sealErr != nil {
				return pluginObs.wrapf("reconcile_settings", "reseal existing value for %s", sealErr, key)
			}
			if sealedValue != best.valueJSON {
				if _, err := exec.ExecContext(ctx, `
UPDATE plugin_settings SET value_json = ?, updated_at = ? WHERE id = ?`,
					sealedValue, time.Now().UTC().Format(time.RFC3339), best.id); err != nil {
					return pluginObs.wrap("reconcile_settings", err)
				}
			}
		}
	}

	for _, d := range declared {
		if _, ok := byKey[d.Key]; ok {
			continue
		}
		if d.ID == "" {
			d.ID = uuid.NewString()
		}
		// ut-docs#1746 (ADR-0082): a manifest default_value for a
		// declared-secret or heuristic-matching key must not land in
		// plugin_settings.value_json in cleartext just because it arrived
		// via install-time seeding rather than an operator write — the same
		// sealSettingValue seam every other writer in this file goes
		// through, so the seam's own doc comment ("no caller can bypass it")
		// is actually true.
		valueJSON, err := sealSettingValue(ctx, d.Key, d.ValueJSON, d.DeclaredSecret)
		if err != nil {
			return pluginObs.wrapf("reconcile_settings", "seal default for %s", err, d.Key)
		}
		if _, err := exec.ExecContext(ctx, `
INSERT INTO plugin_settings (id, plugin_id, key, value_json, scope, scope_id, updated_at, origin)
VALUES (?, ?, ?, ?, ?, ?, ?, 'default')`,
			d.ID, pluginID, d.Key, valueJSON, d.Scope, d.ScopeID,
			d.UpdatedAt.UTC().Format(time.RFC3339)); err != nil {
			return pluginObs.wrap("reconcile_settings", err)
		}
	}
	return nil
}

// InsertPluginHooks upserts plugin hooks.
func (r *PluginRepo) InsertPluginHooks(ctx context.Context, tx *sql.Tx, hooks []PluginHookRow) error {
	if len(hooks) == 0 {
		return nil
	}
	exec := r.executor(tx)
	stmt, err := exec.PrepareContext(ctx, `
INSERT INTO plugin_hooks (
	id, plugin_id, event, action, priority, is_active, config_json
) VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(plugin_id, event, action) DO UPDATE SET
	priority = excluded.priority,
	config_json = excluded.config_json
`)
	if err != nil {
		return pluginObs.wrap("prepare_hooks", err)
	}
	defer stmt.Close()
	for _, h := range hooks {
		if h.ID == "" {
			h.ID = uuid.NewString()
		}
		active := 0
		if h.IsActive {
			active = 1
		}
		if _, err := stmt.ExecContext(ctx, h.ID, h.PluginID, h.Event, h.Action, h.Priority, active, h.ConfigJSON); err != nil {
			return pluginObs.wrap("insert_hook", err)
		}
	}
	return nil
}

// InsertPluginPermissions ensures permission rows exist (default not granted).
func (r *PluginRepo) InsertPluginPermissions(ctx context.Context, tx *sql.Tx, pluginID string, permissions []string) error {
	if len(permissions) == 0 {
		return nil
	}
	exec := r.executor(tx)
	stmt, err := exec.PrepareContext(ctx, `
INSERT INTO plugin_permissions (
	id, plugin_id, permission, granted
) VALUES (?, ?, ?, 0)
ON CONFLICT(plugin_id, permission) DO NOTHING
`)
	if err != nil {
		return pluginObs.wrap("prepare_permissions", err)
	}
	defer stmt.Close()
	for _, perm := range permissions {
		if perm == "" {
			continue
		}
		if _, err := stmt.ExecContext(ctx, uuid.NewString(), pluginID, perm); err != nil {
			return pluginObs.wrap("insert_permission", err)
		}
	}
	return nil
}

// PrunePluginPermissions removes permission rows for a plugin that its
// current manifest no longer declares. Pairs with InsertPluginPermissions,
// which is insert-only (ON CONFLICT DO NOTHING) to protect an existing
// grant across a re-apply — this is the delete half neither that function
// nor PersistManifest previously performed, so a permission dropped from a
// manifest update used to survive in the DB with its grant intact
// (ut-docs#2419).
func (r *PluginRepo) PrunePluginPermissions(ctx context.Context, tx *sql.Tx, pluginID string, declared []string) error {
	exec := r.executor(tx)
	declaredSet := make(map[string]struct{}, len(declared))
	for _, perm := range declared {
		if perm == "" {
			continue
		}
		declaredSet[perm] = struct{}{}
	}
	rows, err := exec.QueryContext(ctx, `
SELECT id, permission FROM plugin_permissions WHERE plugin_id = ?`, pluginID)
	if err != nil {
		return pluginObs.wrap("prune_permissions", err)
	}
	type existing struct{ id, permission string }
	var have []existing
	for rows.Next() {
		var e existing
		if err := rows.Scan(&e.id, &e.permission); err != nil {
			rows.Close()
			return pluginObs.wrap("prune_permissions", err)
		}
		have = append(have, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return pluginObs.wrap("prune_permissions", err)
	}
	for _, e := range have {
		if _, ok := declaredSet[e.permission]; ok {
			continue
		}
		if _, err := exec.ExecContext(ctx, `DELETE FROM plugin_permissions WHERE id = ?`, e.id); err != nil {
			return pluginObs.wrap("prune_permissions", err)
		}
	}
	return nil
}

// SetPluginActive flags a plugin as active/inactive.
func (r *PluginRepo) SetPluginActive(ctx context.Context, tx *sql.Tx, pluginID string, active bool) error {
	val := 0
	if active {
		val = 1
	}
	_, err := r.executor(tx).ExecContext(ctx, `UPDATE plugins SET is_active = ?, updated_at = ? WHERE id = ?`, val, time.Now().UTC().Format(time.RFC3339), pluginID)
	if err != nil {
		return pluginObs.wrapf("set_active", "set active %s", err, pluginID)
	}
	return nil
}

// PluginTrustLevel returns the installed plugin's trust level ("system" for
// the first-party plugins that ship inside the app, ADR-0194). found is false
// when the plugin is not installed.
func (r *PluginRepo) PluginTrustLevel(ctx context.Context, pluginID string) (trust string, found bool, err error) {
	err = r.db.QueryRowContext(ctx, `SELECT COALESCE(trust_level, '') FROM plugins WHERE id = ? LIMIT 1`, pluginID).Scan(&trust)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, pluginObs.wrap("plugin_trust_level", err)
	}
	return trust, true, nil
}

// GetPlugin returns plugin metadata optionally filtered by version.
func (r *PluginRepo) GetPlugin(ctx context.Context, pluginID, version string) (PluginInfoRow, bool, error) {
	row := PluginInfoRow{}
	args := []any{pluginID}
	query := `
SELECT id, COALESCE(version, ''), COALESCE(entrypoint, ''), COALESCE(runtime, ''), COALESCE(install_state, ''), is_active
FROM plugins
WHERE id = ?
`
	if version != "" {
		query += " AND version = ?"
		args = append(args, version)
	}
	query += " LIMIT 1"
	var active int
	err := r.db.QueryRowContext(ctx, query, args...).Scan(&row.ID, &row.Version, &row.Entrypoint, &row.Runtime, &row.InstallState, &active)
	if err == sql.ErrNoRows {
		return row, false, nil
	}
	if err != nil {
		return row, false, pluginObs.wrap("get_plugin", err)
	}
	row.IsActive = active == 1
	return row, true, nil
}

// GetActivePluginVersion fetches the active version for a plugin.
func (r *PluginRepo) GetActivePluginVersion(ctx context.Context, pluginID string) (string, bool, error) {
	var version string
	err := r.db.QueryRowContext(ctx, `
SELECT version FROM plugins WHERE id = ? AND is_active = 1 LIMIT 1
`, pluginID).Scan(&version)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, pluginObs.wrap("get_active_version", err)
	}
	return version, true, nil
}

// GetInstalledPluginVersion fetches a plugin's row version regardless of its
// is_active flag — unlike GetActivePluginVersion, this also finds a plugin an
// operator has manually DISABLED. A caller deciding whether to uninstall a
// plugin that should no longer apply (e.g. the retired-layout migration reacting to a
// shop_type change) must key off "is this plugin installed at all", not "is
// it currently active" — a disabled-but-still-installed plugin would
// otherwise never be cleaned up, and a later re-enable would resurrect
// behavior a shop already moved away from.
func (r *PluginRepo) GetInstalledPluginVersion(ctx context.Context, pluginID string) (string, bool, error) {
	var version string
	err := r.db.QueryRowContext(ctx, `
SELECT version FROM plugins WHERE id = ? LIMIT 1
`, pluginID).Scan(&version)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, pluginObs.wrap("get_installed_version", err)
	}
	return version, true, nil
}

// UpdatePluginInstallState flips ONLY the install lifecycle state of one
// plugin (is_active and version are untouched, unlike SetPluginState).
// WasmRuntime.Sync uses it to mark a registered-but-unloadable plugin
// 'broken' and to flip it back to 'installed' on a later successful load
// (ut-docs#368) — both directions must be visible in the row, not just in
// the log.
func (r *PluginRepo) UpdatePluginInstallState(ctx context.Context, pluginID, state string) error {
	_, err := r.db.ExecContext(ctx, `
UPDATE plugins
SET install_state = ?, updated_at = ?
WHERE id = ?
`, state, time.Now().UTC().Format(time.RFC3339), pluginID)
	if err != nil {
		return pluginObs.wrapf("update_install_state", "update install state %s", err, pluginID)
	}
	return nil
}

// HasBrokenActivePluginForEvent reports whether any ACTIVE plugin whose
// manifest-registered hook events (plugin_hooks — written at install time,
// independent of whether the plugin is currently loaded) include event
// currently sits in install_state='broken'. This is the tax fail-closed
// check (ut-docs#368): a broken tax plugin cannot subscribe to the event
// bus, so "no subscribers" alone cannot distinguish "no tax plugin was ever
// installed" from "the plugin that owns this event is broken right now" —
// this manifest-registration query can.
func (r *PluginRepo) HasBrokenActivePluginForEvent(ctx context.Context, event string) (bool, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `
SELECT COUNT(*)
FROM plugins p
JOIN plugin_hooks h ON h.plugin_id = p.id
WHERE p.is_active = 1
  AND p.install_state = 'broken'
  AND h.is_active = 1
  AND h.event = ?
`, event).Scan(&n)
	if err != nil {
		return false, pluginObs.wrap("has_broken_for_event", err)
	}
	return n > 0, nil
}

// ActiveHookOwner returns the id and display name of an ACTIVE plugin other
// than excludePluginID currently holding an active hook for event — the
// exclusivity check for an ADR-0041 `exclusive` extension point
// (fiscal.sign.ask today, ut-docs#675): setPluginActiveHandler refuses to
// enable a second answerer while this owner is active, and PersistManifest
// refuses an install/update whose manifest declares the hook (review of
// ut-docs#675, B2 — pass the install transaction as tx so the check sees a
// consistent snapshot; nil outside one). found=false means the point is
// unowned (or owned only by the excluded plugin itself, e.g. a re-enable
// or a self-update).
func (r *PluginRepo) ActiveHookOwner(ctx context.Context, tx *sql.Tx, event, excludePluginID string) (id, name string, found bool, err error) {
	err = r.executor(tx).QueryRowContext(ctx, `
SELECT p.id, COALESCE(p.name, p.id)
FROM plugins p
JOIN plugin_hooks h ON h.plugin_id = p.id
WHERE p.is_active = 1
  AND h.is_active = 1
  AND h.event = ?
  AND p.id <> ?
LIMIT 1
`, event, excludePluginID).Scan(&id, &name)
	if err == sql.ErrNoRows {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, pluginObs.wrap("active_hook_owner", err)
	}
	return id, name, true, nil
}

// HookHolder is an installed plugin with a manifest-registered hook. Active:
// the event bus asks it, so it is enabled and may receive events.
type HookHolder struct {
	ID, Version string
	Active      bool
}

// HookHoldersTx lists the plugins holding a hook for event whether or not
// they are active right now, the active ones first, then by id. It serves
// callers that must tell "installed but disabled" from "not installed"
// (ut-docs#7473); ActiveHookOwner stays the enabled-only lookup.
func (r *PluginRepo) HookHoldersTx(ctx context.Context, tx *sql.Tx, event string) ([]HookHolder, error) {
	rows, err := r.executor(tx).QueryContext(ctx, `
SELECT DISTINCT p.id, p.version, p.is_active = 1 AND EXISTS (
    SELECT 1 FROM plugin_permissions pp
    WHERE pp.plugin_id = p.id AND pp.permission = 'events:receive' AND pp.granted = 1) AS asked
FROM plugins p
JOIN plugin_hooks h ON h.plugin_id = p.id
WHERE h.event = ?
ORDER BY asked DESC, p.id
`, event)
	if err != nil {
		return nil, pluginObs.wrap("hook_holders", err)
	}
	defer rows.Close()
	var out []HookHolder
	for rows.Next() {
		var h HookHolder
		if err := rows.Scan(&h.ID, &h.Version, &h.Active); err != nil {
			return nil, pluginObs.wrap("hook_holders", err)
		}
		out = append(out, h)
	}
	return out, pluginObs.wrap("hook_holders", rows.Err())
}

// Audit actions on a plugin ('plugin', its id) that FirstInstall reads.
const (
	AuditPluginRemoved        = "plugin_removed"
	auditPluginUninstalled    = "plugin_uninstall" // plugins.UninstallPlugin, also before v0.47.0
	AuditTakeawayRatesTaken   = "takeaway_rates_taken"
	auditFirstInstallEvidence = "'" + AuditPluginRemoved + "', '" + auditPluginUninstalled + "', '" + AuditTakeawayRatesTaken + "'"
)

// FirstInstall reports whether the plugin's present install is the first one
// this till has seen: never updated, switched off and on, or removed before.
// It reads what the installs left behind, so it holds whichever path
// installed the plugin; in doubt it answers false.
func (r *PluginRepo) FirstInstall(ctx context.Context, tx *sql.Tx, pluginID string) (bool, error) {
	var first bool
	err := r.executor(tx).QueryRowContext(ctx, `
SELECT p.installed_at = p.updated_at
   AND (SELECT COUNT(*) FROM plugin_catalog c WHERE c.id = p.id) = 1
   AND NOT EXISTS (SELECT 1 FROM audit_log a WHERE a.entity_type = 'plugin' AND a.entity_id = p.id
                   AND a.action IN (`+auditFirstInstallEvidence+`))
FROM plugins p WHERE p.id = ?`, pluginID).Scan(&first)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return first, pluginObs.wrap("first_install", err)
}

// LastPluginAudit is the newest audit entry of an action on a plugin.
func (r *PluginRepo) LastPluginAudit(ctx context.Context, pluginID, action string) (dataJSON string, at time.Time, found bool, err error) {
	var created string
	err = r.db.QueryRowContext(ctx, `
SELECT COALESCE(data_json, ''), created_at FROM audit_log
WHERE entity_type = 'plugin' AND entity_id = ? AND action = ? ORDER BY created_at DESC LIMIT 1`, pluginID, action).Scan(&dataJSON, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return "", time.Time{}, false, nil
	}
	if err != nil {
		return "", time.Time{}, false, pluginObs.wrap("last_plugin_audit", err)
	}
	at, err = time.Parse(time.RFC3339, created)
	if err != nil {
		return "", time.Time{}, false, pluginObs.wrap("last_plugin_audit", err)
	}
	return dataJSON, at, true, nil
}

// HasActiveLayoutRole reports whether pluginID's persisted registration has
// an active `layout` entry whose config_json carries "role": role — the
// enable-time analogue of HasActiveHook for ADR-0106's role:"preset"
// convention (ut-docs#1905), when only the DB row exists and the manifest
// is gone. The JSON1 lookup is guarded by json_valid so a malformed
// config_json (which cannot normally reach the table — PersistManifest
// parses it first) reads as "no role" rather than erroring the query.
func (r *PluginRepo) HasActiveLayoutRole(ctx context.Context, pluginID, role string) (bool, error) {
	var count int
	err := r.db.QueryRowContext(ctx, `
SELECT COUNT(*)
FROM plugin_entries pe
WHERE pe.plugin_id = ?
  AND pe.type = 'layout'
  AND pe.is_active = 1
  AND CASE WHEN json_valid(pe.config_json) THEN json_extract(pe.config_json, '$.role') END = ?
`, pluginID, role).Scan(&count)
	if err != nil {
		return false, pluginObs.wrap("has_active_layout_role", err)
	}
	return count > 0, nil
}

// ActiveLayoutRoleOwner returns the id and display name of an ACTIVE plugin
// other than excludePluginID holding an active `layout` entry whose
// config_json carries "role": role — ActiveHookOwner's twin for ADR-0106
// Decision C's preset exclusivity (ut-docs#1905): setPluginActiveHandler
// refuses to enable a second preset while this owner is active, and
// PersistManifest refuses an install/update whose manifest declares the
// role (pass the install transaction as tx so the check sees a consistent
// snapshot; nil outside one). found=false means the role is unowned, or
// owned only by the excluded plugin itself (a re-enable or a self-update).
// A DB error is returned as-is for the caller to fail CLOSED on.
func (r *PluginRepo) ActiveLayoutRoleOwner(ctx context.Context, tx *sql.Tx, role, excludePluginID string) (id, name string, found bool, err error) {
	err = r.executor(tx).QueryRowContext(ctx, `
SELECT p.id, COALESCE(p.name, p.id)
FROM plugins p
JOIN plugin_entries pe ON pe.plugin_id = p.id
WHERE p.is_active = 1
  AND pe.is_active = 1
  AND pe.type = 'layout'
  AND CASE WHEN json_valid(pe.config_json) THEN json_extract(pe.config_json, '$.role') END = ?
  AND p.id <> ?
LIMIT 1
`, role, excludePluginID).Scan(&id, &name)
	if err == sql.ErrNoRows {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, pluginObs.wrap("active_layout_role_owner", err)
	}
	return id, name, true, nil
}

// SetPluginState toggles active flag and install state for a specific version.
func (r *PluginRepo) SetPluginState(ctx context.Context, pluginID, version, installState string, active bool) error {
	val := 0
	if active {
		val = 1
	}
	_, err := r.db.ExecContext(ctx, `
UPDATE plugins
SET is_active = ?, install_state = ?, updated_at = ?
WHERE id = ? AND version = ?
`, val, installState, time.Now().UTC().Format(time.RFC3339), pluginID, version)
	if err != nil {
		return pluginObs.wrapf("set_state", "set state %s", err, pluginID)
	}
	return nil
}

// ListAutoStartPlugins returns active installed plugins for auto-start.
func (r *PluginRepo) ListAutoStartPlugins(ctx context.Context) ([]AutoStartRow, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT id, entrypoint, runtime
FROM plugins
WHERE is_active = 1 AND install_state = 'installed'
ORDER BY id
`)
	if err != nil {
		return nil, pluginObs.wrap("list_autostart", err)
	}
	defer rows.Close()
	var res []AutoStartRow
	for rows.Next() {
		var row AutoStartRow
		if err := rows.Scan(&row.ID, &row.Entrypoint, &row.Runtime); err != nil {
			return nil, pluginObs.wrap("list_autostart", err)
		}
		res = append(res, row)
	}
	return res, rows.Err()
}

// HasActiveHook checks if a plugin has an active hook for an event.
func (r *PluginRepo) HasActiveHook(ctx context.Context, pluginID, event string) (bool, error) {
	var count int
	err := r.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM plugin_hooks
WHERE plugin_id = ? AND event = ? AND is_active = 1
`, pluginID, event).Scan(&count)
	if err != nil {
		return false, pluginObs.wrap("has_active_hook", err)
	}
	return count > 0, nil
}

// Permission helpers

func (r *PluginRepo) CheckPermission(ctx context.Context, pluginID, permission string) (granted bool, exists bool, err error) {
	var grantedInt int
	err = r.executor(nil).QueryRowContext(ctx, `
SELECT granted
FROM plugin_permissions
WHERE plugin_id = ? AND permission = ?
`, pluginID, permission).Scan(&grantedInt)
	if err == sql.ErrNoRows {
		return false, false, nil
	}
	if err != nil {
		return false, false, pluginObs.wrap("check_permission", err)
	}
	return grantedInt == 1, true, nil
}

func (r *PluginRepo) SetPermission(ctx context.Context, pluginID, permission string, granted bool) error {
	val := 0
	if granted {
		val = 1
	}
	res, err := r.executor(nil).ExecContext(ctx, `
UPDATE plugin_permissions
SET granted = ?
WHERE plugin_id = ? AND permission = ?
`, val, pluginID, permission)
	if err != nil {
		return pluginObs.wrap("set_permission", err)
	}
	rows, _ := res.RowsAffected()
	if rows == 0 {
		return fmt.Errorf("permission %s not found for plugin %s", permission, pluginID)
	}
	return nil
}

// PluginIDsWithPermissionRow lists the installed plugins that asked for
// permission, granted now or not (ut-docs#8637: a revoked cloud:records
// grant is still watched so its switch-off is noticed).
func (r *PluginRepo) PluginIDsWithPermissionRow(ctx context.Context, permission string) ([]string, error) {
	rows, err := r.executor(nil).QueryContext(ctx, `
SELECT DISTINCT plugin_id FROM plugin_permissions WHERE permission = ? ORDER BY plugin_id`, permission)
	if err != nil {
		return nil, pluginObs.wrap("plugins_with_permission", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, pluginObs.wrap("plugins_with_permission", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (r *PluginRepo) ListPermissions(ctx context.Context, pluginID string) ([]PermissionRow, error) {
	rows, err := r.executor(nil).QueryContext(ctx, `
SELECT permission, granted
FROM plugin_permissions
WHERE plugin_id = ?
ORDER BY permission
`, pluginID)
	if err != nil {
		return nil, pluginObs.wrap("list_permissions", err)
	}
	defer rows.Close()
	var res []PermissionRow
	for rows.Next() {
		var p PermissionRow
		if err := rows.Scan(&p.Permission, &p.Granted); err != nil {
			return nil, pluginObs.wrap("list_permissions", err)
		}
		res = append(res, p)
	}
	return res, rows.Err()
}

// ListPluginSettings returns a plugin's global-scope settings (the
// manager settings editor + host feature configs read these).
func (r *PluginRepo) ListPluginSettings(ctx context.Context, pluginID string) ([]PluginSettingRow, error) {
	rows, err := r.executor(nil).QueryContext(ctx, `
SELECT id, plugin_id, key, value_json, scope, scope_id, updated_at, ver, origin, ver_at
FROM plugin_settings WHERE plugin_id = ? AND scope IN ('global', 'register') ORDER BY key`, pluginID)
	if err != nil {
		return nil, pluginObs.wrap("list_settings", err)
	}
	defer rows.Close()
	var out []PluginSettingRow
	for rows.Next() {
		var s PluginSettingRow
		var updated string // stored as SQLite datetime TEXT
		var verAt sql.NullString
		if err := rows.Scan(&s.ID, &s.PluginID, &s.Key, &s.ValueJSON, &s.Scope, &s.ScopeID, &updated, &s.Ver, &s.Origin, &verAt); err != nil {
			return nil, pluginObs.wrap("scan_setting", err)
		}
		s.UpdatedAt, _ = time.Parse("2006-01-02 15:04:05", updated)
		if verAt.Valid {
			s.VerAt, _ = time.Parse(time.RFC3339, verAt.String)
		}
		// ADR-0082: a sealed row is opened here so no caller ever sees
		// ciphertext. An unopenable one is still LISTED (the operator needs
		// the field on the page to re-enter it) but with an empty value —
		// "not configured", the same as GetPluginSetting reports it.
		var opened bool
		s.ValueJSON, opened = openStoredSettingValue(ctx, s.PluginID, s.Key, s.ValueJSON)
		// ut-docs#5157: tell the page the stored secret exists but this till
		// cannot read it (e.g. restored without its secrets key).
		s.Unreadable = !opened
		out = append(out, s)
	}
	return out, rows.Err()
}

// openStoredSettingValue is the single read-side seam for ADR-0082
// (ut-docs#1739): every path that hands a plugin_settings.value_json to a
// caller goes through it, so no call site can see raw ciphertext or, worse,
// re-seal an already-sealed value.
//
//   - no secrets.Prefix → legacy plaintext (written before ADR-0082) →
//     returned unchanged, ok=true;
//   - sealed and opens → plaintext, ok=true;
//   - sealed and does NOT open (wrong key, corruption, replica that has not
//     fetched its key yet) → "", ok=false: the setting is treated as NOT
//     CONFIGURED — exactly what an absent row signals — and the failure is
//     logged at error level so it is diagnosable. The ciphertext itself
//     never leaves this function.
func openStoredSettingValue(ctx context.Context, pluginID, key, stored string) (string, bool) {
	if !secrets.IsSealed(stored) {
		return stored, true
	}
	plaintext, err := secrets.OpenWithDefault(ctx, stored)
	if err != nil {
		logging.L().Errorf("plugin setting %s/%s: cannot open sealed value (%v) — treating as not configured (ADR-0082)", pluginID, key, err)
		return "", false
	}
	return string(plaintext), true
}

// sealSettingValue is the single write-side seam for ADR-0082: a setting
// declared `type: "secret"` by its manifest (declaredSecret, computed by the
// caller who has the manifest — the repository stays free of manifest
// lookups) OR whose key name matches secrets.IsSecretSettingKey (applied
// HERE, unconditionally, so no caller can bypass it) is sealed before it
// reaches SQL. Anything else is stored as the plain JSON it always was.
//
// Fails closed: with no key available (no store registered, or a replica
// that has not reached its primary yet) the write errors out. It must never
// fall back to storing the plaintext.
func sealSettingValue(ctx context.Context, key, valueJSON string, declaredSecret bool) (string, error) {
	if !declaredSecret && !secrets.IsSecretSettingKey(key) {
		return valueJSON, nil
	}
	sealed, err := secrets.SealWithDefault(ctx, []byte(valueJSON))
	if err != nil {
		return "", fmt.Errorf("seal plugin setting %s: %w", key, err)
	}
	return sealed, nil
}

// GetPluginSetting returns one setting's value_json for a plugin — opened
// if it was sealed at rest (ADR-0082; see openStoredSettingValue for the
// not-configured-on-failure policy) — preferring the most specific scope
// (register beats global) so a per-till value shadows a shop-wide one.
// found is false when the key is not set. Backs the settings_get WASM host
// function (configurable connector plugins, ADR-0014).
func (r *PluginRepo) GetPluginSetting(ctx context.Context, pluginID, key string) (string, bool, error) {
	var valueJSON string
	err := r.executor(nil).QueryRowContext(ctx, `
SELECT value_json FROM plugin_settings WHERE plugin_id = ? AND key = ?
ORDER BY CASE scope WHEN 'register' THEN 0 WHEN 'user' THEN 1 ELSE 2 END LIMIT 1`,
		pluginID, key).Scan(&valueJSON)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, pluginObs.wrap("get_setting", err)
	}
	opened, ok := openStoredSettingValue(ctx, pluginID, key, valueJSON)
	if !ok {
		return "", false, nil
	}
	return opened, true, nil
}

// UpsertPluginSetting sets one global-scope plugin setting. It carries no
// manifest declaration (declaredSecret=false) — the key-name heuristic still
// seals a credential-named key; a caller that has the manifest in hand and
// needs `type: "secret"` honoured uses UpsertPluginSettingScoped.
func (r *PluginRepo) UpsertPluginSetting(ctx context.Context, pluginID, key, valueJSON string) error {
	return r.UpsertPluginSettingScoped(ctx, pluginID, key, valueJSON, "global", false)
}

// UpsertPluginSettingScoped sets one plugin setting in the given scope
// (global|register|user). Register-scoped rows never travel in LAN sync —
// they are this till's own (scope_id stays NULL: one till, one register).
// Update-then-insert rather than ON CONFLICT: the unique index includes
// scope_id, which is NULL here, and SQLite treats NULLs as distinct.
//
// Runs inside its own transaction (ut-docs#785): the DSN's _txlock=immediate
// (ut-docs#311) makes BeginTx take the write lock at BEGIN, so a second
// caller for the same (plugin_id, key, scope) can't start its own UPDATE
// until the first has committed — closing the gap a separate
// UPDATE-then-INSERT pair leaves open, where two callers can each see zero
// rows updated and both fall through to INSERT, leaving two rows for the
// same global setting (the unique index doesn't catch it — scope_id is NULL
// for global rows and SQLite treats NULLs as distinct in a unique index).
// Same serialization pattern as MergeAdditiveJSONMapSetting (ut-docs#532).
//
// Owns its own transaction, same as MergeAdditiveJSONMapSetting — a future
// caller invoking this while already holding a write transaction on the
// same DB will block for busy_timeout(5000ms) and then fail with
// SQLITE_BUSY rather than nest. No current caller does this (checked at
// ut-docs#785 time).
//
// declaredSecret is whether the plugin's manifest declares this key
// `type: "secret"` (ADR-0082) — the caller computes it because it has the
// manifest; the key-name heuristic is applied here regardless. Either makes
// the stored value_json a sealed string instead of the plaintext JSON. The
// seal happens BEFORE the transaction opens so a replica without its key
// yet fails fast without ever taking the write lock.
func (r *PluginRepo) UpsertPluginSettingScoped(ctx context.Context, pluginID, key, valueJSON, scope string, declaredSecret bool) (err error) {
	done := pluginObs.trace("upsert_setting")
	defer func() { done(err) }()

	if valueJSON, err = sealSettingValue(ctx, key, valueJSON, declaredSecret); err != nil {
		return err
	}

	tx, txErr := r.db.BeginTx(ctx, nil)
	if txErr != nil {
		err = pluginObs.wrap("upsert_setting", txErr)
		return err
	}
	defer tx.Rollback()

	changed, err := upsertPluginSettingTx(ctx, tx, pluginID, key, valueJSON, scope, nil)
	if err != nil {
		return pluginObs.wrap("upsert_setting", err)
	}
	if err = tx.Commit(); err != nil {
		return pluginObs.wrap("upsert_setting", err)
	}
	// Only after the commit has actually landed — a hook that fired before
	// a failed commit would invalidate caches for a value that never stuck.
	if changed && r.onSettingsChanged != nil {
		r.onSettingsChanged()
	}
	return nil
}

// upsertPluginSettingTx writes one already-sealed setting value inside tx
// (update-then-insert, see UpsertPluginSettingScoped for why not ON
// CONFLICT) and reports whether it changed the stored bytes.
//
// ut-docs#1941: the stored bytes are read BEFORE the write (inside the same
// write-locked transaction, so this can't race a concurrent writer) to
// decide whether this call actually changes anything. Compared on the
// stored (post-seal) form, so a sealed secret — fresh nonce every write —
// always counts as changed; a plain value re-submitted unchanged does not,
// mirroring the `raw == row.ValueJSON → skip` diff guard the settings
// editor applies caller-side. The write itself is unchanged either way
// (updated_at still moves on an identical re-write) — this only gates the
// onSettingsChanged hook.
func upsertPluginSettingTx(ctx context.Context, tx *sql.Tx, pluginID, key, valueJSON, scope string, meta *PluginSettingMeta) (bool, error) {
	var prior sql.NullString
	if scanErr := tx.QueryRowContext(ctx, `
SELECT value_json FROM plugin_settings WHERE plugin_id = ? AND key = ? AND scope = ?
LIMIT 1`, pluginID, key, scope).Scan(&prior); scanErr != nil && !errors.Is(scanErr, sql.ErrNoRows) {
		return false, scanErr
	}
	changed := !prior.Valid || prior.String != valueJSON
	now := time.Now().UTC().Format(time.RFC3339)

	// ver/origin/ver_at: an explicit meta (the cloud's directive) is stored
	// as sent; any other write that changes the stored bytes is a till edit
	// and moves ver by one. An unchanged re-save leaves the version alone.
	var res sql.Result
	var err error
	switch {
	case meta != nil:
		res, err = tx.ExecContext(ctx, `
UPDATE plugin_settings SET value_json = ?, updated_at = datetime('now'), ver = ?, origin = ?, ver_at = ?
WHERE plugin_id = ? AND key = ? AND scope = ?`,
			valueJSON, meta.Ver, meta.Origin, now, pluginID, key, scope)
	case changed:
		res, err = tx.ExecContext(ctx, `
UPDATE plugin_settings SET value_json = ?, updated_at = datetime('now'), ver = ver + 1, origin = 'till', ver_at = ?
WHERE plugin_id = ? AND key = ? AND scope = ?`,
			valueJSON, now, pluginID, key, scope)
	default:
		res, err = tx.ExecContext(ctx, `
UPDATE plugin_settings SET value_json = ?, updated_at = datetime('now')
WHERE plugin_id = ? AND key = ? AND scope = ?`,
			valueJSON, pluginID, key, scope)
	}
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		insVer, insOrigin := int64(2), PluginSettingOriginTill // an unwritten key reads as ver 1
		if meta != nil {
			insVer, insOrigin = meta.Ver, meta.Origin
		}
		if _, err = tx.ExecContext(ctx, `
INSERT INTO plugin_settings (id, plugin_id, key, value_json, scope, ver, origin, ver_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			uuid.NewString(), pluginID, key, valueJSON, scope, insVer, insOrigin, now); err != nil {
			return false, err
		}
		changed = true
	}
	return changed, nil
}

// PluginSettingWrite is one setting value for SavePluginSettingsBatch:
// ValueJSON is the plain (unsealed) value_json, Scope the row's own scope
// (global|register|user), DeclaredSecret whether the manifest declares the
// key `type: "secret"` (the key-name heuristic is applied regardless).
type PluginSettingWrite struct {
	Key, Scope, ValueJSON string
	DeclaredSecret        bool
	// Meta, when set, is stored as the row's ver/origin exactly as given (the
	// cloud's directive, internal/pluginsecretapply). Nil = a till edit: a
	// changed value moves ver by one with origin till.
	Meta *PluginSettingMeta
}

// Who wrote a plugin setting's current value.
const (
	PluginSettingOriginTill    = "till"
	PluginSettingOriginCloud   = "cloud"
	PluginSettingOriginDefault = "default" // the manifest default seeded at install, never edited
)

// PluginSettingMeta is the per-field version of one plugin setting.
type PluginSettingMeta struct {
	Ver    int64
	Origin string
}

// PluginSettingVer returns the version of the GLOBAL row of key as the cloud's
// conflict rule must see it: found=false and ver 0 for no row; ver 0 for a
// seeded manifest default nobody edited (no unreported local edit exists);
// otherwise the stored ver. origin is the stored origin.
func (r *PluginRepo) PluginSettingVer(ctx context.Context, pluginID, key string) (ver int64, origin string, found bool, err error) {
	return r.settingVer(ctx, nil, pluginID, key, "global")
}

// PluginSettingScopedVer is PluginSettingVer for one scope; "register" is
// this till's own row (shop-config-v1 4.4).
func (r *PluginRepo) PluginSettingScopedVer(ctx context.Context, pluginID, key, scope string) (ver int64, origin string, found bool, err error) {
	return r.settingVer(ctx, nil, pluginID, key, scope)
}

func (r *PluginRepo) settingVer(ctx context.Context, tx *sql.Tx, pluginID, key, scope string) (ver int64, origin string, found bool, err error) {
	err = r.executor(tx).QueryRowContext(ctx, `
SELECT ver, origin FROM plugin_settings WHERE plugin_id = ? AND key = ? AND scope = ? LIMIT 1`,
		pluginID, key, scope).Scan(&ver, &origin)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, pluginObs.wrap("get_setting_ver", err)
	}
	if origin == PluginSettingOriginDefault {
		ver = 0
	}
	return ver, origin, true, nil
}

// SavePluginSettingsBatch saves a whole settings form at once (ADR-0121
// amendment S2 "one save, one commit", ut-docs#4157): every value is
// sealed first (a secret that can't be sealed fails the batch before the
// write lock is taken — never a plaintext fallback), every upsert runs in
// ONE transaction, and onSettingsChanged fires once, after the commit, iff
// any stored value changed. Any failure rolls back every write in the
// batch. changedKeys lists the keys whose stored bytes changed, sorted and
// de-duplicated (a key with a global and a per-till row is named once).
// Same per-row semantics as UpsertPluginSettingScoped (owns its own
// transaction; don't call it while holding one on the same DB).
func (r *PluginRepo) SavePluginSettingsBatch(ctx context.Context, pluginID string, writes []PluginSettingWrite) (changedKeys []string, err error) {
	return r.savePluginSettingsBatch(ctx, pluginID, "global", writes, nil, nil)
}

// SavePluginSettingsBatchChecked is SavePluginSettingsBatch with a guard run
// inside the write transaction before any upsert (the DSN's immediate txlock
// already holds the write lock, so nothing can change between the guard's
// reads and the writes). check reads versions and origins through localMeta
// (same rule as PluginSettingVer; origin "" for an absent row); an error from check is returned unchanged and nothing is
// written. The cloud's set_plugin_secret apply uses it so a till edit made
// between the version check and the write is never overwritten.
func (r *PluginRepo) SavePluginSettingsBatchChecked(ctx context.Context, pluginID string, writes []PluginSettingWrite,
	check func(localMeta func(key string) (int64, string, error)) error) ([]string, error) {
	return r.savePluginSettingsBatch(ctx, pluginID, "global", writes, check, nil)
}

// SavePluginSettingsBatchCheckedScope is SavePluginSettingsBatchChecked with
// localMeta reading the rows of scope instead of the global ones.
func (r *PluginRepo) SavePluginSettingsBatchCheckedScope(ctx context.Context, pluginID, scope string, writes []PluginSettingWrite,
	check func(localMeta func(key string) (int64, string, error)) error) ([]string, error) {
	return r.savePluginSettingsBatch(ctx, pluginID, scope, writes, check, nil)
}

// FinishPluginAction stores a plugin action's register writes and its result
// in ONE transaction (shop-config-v1 4.5 step 9), replacing the marker
// DirectiveResultsRepo.Begin left. dataJSON builds the result's data block from
// the written keys' new versions. Without a marker nothing is written.
func (r *PluginRepo) FinishPluginAction(ctx context.Context, pluginID string, writes []PluginSettingWrite, res DirectiveResult,
	dataJSON func(vers map[string]int64) string) (changedKeys []string, err error) {
	return r.savePluginSettingsBatch(ctx, pluginID, "register", writes, nil, func(tx *sql.Tx) error {
		vers := make(map[string]int64, len(writes))
		for _, w := range writes {
			ver, _, _, err := r.settingVer(ctx, tx, pluginID, w.Key, w.Scope)
			if err != nil {
				return err
			}
			vers[w.Key] = ver
		}
		res.Data = dataJSON(vers)
		n, err := finishDirective(ctx, tx, res)
		if err == nil && n != 1 {
			err = errors.New("plugin action: no in-flight marker")
		}
		return err
	})
}

// savePluginSettingsBatch: scope is what check's localMeta reads; finish, when
// set, runs inside the transaction after the upserts.
func (r *PluginRepo) savePluginSettingsBatch(ctx context.Context, pluginID, scope string, writes []PluginSettingWrite,
	check func(localMeta func(key string) (int64, string, error)) error, finish func(tx *sql.Tx) error) (changedKeys []string, err error) {
	done := pluginObs.trace("save_settings_batch")
	defer func() { done(err) }()
	if len(writes) == 0 && finish == nil {
		return nil, nil
	}
	sealed := make([]string, len(writes))
	for i, w := range writes {
		if sealed[i], err = sealSettingValue(ctx, w.Key, w.ValueJSON, w.DeclaredSecret); err != nil {
			return nil, err
		}
	}
	tx, txErr := r.db.BeginTx(ctx, nil)
	if txErr != nil {
		err = pluginObs.wrap("save_settings_batch", txErr)
		return nil, err
	}
	defer tx.Rollback()
	if check != nil {
		if err = check(func(key string) (int64, string, error) {
			ver, origin, _, e := r.settingVer(ctx, tx, pluginID, key, scope)
			return ver, origin, e
		}); err != nil {
			return nil, err
		}
	}
	seen := map[string]bool{}
	for i, w := range writes {
		changed, upErr := upsertPluginSettingTx(ctx, tx, pluginID, w.Key, sealed[i], w.Scope, w.Meta)
		if upErr != nil {
			err = pluginObs.wrap("save_settings_batch", upErr)
			return nil, err
		}
		if changed && !seen[w.Key] {
			seen[w.Key] = true
			changedKeys = append(changedKeys, w.Key)
		}
	}
	if finish != nil {
		if err = finish(tx); err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(); err != nil {
		err = pluginObs.wrap("save_settings_batch", err)
		return nil, err
	}
	sort.Strings(changedKeys)
	// Only after the commit has actually landed (see UpsertPluginSettingScoped).
	if len(changedKeys) > 0 && r.onSettingsChanged != nil {
		r.onSettingsChanged()
	}
	return changedKeys, nil
}

// MergeAdditiveJSONMapSetting atomically merges newEntries into a JSON
// object (string key -> int value) stored as one global-scope plugin
// setting, adding only keys not already present — an existing entry (e.g. a
// merchant's hand-set override) always wins over a newly discovered one.
// Runs the read, merge and write inside a single transaction: the DSN's
// _txlock=immediate (ut-docs#311) makes BeginTx take the write lock at
// BEGIN, so a second concurrent caller cannot start its own read until the
// first has committed its write — closing the lost-update race a separate
// GetPluginSetting + UpsertPluginSetting pair leaves open, where both calls
// can read the same starting value and the second write clobbers the
// first's additions (ut-docs#532).
//
// If the existing value isn't valid JSON, it is left completely untouched
// and an error is returned — a hand-edited value that fails to parse must
// never be silently overwritten by whatever this merge would have written.
//
// Scope: both the read and the write target scope='global' only, by design
// (ut-docs#668 — a pre-existing read/write scope mismatch here, found in
// ut-docs#532's review, is now fixed). A register- or user-scoped row for
// the same key is intentionally invisible to this method; unlike
// GetPluginSetting, which prefers the most specific scope present, this
// merge never reads or writes anything but the global row, so a caller
// needing scoped merge semantics needs a distinct method, not this one.
//
// Owns its own transaction: a caller already holding a write transaction
// uses EditJSONMapSettingTx.
func (r *PluginRepo) MergeAdditiveJSONMapSetting(ctx context.Context, pluginID, key string, newEntries map[string]int) (added int, err error) {
	done := pluginObs.trace("merge_additive_json_map_setting")
	defer func() { done(err) }()

	if len(newEntries) == 0 {
		return 0, nil
	}

	return r.editJSONMapSetting(ctx, pluginID, key, func(m map[string]int) (n int) {
		for id, v := range newEntries {
			if _, ok := m[id]; !ok {
				m[id] = v
				n++
			}
		}
		return n
	})
}

// JSONMapReplace is one ReplaceJSONMapSettingEntries entry: the value the
// key must still hold (From) and its new value (To; nil removes the key).
type JSONMapReplace struct {
	From int
	To   *int
}

// ReplaceJSONMapSettingEntries is MergeAdditiveJSONMapSetting's companion
// for a value the HOST wrote and now changes (ADR-0275 review S1: the
// sample café code's takeaway override copied at the UK's 5 % must follow
// the code to the country's rate). A key is replaced only while it still
// holds exactly From, so a merchant's own value is never touched; a key
// that is absent stays absent (the add-only merge adds it). Same
// transaction, seal and refuse-to-clobber rules as the merge; fires the
// settings-changed hook after a commit that changed something. No row:
// nothing to do.
func (r *PluginRepo) ReplaceJSONMapSettingEntries(ctx context.Context, pluginID, key string, entries map[string]JSONMapReplace) (changed int, err error) {
	done := pluginObs.trace("replace_json_map_setting_entries")
	defer func() { done(err) }()
	if len(entries) == 0 {
		return 0, nil
	}
	return r.editJSONMapSetting(ctx, pluginID, key, func(m map[string]int) (n int) {
		for id, e := range entries {
			if v, ok := m[id]; !ok || v != e.From {
				continue
			}
			if e.To == nil {
				delete(m, id)
			} else {
				m[id] = *e.To
			}
			n++
		}
		return n
	})
}

// editJSONMapSetting is EditJSONMapSettingTx in its own transaction, firing
// the settings-changed hook after a commit that changed something: a changed
// setting changes what an .ask-hook asker would read (ut-docs#1351, #1941).
func (r *PluginRepo) editJSONMapSetting(ctx context.Context, pluginID, key string, edit func(map[string]int) int) (int, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, pluginObs.wrap("edit_json_map_setting", err)
	}
	defer tx.Rollback()
	n, err := r.EditJSONMapSettingTx(ctx, tx, pluginID, key, edit)
	if err != nil || n == 0 {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, pluginObs.wrap("edit_json_map_setting", err)
	}
	if r.onSettingsChanged != nil {
		r.onSettingsChanged()
	}
	return n, nil
}

// EditJSONMapSettingTx reads a JSON object setting (string key -> int value,
// global scope), lets edit change the map and writes it back when edit
// reports a change, all inside the caller's transaction. The caller tells
// the plugin bus after its commit (editJSONMapSetting does it here).
//
// ADR-0082: the read and the write go through the same seal/open seams as
// every other path, so a sealed row is never parsed as JSON nor overwritten
// in plaintext; an unopenable one is refused. A value that is not valid JSON
// is refused too, never overwritten.
func (r *PluginRepo) EditJSONMapSettingTx(ctx context.Context, tx *sql.Tx, pluginID, key string, edit func(map[string]int) int) (int, error) {
	m, err := r.JSONMapSettingTx(ctx, tx, pluginID, key)
	if err != nil {
		return 0, err
	}
	n := edit(m)
	if n == 0 {
		return 0, nil
	}
	// EncodeMapSettingValue (ut-docs#1269) is the shared write-side seam:
	// marshal the map, then JSON-string-wrap it, the shape every other
	// setting type has on disk.
	encoded, err := EncodeMapSettingValue(m)
	if err != nil {
		return 0, fmt.Errorf("marshal value for %s/%s: %w", pluginID, key, err)
	}
	toStore, err := sealSettingValue(ctx, key, encoded, false)
	if err != nil {
		return 0, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := tx.ExecContext(ctx, `
UPDATE plugin_settings SET value_json = ?, updated_at = datetime('now'), ver = ver + 1, origin = 'till', ver_at = ?
WHERE plugin_id = ? AND key = ? AND scope = 'global'`, toStore, now, pluginID, key)
	if err != nil {
		return 0, pluginObs.wrap("edit_json_map_setting", err)
	}
	if updated, _ := res.RowsAffected(); updated == 0 {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO plugin_settings (id, plugin_id, key, value_json, scope, ver, ver_at)
VALUES (?, ?, ?, ?, 'global', 2, ?)`, uuid.NewString(), pluginID, key, toStore, now); err != nil {
			return 0, pluginObs.wrap("edit_json_map_setting", err)
		}
	}
	return n, nil
}

// JSONMapSettingTx is the stored map of a JSON object setting (global scope),
// empty when there is none. tx may be nil.
func (r *PluginRepo) JSONMapSettingTx(ctx context.Context, tx *sql.Tx, pluginID, key string) (map[string]int, error) {
	m := map[string]int{}
	var raw string
	err := r.executor(tx).QueryRowContext(ctx, `
SELECT value_json FROM plugin_settings WHERE plugin_id = ? AND key = ? AND scope = 'global'
LIMIT 1`, pluginID, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return m, nil
	}
	if err != nil {
		return nil, pluginObs.wrap("json_map_setting", err)
	}
	if secrets.IsSealed(raw) {
		opened, ok := openStoredSettingValue(ctx, pluginID, key, raw)
		if !ok {
			return nil, fmt.Errorf("existing value for %s/%s is sealed and cannot be opened", pluginID, key)
		}
		raw = opened
	}
	if strings.TrimSpace(raw) != "" {
		// DecodeMapSettingValue (ut-docs#1269) unwraps a string-wrapped value.
		if err := json.Unmarshal([]byte(DecodeMapSettingValue(raw)), &m); err != nil {
			return nil, fmt.Errorf("existing value for %s/%s is not valid JSON: %w", pluginID, key, err)
		}
	}
	// A stored JSON null unmarshals into a nil map; treat it as empty.
	if m == nil {
		m = map[string]int{}
	}
	return m, nil
}

// PluginActive reports whether a plugin is installed and enabled.
func (r *PluginRepo) PluginActive(ctx context.Context, pluginID string) (bool, error) {
	var n int
	err := r.executor(nil).QueryRowContext(ctx,
		`SELECT COUNT(*) FROM plugins WHERE id = ? AND is_active = 1`, pluginID).Scan(&n)
	if err != nil {
		return false, pluginObs.wrap("plugin_active", err)
	}
	return n > 0, nil
}

// Plugin KV storage (wasm `storage` host function). Caps keep a plugin from
// bloating a Pi's SD card; the host function surfaces violations as -4.
const (
	StorageMaxKeyBytes   = 128
	StorageMaxValueBytes = 64 << 10
	StorageMaxKeys       = 1024
)

var (
	ErrStorageNotFound = errors.New("plugin storage: key not found")
	ErrStorageTooLarge = errors.New("plugin storage: key/value over size cap or key quota reached")
)

// StorageGet reads one value from the plugin's namespace.
func (r *PluginRepo) StorageGet(ctx context.Context, pluginID, key string) ([]byte, error) {
	var v []byte
	err := r.executor(nil).QueryRowContext(ctx,
		`SELECT value FROM plugin_storage WHERE plugin_id = ? AND key = ?`,
		pluginID, key).Scan(&v)
	if err == sql.ErrNoRows {
		return nil, ErrStorageNotFound
	}
	if err != nil {
		return nil, pluginObs.wrap("storage_get", err)
	}
	return v, nil
}

// StorageSet upserts one value in the plugin's namespace, enforcing the caps.
func (r *PluginRepo) StorageSet(ctx context.Context, pluginID, key string, value []byte) error {
	if len(key) == 0 || len(key) > StorageMaxKeyBytes || len(value) > StorageMaxValueBytes {
		return ErrStorageTooLarge
	}
	var n int
	if err := r.executor(nil).QueryRowContext(ctx,
		`SELECT COUNT(*) FROM plugin_storage WHERE plugin_id = ? AND key != ?`,
		pluginID, key).Scan(&n); err != nil {
		return pluginObs.wrap("storage_set", err)
	}
	if n >= StorageMaxKeys {
		return ErrStorageTooLarge
	}
	_, err := r.executor(nil).ExecContext(ctx, `
INSERT INTO plugin_storage (plugin_id, key, value, updated_at)
VALUES (?, ?, ?, datetime('now'))
ON CONFLICT (plugin_id, key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		pluginID, key, value)
	if err != nil {
		return pluginObs.wrap("storage_set", err)
	}
	return nil
}

// StorageEntry is one key/value pair from a plugin's storage namespace, as
// returned by ListStorageByPrefix.
type StorageEntry struct {
	Key   string
	Value []byte
}

// ListStorageByPrefix returns every entry in a plugin's namespace whose key
// starts with prefix, ordered by key. Deliberately generic — any plugin, any
// prefix (ADR-0072): this is the enumeration primitive the core-UI-over-
// plugin-storage pattern needs, not something fiscal-register-specific.
// Literal '%'/'_' (and '\') in prefix are escaped so they match themselves
// instead of acting as LIKE wildcards — today's only caller passes a fixed
// literal, but a generic primitive shouldn't carry a latent injection quirk.
func (r *PluginRepo) ListStorageByPrefix(ctx context.Context, pluginID, prefix string) ([]StorageEntry, error) {
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(prefix)
	rows, err := r.executor(nil).QueryContext(ctx, `
SELECT key, value FROM plugin_storage
WHERE plugin_id = ? AND key LIKE ? ESCAPE '\'
ORDER BY key`, pluginID, escaped+"%")
	if err != nil {
		return nil, pluginObs.wrap("storage_list_prefix", err)
	}
	defer rows.Close()
	var out []StorageEntry
	for rows.Next() {
		var e StorageEntry
		if err := rows.Scan(&e.Key, &e.Value); err != nil {
			return nil, pluginObs.wrap("storage_list_prefix", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// DeleteStorageKey removes one key from a plugin's namespace. Deleting an
// absent key is a no-op, not an error. No production caller yet — added for
// KV-primitive symmetry per ADR-0072 (fiscal-register decommission is an
// update, never a delete).
func (r *PluginRepo) DeleteStorageKey(ctx context.Context, pluginID, key string) error {
	_, err := r.executor(nil).ExecContext(ctx,
		`DELETE FROM plugin_storage WHERE plugin_id = ? AND key = ?`, pluginID, key)
	if err != nil {
		return pluginObs.wrap("storage_delete_key", err)
	}
	return nil
}

// DeleteStorage clears a plugin's entire storage namespace. No production
// caller today — actual uninstall housekeeping
// (internal/plugins.UninstallPlugin) deliberately calls the narrower
// DeleteStorageExceptPrefix instead, preserving any fiscal-register key
// (ADR-0072/ut-docs#1106) so a §146a Abs. 4 AO bookkeeping record is never
// silently destroyed by an automatic uninstall. This full-purge primitive
// is kept for the "operator explicitly wants old records purged" action
// that same comment describes as deliberately out of scope — not dead code
// so much as a not-yet-built feature's primitive (found while burning down
// ut-docs#1566's `internal/data` baseline entries).
func (r *PluginRepo) DeleteStorage(ctx context.Context, pluginID string) error {
	_, err := r.executor(nil).ExecContext(ctx,
		`DELETE FROM plugin_storage WHERE plugin_id = ?`, pluginID)
	if err != nil {
		return pluginObs.wrap("storage_delete", err)
	}
	return nil
}

// DeleteStorageExceptPrefix clears a plugin's namespace except entries whose
// key starts with preservePrefix. Added for ADR-0072 / ut-docs#1106's
// independent review finding B1: UninstallPlugin's blanket DeleteStorage is
// reachable not only from a deliberate operator uninstall but also from
// fully automatic plugin-lifecycle paths with no operator action at all —
// sync-driven pruning of a plugin the primary no longer has
// (internal/pages/sync_admin.go) and a pinned-version-mismatch rollback
// (internal/pages/cloudsync_wire.go) both funnel through UninstallPlugin. A
// legally-relevant record (e.g. the §146a Abs. 4 AO till/TSE bookkeeping
// under the "fiscal_register:" prefix) must never be silently destroyed by
// either — migration 059's own header already invokes ADR-0042's "destroys
// nothing" discipline for this exact data. Same LIKE-escaping discipline as
// ListStorageByPrefix.
func (r *PluginRepo) DeleteStorageExceptPrefix(ctx context.Context, pluginID, preservePrefix string) error {
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(preservePrefix)
	_, err := r.executor(nil).ExecContext(ctx,
		`DELETE FROM plugin_storage WHERE plugin_id = ? AND key NOT LIKE ? ESCAPE '\'`,
		pluginID, escaped+"%")
	if err != nil {
		return pluginObs.wrap("storage_delete_except_prefix", err)
	}
	return nil
}

// Types for repo inputs
type ManifestRow struct {
	ID           string
	Name         string
	Version      string
	InstallState string
	Description  string
	Author       string
	Website      string
	Entrypoint   string
	Runtime      string
	PackageURL   string
	SHA256       string
	TrustLevel   string
	InstalledAt  time.Time
	UpdatedAt    time.Time
}

type PluginEntryRow struct {
	ID            string
	Type          string
	Key           string
	Label         string
	IconPath      string
	SortOrder     int
	ParentPageKey string
	MenuGroup     string
	Route         string
	TargetAction  string
	TriggerEvent  string
	ConfigJSON    string
}

type PermissionRow struct {
	Permission string
	Granted    bool
}

// InstalledPluginRow represents installed plugin metadata.
type InstalledPluginRow struct {
	ID         string
	Name       string
	Version    string
	Author     string
	Runtime    string
	Entrypoint string
	IsActive   bool
	// InstallState is the plugins.install_state lifecycle value —
	// WasmRuntime.Sync keys its broken/heal transitions on it (ut-docs#368).
	InstallState string
	// InstalledSHA256 is the verified bundle checksum recorded at install
	// (plugins.installed_sha256, "" for a row that predates it) — the
	// diagnostic-mode plugin inventory reports it (ADR-0092 §2).
	InstalledSHA256 string
}

// MenuEntryRow represents a plugin menu entry with aggregated permissions.
type MenuEntryRow struct {
	PluginID            string
	Key                 string
	Route               string
	Label               string
	MenuGroup           string
	RequiredPermissions sql.NullString
	GrantedFlags        sql.NullString
	// IconName is plugin_entries.icon_path for a type:"page" row — a page
	// entry's own declared default menu-tile icon name (ut-docs#1734), "" if
	// the plugin declared none. Despite the column name, a page row written
	// since #1734 never holds a file path here — see
	// plugins.ManifestEntry.IconName's doc comment. A page row installed
	// BEFORE #1734 may still carry a manifest's old icon_path file path
	// verbatim; it is treated as untrusted and only ever used as a lookup
	// key into httpx's bounded icon map (menu_page.go's menuIcon), where an
	// unknown value renders the generic fallback.
	IconName string
	// Slot is the content slot the entry declares (config_json
	// "content_slot", ut-docs#3982), "" for none or malformed JSON -- the
	// same parse as ListPageEntries.
	Slot string
	// OverlayOnly (ut-docs#7487): config_json "overlay_only" is true, so the
	// entry gets no menu tile. Same lenient parse as ListPageEntries.
	OverlayOnly bool
}

// ReceiptTemplateRow represents receipt template metadata stored in plugin entries.
type ReceiptTemplateRow struct {
	PluginID      string
	PluginName    string
	PluginVersion string
	EntryKey      string
	SortOrder     int
	ConfigJSON    string
}

// PluginInfoRow represents plugin state/metadata for control plane operations.
type PluginInfoRow struct {
	ID           string
	Version      string
	Entrypoint   string
	Runtime      string
	InstallState string
	IsActive     bool
}

// AutoStartRow represents plugins eligible for auto start.
type AutoStartRow struct {
	ID         string
	Entrypoint string
	Runtime    string
}

// CatalogUpsertRow is the input for upserting a marketplace catalog entry.
type CatalogUpsertRow struct {
	ID            string
	Version       string
	Name          string
	Description   string
	Author        string
	Website       string
	Runtime       string
	Entrypoint    string
	PackageURL    string
	SHA256        string
	Signature     string
	MinPOSVersion string
	PublishedAt   string
}

// EnsureCatalogEntry inserts a plugin_catalog row if one does not already
// exist for (id, version). plugins(id,version) has a foreign key onto
// plugin_catalog, so locally imported plugins (no marketplace catalog row)
// need one before they can be persisted. Existing rows (e.g. written by the
// marketplace installer) are left untouched.
func (r *PluginRepo) EnsureCatalogEntry(ctx context.Context, tx *sql.Tx, in CatalogUpsertRow) error {
	exec := r.executor(tx)
	_, err := exec.ExecContext(ctx, `
INSERT INTO plugin_catalog (
	id, version, name, description, author, website, repository_url,
	runtime, entrypoint, package_url, sha256, signature, size_bytes,
	min_pos_version, max_pos_version, api_version, tags_json, capabilities_json,
	published_at, is_deprecated
) VALUES (?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?, ?, 0, ?, '', '1.0.0', '', '', ?, 0)
ON CONFLICT(id, version) DO NOTHING
`, in.ID, in.Version, in.Name, in.Description, in.Author, in.Website,
		in.Runtime, in.Entrypoint, in.PackageURL, in.SHA256, in.Signature,
		in.MinPOSVersion, in.PublishedAt)
	if err != nil {
		return pluginObs.wrapf("ensure_catalog_entry", "ensure catalog entry %s@%s", err, in.ID, in.Version)
	}
	return nil
}

// UpsertCatalogEntry inserts or updates a plugin_catalog entry from a
// marketplace install. Keeping the SQL here preserves the repository pattern
// (data access lives only in internal/data).
func (r *PluginRepo) UpsertCatalogEntry(ctx context.Context, in CatalogUpsertRow) error {
	_, err := r.db.ExecContext(ctx, `
INSERT INTO plugin_catalog (
	id, version, name, description, author, website, repository_url,
	runtime, entrypoint, package_url, sha256, signature, size_bytes,
	min_pos_version, max_pos_version, api_version, tags_json, capabilities_json,
	published_at, is_deprecated
) VALUES (?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?, ?, 0, ?, '', '1.0.0', '', '', ?, 0)
ON CONFLICT(id, version) DO UPDATE SET
	name = excluded.name,
	description = excluded.description,
	author = excluded.author,
	website = excluded.website,
	runtime = excluded.runtime,
	entrypoint = excluded.entrypoint,
	package_url = excluded.package_url,
	sha256 = excluded.sha256,
	signature = excluded.signature,
	min_pos_version = excluded.min_pos_version,
	published_at = excluded.published_at,
	is_deprecated = 0
`, in.ID, in.Version, in.Name, in.Description, in.Author, in.Website, in.Runtime, in.Entrypoint, in.PackageURL, in.SHA256, in.Signature, in.MinPOSVersion, in.PublishedAt)
	return pluginObs.wrap("upsert_catalog_entry", err)
}

// PluginSettingRow represents a plugin setting row.
type PluginSettingRow struct {
	ID        string
	PluginID  string
	Key       string
	ValueJSON string
	Scope     string
	ScopeID   sql.NullString
	UpdatedAt time.Time
	// DeclaredSecret mirrors UpsertPluginSettingScoped's declaredSecret
	// parameter: whether the plugin's manifest declares this key
	// `type: "secret"` (ADR-0082). The caller (manifest.go) computes it from
	// the manifest it already has in hand; ReconcilePluginSettings applies
	// it, plus the unconditional key-name heuristic, via the same
	// sealSettingValue seam every other writer uses — see ut-docs#1746.
	DeclaredSecret bool
	// Unreadable is set by ListPluginSettings when the stored value is
	// sealed and cannot be opened on this till (ADR-0082; ut-docs#5157: the
	// secrets key does not travel in a phone backup). ValueJSON is empty
	// then; the settings page asks the operator to enter it again.
	Unreadable bool
	// Ver/Origin/VerAt: the row's per-field version (migration 121; Ver 1 and
	// Origin till for a row nobody versioned). VerAt is the till clock, zero
	// when never set. Filled by ListPluginSettings.
	Ver    int64
	Origin string
	VerAt  time.Time
}

// PluginHookRow represents a plugin hook row.
type PluginHookRow struct {
	ID         string
	PluginID   string
	Event      string
	Action     string
	Priority   int
	IsActive   bool
	ConfigJSON string
}

// ManagedPluginRow is a plugin row for the management page — includes
// disabled plugins (unlike ListInstalledPlugins) so they can be re-enabled.
type ManagedPluginRow struct {
	ID           string
	Name         string
	Version      string
	IsActive     bool
	TrustLevel   string
	InstallState string
	// Author is the manifest's author string (ut-docs#2131) — needed
	// alongside Name so the management page can resolve a catalog match
	// via the same author+name fallback UpdateChecker already uses for a
	// plugin with no install-status listing mapping (e.g. file-imported).
	Author string
	// Runtime is the manifest runtime (wasm, go, none); empty when unset.
	Runtime string
	// InstalledSHA256 and InstalledFromURL are what the last install wrote:
	// the marketplace installer records the bundle checksum and URL, a file
	// import records no checksum and a file:// URL.
	InstalledSHA256  string
	InstalledFromURL string
	// InstallID is the random id of this install (ut-docs#7436 round 5):
	// made at install, kept by an update, gone at uninstall.
	InstallID string
}

// ListManagedPlugins returns every plugin row regardless of active state.
func (r *PluginRepo) ListManagedPlugins(ctx context.Context) ([]ManagedPluginRow, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT id, name, version, is_active, trust_level, install_state, COALESCE(author, ''), COALESCE(runtime, ''),
       COALESCE(installed_sha256, ''), COALESCE(installed_from_url, ''), install_id
FROM plugins
ORDER BY name COLLATE NOCASE
`)
	if err != nil {
		return nil, pluginObs.wrap("list_managed", err)
	}
	defer rows.Close()
	var res []ManagedPluginRow
	for rows.Next() {
		var p ManagedPluginRow
		if err := rows.Scan(&p.ID, &p.Name, &p.Version, &p.IsActive, &p.TrustLevel, &p.InstallState, &p.Author, &p.Runtime, &p.InstalledSHA256, &p.InstalledFromURL, &p.InstallID); err != nil {
			return nil, pluginObs.wrap("list_managed", err)
		}
		res = append(res, p)
	}
	return res, rows.Err()
}

// ListWasmPluginIDs returns the id of every installed wasm plugin, active
// or disabled, ordered by id. The WASM compile cache prunes against it, so
// a disabled plugin keeps its compiled entry (ut-docs#3912).
func (r *PluginRepo) ListWasmPluginIDs(ctx context.Context) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id FROM plugins WHERE runtime = 'wasm' ORDER BY id`)
	if err != nil {
		return nil, pluginObs.wrap("list_wasm_ids", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, pluginObs.wrap("list_wasm_ids", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (r *PluginRepo) ListInstalledPlugins(ctx context.Context) ([]InstalledPluginRow, error) {
	// ORDER BY id (ut-docs#628 follow-up): WasmRuntime.Sync iterates this
	// result and processes plugins in whatever order it returns, so an
	// unordered SELECT left "which plugin loads/generation-bumps last"
	// dependent on SQLite's unspecified row order. Not a live bug (Sync
	// bumps the generation after any failure regardless of order), but an
	// explicit order removes the ambiguity for the next reader.
	rows, err := r.db.QueryContext(ctx, `
SELECT id, name, version, COALESCE(author, ''), COALESCE(runtime, 'go'), COALESCE(entrypoint, ''), is_active, COALESCE(install_state, ''), COALESCE(installed_sha256, '')
FROM plugins
WHERE is_active = 1
ORDER BY id
`)
	if err != nil {
		return nil, pluginObs.wrap("list_installed", err)
	}
	defer rows.Close()
	var res []InstalledPluginRow
	for rows.Next() {
		var p InstalledPluginRow
		if err := rows.Scan(&p.ID, &p.Name, &p.Version, &p.Author, &p.Runtime, &p.Entrypoint, &p.IsActive, &p.InstallState, &p.InstalledSHA256); err != nil {
			return nil, pluginObs.wrap("list_installed", err)
		}
		res = append(res, p)
	}
	return res, rows.Err()
}

func (r *PluginRepo) ListMenuEntries(ctx context.Context) ([]MenuEntryRow, error) {
	// ut-docs#5475: route/menu_group are nullable (migration 089) and the
	// scan targets are plain strings, so one NULL row (raw insert, restored
	// DB) failed the whole query and the till refused to boot. COALESCE makes
	// NULL read as the '' a normal write stores. GROUP BY/ORDER BY stay on
	// the raw columns.
	rows, err := r.db.QueryContext(ctx, `
SELECT
    pe.plugin_id,
    pe.key,
    COALESCE(pe.route, ''),
    COALESCE(pe.label, ''),
    COALESCE(pe.menu_group, ''),
    COALESCE(pe.icon_path, ''),
    COALESCE(pe.config_json, ''),
    GROUP_CONCAT(pp.permission) as required_permissions,
    GROUP_CONCAT(pp.granted) as granted_flags
FROM plugin_entries pe
JOIN plugins p ON p.id = pe.plugin_id
LEFT JOIN plugin_permissions pp ON pp.plugin_id = pe.plugin_id
WHERE pe.type = 'page' AND pe.is_active = 1 AND p.is_active = 1
GROUP BY pe.plugin_id, pe.key, pe.route, pe.label, pe.menu_group, pe.icon_path, pe.config_json
ORDER BY pe.sort_order, pe.label
`)
	if err != nil {
		return nil, pluginObs.wrap("list_menu_entries", err)
	}
	defer rows.Close()
	var res []MenuEntryRow
	for rows.Next() {
		var row MenuEntryRow
		var configJSON string
		if err := rows.Scan(&row.PluginID, &row.Key, &row.Route, &row.Label, &row.MenuGroup, &row.IconName, &configJSON, &row.RequiredPermissions, &row.GrantedFlags); err != nil {
			return nil, pluginObs.wrap("list_menu_entries", err)
		}
		if configJSON != "" {
			// ut-docs#3982: malformed JSON just means no slot.
			var cfg struct {
				Slot        string          `json:"content_slot"`
				OverlayOnly json.RawMessage `json:"overlay_only"`
			}
			if json.Unmarshal([]byte(configJSON), &cfg) == nil {
				row.Slot = cfg.Slot
				row.OverlayOnly = rawBoolTrue(cfg.OverlayOnly)
			}
		}
		res = append(res, row)
	}
	return res, rows.Err()
}

// ListReceiptTemplates returns active receipt template entries with plugin metadata.
func (r *PluginRepo) ListReceiptTemplates(ctx context.Context) ([]ReceiptTemplateRow, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT 
    p.id,
    p.name,
    p.version,
    pe.key,
    pe.sort_order,
    COALESCE(pe.config_json, '')
FROM plugin_entries pe
JOIN plugins p ON p.id = pe.plugin_id
WHERE pe.type = 'receipt_template' AND pe.is_active = 1 AND p.is_active = 1
ORDER BY pe.sort_order, pe.plugin_id, pe.key
`)
	if err != nil {
		return nil, pluginObs.wrap("list_receipt_templates", err)
	}
	defer rows.Close()
	var res []ReceiptTemplateRow
	for rows.Next() {
		var row ReceiptTemplateRow
		if err := rows.Scan(&row.PluginID, &row.PluginName, &row.PluginVersion, &row.EntryKey, &row.SortOrder, &row.ConfigJSON); err != nil {
			return nil, pluginObs.wrap("list_receipt_templates", err)
		}
		res = append(res, row)
	}
	return res, rows.Err()
}

// ListPluginHookEvents returns the events a plugin's active hooks subscribe
// to (manifest "hooks" — what its wasm handler consumes).
func (r *PluginRepo) ListPluginHookEvents(ctx context.Context, pluginID string) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT DISTINCT event FROM plugin_hooks
WHERE plugin_id = ? AND is_active = 1`, pluginID)
	if err != nil {
		return nil, pluginObs.wrap("list_hook_events", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var ev string
		if err := rows.Scan(&ev); err != nil {
			return nil, pluginObs.wrap("list_hook_events", err)
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// PaymentEntryRow is a tender method contributed by an active plugin.
type PaymentEntryRow struct {
	PluginID     string
	PluginName   string
	EntryKey     string
	Label        string
	TriggerEvent string
	ConfigJSON   string
}

// ListPaymentEntries returns payment entries from active plugins.
func (r *PluginRepo) ListPaymentEntries(ctx context.Context) ([]PaymentEntryRow, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT p.id, p.name, pe.key, pe.label, COALESCE(pe.trigger_event, ''), COALESCE(pe.config_json, '')
FROM plugin_entries pe
JOIN plugins p ON p.id = pe.plugin_id
WHERE pe.type = 'payment' AND pe.is_active = 1 AND p.is_active = 1
ORDER BY pe.sort_order, pe.label`)
	if err != nil {
		return nil, fmt.Errorf("list payment entries: %w", err)
	}
	defer rows.Close()
	var out []PaymentEntryRow
	for rows.Next() {
		var e PaymentEntryRow
		if err := rows.Scan(&e.PluginID, &e.PluginName, &e.EntryKey, &e.Label, &e.TriggerEvent, &e.ConfigJSON); err != nil {
			return nil, fmt.Errorf("scan payment entry: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// PaymentKeyConflict is an install-time payment-entry key collision.
type PaymentKeyConflict struct {
	Key            string
	Owner          string // owning plugin id; empty = built-in or shop-created tender
	OwnerInstalled bool   // false when the owning plugin's row is gone (uninstalled; its tender row is retained for sales history)
}

// FindPaymentKeyConflicts returns, for the candidate payment-entry keys of
// pluginID, those already taken by a non-plugin payment method (built-in or
// shop-created via EnsurePaymentMethod) or by ANOTHER plugin's payment
// entry. The plugin's own existing keys never conflict, so reinstall and
// upgrade stay clean. Companion to SyncPluginPaymentMethods' ownership
// guard (ADR-0031): the guard makes a collision harmless, this makes it
// loud at install time.
func (r *PluginRepo) FindPaymentKeyConflicts(ctx context.Context, tx *sql.Tx, pluginID string, keys []string) ([]PaymentKeyConflict, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	exec := r.executor(tx)
	placeholders := make([]string, len(keys))
	pmArgs := make([]any, len(keys))
	for i, key := range keys {
		placeholders[i] = "?"
		pmArgs[i] = key
	}
	in := strings.Join(placeholders, ",")

	// Batched replacement for what used to be one payment_methods lookup
	// per candidate key (ut-docs#1323, install-time N+1). Same JOIN, same
	// columns, now scoped to every key at once.
	type pmHit struct {
		owner     string
		hasOwner  bool
		installed bool
	}
	pmByKey := map[string]pmHit{}
	pmRows, err := exec.QueryContext(ctx, `
SELECT pm.id, pm.plugin_id, CASE WHEN p.id IS NULL THEN 0 ELSE 1 END
FROM payment_methods pm
LEFT JOIN plugins p ON p.id = pm.plugin_id
WHERE pm.id IN (`+in+`)`, pmArgs...)
	if err != nil {
		return nil, pluginObs.wrap("payment_key_conflicts", err)
	}
	for pmRows.Next() {
		var key string
		var owner sql.NullString
		var ownerInstalled int
		if err := pmRows.Scan(&key, &owner, &ownerInstalled); err != nil {
			pmRows.Close()
			return nil, pluginObs.wrap("payment_key_conflicts", err)
		}
		pmByKey[key] = pmHit{owner: owner.String, hasOwner: owner.Valid, installed: ownerInstalled == 1}
	}
	if err := pmRows.Err(); err != nil {
		pmRows.Close()
		return nil, pluginObs.wrap("payment_key_conflicts", err)
	}
	pmRows.Close()

	// Keys needing the plugin_entries fallback check: no payment_methods
	// row at all, or the row is already owned by pluginID itself (a
	// just-installed sibling plugin's entry may not be synced into
	// payment_methods yet — same reasoning as FindPaymentNameConflicts).
	var needEntryCheck []string
	for _, key := range keys {
		hit, hasRow := pmByKey[key]
		if !hasRow || (hit.hasOwner && hit.owner == pluginID) {
			needEntryCheck = append(needEntryCheck, key)
		}
	}
	entryOwnerByKey := map[string]string{}
	if len(needEntryCheck) > 0 {
		ph2 := make([]string, len(needEntryCheck))
		args2 := make([]any, len(needEntryCheck)+1)
		for i, key := range needEntryCheck {
			ph2[i] = "?"
			args2[i] = key
		}
		args2[len(needEntryCheck)] = pluginID
		entryRows, err := exec.QueryContext(ctx, `
SELECT key, plugin_id FROM plugin_entries
WHERE type = 'payment' AND key IN (`+strings.Join(ph2, ",")+`) AND plugin_id != ?`, args2...)
		if err != nil {
			return nil, pluginObs.wrap("payment_key_conflicts", err)
		}
		for entryRows.Next() {
			var key, owner string
			if err := entryRows.Scan(&key, &owner); err != nil {
				entryRows.Close()
				return nil, pluginObs.wrap("payment_key_conflicts", err)
			}
			// Original per-key query used LIMIT 1 with no ORDER BY — an
			// arbitrary but single row per key. First-seen-wins here
			// reproduces that "pick any one" contract without needing an
			// ORDER BY the original never had either.
			if _, seen := entryOwnerByKey[key]; !seen {
				entryOwnerByKey[key] = owner
			}
		}
		if err := entryRows.Err(); err != nil {
			entryRows.Close()
			return nil, pluginObs.wrap("payment_key_conflicts", err)
		}
		entryRows.Close()
	}

	// Rebuild the result strictly in the caller's own key order — callers
	// key off conflicts[0], so this preserves the original's "first
	// conflicting key wins" semantics exactly.
	var out []PaymentKeyConflict
	for _, key := range keys {
		hit, hasRow := pmByKey[key]
		switch {
		case hasRow && hit.hasOwner && hit.owner != "" && hit.owner != pluginID:
			out = append(out, PaymentKeyConflict{Key: key, Owner: hit.owner, OwnerInstalled: hit.installed})
		case hasRow && (!hit.hasOwner || hit.owner == ""):
			out = append(out, PaymentKeyConflict{Key: key})
		default:
			if owner, ok := entryOwnerByKey[key]; ok {
				out = append(out, PaymentKeyConflict{Key: key, Owner: owner, OwnerInstalled: true})
			}
		}
	}
	return out, nil
}

// FindPaymentNameConflicts returns, for the candidate payment-entry labels
// of pluginID, those already taken by a non-plugin payment method (built-in
// or shop-created) or by ANOTHER plugin's payment entry — checking both
// payment_methods.name (also UNIQUE) AND plugin_entries.label directly,
// same two-step shape as FindPaymentKeyConflicts, since a just-installed
// sibling plugin's entries haven't necessarily been synced into
// payment_methods yet. A plugin choosing a label that collides with an
// existing tender's name would otherwise hard-fail the sync's INSERT at
// every startup (ut-docs#16, ADR-0031's documented residual). The plugin's
// own existing rows never conflict, so reinstall/upgrade stay clean.
func (r *PluginRepo) FindPaymentNameConflicts(ctx context.Context, tx *sql.Tx, pluginID string, names []string) ([]PaymentKeyConflict, error) {
	if len(names) == 0 {
		return nil, nil
	}
	exec := r.executor(tx)
	placeholders := make([]string, len(names))
	pmArgs := make([]any, len(names)+1)
	for i, name := range names {
		placeholders[i] = "?"
		pmArgs[i] = name
	}
	pmArgs[len(names)] = pluginID
	in := strings.Join(placeholders, ",")

	// Batched replacement for what used to be one payment_methods lookup
	// per candidate label (ut-docs#1323, install-time N+1).
	type pmHit struct {
		owner     string
		installed bool
	}
	pmByName := map[string]pmHit{}
	pmRows, err := exec.QueryContext(ctx, `
SELECT pm.name, pm.plugin_id, CASE WHEN p.id IS NULL THEN 0 ELSE 1 END
FROM payment_methods pm
LEFT JOIN plugins p ON p.id = pm.plugin_id
WHERE pm.name IN (`+in+`) AND COALESCE(pm.plugin_id, '') != ?`, pmArgs...)
	if err != nil {
		return nil, pluginObs.wrap("payment_name_conflicts", err)
	}
	for pmRows.Next() {
		var name string
		var owner sql.NullString
		var ownerInstalled int
		if err := pmRows.Scan(&name, &owner, &ownerInstalled); err != nil {
			pmRows.Close()
			return nil, pluginObs.wrap("payment_name_conflicts", err)
		}
		pmByName[name] = pmHit{owner: owner.String, installed: ownerInstalled == 1}
	}
	if err := pmRows.Err(); err != nil {
		pmRows.Close()
		return nil, pluginObs.wrap("payment_name_conflicts", err)
	}
	pmRows.Close()

	// A name with no matching row above (either no payment_methods row at
	// all, or its only row belongs to pluginID itself — excluded by the
	// query's own COALESCE(...) != ? filter) falls through to the
	// plugin_entries check, exactly as the original per-name query did.
	var needEntryCheck []string
	for _, name := range names {
		if _, hit := pmByName[name]; !hit {
			needEntryCheck = append(needEntryCheck, name)
		}
	}
	entryOwnerByName := map[string]string{}
	if len(needEntryCheck) > 0 {
		ph2 := make([]string, len(needEntryCheck))
		args2 := make([]any, len(needEntryCheck)+1)
		for i, name := range needEntryCheck {
			ph2[i] = "?"
			args2[i] = name
		}
		args2[len(needEntryCheck)] = pluginID
		entryRows, err := exec.QueryContext(ctx, `
SELECT label, plugin_id FROM plugin_entries
WHERE type = 'payment' AND label IN (`+strings.Join(ph2, ",")+`) AND plugin_id != ?`, args2...)
		if err != nil {
			return nil, pluginObs.wrap("payment_name_conflicts", err)
		}
		for entryRows.Next() {
			var name, owner string
			if err := entryRows.Scan(&name, &owner); err != nil {
				entryRows.Close()
				return nil, pluginObs.wrap("payment_name_conflicts", err)
			}
			if _, seen := entryOwnerByName[name]; !seen {
				entryOwnerByName[name] = owner
			}
		}
		if err := entryRows.Err(); err != nil {
			entryRows.Close()
			return nil, pluginObs.wrap("payment_name_conflicts", err)
		}
		entryRows.Close()
	}

	// Rebuild strictly in the caller's own name order — callers key off
	// conflicts[0].
	var out []PaymentKeyConflict
	for _, name := range names {
		if hit, ok := pmByName[name]; ok {
			if hit.owner == "" {
				out = append(out, PaymentKeyConflict{Key: name})
			} else {
				out = append(out, PaymentKeyConflict{Key: name, Owner: hit.owner, OwnerInstalled: hit.installed})
			}
			continue
		}
		if owner, ok := entryOwnerByName[name]; ok {
			out = append(out, PaymentKeyConflict{Key: name, Owner: owner, OwnerInstalled: true})
		}
	}
	return out, nil
}

// PageKeyConflict is an install-time type:"page" entry key collision.
type PageKeyConflict struct {
	Key   string
	Owner string // owning plugin id
}

// FindPageKeyConflicts returns, for the candidate type:"page" entry keys of
// pluginID, those already owned by another plugin's type:"page" entry.
// internal/plugins.Manager.MenuPlugins (and the /ext/{key} dispatch it
// backs, internal/pages/external_api.go) is keyed by bare entry key, so an
// unchecked collision silently overwrites one plugin's menu tile/route with
// another's (ut-docs#472). Unlike payment keys, a page entry has no
// standalone table it can outlive — plugin_entries FK CASCADEs when a
// plugin row is deleted — so any row found here belongs to a plugin that
// still exists. The plugin's own existing keys never conflict, so
// reinstall/upgrade stay clean. An entry in the content slot offMenuSlot has
// no menu tile and owns no key. Companion to validatePaymentEntryKeys'
// pattern, deliberately reused for a second entry type rather than
// namespacing MenuPlugins itself, to keep the two conventions consistent.
func (r *PluginRepo) FindPageKeyConflicts(ctx context.Context, tx *sql.Tx, pluginID string, keys []string, offMenuSlot string) ([]PageKeyConflict, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	exec := r.executor(tx)
	placeholders := make([]string, len(keys))
	args := make([]any, len(keys)+2)
	for i, key := range keys {
		placeholders[i] = "?"
		args[i] = key
	}
	args[len(keys)], args[len(keys)+1] = pluginID, offMenuSlot
	// Batched replacement for what used to be one plugin_entries lookup
	// per candidate key (ut-docs#1323, install-time N+1).
	rows, err := exec.QueryContext(ctx, `
SELECT key, plugin_id FROM plugin_entries
WHERE type = 'page' AND key IN (`+strings.Join(placeholders, ",")+`) AND plugin_id != ?
  AND COALESCE(CASE WHEN json_valid(config_json) THEN json_extract(config_json, '$.content_slot') END, '') != ?`, args...)
	if err != nil {
		return nil, pluginObs.wrap("page_key_conflicts", err)
	}
	ownerByKey := map[string]string{}
	for rows.Next() {
		var key, owner string
		if err := rows.Scan(&key, &owner); err != nil {
			rows.Close()
			return nil, pluginObs.wrap("page_key_conflicts", err)
		}
		// Original per-key query used LIMIT 1 with no ORDER BY; first-seen
		// here reproduces that same "pick any one" contract.
		if _, seen := ownerByKey[key]; !seen {
			ownerByKey[key] = owner
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, pluginObs.wrap("page_key_conflicts", err)
	}
	rows.Close()

	// Rebuild strictly in the caller's own key order — callers key off
	// conflicts[0].
	var out []PageKeyConflict
	for _, key := range keys {
		if owner, ok := ownerByKey[key]; ok {
			out = append(out, PageKeyConflict{Key: key, Owner: owner})
		}
	}
	return out, nil
}

// PageRouteConflict is an install-time type:"page" entry route collision —
// the sibling of PageKeyConflict for a second, independent namespace.
type PageRouteConflict struct {
	Route string
	Owner string // owning plugin id
}

// FindPageRouteConflicts returns, for the candidate type:"page" entry routes
// of pluginID, those already owned by another plugin's type:"page" entry.
// internal/pages/plugin_page.go's findPageEntry resolves GET /plugin/… by
// matching route against ListPageEntries' rows and returning the first hit
// (ORDER BY sort_order, plugin_id, key) — an unchecked collision means
// whichever plugin sorts first silently serves every request to that route,
// with the second plugin's page unreachable and no signal to either author
// or the shop owner (ut-docs#499, found reviewing ut-docs#472's sibling
// `key` check). Unlike DocsEntryKey's key exemption, no route is exempt
// here: ADR-0037 has every plugin — docs entries included — declare its own
// route ("/plugin/<its-usual-route>"), so a route collision, docs or not,
// is always a genuine authoring conflict, never the expected shape. An
// empty route entry is not dispatchable via findPageEntry at all (it
// requires e.Route != ""), so it cannot collide and is skipped by the
// caller before this is ever called with it.
func (r *PluginRepo) FindPageRouteConflicts(ctx context.Context, tx *sql.Tx, pluginID string, routes []string) ([]PageRouteConflict, error) {
	if len(routes) == 0 {
		return nil, nil
	}
	exec := r.executor(tx)
	placeholders := make([]string, len(routes))
	args := make([]any, len(routes)+1)
	for i, route := range routes {
		placeholders[i] = "?"
		args[i] = route
	}
	args[len(routes)] = pluginID
	// Batched replacement for what used to be one plugin_entries lookup
	// per candidate route (ut-docs#1323, install-time N+1).
	rows, err := exec.QueryContext(ctx, `
SELECT route, plugin_id FROM plugin_entries
WHERE type = 'page' AND route IN (`+strings.Join(placeholders, ",")+`) AND plugin_id != ?`, args...)
	if err != nil {
		return nil, pluginObs.wrap("page_route_conflicts", err)
	}
	ownerByRoute := map[string]string{}
	for rows.Next() {
		var route, owner string
		if err := rows.Scan(&route, &owner); err != nil {
			rows.Close()
			return nil, pluginObs.wrap("page_route_conflicts", err)
		}
		// Original per-route query used LIMIT 1 with no ORDER BY;
		// first-seen here reproduces that same "pick any one" contract.
		if _, seen := ownerByRoute[route]; !seen {
			ownerByRoute[route] = owner
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, pluginObs.wrap("page_route_conflicts", err)
	}
	rows.Close()

	// Rebuild strictly in the caller's own route order — callers key off
	// conflicts[0].
	var out []PageRouteConflict
	for _, route := range routes {
		if owner, ok := ownerByRoute[route]; ok {
			out = append(out, PageRouteConflict{Route: route, Owner: owner})
		}
	}
	return out, nil
}

// OrphanedPaymentMethod is a plugin-owned payment_methods row whose owning
// plugin no longer exists on this till — a shop-created or built-in tender
// captured before ADR-0031's ownership guard shipped, which migration 021
// only repairs for the three seeded built-ins (cash/card/gift). A row alone
// can't distinguish that capture from a genuine, still-valid plugin method
// whose plugin was simply uninstalled (sales history retains those rows
// deliberately) — this is surfaced as a startup warning, not auto-repaired.
type OrphanedPaymentMethod struct {
	ID       string
	Name     string
	PluginID string
}

// FindOrphanedPaymentMethods returns every payment_methods row stamped with
// a plugin_id that has no corresponding plugins row.
func (r *PluginRepo) FindOrphanedPaymentMethods(ctx context.Context) ([]OrphanedPaymentMethod, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT pm.id, pm.name, pm.plugin_id
FROM payment_methods pm
WHERE pm.plugin_id IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM plugins p WHERE p.id = pm.plugin_id)`)
	if err != nil {
		return nil, pluginObs.wrap("find_orphaned_payment_methods", err)
	}
	defer rows.Close()
	var out []OrphanedPaymentMethod
	for rows.Next() {
		var o OrphanedPaymentMethod
		if err := rows.Scan(&o.ID, &o.Name, &o.PluginID); err != nil {
			return nil, pluginObs.wrap("find_orphaned_payment_methods", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// SuppressedPaymentNameEntry is an active plugin payment entry that could
// not materialize (or rename) into its own payment_methods row because
// another row already holds its label — the sync's name-collision guards
// (SyncPluginPaymentMethods) leave the entry's row alone rather than error,
// so this is how the caller (plugins.Init) turns that silence into a
// startup warning instead of a tender quietly not appearing (ut-docs#16,
// found by the independent review of the first pass at this fix).
type SuppressedPaymentNameEntry struct {
	PluginID   string
	Key        string
	Label      string
	BlockingID string // the payment_methods row already holding Label
}

// FindSuppressedPaymentNameEntries returns every active plugin payment
// entry whose (key, label) hasn't fully landed in payment_methods because a
// DIFFERENT row already owns that label.
func (r *PluginRepo) FindSuppressedPaymentNameEntries(ctx context.Context) ([]SuppressedPaymentNameEntry, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT pe.plugin_id, pe.key, pe.label, blocker.id
FROM plugin_entries pe
JOIN plugins p ON p.id = pe.plugin_id
JOIN payment_methods blocker ON blocker.name = pe.label AND blocker.id != pe.key
WHERE pe.type = 'payment' AND pe.is_active = 1 AND p.is_active = 1
  AND NOT EXISTS (
      SELECT 1 FROM payment_methods pm
      WHERE pm.id = pe.key AND pm.name = pe.label AND pm.plugin_id = pe.plugin_id
  )`)
	if err != nil {
		return nil, pluginObs.wrap("find_suppressed_payment_name_entries", err)
	}
	defer rows.Close()
	var out []SuppressedPaymentNameEntry
	for rows.Next() {
		var s SuppressedPaymentNameEntry
		if err := rows.Scan(&s.PluginID, &s.Key, &s.Label, &s.BlockingID); err != nil {
			return nil, pluginObs.wrap("find_suppressed_payment_name_entries", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// builtinPaymentMethodIDs are the seeded built-in tenders: never owned by a
// plugin, never adoptable (single definition for the SyncPluginPaymentMethods
// invariant and AdoptOwnerlessPaymentMethods, ut-docs#6928).
var builtinPaymentMethodIDs = []string{"cash", "card", "gift", "voucher", "card_external"}

// AdoptOwnerlessPaymentMethods sets payment_methods.plugin_id = pluginID on
// the rows among keys that have no owner and are not built-ins — the
// replica-sync half of ADR-0031's 2026-11 amendment (ut-docs#6928). Runs
// only inside the caller's install tx; a row with ANY owner (the empty
// string included) is never touched. Returns the ids actually adopted.
func (r *PluginRepo) AdoptOwnerlessPaymentMethods(ctx context.Context, tx *sql.Tx, pluginID string, keys []string) ([]string, error) {
	if tx == nil {
		return nil, errors.New("adopt payment methods: a transaction is required")
	}
	if pluginID == "" {
		return nil, errors.New("adopt payment methods: plugin id is required")
	}
	if len(keys) == 0 {
		return nil, nil
	}
	keyPH, keyArgs := inPlaceholders(keys)
	builtinPH, builtinArgs := inPlaceholders(builtinPaymentMethodIDs)
	args := append([]any{pluginID}, keyArgs...)
	args = append(args, builtinArgs...)
	rows, err := tx.QueryContext(ctx, `
UPDATE payment_methods SET plugin_id = ?
WHERE id IN (`+keyPH+`) AND plugin_id IS NULL
  AND id NOT IN (`+builtinPH+`)
RETURNING id`, args...)
	if err != nil {
		return nil, pluginObs.wrap("payment_adopt", err)
	}
	defer rows.Close()
	var adopted []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, pluginObs.wrap("payment_adopt", err)
		}
		adopted = append(adopted, id)
	}
	if err := rows.Err(); err != nil {
		return nil, pluginObs.wrap("payment_adopt", err)
	}
	sort.Strings(adopted)
	return adopted, nil
}

// SyncPluginPaymentMethods derives payment_methods rows from active plugins'
// payment entries: upserts a method per entry (id = entry key) and
// deactivates plugin-backed methods whose plugin is gone or disabled.
// Rows are never deleted — payments history references them.
//
// Ownership guard (ADR-0031): the upsert only updates a conflicting row the
// same plugin already owns. A key colliding with a built-in (plugin_id NULL)
// or another plugin's method leaves the existing row untouched — the entry
// simply doesn't materialize (and install-time validation in
// plugins.PersistManifest rejects such keys with a clear error). Before this
// guard a plugin declaring key "cash" captured the built-in cash tender, and
// the deactivate step below then removed cash from checkout entirely when
// the plugin went away (migration 021 repairs tills hit by that).
//
// Two defenses against payment_methods.name's separate UNIQUE constraint
// (SQLite routes an upsert to whichever clause's target matches the
// constraint actually violated), both needed — an independent review of
// the first found the DO UPDATE branch alone still reachable and boot-
// fatal (ut-docs#16):
//   - The INSERT path carries a second ON CONFLICT(name) DO NOTHING: a
//     LEGACY entry whose label collides with an existing tender's name (an
//     install predating FindPaymentNameConflicts) simply doesn't
//     materialize instead of aborting this whole statement.
//   - The DO UPDATE's own `name` write is guarded by a CASE: a plugin
//     renaming (or swapping labels between) its OWN already-materialized
//     entries — accepted at install time since neither label conflicts
//     with the OTHER plugin's rows — must not itself attempt writing a
//     name another row still holds. Without this, every future startup's
//     sync hard-aborted on the very next run after such a rename.
//
// Both leave the stale name in place rather than erroring — the entry
// simply doesn't relabel until the collision clears, same "silently
// doesn't materialize" treatment id collisions already get.
//
// SQLITE_BUSY under contention (ut-docs#775, investigated): this method's
// three statements are each a single autocommit ExecContext — no explicit
// Tx wraps them, so none hits the SHARED->RESERVED lock-promotion gap
// _txlock=immediate exists to fix (ut-docs#311, internal/db.Open): that gap
// is specific to a DEFERRED transaction that reads then tries to upgrade an
// already-held SHARED lock, which SQLite's deadlock avoidance refuses to
// retry via the busy handler. A fresh autocommit write has no held SHARED
// lock to promote from, so it goes through ordinary lock acquisition, where
// the DSN's busy_timeout(5000) applies in full.
//
// This holds even for a HYPOTHETICAL future Tx-wrap of this method:
// _txlock=immediate is DSN-wide (internal/db.Open's comment: "makes every
// database/sql Begin/BeginTx run BEGIN IMMEDIATE"), so any BeginTx on this
// handle takes the write lock at BEGIN, before any read — there is no held
// SHARED lock left to promote from either way. The gap could only reappear
// via a raw "BEGIN DEFERRED" bypassing sql.DB.Begin — not something
// anything in this codebase does today. The guard that actually holds that
// DSN flag in place is internal/db's
// TestConcurrentWriterWaitsInsteadOfInstantBusy, which fails within ~1ms
// with SQLITE_BUSY if _txlock=immediate is removed.
//
// Verified empirically for the Reload path, not just reasoned:
// TestReload_SurvivesRealisticPublisherContention (this package's caller,
// internal/plugins) races Manager.Reload against an unthrottled publisher
// goroutine on the SAME production-shaped, deliberately-unpinned connection
// pool #770's own test pins to 1 — clean under -race with hundreds of
// concurrent publishes per run, with Reload observably parking in the busy
// handler (waits of up to ~1-2s at a pathological publish rate) rather than
// erroring. No retry wrapper added — there's nothing here for one to catch.
//
// Scope caveat, stated because the obvious stronger claim is NOT supported:
// that contention test does not detect removal of _txlock=immediate, so it
// is evidence about THIS path's behaviour under load, not a regression test
// for the DSN flag. Keep both.
//
// ut-docs#1151 (2026-08-27): the real repeat CI failures (#979 x2, #1151
// x2, all on commits touching nothing near this path) were never directly
// reproduced with a measured elapsed-time-to-SQLITE_BUSY — attempts to force
// it via artificial CPU starvation (this test pinned to a single core
// shared with busy-loop CPU hogs, standing in for a slow shared CI vCPU)
// did not reliably reproduce SQLITE_BUSY on this path at all in that
// exercise. Absent a direct reproduction, the #775 conclusion stands on its
// own already-independently-reviewed evidence (no lock-promotion-gap defect
// on this path; genuine non-error parking up to ~2s observed under massive
// synthetic load) plus the fact that all 4 real failures were SQLITE_BUSY
// specifically, never an unrelated error — consistent with slow-runner
// busy_timeout exhaustion, not with the instant (~1ms) failure the actual
// #311-class defect produces. The contention test now classifies BUSY by
// elapsed time instead of hard-failing on the first one, so it can tolerate
// a genuinely slow exhaustion without masking a fast one — see that test's
// own comments for the full reasoning and for a related, separate flake
// mode (the test's publisher-completion floor, not this statement) found
// but not fixed during this investigation.
func (r *PluginRepo) SyncPluginPaymentMethods(ctx context.Context) error {
	// Standing invariant, re-asserted EVERY run (not just migration 021):
	// the seeded built-ins are never plugin-owned. Damage can re-enter a
	// repaired till after the one-shot migration — e.g. LAN admin sync
	// from a not-yet-upgraded primary — and the hijacking plugin may not
	// even exist locally, so the deactivate step below would otherwise pin
	// the row inactive forever.
	//
	// 'voucher' joined this list with 013_voucher_payment_method.sql
	// (ut-docs#1832 review): it is a seeded built-in exactly like the other
	// three, so the invariant's own wording already covered it. Not
	// reachable damage today — the upsert below cannot take ownership of a
	// plugin_id IS NULL row (its DO UPDATE ... WHERE compares against NULL
	// and never matches), and syncAdminTables gives payment_methods
	// skipCols ["plugin_id"] so the LAN path cannot import one either — but
	// leaving the new built-in out would have made this repair the one
	// place that silently disagreed about what "built-in" means, and a
	// hijacked+deactivated 'voucher' row is precisely the regression that
	// takes tracked voucher redemption back out of the cashier UI.
	builtinPH, builtinArgs := inPlaceholders(builtinPaymentMethodIDs)
	if _, err := r.db.ExecContext(ctx, `
UPDATE payment_methods SET plugin_id = NULL, is_active = 1
WHERE id IN (`+builtinPH+`) AND plugin_id IS NOT NULL`, builtinArgs...); err != nil {
		return fmt.Errorf("sync plugin payment methods (built-in invariant): %w", err)
	}
	if _, err := r.db.ExecContext(ctx, `
INSERT INTO payment_methods (id, name, type, is_active, sort_order, plugin_id)
SELECT pe.key, pe.label,
       COALESCE(CASE WHEN json_valid(pe.config_json) THEN json_extract(pe.config_json, '$.method_type') END, 'card'),
       1, 100 + pe.sort_order, pe.plugin_id
FROM plugin_entries pe
JOIN plugins p ON p.id = pe.plugin_id
WHERE pe.type = 'payment' AND pe.is_active = 1 AND p.is_active = 1
ON CONFLICT(id) DO UPDATE SET
    name = CASE WHEN EXISTS (
        SELECT 1 FROM payment_methods pm2
        WHERE pm2.name = excluded.name AND pm2.id != payment_methods.id
    ) THEN payment_methods.name ELSE excluded.name END,
    is_active = 1
WHERE payment_methods.plugin_id = excluded.plugin_id
ON CONFLICT(name) DO NOTHING`); err != nil {
		return fmt.Errorf("sync plugin payment methods (upsert): %w", err)
	}
	// Ownership-aware: only the OWNING plugin's live entries keep a row
	// active — an unrelated plugin's entry with the same key must not.
	if _, err := r.db.ExecContext(ctx, `
UPDATE payment_methods SET is_active = 0
WHERE plugin_id IS NOT NULL AND NOT EXISTS (
    SELECT 1 FROM plugin_entries pe
    JOIN plugins p ON p.id = pe.plugin_id
    WHERE pe.type = 'payment' AND pe.is_active = 1 AND p.is_active = 1
      AND pe.key = payment_methods.id AND pe.plugin_id = payment_methods.plugin_id
)`); err != nil {
		return fmt.Errorf("sync plugin payment methods (deactivate): %w", err)
	}
	return nil
}

// PageEntryRow is a plugin-provided page (plugin_entries type='page') with
// the installed plugin version so callers can locate its on-disk content.
type PageEntryRow struct {
	PluginID      string
	PluginName    string
	PluginVersion string
	EntryKey      string
	Label         string
	Route         string
	ConfigJSON    string
	// View is the plugin view document this page renders (ADR-0121 §7,
	// ut-docs#3160), unpacked from config_json's "view" key; "" for a
	// static/content page.
	View string
	// UploadMaxMB is the largest file, in MiB, the entry's plugin view's
	// file fields accept (ut-docs#3793), unpacked from config_json's
	// "upload_max_mb"; 0 = the view accepts no uploads.
	UploadMaxMB int
	// Slot is the core content slot this entry's view also fills (ADR-0121
	// §7, ut-docs#3872), unpacked from config_json's "content_slot" key;
	// "" when the entry is a page only.
	Slot string
	// OverlayOnly is config_json's "overlay_only" (ut-docs#7487): the page
	// is reachable only through its opens_view button in the sell-screen
	// overlay. A non-bool or absent value reads as false.
	OverlayOnly bool
	// IconName is plugin_entries.icon_path: the entry's declared icon name
	// (ut-docs#1734); a row from before it may hold a file path instead,
	// so callers check uislot.IsKnownIconName.
	IconName string
}

// rawBoolTrue reports whether a raw JSON value is exactly the boolean true;
// absent, false or any other type reads as false.
func rawBoolTrue(raw json.RawMessage) bool {
	var b bool
	return len(raw) > 0 && json.Unmarshal(raw, &b) == nil && b
}

// pageEntryUploadMaxMB is plugins.MaxUploadMaxMB (validated at install);
// a row outside 1..it reads as 0 — no uploads.
const pageEntryUploadMaxMB = 32

// ListPageEntries returns active page entries from active plugins.
func (r *PluginRepo) ListPageEntries(ctx context.Context) ([]PageEntryRow, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT
    p.id,
    p.name,
    p.version,
    pe.key,
    pe.label,
    COALESCE(pe.route, ''),
    COALESCE(pe.config_json, ''),
    COALESCE(pe.icon_path, '')
FROM plugin_entries pe
JOIN plugins p ON p.id = pe.plugin_id
WHERE pe.type = 'page' AND pe.is_active = 1 AND p.is_active = 1
ORDER BY pe.sort_order, pe.plugin_id, pe.key
`)
	if err != nil {
		return nil, pluginObs.wrap("list_page_entries", err)
	}
	defer rows.Close()
	var res []PageEntryRow
	for rows.Next() {
		var row PageEntryRow
		if err := rows.Scan(&row.PluginID, &row.PluginName, &row.PluginVersion, &row.EntryKey, &row.Label, &row.Route, &row.ConfigJSON, &row.IconName); err != nil {
			return nil, pluginObs.wrap("list_page_entries", err)
		}
		if row.ConfigJSON != "" {
			// A malformed blob just means "no view" (a static page) and
			// no slot.
			var cfg struct {
				View        string          `json:"view"`
				UploadMaxMB json.RawMessage `json:"upload_max_mb"`
				Slot        string          `json:"content_slot"`
				OverlayOnly json.RawMessage `json:"overlay_only"`
			}
			if json.Unmarshal([]byte(row.ConfigJSON), &cfg) == nil {
				row.View = cfg.View
				row.Slot = cfg.Slot
				row.OverlayOnly = rawBoolTrue(cfg.OverlayOnly)
				var mb float64
				if len(cfg.UploadMaxMB) > 0 && json.Unmarshal(cfg.UploadMaxMB, &mb) == nil && mb == math.Trunc(mb) && mb >= 1 && mb <= pageEntryUploadMaxMB {
					row.UploadMaxMB = int(mb)
				}
			}
		}
		res = append(res, row)
	}
	return res, rows.Err()
}

// ButtonEntryRow is a plugin-provided action button (plugin_entries
// type='button'). TargetAction / TriggerEvent name the event the POS publishes
// when the button is pressed.
type ButtonEntryRow struct {
	PluginID      string
	PluginVersion string
	PluginName    string
	EntryKey      string
	// Label is rendered through T at render time (ut-docs#2015,
	// web/ui/partials/plugin_buttons.html): a translator key resolved via
	// the owning plugin's own locales/ overlay (ADR-0010, "any active plugin
	// may also ship locales/*.json to translate its own strings"; the
	// entry-label contract itself is reference/plugin-manifest.md's entries
	// table, `label` row), same convention as a page/export/report entry's
	// label.
	Label         string
	IconPath      string
	ParentPageKey string
	TargetAction  string
	TriggerEvent  string
	SortOrder     int
	ConfigJSON    string
	// OpensView (ADR-0149 §6, ut-docs#3699) is the plugin view the button
	// opens in the sell-screen overlay, unpacked from config_json's
	// "opens_view" key; "" for an event button.
	OpensView string
}

// ListButtonEntries returns active button entries from active plugins.
func (r *PluginRepo) ListButtonEntries(ctx context.Context) ([]ButtonEntryRow, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT
    p.id,
    p.version,
    p.name,
    pe.key,
    pe.label,
    COALESCE(pe.icon_path, ''),
    COALESCE(pe.parent_page_key, ''),
    COALESCE(pe.target_action, ''),
    COALESCE(pe.trigger_event, ''),
    pe.sort_order,
    COALESCE(pe.config_json, '')
FROM plugin_entries pe
JOIN plugins p ON p.id = pe.plugin_id
WHERE pe.type = 'button' AND pe.is_active = 1 AND p.is_active = 1
ORDER BY pe.sort_order, pe.plugin_id, pe.key
`)
	if err != nil {
		return nil, pluginObs.wrap("list_button_entries", err)
	}
	defer rows.Close()
	var res []ButtonEntryRow
	for rows.Next() {
		var row ButtonEntryRow
		if err := rows.Scan(&row.PluginID, &row.PluginVersion, &row.PluginName, &row.EntryKey, &row.Label, &row.IconPath, &row.ParentPageKey, &row.TargetAction, &row.TriggerEvent, &row.SortOrder, &row.ConfigJSON); err != nil {
			return nil, pluginObs.wrap("list_button_entries", err)
		}
		if row.ConfigJSON != "" {
			// A malformed blob just means an event button.
			var cfg struct {
				OpensView string `json:"opens_view"`
			}
			if json.Unmarshal([]byte(row.ConfigJSON), &cfg) == nil {
				row.OpensView = cfg.OpensView
			}
		}
		res = append(res, row)
	}
	return res, rows.Err()
}

// ExportEntryRow is a plugin-provided export/report trigger (plugin_entries
// type='export' or type='report'). The manager-gated /api/data/export
// dispatcher (internal/pages/data_api.go) resolves Key to this row, then
// asks PluginID specifically (EventBus.AskPlugin("export.requested.ask",
// ...) — never a broadcast Ask, which would let a different installed
// plugin answer on this entry's behalf) to produce the export. Entities is
// the entry's own manifest declaration (ManifestEntry.Entities), persisted
// inside config_json exactly like ImportEntryRow.Entities (ut-docs#600,
// mirroring #599's import-side pattern) — it's what lets the dispatcher
// gate a catalog-entity ledger (e.g. "items") on both a declared entity AND
// a permission grant, rather than every export entry silently being asked
// for every ledger it happens to hold read access to.
type ExportEntryRow struct {
	PluginID  string
	Key       string
	Label     string
	SortOrder int
	Entities  []string
}

// ListExportEntries returns active export/report entries from active
// plugins — the Data-management settings page's export dispatcher populates
// its entry picker from this.
func (r *PluginRepo) ListExportEntries(ctx context.Context) ([]ExportEntryRow, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT
    p.id,
    pe.key,
    pe.label,
    pe.sort_order,
    COALESCE(pe.config_json, '')
FROM plugin_entries pe
JOIN plugins p ON p.id = pe.plugin_id
WHERE pe.type IN ('export', 'report') AND pe.is_active = 1 AND p.is_active = 1
  AND p.runtime != 'none' -- a report plugin's entries are definitions, not exports (ADR-0280)
ORDER BY pe.sort_order, pe.plugin_id, pe.key
`)
	if err != nil {
		return nil, pluginObs.wrap("list_export_entries", err)
	}
	defer rows.Close()
	var res []ExportEntryRow
	for rows.Next() {
		var row ExportEntryRow
		var configJSON string
		if err := rows.Scan(&row.PluginID, &row.Key, &row.Label, &row.SortOrder, &configJSON); err != nil {
			return nil, pluginObs.wrap("list_export_entries", err)
		}
		if configJSON != "" {
			// Same unpack shape as ListImportEntries: a malformed
			// config_json (hand-edited DB, legacy row) just yields an empty
			// Entities — the dispatcher then finds no declared entity and
			// omits the ledger rather than this listing failing wholesale.
			var cfg struct {
				Entities []string `json:"entities"`
			}
			if err := json.Unmarshal([]byte(configJSON), &cfg); err == nil {
				row.Entities = cfg.Entities
			}
		}
		res = append(res, row)
	}
	return res, rows.Err()
}

// ImportEntryRow is a plugin-provided import handler (plugin_entries
// type='import'). The manager-gated /api/data/import dispatcher
// (internal/pages/import_dispatch.go, ut-docs#599) resolves Key to this
// row, then asks PluginID specifically (EventBus.AskPlugin(
// "import.requested.ask", ...) — never a broadcast Ask, same rule as
// ExportEntryRow above) to consume the staged upload. Entities/FileFormats
// are the entry's own manifest declarations (ManifestEntry.Entities /
// .FileFormats), persisted inside config_json by
// plugins.PersistManifest/Rollback and unpacked here so callers get typed
// slices rather than raw JSON.
type ImportEntryRow struct {
	PluginID    string
	Key         string
	Label       string
	SortOrder   int
	Entities    []string
	FileFormats []string
	// Source is "api" for an API-source entry (ADR-0161), "file" for a
	// file-rows entry (ADR-0164 §2), "" for a legacy file one.
	Source string
	// FileHeaders are a file-rows entry's claim columns (ADR-0164 §2).
	FileHeaders []string
	// PluginName is the owning plugin's name — the import page lists API
	// importers by it (ut-docs#4431).
	PluginName string
}

// ListImportEntries returns active import entries from active plugins —
// the /api/data/import dispatcher resolves its entry_key against this.
func (r *PluginRepo) ListImportEntries(ctx context.Context) ([]ImportEntryRow, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT
    p.id,
    COALESCE(p.name, ''),
    pe.key,
    pe.label,
    pe.sort_order,
    COALESCE(pe.config_json, '')
FROM plugin_entries pe
JOIN plugins p ON p.id = pe.plugin_id
WHERE pe.type = 'import' AND pe.is_active = 1 AND p.is_active = 1
ORDER BY pe.sort_order, pe.plugin_id, pe.key
`)
	if err != nil {
		return nil, pluginObs.wrap("list_import_entries", err)
	}
	defer rows.Close()
	var res []ImportEntryRow
	for rows.Next() {
		var row ImportEntryRow
		var configJSON string
		if err := rows.Scan(&row.PluginID, &row.PluginName, &row.Key, &row.Label, &row.SortOrder, &configJSON); err != nil {
			return nil, pluginObs.wrap("list_import_entries", err)
		}
		if configJSON != "" {
			// Unpack the persisted declarations; a malformed config_json
			// (hand-edited DB, legacy row) just yields empty slices — the
			// dispatcher then finds no declared entities and 400s cleanly
			// rather than this listing failing wholesale.
			var cfg struct {
				Entities    []string `json:"entities"`
				FileFormats []string `json:"file_formats"`
				Source      string   `json:"source"`
				FileHeaders []string `json:"file_headers"`
			}
			if err := json.Unmarshal([]byte(configJSON), &cfg); err == nil {
				row.Entities = cfg.Entities
				row.FileFormats = cfg.FileFormats
				row.Source = cfg.Source
				row.FileHeaders = cfg.FileHeaders
			}
		}
		res = append(res, row)
	}
	return res, rows.Err()
}

// ReportEntryRow is one report plugin's entry (ADR-0280): ConfigJSON holds
// {"definition": …}, decoded and checked by the reports library every time.
type ReportEntryRow struct {
	PluginID   string
	PluginName string
	Version    string
	Key        string
	ConfigJSON string
}

// ListReportEntries returns the report entries of active, non-revoked
// report plugins (runtime none). Read on every library list, never copied:
// uninstall, disable, rollback and revocation need no hook.
func (r *PluginRepo) ListReportEntries(ctx context.Context) ([]ReportEntryRow, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT p.id, p.name, p.version, pe.key, COALESCE(pe.config_json, '')
FROM plugin_entries pe
JOIN plugins p ON p.id = pe.plugin_id
WHERE pe.type = 'report' AND pe.is_active = 1 AND p.is_active = 1
  AND p.runtime = 'none' AND p.install_state != 'revoked'
ORDER BY p.name, pe.sort_order, pe.key
`)
	if err != nil {
		return nil, pluginObs.wrap("list_report_entries", err)
	}
	defer rows.Close()
	var res []ReportEntryRow
	for rows.Next() {
		var row ReportEntryRow
		if err := rows.Scan(&row.PluginID, &row.PluginName, &row.Version, &row.Key, &row.ConfigJSON); err != nil {
			return nil, pluginObs.wrap("list_report_entries", err)
		}
		res = append(res, row)
	}
	return res, rows.Err()
}

// ThemeRow is a UI theme provided by an installed plugin (plugin_entries
// type='theme'). ConfigJSON carries the theme config, e.g. {"css":"assets/theme.css"}.
type ThemeRow struct {
	PluginID      string
	PluginVersion string
	EntryKey      string
	Label         string
	ConfigJSON    string
}

// ListThemeEntries returns active theme entries from active plugins.
func (r *PluginRepo) ListThemeEntries(ctx context.Context) ([]ThemeRow, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT
    p.id,
    p.version,
    pe.key,
    pe.label,
    COALESCE(pe.config_json, '')
FROM plugin_entries pe
JOIN plugins p ON p.id = pe.plugin_id
WHERE pe.type = 'theme' AND pe.is_active = 1 AND p.is_active = 1
ORDER BY pe.sort_order, pe.plugin_id, pe.key
`)
	if err != nil {
		return nil, pluginObs.wrap("list_theme_entries", err)
	}
	defer rows.Close()
	var res []ThemeRow
	for rows.Next() {
		var row ThemeRow
		if err := rows.Scan(&row.PluginID, &row.PluginVersion, &row.EntryKey, &row.Label, &row.ConfigJSON); err != nil {
			return nil, pluginObs.wrap("list_theme_entries", err)
		}
		res = append(res, row)
	}
	return res, rows.Err()
}

// LayoutEntryRow is one type:"layout" plugin entry (ADR-0088): the
// amendment document over a UI slot lives in ConfigJSON, parsed by
// internal/uislot.ParseAmendmentsJSON. Never read per render — the
// plugin manager loads these once per lifecycle change (Decision I).
type LayoutEntryRow struct {
	PluginID   string
	PluginName string
	EntryKey   string
	ConfigJSON string
}

// ListLayoutEntries returns the active layout entries of active plugins —
// the amendments that actually apply to the till's UI right now.
func (r *PluginRepo) ListLayoutEntries(ctx context.Context) ([]LayoutEntryRow, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT
    p.id,
    p.name,
    pe.key,
    COALESCE(pe.config_json, '')
FROM plugin_entries pe
JOIN plugins p ON p.id = pe.plugin_id
WHERE pe.type = 'layout' AND pe.is_active = 1 AND p.is_active = 1
ORDER BY pe.sort_order, pe.plugin_id, pe.key
`)
	if err != nil {
		return nil, pluginObs.wrap("list_layout_entries", err)
	}
	defer rows.Close()
	var res []LayoutEntryRow
	for rows.Next() {
		var row LayoutEntryRow
		if err := rows.Scan(&row.PluginID, &row.PluginName, &row.EntryKey, &row.ConfigJSON); err != nil {
			return nil, pluginObs.wrap("list_layout_entries", err)
		}
		res = append(res, row)
	}
	return res, rows.Err()
}

// ListLayoutEntriesExcept returns every OTHER installed plugin's layout
// entries, active or not — the install-time conflict check's view
// (ADR-0088 Decision F). Same ownership rule as FindPageKeyConflicts: an
// installed-but-disabled plugin still owns the keys it restructures until
// it is uninstalled, so disabling one never lets a second plugin quietly
// take a key over. The plugin's own rows are excluded so reinstall /
// upgrade never self-conflict.
func (r *PluginRepo) ListLayoutEntriesExcept(ctx context.Context, tx *sql.Tx, pluginID string) ([]LayoutEntryRow, error) {
	exec := r.executor(tx)
	rows, err := exec.QueryContext(ctx, `
SELECT
    pe.plugin_id,
    pe.key,
    COALESCE(pe.config_json, '')
FROM plugin_entries pe
WHERE pe.type = 'layout' AND pe.plugin_id != ?
ORDER BY pe.plugin_id, pe.key
`, pluginID)
	if err != nil {
		return nil, pluginObs.wrap("list_layout_entries_except", err)
	}
	defer rows.Close()
	var res []LayoutEntryRow
	for rows.Next() {
		var row LayoutEntryRow
		if err := rows.Scan(&row.PluginID, &row.EntryKey, &row.ConfigJSON); err != nil {
			return nil, pluginObs.wrap("list_layout_entries_except", err)
		}
		res = append(res, row)
	}
	return res, rows.Err()
}

// HasActivePrinterCapability checks if an active plugin is permitted to use printers.
//
// ut-docs#2226: this used to have a broader, install-state-agnostic sibling,
// HasActivePrinterPermission, kept alive only by its own differential test.
// A repo-wide search (pages, plugin-detail/setup-wizard UI, planned work)
// found no call site — past, present or planned — that wants the grant
// visible while a plugin is mid-upgrade rather than gated on
// install_state='installed'; it was deleted along with the differential
// test, which now asserts only this method's own install_state gate.
func (r *PluginRepo) HasActivePrinterCapability(ctx context.Context) (bool, error) {
	var count int
	err := r.db.QueryRowContext(ctx, `
SELECT COUNT(*)
FROM plugin_permissions pp
JOIN plugins p ON p.id = pp.plugin_id
WHERE pp.permission = 'devices:printer' AND pp.granted = 1 AND p.is_active = 1 AND p.install_state = 'installed'
`).Scan(&count)
	if err != nil {
		return false, pluginObs.wrap("has_printer_capability", err)
	}
	return count > 0, nil
}

// GetPluginVersionAt returns the plugin version active at or before the
// given timestamp — a point-in-time lookup over the `plugins` table's own
// updated_at. No production caller today, but this is a superseded-in-place
// case, not a never-wired one: ut-docs#1323 replaced its one production
// caller (loadReceiptLegalBlocks, on the real tender path) with the batched
// GetPluginVersionsAt just below, called once per sale instead of once per
// receipt-template plugin. Unrelated to the plugin-rollback feature
// (internal/plugins.RollbackManager), which is live in production
// (StoreVersion/Rollback) but tracks version history via on-disk snapshot
// directories, never this table. Kept rather than deleted alongside its
// tests: TestPluginRepoGetPluginVersionAt_SeedForPagesSchema
// (internal/pages/ui_smoke_test.go, ut-docs#625) is a real schema-drift
// regression test that happens to call the singular form, and
// TestGetPluginVersionsAt_SameDayBoundary is explicitly written to mirror
// this method's own same-day-boundary test — deleting the singular cleanly
// means re-pointing ut-docs#625's regression at the batched form first, a
// small follow-up left for a future `internal/data` slice rather than
// bundled into this comment-only one (found while burning down
// ut-docs#1566's `internal/data` baseline entries).
func (r *PluginRepo) GetPluginVersionAt(ctx context.Context, pluginID string, at time.Time) (string, bool, error) {
	query := `
SELECT version
FROM plugins
WHERE id = ? AND updated_at <= ?
ORDER BY updated_at DESC
LIMIT 1
`
	var version string
	err := r.db.QueryRowContext(ctx, query, pluginID, at.UTC().Format(time.RFC3339)).Scan(&version)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, pluginObs.wrap("get_plugin_version_at", err)
	}
	return version, true, nil
}

// GetPluginVersionsAt is GetPluginVersionAt batched over multiple plugin
// ids in one query, instead of one round trip per id (ut-docs#1323 —
// found on the receipt-legal-blocks path, which previously called
// GetPluginVersionAt once per receipt-template plugin on every completed
// sale). A plugin id absent from the result carries no `updated_at <= at`
// row (never existed, or was created after `at`) — same "not found" the
// singular form reports via its bool. Semantics match exactly: for each
// id, the version from the row with the greatest updated_at at or before
// at, picked in Go rather than via a per-id LIMIT 1 (SQLite has no
// portable "top-1 per group" without a window function, and this keeps
// the query itself trivial to read).
func (r *PluginRepo) GetPluginVersionsAt(ctx context.Context, ids []string, at time.Time) (map[string]string, error) {
	if len(ids) == 0 {
		return map[string]string{}, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, 0, len(ids)+1)
	for i, id := range ids {
		placeholders[i] = "?"
		args = append(args, id)
	}
	args = append(args, at.UTC().Format(time.RFC3339))
	rows, err := r.db.QueryContext(ctx, `
SELECT id, version, updated_at
FROM plugins
WHERE id IN (`+strings.Join(placeholders, ",")+`) AND updated_at <= ?
ORDER BY id, updated_at DESC
`, args...)
	if err != nil {
		return nil, pluginObs.wrap("get_plugin_versions_at", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, version, updatedAt string
		if err := rows.Scan(&id, &version, &updatedAt); err != nil {
			return nil, pluginObs.wrap("get_plugin_versions_at", err)
		}
		// ORDER BY id, updated_at DESC: the first row seen for an id is
		// its most-recent-at-or-before-`at` version — later rows for the
		// same id are older and must not overwrite it.
		if _, seen := out[id]; !seen {
			out[id] = version
		}
	}
	return out, rows.Err()
}

type executor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	PrepareContext(ctx context.Context, query string) (*sql.Stmt, error)
}

func (r *PluginRepo) executor(tx *sql.Tx) executor {
	if tx != nil {
		return tx
	}
	return r.db
}

// RevocationNotice is why the marketplace revocation check turned a plugin off (ut-docs#5660).
type RevocationNotice struct {
	Version   string    // the plugins row version, which is the version the check disabled
	Reason    string    // feed text, untrusted; passed through CapRevocationReason
	RevokedAt time.Time // audit created_at; zero when no audit row exists (legacy)
}

// maxRevocationReasonRunes caps the stored/shown feed reason.
const maxRevocationReasonRunes = 200

// CapRevocationReason trims, collapses whitespace and control characters to
// single spaces and caps at 200 runes (199 + "…"). Used on write
// (processRevocation) and again on read, for rows written before the cap.
func CapRevocationReason(s string) string {
	var b strings.Builder
	pendingSpace := false
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			pendingSpace = b.Len() > 0
			continue
		}
		if pendingSpace {
			b.WriteByte(' ')
			pendingSpace = false
		}
		b.WriteRune(r)
	}
	out := b.String()
	if utf8.RuneCountInString(out) <= maxRevocationReasonRunes {
		return out
	}
	return string([]rune(out)[:maxRevocationReasonRunes-1]) + "…"
}

// RevocationNotices returns one notice per plugin whose install_state is
// 'revoked', keyed by plugin id. The audit row used is the latest
// disable_revoked row whose version equals the plugin row's version (the last
// one processed wins). With no matching row the notice still appears, with an
// empty Reason and a zero RevokedAt.
func (r *PluginRepo) RevocationNotices(ctx context.Context) (map[string]RevocationNotice, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT p.id, p.version,
       COALESCE(json_extract(a.data_json, '$.reason'), ''),
       COALESCE(a.created_at, '')
FROM plugins p
LEFT JOIN audit_log a ON a.rowid = (
    SELECT x.rowid FROM audit_log x
    WHERE x.entity_type = 'plugin' AND x.entity_id = p.id
      AND x.action = 'disable_revoked'
      AND json_extract(x.data_json, '$.version') = p.version
    ORDER BY x.created_at DESC, x.rowid DESC LIMIT 1)
WHERE p.install_state = ?
`, PluginStateRevoked)
	if err != nil {
		return nil, pluginObs.wrap("revocation_notices", err)
	}
	defer rows.Close()
	out := map[string]RevocationNotice{}
	for rows.Next() {
		var id, ver, reason, at string
		if err := rows.Scan(&id, &ver, &reason, &at); err != nil {
			return nil, pluginObs.wrap("revocation_notices_scan", err)
		}
		n := RevocationNotice{Version: ver, Reason: CapRevocationReason(reason)}
		if at != "" {
			if ts, perr := time.Parse(time.RFC3339, at); perr == nil {
				n.RevokedAt = ts
			}
		}
		out[id] = n
	}
	if err := rows.Err(); err != nil {
		return nil, pluginObs.wrap("revocation_notices_rows", err)
	}
	return out, nil
}
