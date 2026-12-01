package data_test

import (
	"context"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/shoptemplate"
)

// ADR-0190 amendment 6 (ut-docs#7429): an Items row is never tucked away
// while the shop uses it. "In use" = at least one row, active or not,
// assigned to an item or not.
func TestItemsUsageRepo_InUse(t *testing.T) {
	ctx := context.Background()
	d := openOptionSetTestDB(t)
	repo := data.NewItemsUsageRepo(d.DB)
	want := func(step string, w data.ItemToolsUsage) {
		t.Helper()
		got, err := repo.InUse(ctx)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if got != w {
			t.Fatalf("%s: InUse = %+v, want %+v", step, got, w)
		}
	}
	want("empty shop", data.ItemToolsUsage{})

	mods := data.NewModifierRepo(d.DB)
	gid, err := mods.CreateGroup(ctx, "grp-1", "Gift wrap", false, 0, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := mods.UpdateGroup(ctx, gid, "Gift wrap", false, 0, 1, 0, false); err != nil {
		t.Fatal(err)
	}
	want("one deactivated, unassigned modifier group", data.ItemToolsUsage{ModifierGroups: true})

	sets := data.NewOptionSetRepo(d.DB)
	name := "Size"
	vals := []data.OptionSetValueInput{{ID: "v-s", Value: "S"}, {ID: "v-m", Value: "M"}}
	if _, err := sets.SaveOptionSet(ctx, data.OptionSetSave{ID: "set-1", Create: true, Name: &name, Values: &vals}); err != nil {
		t.Fatal(err)
	}
	want("plus one option set", data.ItemToolsUsage{ModifierGroups: true, OptionSets: true})

	if err := mods.DeleteGroup(ctx, gid); err != nil {
		t.Fatal(err)
	}
	want("last modifier group deleted", data.ItemToolsUsage{OptionSets: true})

	if ok, err := sets.DeleteOptionSetIfUnused(ctx, "set-1"); err != nil || !ok {
		t.Fatalf("delete option set: ok=%v err=%v", ok, err)
	}
	want("last option set deleted", data.ItemToolsUsage{})
}

// The dark switch is shop-wide (every till of a shop agrees) and is not a
// settings-registry key: the connector can neither see nor write it.
func TestItemsDemotionKeyIsShopWideAndNotARegistryKey(t *testing.T) {
	const key = "shop.items_demotion"
	if shoptemplate.ItemsDemotionKey != key {
		t.Fatalf("ItemsDemotionKey = %q, want %q", shoptemplate.ItemsDemotionKey, key)
	}
	if got := data.SettingScope(key); got != data.SettingShopWide {
		t.Fatalf("SettingScope(%s) = %v, want shop-wide", key, got)
	}
	if _, ok := data.LookupAgentSetting(key); ok {
		t.Errorf("%s must not be an AgentSettings (registry) entry", key)
	}
	if data.RemoteWritableKeys()[key] {
		t.Errorf("%s must not be remote-writable", key)
	}
	if shoptemplate.IsSeedable(key) {
		t.Errorf("%s must not be on the template seed whitelist", key)
	}
}
