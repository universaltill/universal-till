package pages

import (
	"context"
	"encoding/json"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// A setting core writes is not the manager's to type (owner 2026-12-22). The
// one such setting today is a payment plugin's credential source: its payment
// entry names it in config connect.source_setting, and core sets it when a
// manager connects or disconnects the provider (providerConnectBackend).
// The plugin settings page neither draws it nor saves it; nothing here names
// a provider or a plugin.

// coreOwnedSettingKeys returns the setting keys of pluginID that core writes:
// from its active payment entries and, so a switched-off plugin reads the
// same, from its installed manifest (nil = unreadable, entries only).
func coreOwnedSettingKeys(ctx context.Context, d *common.Deps, pluginID string, manifest *plugins.Manifest) map[string]bool {
	owned := map[string]bool{}
	if d != nil && d.Db != nil {
		if entries, err := data.NewPluginRepo(d.Db).ListPaymentEntries(ctx); err == nil {
			for _, e := range entries {
				if e.PluginID != pluginID {
					continue
				}
				if k := declaredSourceSetting(e.ConfigJSON); k != "" {
					owned[k] = true
				}
			}
		}
	}
	if manifest != nil {
		for _, e := range manifest.Entries {
			if e.Type != "payment" || len(e.Config) == 0 {
				continue
			}
			raw, err := json.Marshal(e.Config)
			if err != nil {
				continue
			}
			if k := declaredSourceSetting(string(raw)); k != "" {
				owned[k] = true
			}
		}
	}
	return owned
}

// withoutCoreOwnedSettings drops the rows core writes, so the form never
// draws them and a save never validates or writes them (a hand-made post of
// such a key is ignored like any key the form does not have).
func withoutCoreOwnedSettings(ctx context.Context, d *common.Deps, pluginID string, manifest *plugins.Manifest, rows []data.PluginSettingRow) []data.PluginSettingRow {
	owned := coreOwnedSettingKeys(ctx, d, pluginID, manifest)
	if len(owned) == 0 {
		return rows
	}
	kept := make([]data.PluginSettingRow, 0, len(rows))
	for _, r := range rows {
		if !owned[r.Key] {
			kept = append(kept, r)
		}
	}
	return kept
}
