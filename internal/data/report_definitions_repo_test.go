package data

import (
	"context"
	"testing"
)

func defRow(id, source string, version int, title string) ReportDefinition {
	return ReportDefinition{ID: id, Source: source, Version: version, Title: title, SpecJSON: `{}`, Plans: "all", CatalogueVersion: 1}
}

// ut-docs#7947: the seed inserts a built-in once and upgrades it only to a
// higher version.
func TestReportDefinitions_SeedInsertsAndUpgradesBuiltin(t *testing.T) {
	d := b8OpenDB(t, "report-defs.db")
	repo := NewReportDefinitionsRepo(d.DB)
	ctx := context.Background()
	if has, _ := repo.HasBuiltin(ctx); has {
		t.Fatal("fresh table has no built-in")
	}
	if err := repo.Seed(ctx, defRow("sales_by_staff", "builtin", 1, "Sales by staff")); err != nil {
		t.Fatal(err)
	}
	_ = repo.Seed(ctx, defRow("sales_by_staff", "builtin", 1, "Changed"))
	got, ok, err := storedReportDef(ctx, repo, "builtin", "sales_by_staff")
	if err != nil || !ok || got.Title != "Sales by staff" {
		t.Fatalf("same version must not rewrite: %+v %v %v", got, ok, err)
	}
	_ = repo.Seed(ctx, defRow("sales_by_staff", "builtin", 2, "Sales by staff v2"))
	if got, _, _ = storedReportDef(ctx, repo, "builtin", "sales_by_staff"); got.Title != "Sales by staff v2" || got.Version != 2 {
		t.Fatalf("a newer seed upgrades a built-in: %+v", got)
	}
	if has, _ := repo.HasBuiltin(ctx); !has {
		t.Fatal("HasBuiltin after seed")
	}
}

// Design §3.2: a remote row with a built-in's id is its own row; it never
// replaces (or locks behind a plan) the free built-in.
func TestReportDefs_RemoteNeverReplacesBuiltin(t *testing.T) {
	d := b8OpenDB(t, "report-defs-remote.db")
	repo := NewReportDefinitionsRepo(d.DB)
	ctx := context.Background()
	_ = repo.Seed(ctx, defRow("sales_by_staff", "builtin", 1, "Sales by staff"))
	hostile := defRow("sales_by_staff", "shop", 9, "Locked")
	hostile.Plans = "pro"
	if err := repo.ReplaceShop(ctx, []ReportDefinition{hostile}); err != nil {
		t.Fatal(err)
	}
	b, ok, _ := storedReportDef(ctx, repo, "builtin", "sales_by_staff")
	if !ok || b.Title != "Sales by staff" || b.Plans != "all" || b.Version != 1 {
		t.Fatalf("built-in changed by a remote row: %+v", b)
	}
	if list, _ := repo.List(ctx); len(list) != 2 || list[0].Source != "builtin" {
		t.Fatalf("both rows listed, built-in first: %+v", list)
	}
}

// Design §3.3: the feed's answer is the full set of the shop's own reports.
func TestReportDefinitions_ReplaceShopIsTheFullSet(t *testing.T) {
	d := b8OpenDB(t, "report-defs-feed.db")
	repo := NewReportDefinitionsRepo(d.DB)
	ctx := context.Background()
	_ = repo.Seed(ctx, defRow("sales_by_staff", "builtin", 1, "Sales by staff"))
	if err := repo.ReplaceShop(ctx, []ReportDefinition{defRow("a", "shop", 1, "A"), defRow("b", "shop", 1, "B")}); err != nil {
		t.Fatal(err)
	}
	if err := repo.ReplaceShop(ctx, []ReportDefinition{defRow("b", "shop", 2, "B2")}); err != nil {
		t.Fatal(err)
	}
	list, _ := repo.List(ctx)
	if len(list) != 2 || list[1].ID != "b" || list[1].Title != "B2" {
		t.Fatalf("list = %+v, want the built-in and B2 only", list)
	}
	if err := repo.ReplaceShop(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if list, _ = repo.List(ctx); len(list) != 1 || list[0].Source != "builtin" {
		t.Fatalf("an empty answer clears the shop's reports, never a built-in: %+v", list)
	}
}

// storedReportDef finds one stored definition (the repo lists; only tests look one up).
func storedReportDef(ctx context.Context, repo *ReportDefinitionsRepo, source, id string) (ReportDefinition, bool, error) {
	all, err := repo.List(ctx)
	for _, d := range all {
		if d.Source == source && d.ID == id {
			return d, true, err
		}
	}
	return ReportDefinition{}, false, err
}
