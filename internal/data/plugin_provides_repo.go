package data

import (
	"context"
	"database/sql"
	"strings"
)

// ADR-0129 §2/§3 (ut-docs#3281): an installed plugin's declared `provides`
// capabilities and `markets` live in plugin_provides / plugin_markets
// (migration 053) — the plugins table stores no manifest JSON. Both are
// written only from an installed, Ed25519-verified manifest (PersistManifest
// and Rollback in internal/plugins), so there is no path from an unverified
// manifest to a lookup here. Uninstall removes them through ON DELETE
// CASCADE on plugins(id).

// ReplacePluginProvides replaces pluginID's persisted `provides` rows with
// capabilities (empty clears them). tx is the install/rollback transaction.
func (r *PluginRepo) ReplacePluginProvides(ctx context.Context, tx *sql.Tx, pluginID string, capabilities []string) error {
	return r.replacePluginValues(ctx, tx, "replace_provides",
		`DELETE FROM plugin_provides WHERE plugin_id = ?`,
		`INSERT INTO plugin_provides (plugin_id, capability) VALUES (?, ?)`,
		pluginID, capabilities)
}

// ReplacePluginMarkets replaces pluginID's persisted `markets` rows (empty
// clears them, which means every market — ADR-0129 §3).
func (r *PluginRepo) ReplacePluginMarkets(ctx context.Context, tx *sql.Tx, pluginID string, markets []string) error {
	return r.replacePluginValues(ctx, tx, "replace_markets",
		`DELETE FROM plugin_markets WHERE plugin_id = ?`,
		`INSERT INTO plugin_markets (plugin_id, market) VALUES (?, ?)`,
		pluginID, markets)
}

func (r *PluginRepo) replacePluginValues(ctx context.Context, tx *sql.Tx, op, deleteSQL, insertSQL, pluginID string, values []string) error {
	exec := r.executor(tx)
	if _, err := exec.ExecContext(ctx, deleteSQL, pluginID); err != nil {
		return pluginObs.wrap(op, err)
	}
	for _, v := range values {
		if _, err := exec.ExecContext(ctx, insertSQL, pluginID, v); err != nil {
			return pluginObs.wrap(op, err)
		}
	}
	return nil
}

// providerQuery builds the one "who provides capability" statement behind
// PluginsProviding, ProvidersForMarket and CapabilityProviderOwner: the
// declared providers (plugin_provides rows) and, when legacyIDs is not
// empty, the ADR-0129 §5.4 shim arm — those installed ids with NO persisted
// provides row (plugin_provides_legacy.go). legacyIDs come from the fixed
// map, never from input; every value is bound, none is written into the
// text.
type providerQuery struct {
	columns    string // "p.id" or "p.id, COALESCE(p.name, p.id)"
	capability string
	activeOnly bool
	excludeID  string // "" = nobody excluded
	byMarket   bool
	market     string
	legacyIDs  []string
	first      bool // LIMIT 1
}

func (q providerQuery) build() (string, []any) {
	var sb strings.Builder
	var args []any
	filters := func() {
		sb.WriteString("  AND (? = 0 OR p.is_active = 1)\n")
		args = append(args, q.activeOnly)
		if q.excludeID != "" {
			sb.WriteString("  AND p.id <> ?\n")
			args = append(args, q.excludeID)
		}
	}
	sb.WriteString("\nSELECT " + q.columns + "\nFROM plugins p\nJOIN plugin_provides pp ON pp.plugin_id = p.id\nWHERE pp.capability = ?\n")
	args = append(args, q.capability)
	filters()
	if q.byMarket {
		sb.WriteString(`  AND (NOT EXISTS (SELECT 1 FROM plugin_markets m WHERE m.plugin_id = p.id)
       OR EXISTS (SELECT 1 FROM plugin_markets m WHERE m.plugin_id = p.id AND m.market = ?))
`)
		args = append(args, q.market)
	}
	if len(q.legacyIDs) > 0 {
		sb.WriteString("UNION\nSELECT " + q.columns + "\nFROM plugins p\nWHERE p.id IN (" +
			strings.TrimSuffix(strings.Repeat("?,", len(q.legacyIDs)), ",") + ")\n")
		for _, id := range q.legacyIDs {
			args = append(args, id)
		}
		filters()
		sb.WriteString("  AND NOT EXISTS (SELECT 1 FROM plugin_provides pp WHERE pp.plugin_id = p.id)\n")
	}
	sb.WriteString("ORDER BY 1\n")
	if q.first {
		sb.WriteString("LIMIT 1\n")
	}
	return sb.String(), args
}

