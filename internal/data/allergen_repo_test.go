package data

import (
	"context"
	"errors"
	"testing"

	"github.com/universaltill/universal-till/internal/allergens"
	"github.com/universaltill/universal-till/internal/catalogtypes"
	"github.com/universaltill/universal-till/internal/db"
)

func decl(t *testing.T, contains ...string) *allergens.Declaration {
	t.Helper()
	d, err := allergens.New(contains, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func seedAllergenShop(t *testing.T, d *db.DB) {
	t.Helper()
	mustExec(t, d, `INSERT INTO items (id, sku, name, base_price) VALUES ('itm', 'CAKE', 'Cake', 500)`)
	mustExec(t, d, `INSERT INTO item_variants (id, item_id, sku, name, price) VALUES ('var', 'itm', 'CAKE-L', 'Large', 700)`)
	mustExec(t, d, `INSERT INTO item_modifier_groups (id, name) VALUES ('grp', 'Milk')`)
	mustExec(t, d, `INSERT INTO item_modifier_options (id, group_id, name) VALUES ('opt', 'grp', 'Oat')`)
}

var allergenRecords = map[string]string{AllergenItem: "itm", AllergenVariant: "var", AllergenOption: "opt"}

func storedDecl(t *testing.T, d *db.DB, kind, id string) *allergens.Declaration {
	t.Helper()
	got, found, err := NewAllergenRepo(d.DB).Get(context.Background(), kind, id)
	if err != nil || !found {
		t.Fatalf("Get(%s, %s): found=%v err=%v", kind, id, found, err)
	}
	return got
}

func declare(t *testing.T, d *db.DB, kind, id string, next *allergens.Declaration) {
	t.Helper()
	conflict, err := NewAllergenRepo(d.DB).Set(context.Background(), kind, id, storedDecl(t, d, kind, id), next)
	if err != nil || conflict {
		t.Fatalf("Set(%s): conflict=%v err=%v", kind, conflict, err)
	}
}

// Every record starts undeclared and keeps the three states apart.
func TestAllergenThreeStatesPerRecord(t *testing.T) {
	d := openMigratedDB(t, "till.db")
	seedAllergenShop(t, d)
	for kind, id := range allergenRecords {
		if got := storedDecl(t, d, kind, id); got != nil {
			t.Fatalf("%s starts as %+v, want not declared", kind, got)
		}
		for _, next := range []*allergens.Declaration{decl(t), decl(t, "milk"), nil} {
			declare(t, d, kind, id, next)
			if got := storedDecl(t, d, kind, id); !got.Equal(next) {
				t.Errorf("%s: stored %q, want %q", kind, got.Encode(), next.Encode())
			}
		}
	}
}

func TestAllergenConflictFallsBackToNotDeclared(t *testing.T) {
	d := openMigratedDB(t, "till.db")
	seedAllergenShop(t, d)
	declare(t, d, AllergenItem, "itm", decl(t, "milk"))
	conflict, err := NewAllergenRepo(d.DB).Set(context.Background(), AllergenItem, "itm", nil, decl(t))
	if err != nil || !conflict {
		t.Fatalf("conflict=%v err=%v, want a conflict", conflict, err)
	}
	if got := storedDecl(t, d, AllergenItem, "itm"); got != nil {
		t.Fatalf("after a conflict: %q, want not declared", got.Encode())
	}
}

// A damaged stored value is not declared, never "none".
func TestAllergenDamagedValueIsNotDeclared(t *testing.T) {
	d := openMigratedDB(t, "till.db")
	seedAllergenShop(t, d)
	mustExec(t, d, `UPDATE items SET allergen_declaration = '{"allergens":' WHERE id = 'itm'`)
	if got := storedDecl(t, d, AllergenItem, "itm"); got != nil {
		t.Fatalf("damaged value reads %q", got.Encode())
	}
	all, err := NewAllergenRepo(d.DB).All(context.Background(), AllergenItem)
	if err != nil || len(all) != 0 {
		t.Fatalf("All = %v, %v", all, err)
	}
}

// Ordinary edits (and an old my. or an old replica till, whose saves do not
// name the field) never touch a declaration.
func TestAllergenKeptByOrdinaryEdits(t *testing.T) {
	ctx := context.Background()
	d := openMigratedDB(t, "till.db")
	seedAllergenShop(t, d)
	for kind, id := range allergenRecords {
		declare(t, d, kind, id, decl(t, "milk"))
	}
	name, price := "Cheese cake", int64(650)
	if _, err := NewCatalogRepo(d.DB).SaveItem(ctx, ItemPatch{ID: "itm", Name: &name, PriceMinor: &price}); err != nil {
		t.Fatal(err)
	}
	if _, err := NewCatalogRepo(d.DB).SaveVariant(ctx, VariantSave{ItemID: "itm", ID: "var", PriceMinor: &price}); err != nil {
		t.Fatal(err)
	}
	opts := []ModifierOption{{ID: "opt", Name: "Oat milk", IsActive: true}, {ID: "opt2", Name: "Soy", IsActive: true}}
	if _, err := NewModifierRepo(d.DB).SaveGroup(ctx, ModifierGroupSave{ID: "grp", Options: &opts}); err != nil {
		t.Fatal(err)
	}
	for kind, id := range allergenRecords {
		if got := storedDecl(t, d, kind, id); !got.Equal(decl(t, "milk")) {
			t.Errorf("%s: %q after an ordinary edit", kind, got.Encode())
		}
	}
	if got := storedDecl(t, d, AllergenOption, "opt2"); got != nil {
		t.Errorf("a new option starts as %q", got.Encode())
	}
}

// A new variant never inherits the item's "none": it starts not declared.
func TestAllergenNewVariantIsNotDeclared(t *testing.T) {
	ctx := context.Background()
	d := openMigratedDB(t, "till.db")
	seedAllergenShop(t, d)
	declare(t, d, AllergenItem, "itm", decl(t))
	name, price := "Small", int64(300)
	if _, err := NewCatalogRepo(d.DB).SaveVariant(ctx, VariantSave{ItemID: "itm", ID: "var2", Create: true, Name: &name, PriceMinor: &price}); err != nil {
		t.Fatal(err)
	}
	if got := storedDecl(t, d, AllergenVariant, "var2"); got != nil {
		t.Fatalf("new variant starts as %q", got.Encode())
	}
}

// An import, a catalogue sync or the cloud pull that changes what a record IS
// (its name or description) may make it another product: the declaration
// made for the old one is stale. A price change leaves it.
func TestAllergenClearedWhenAnImportRenames(t *testing.T) {
	ctx := context.Background()
	none := decl(t)
	setup := func(t *testing.T) (*db.DB, *CatalogRepo) {
		d := openMigratedDB(t, "till.db")
		seedAllergenShop(t, d)
		for kind, id := range allergenRecords {
			declare(t, d, kind, id, none)
		}
		return d, NewCatalogRepo(d.DB)
	}
	update := func(t *testing.T, d *db.DB, cat *CatalogRepo, change func(*catalogtypes.ItemInput)) {
		t.Helper()
		tx, err := d.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		it, _, err := cat.GetItemTx(ctx, tx, "itm")
		if err != nil {
			t.Fatal(err)
		}
		change(&it)
		if err := cat.UpdateItemTx(ctx, tx, it); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("price only keeps", func(t *testing.T) {
		d, cat := setup(t)
		update(t, d, cat, func(it *catalogtypes.ItemInput) { it.BasePrice = 999 })
		if got := storedDecl(t, d, AllergenItem, "itm"); !got.Equal(none) {
			t.Fatalf("got %q", got.Encode())
		}
	})
	t.Run("rename clears", func(t *testing.T) {
		d, cat := setup(t)
		update(t, d, cat, func(it *catalogtypes.ItemInput) { it.Name = "Almond cake" })
		if got := storedDecl(t, d, AllergenItem, "itm"); got != nil {
			t.Fatalf("got %q, want not declared", got.Encode())
		}
	})
	t.Run("description clears", func(t *testing.T) {
		d, cat := setup(t)
		update(t, d, cat, func(it *catalogtypes.ItemInput) { it.Description = "with nuts" })
		if got := storedDecl(t, d, AllergenItem, "itm"); got != nil {
			t.Fatalf("got %q, want not declared", got.Encode())
		}
	})
	t.Run("pull renames item, variant and option", func(t *testing.T) {
		d, cat := setup(t)
		tx, err := d.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		name := "Other"
		if _, err := cat.SaveItemTx(ctx, tx, ItemPatch{ID: "itm", Name: &name}); err != nil {
			t.Fatal(err)
		}
		if _, err := cat.SaveVariantTx(ctx, tx, VariantSave{ItemID: "itm", ID: "var", Name: &name}); err != nil {
			t.Fatal(err)
		}
		opts := []ModifierOption{{ID: "opt", Name: "Almond", IsActive: true}}
		if _, err := NewModifierRepo(d.DB).SaveGroupTx(ctx, tx, ModifierGroupSave{ID: "grp", Options: &opts}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		for kind, id := range allergenRecords {
			if got := storedDecl(t, d, kind, id); got != nil {
				t.Errorf("%s: %q, want not declared", kind, got.Encode())
			}
		}
	})
}

// save_item from my.: the edit carries what the person saw.
func TestAllergenDirectiveEdit(t *testing.T) {
	ctx := context.Background()
	d := openMigratedDB(t, "till.db")
	seedAllergenShop(t, d)
	cat := NewCatalogRepo(d.DB)
	edit := func(seen, next *allergens.Declaration) ItemSaveResult {
		t.Helper()
		res, err := cat.SaveItem(ctx, ItemPatch{ID: "itm", Allergens: &AllergenEdit{Seen: seen, Next: next}})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := edit(nil, decl(t, "milk")); res.AllergenConflict || !storedDecl(t, d, AllergenItem, "itm").Equal(decl(t, "milk")) {
		t.Fatalf("first edit: %+v", res)
	}
	// Re-served after a lost result post: same state, no conflict.
	if res := edit(nil, decl(t, "milk")); res.AllergenConflict || !storedDecl(t, d, AllergenItem, "itm").Equal(decl(t, "milk")) {
		t.Fatalf("replay: %+v", res)
	}
	// my. still showed "not declared"; the till has a list since.
	if res := edit(nil, decl(t)); !res.AllergenConflict || storedDecl(t, d, AllergenItem, "itm") != nil {
		t.Fatalf("conflict: %+v, stored %q", res, storedDecl(t, d, AllergenItem, "itm").Encode())
	}
}

// LAN: a replica mirrors all three records; a bundle from a main till that
// does not know the field keeps the replica's value; a replica that does not
// know the field drops it and never invents one.
func TestAllergenLANSync(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")
	seedAllergenShop(t, primary)
	want := map[string]*allergens.Declaration{AllergenItem: decl(t, "milk"), AllergenVariant: decl(t), AllergenOption: nil}
	for kind, v := range want {
		declare(t, primary, kind, allergenRecords[kind], v)
	}
	apply := func(edit func(AdminBundle)) {
		t.Helper()
		b, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		b = wireTrip(t, b)
		if edit != nil {
			edit(b)
		}
		if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	check := func(step string) {
		t.Helper()
		for kind, v := range want {
			if got := storedDecl(t, replica, kind, allergenRecords[kind]); !got.Equal(v) {
				t.Errorf("%s: replica %s = %q, want %q", step, kind, got.Encode(), v.Encode())
			}
		}
	}
	apply(nil)
	check("first")
	apply(func(b AdminBundle) {
		for _, table := range []string{"items", "item_variants", "item_modifier_options"} {
			for _, row := range b.Tables[table] {
				delete(row, "allergen_declaration")
			}
		}
	})
	check("older main till")
	declare(t, primary, AllergenItem, "itm", nil)
	want[AllergenItem] = nil
	apply(nil)
	check("cleared on the main till")

	mustExec(t, replica, `ALTER TABLE items DROP COLUMN allergen_declaration`)
	declare(t, primary, AllergenItem, "itm", decl(t, "eggs"))
	apply(nil)
	var name string
	if err := replica.QueryRow(`SELECT name FROM items WHERE id = 'itm'`).Scan(&name); err != nil || name != "Cake" {
		t.Fatalf("older replica: %q %v", name, err)
	}
}

func TestAllergenRepoRefusesUnknown(t *testing.T) {
	d := openMigratedDB(t, "till.db")
	seedAllergenShop(t, d)
	r := NewAllergenRepo(d.DB)
	if _, err := r.Set(context.Background(), AllergenItem, "gone", nil, decl(t)); err == nil {
		t.Error("a record that does not exist was accepted")
	}
	if _, err := r.Set(context.Background(), "users", "x", nil, decl(t)); err == nil {
		t.Error("an unknown kind was accepted")
	}
}

// A create re-sent whole carries what the person saw in the cloud; on a till
// that never had the item there is nothing to conflict with.
func TestAllergenDirectiveCreateTakesTheDeclaration(t *testing.T) {
	d := openMigratedDB(t, "till.db")
	name, price, milk := "Cake", int64(300), decl(t, "milk")
	res, err := NewCatalogRepo(d.DB).SaveItem(context.Background(), ItemPatch{ID: "new", Create: true, Name: &name, PriceMinor: &price,
		Allergens: &AllergenEdit{Seen: milk, Next: milk}})
	if err != nil || res.AllergenConflict || !storedDecl(t, d, AllergenItem, "new").Equal(milk) {
		t.Fatalf("res %+v err %v stored %q", res, err, storedDecl(t, d, AllergenItem, "new").Encode())
	}
}

// The cloud's older single-field directives (rename_item,
// update_item_details) are foreign writers too: another name or description
// may be another product. Everything else keeps the declaration.
func TestAllergenClearedByCloudRenameAndDescription(t *testing.T) {
	ctx, none := context.Background(), decl(t)
	str := func(s string) *string { return &s }
	for name, tc := range map[string]struct {
		change func(*CatalogRepo) error
		kind   string
		clears bool
	}{
		"rename item":        {func(r *CatalogRepo) error { return r.SetItemName(ctx, "itm", "Almond cake") }, AllergenItem, true},
		"rename variant":     {func(r *CatalogRepo) error { return r.SetItemName(ctx, "var", "With almonds") }, AllergenVariant, true},
		"same item name":     {func(r *CatalogRepo) error { return sameName(ctx, r, "itm") }, AllergenItem, false},
		"description":        {func(r *CatalogRepo) error { return partial(ctx, r, str("with almonds"), nil) }, AllergenItem, true},
		"unit, not the text": {func(r *CatalogRepo) error { return partial(ctx, r, nil, str("kg")) }, AllergenItem, false},
	} {
		d := openMigratedDB(t, "till.db")
		seedAllergenShop(t, d)
		declare(t, d, tc.kind, allergenRecords[tc.kind], none)
		if err := tc.change(NewCatalogRepo(d.DB)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := storedDecl(t, d, tc.kind, allergenRecords[tc.kind]); (got == nil) != tc.clears {
			t.Errorf("%s: declaration %q, want cleared=%v", name, got.Encode(), tc.clears)
		}
	}
}

func sameName(ctx context.Context, r *CatalogRepo, id string) error {
	l, _, err := r.GetItemLabel(ctx, id)
	if err != nil {
		return err
	}
	return r.SetItemName(ctx, id, l.Name)
}

func partial(ctx context.Context, r *CatalogRepo, description, unit *string) error {
	ok, err := r.UpdateItemPartial(ctx, "itm", nil, description, unit, nil, nil, nil)
	if err == nil && !ok {
		return errors.New("item not found")
	}
	return err
}
