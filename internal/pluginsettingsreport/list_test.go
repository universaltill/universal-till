package pluginsettingsreport

import (
	"fmt"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7436 review round 4: the check-in carries every installed plugin
// beside plugin_settings, also one with nothing to report, and says whether
// the list is complete. The cloud removes a till's per-till rows only for a
// plugin a complete list no longer names.
func TestListOf_EveryInstalledPluginAndComplete(t *testing.T) {
	got := ListOf([]data.ManagedPluginRow{
		{ID: "com.example.pay", Version: "1.2.0", IsActive: true, InstallID: "0123456789abcdef0123456789abcdef"},
		{ID: "com.example.off", Version: "0.9.0", IsActive: false, InstallID: "fedcba9876543210fedcba9876543210"},
		{ID: "com.example.pay", Version: "1.2.0", IsActive: true},
		{ID: "", Version: "1.0.0", IsActive: true},
	})
	if !got.Complete {
		t.Fatalf("list not complete: %+v", got)
	}
	want := []ListedPlugin{{ID: "com.example.off", Version: "0.9.0", InstallID: "fedcba9876543210fedcba9876543210"},
		{ID: "com.example.pay", Version: "1.2.0", InstallID: "0123456789abcdef0123456789abcdef"}}
	if fmt.Sprint(got.Plugins) != fmt.Sprint(want) {
		t.Fatalf("plugins %+v, want %+v (sorted, unique, a disabled plugin keeps its rows so it is listed)", got.Plugins, want)
	}
	if empty := ListOf(nil); !empty.Complete || empty.Plugins == nil || len(empty.Plugins) != 0 {
		t.Fatalf("no plugins: %+v, want an empty complete list", empty)
	}
}

func TestListOf_AtTheCapIsNotComplete(t *testing.T) {
	var rows []data.ManagedPluginRow
	for i := 0; i < MaxListed+5; i++ {
		rows = append(rows, data.ManagedPluginRow{ID: fmt.Sprintf("com.example.p%03d", i), Version: "1.0.0", IsActive: true})
	}
	got := ListOf(rows)
	if got.Complete || len(got.Plugins) != MaxListed-1 {
		t.Fatalf("complete %v, %d plugins; want incomplete and %d (below the cloud's cap)", got.Complete, len(got.Plugins), MaxListed-1)
	}
}
