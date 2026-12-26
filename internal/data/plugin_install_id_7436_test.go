package data

import (
	"context"
	"testing"
)

// ut-docs#7436 review round 5: an install id is made at install, kept by an
// update and gone with an uninstall; installing again makes a new one.
func TestPluginRepo_InstallIDPerInstall(t *testing.T) {
	ctx := context.Background()
	d := openMigratedDB(t, "till.db")
	repo := NewPluginRepo(d.DB)
	idOf := func() string {
		t.Helper()
		ps, err := repo.ListManagedPlugins(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range ps {
			if p.ID == "com.t.inst" {
				return p.InstallID
			}
		}
		return "<not installed>"
	}
	seedCatalogAndPlugin(t, ctx, repo, "com.t.inst", "1.0.0")
	first := idOf()
	if len(first) != 32 {
		t.Fatalf("install id after install %q, want 32 hex characters", first)
	}
	seedCatalogAndPlugin(t, ctx, repo, "com.t.inst", "1.1.0")
	if got := idOf(); got != first {
		t.Fatalf("an update changed the install id: %q -> %q", first, got)
	}
	if err := repo.DeletePlugin(ctx, nil, "com.t.inst"); err != nil {
		t.Fatal(err)
	}
	seedCatalogAndPlugin(t, ctx, repo, "com.t.inst", "1.1.0")
	if got := idOf(); got == first || len(got) != 32 {
		t.Fatalf("installed again: install id %q (before %q), want a new one", got, first)
	}
}
