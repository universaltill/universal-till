package plugins

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/universaltill/universal-till/reportspec"
)

// Declarative report plugins (ADR-0280 §3.4, ut-docs#7947): a plugin of
// canonical type "report" with runtime "none" is data, never code. It has
// no executable, no permissions, hooks, settings, schedules, tables, hosts or
// cloud fields, and 1 to maxReportEntries entries, each of type "report"
// whose config holds exactly one reportspec definition (the template-file
// shape) with the entry's key as its id. The reports library reads those
// entries from plugin_entries; nothing in such a plugin ever runs.
//
// A code plugin of type "report" (runtime wasm, ADR-0121: reports panels and
// views) is unchanged; it, like every other plugin, may keep plain report
// entries (the export picker's) but never one carrying a definition.

const maxReportEntries = 20

// ErrReportNeedsPlan refuses a report plugin below Local Plus (ADR-0280).
var ErrReportNeedsPlan = errors.New("report plugins need the Local Plus plan or above")

// ReportNeedsPlanMsgID is the translated message for ErrReportNeedsPlan.
const ReportNeedsPlanMsgID = "plugins.install.error.needs_plan"

// ReportPlanFloor is the lowest plan that may install a report plugin.
const ReportPlanFloor = "local_plus"

// IsDeclarativeReport reports whether m is a declarative report plugin.
func (m *Manifest) IsDeclarativeReport() bool {
	return m != nil && m.CanonicalType == reportspec.PluginEntryType && m.Runtime == "none"
}

func validateReportManifest(m *Manifest) error {
	if !m.IsDeclarativeReport() {
		for _, e := range m.Entries {
			if e.Type == reportspec.PluginEntryType {
				if _, ok := e.Config[reportspec.PluginConfigKey]; ok {
					return fmt.Errorf("manifest entry %q: a report definition belongs only in a plugin of type report", e.Key)
				}
			}
		}
		return nil
	}
	if m.Entrypoint != "" || m.Executable != "" {
		return errors.New("report plugin: runtime none carries no entrypoint or executable")
	}
	for name, set := range map[string]bool{
		"permissions": len(m.Permissions) > 0, "provider_permissions": len(m.ProviderPermissions) > 0,
		"hooks": len(m.Hooks) > 0, "settings": len(m.Settings) > 0, "settings_tabs": len(m.SettingsTabs) > 0,
		"settings_tests": len(m.SettingsTests) > 0, "settings_setup": m.SettingsSetup != nil,
		"migrate_settings": len(m.MigrateSettings) > 0, "schedules": len(m.Schedules) > 0, "db": m.DB != nil,
		"hosts": len(m.Hosts) > 0 && !(len(m.Hosts) == 1 && m.Hosts[0] == "till"), "link_hosts": len(m.LinkHosts) > 0, "connect": len(m.Connect) > 0,
		"cloud_records": len(m.CloudRecords) > 0, "channel": m.Channel != nil, "channel_contract": m.ChannelContract != 0,
		"records_forward": m.RecordsForward != nil, "provides": len(m.Provides) > 0, "views_used": len(m.ViewsUsed) > 0,
		"wasm_abi": m.WasmABI != 0, "limits": m.Limits != nil,
	} {
		if set {
			return fmt.Errorf("report plugin: %s must be empty", name)
		}
	}
	if n := len(m.Entries); n < 1 || n > maxReportEntries {
		return fmt.Errorf("report plugin: 1 to %d entries", maxReportEntries)
	}
	seen := map[string]bool{}
	for _, e := range m.Entries {
		if e.Type != reportspec.PluginEntryType {
			return fmt.Errorf("report plugin: entry %q must be of type report", e.Key)
		}
		if seen[e.Key] {
			return fmt.Errorf("report plugin: entry %q repeated", e.Key)
		}
		seen[e.Key] = true
		raw, err := json.Marshal(e.Config)
		if err != nil {
			return fmt.Errorf("report plugin: entry %q: %w", e.Key, err)
		}
		if _, err := reportspec.EntryDefinition(e.Key, raw); err != nil && !errors.Is(err, reportspec.ErrNeedsNewerCatalogue) {
			return fmt.Errorf("report plugin: entry %q: %w", e.Key, err)
		}
	}
	return nil
}
