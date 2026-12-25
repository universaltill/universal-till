package pages

import (
	"context"
	"fmt"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

func resetTillTooOldRefusals() { tillTooOldRefusals.Clear() }

// A joined till that refused a version as "needs a newer till" does not
// download that same version again on every tick (review 2026-12-24). A new
// version from the main is tried again.
func TestConvergePluginSet_TillTooOldIsNotDownloadedAgain(t *testing.T) {
	t.Cleanup(resetTillTooOldRefusals)
	dp := newMigratedSyncDeps(t, "till-too-old.db")
	stubRecompute(t)
	orig := pluginSyncInstall
	t.Cleanup(func() { pluginSyncInstall = orig })
	var asked []string
	pluginSyncInstall = func(_ context.Context, _ *common.Deps, listing, version string, _ bool, _ []string) (string, error) {
		asked = append(asked, listing+"@"+version)
		return "", fmt.Errorf("install: %w: needs 9.0.0", plugins.ErrTillTooOld)
	}
	rows := []data.PluginSyncRow{followRow}
	for i := 0; i < 3; i++ {
		convergePluginSet(t.Context(), dp, rows)
	}
	if len(asked) != 1 {
		t.Fatalf("downloads = %v, want one", asked)
	}
	newer := followRow
	newer.Version = "9.9.9"
	convergePluginSet(t.Context(), dp, []data.PluginSyncRow{newer})
	if len(asked) != 2 || asked[1] != newer.ListingID+"@9.9.9" {
		t.Fatalf("downloads = %v, want the new version tried once", asked)
	}
}
