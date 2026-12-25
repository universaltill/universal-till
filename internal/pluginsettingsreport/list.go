package pluginsettingsreport

import (
	"context"
	"database/sql"
	"sort"

	"github.com/universaltill/universal-till/internal/data"
)

// MaxListed is the cloud's cap on a till's plugin list (ut-cloud
// claims.MaxPluginsPerTill): a list counts as complete only below it.
const MaxListed = 200

// ListedPlugin is one installed plugin in the check-in's plugin_list.
type ListedPlugin struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	// InstallID is this install's random id (round 5): the cloud takes
	// another id for the same plugin as a reinstall. Omitted while unset.
	InstallID string `json:"install_id,omitempty"`
}

// PluginList is the check-in's plugin_list (ut-docs#7436 review round 4,
// shop-config-v1 4.4): every installed plugin, also one with nothing to
// report and a disabled one (its settings stay on this till), and whether
// it is all of them. The cloud ends this till's per-till rows only for a
// plugin a complete list no longer names, so the list is complete only when
// nothing was left out. Ids, versions and install ids only.
type PluginList struct {
	Complete bool           `json:"complete"`
	Plugins  []ListedPlugin `json:"plugins"`
}

// ListOf builds the list from the installed plugins: sorted by id, unique,
// rows without an id skipped (they cannot hold settings).
func ListOf(rows []data.ManagedPluginRow) PluginList {
	seen := map[string]bool{}
	out := PluginList{Complete: true, Plugins: []ListedPlugin{}}
	for _, r := range rows {
		if r.ID == "" || seen[r.ID] {
			continue
		}
		seen[r.ID] = true
		out.Plugins = append(out.Plugins, ListedPlugin{ID: r.ID, Version: r.Version, InstallID: r.InstallID})
	}
	sort.Slice(out.Plugins, func(i, j int) bool { return out.Plugins[i].ID < out.Plugins[j].ID })
	if len(out.Plugins) >= MaxListed {
		out.Plugins, out.Complete = out.Plugins[:MaxListed-1], false
	}
	return out
}

// List reads the installed plugins from this till's database. An error means
// "omit the key" (the cloud then removes nothing).
func List(ctx context.Context, db *sql.DB) (PluginList, error) {
	rows, err := data.NewPluginRepo(db).ListManagedPlugins(ctx)
	if err != nil {
		return PluginList{}, err
	}
	return ListOf(rows), nil
}