// PluginsProviding returns the IDs of installed plugins that provide
// capability, sorted by ID: those whose manifest declares it, plus a
// pre-field first-party plugin read through the legacy shim (ADR-0129
// §5.4). activeOnly=false includes disabled plugins: fiscal.register reads
// the installed provider so a disabled plugin's register rows (legal
// records) still sync, while fiscal.device and ai read only the active one
// (ADR-0129 §2). Choosing among several is the caller's policy, never this
// method's. `layout.shop_type:*` is ignored: nobody provides it (ADR-0190).
func (r *PluginRepo) PluginsProviding(ctx context.Context, capability string, activeOnly bool) ([]string, error) {
	if strings.HasPrefix(capability, layoutShopTypePrefix) {
		return nil, nil
	}
	query, args := providerQuery{columns: "p.id", capability: capability, activeOnly: activeOnly,
		legacyIDs: legacyIDs(capability)}.build()
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, pluginObs.wrap("plugins_providing", err)
	}
	return scanStrings(rows, "plugins_providing")
}

// ProvidersForMarket is PluginsProviding narrowed to market: a provider
// counts when its persisted `markets` list market or it has none, which
// means every market (ADR-0129 §3). market is compared exactly as given —
// no upper-casing, no trimming; the caller decides normalisation. One
// query. `layout.shop_type:*` is ignored as in PluginsProviding.
func (r *PluginRepo) ProvidersForMarket(ctx context.Context, capability string, activeOnly bool, market string) ([]string, error) {
	if strings.HasPrefix(capability, layoutShopTypePrefix) {
		return nil, nil
	}
	query, args := providerQuery{columns: "p.id", capability: capability, activeOnly: activeOnly,
		byMarket: true, market: market, legacyIDs: legacyIDsForMarket(capability, market)}.build()
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, pluginObs.wrap("providers_for_market", err)
	}
	return scanStrings(rows, "providers_for_market")
}

// ListPluginProvides returns pluginID's persisted capabilities, sorted —
// what the enable handler checks when only the DB rows exist.
func (r *PluginRepo) ListPluginProvides(ctx context.Context, pluginID string) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT capability FROM plugin_provides WHERE plugin_id = ? ORDER BY capability`, pluginID)
	if err != nil {
		return nil, pluginObs.wrap("list_provides", err)
	}
	return scanStrings(rows, "list_provides")
}

// CapabilityProviderOwner returns an INSTALLED plugin other than
// excludePluginID, active or disabled, that declares capability or is read
// as providing it through the legacy shim (ADR-0129 §5.4) — the
// ownership query behind ADR-0129 §2's `fiscal.*` exclusivity (at most one
// installed provider each). tx is the install/rollback transaction, nil
// from the enable handler. found=false means no other plugin provides it.
// A DB error is returned for the caller to fail CLOSED on.
func (r *PluginRepo) CapabilityProviderOwner(ctx context.Context, tx *sql.Tx, capability, excludePluginID string) (id, name string, found bool, err error) {
	query, args := providerQuery{columns: "p.id, COALESCE(p.name, p.id)", capability: capability,
		excludeID: excludePluginID, legacyIDs: legacyIDs(capability), first: true}.build()
	err = r.executor(tx).QueryRowContext(ctx, query, args...).Scan(&id, &name)
	if err == sql.ErrNoRows {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, pluginObs.wrap("capability_provider_owner", err)
	}
	return id, name, true, nil
}

// HasActiveEntryTypeForMarket reports whether an active plugin with an
// active entry of canonical type entryType is meant for market (ISO 3166-1
// alpha-2, matched upper-cased): its persisted `markets` list it, or it has
// none, which means every market (ADR-0129 §3). The setup wizard asks this
// offline, when there is no catalog listing id to look up, before offering
// a fiscal plugin the till may already have — sideloaded, restored with a
// DB, or a wizard re-run after a reset (ut-docs#3211). Neutral by design: a
// type and a market, never a plugin id or a country list (#2848).
//
// It relies on the plugin owning an active entry of that ADR-0002 type
// (ut-plugin-tax-de declares a `tax` entry); a fiscal plugin with only
// other entry types is invisible here. install_state is deliberately not
// filtered: a 'broken' active plugin still counts as present — a second
// install would collide with ADR-0129's fiscal exclusivity, and the broken
// one is surfaced (and tax fails closed) elsewhere.
func (r *PluginRepo) HasActiveEntryTypeForMarket(ctx context.Context, entryType, market string) (bool, error) {
	var found bool
	err := r.db.QueryRowContext(ctx, `
SELECT EXISTS (
  SELECT 1
  FROM plugins p
  JOIN plugin_entries pe ON pe.plugin_id = p.id
  WHERE pe.type = ? AND pe.is_active = 1 AND p.is_active = 1
    AND (NOT EXISTS (SELECT 1 FROM plugin_markets m WHERE m.plugin_id = p.id)
         OR EXISTS (SELECT 1 FROM plugin_markets m WHERE m.plugin_id = p.id AND m.market = ?))
)
`, entryType, strings.ToUpper(strings.TrimSpace(market))).Scan(&found)
	if err != nil {
		return false, pluginObs.wrap("has_active_entry_type_for_market", err)
	}
	return found, nil
}

func scanStrings(rows *sql.Rows, op string) ([]string, error) {
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, pluginObs.wrap(op, err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, pluginObs.wrap(op, err)
	}
	return out, nil
}
