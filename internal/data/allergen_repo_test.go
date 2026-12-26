package data

import (
	"context"
	"errors"
	"fmt"
	"strings"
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
	conflict, err := NewAllergenRepo(d.DB).SetAs(context.Background(), "", kind, id, storedDecl(t, d, kind, id), next)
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
	conflict, err := NewAllergenRepo(d.DB).SetAs(context.Background(), "", AllergenItem, "itm", nil, decl(t))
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
// name the field) keep a declaration as long as nothing is renamed.
func TestAllergenKeptByOrdinaryEdits(t *testing.T) {
	ctx := context.Background()
	d := openMigratedDB(t, "till.db")
	seedAllergenShop(t, d)
	for kind, id := range allergenRecords {
		declare(t, d, kind, id, decl(t, "milk"))
	}
	price := int64(650)
	if _, err := NewCatalogRepo(d.DB).SaveItem(ctx, ItemPatch{ID: "itm", PriceMinor: &price}); err != nil {
		t.Fatal(err)
	}
	if _, err := NewCatalogRepo(d.DB).SaveVariant(ctx, VariantSave{ItemID: "itm", ID: "var", PriceMinor: &price}); err != nil {
		t.Fatal(err)
	}
	opts := []ModifierOption{{ID: "opt", Name: "Oat", PriceDeltaMinor: 30, IsActive: true}, {ID: "opt2", Name: "Soy", IsActive: true}}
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

// Review H-A (2026-12-24): a renamed record may be another product, so a
// rename clears its declaration on every path: the till form, my., an import,
// a sync, a plugin or plain SQL. A renamed modifier group clears its options.
// Each clear is audited.
func TestAllergenClearedByEveryRename(t *testing.T) {
	ctx := context.Background()
	renames := map[string]func(t *testing.T, d *db.DB){
		"item (SaveItem)": func(t *testing.T, d *db.DB) {
			n := "Cheese cake"
			if _, err := NewCatalogRepo(d.DB).SaveItem(ctx, ItemPatch{ID: "itm", Name: &n}); err != nil {
				t.Fatal(err)
			}
		},
		"variant (SaveVariant)": func(t *testing.T, d *db.DB) {
			n := "Huge"
			if _, err := NewCatalogRepo(d.DB).SaveVariant(ctx, VariantSave{ItemID: "itm", ID: "var", Name: &n}); err != nil {
				t.Fatal(err)
			}
		},
		"option (SaveGroup)": func(t *testing.T, d *db.DB) {
			opts := []ModifierOption{{ID: "opt", Name: "Almond milk", IsActive: true}}
			if _, err := NewModifierRepo(d.DB).SaveGroup(ctx, ModifierGroupSave{ID: "grp", Options: &opts}); err != nil {
				t.Fatal(err)
			}
		},
		"group (SaveGroup)": func(t *testing.T, d *db.DB) {
			n := "Nut butter"
			if _, err := NewModifierRepo(d.DB).SaveGroup(ctx, ModifierGroupSave{ID: "grp", Name: &n}); err != nil {
				t.Fatal(err)
			}
		},
		"group (UpdateGroup, the till's modifier form)": func(t *testing.T, d *db.DB) {
			if err := NewModifierRepo(d.DB).UpdateGroup(ctx, "grp", "Nut butter", false, 0, 1, 0, true); err != nil {
				t.Fatal(err)
			}
		},
		"item (plain SQL)": func(t *testing.T, d *db.DB) { mustExec(t, d, `UPDATE items SET name = 'Tart' WHERE id = 'itm'`) },
		"variant (plain SQL)": func(t *testing.T, d *db.DB) {
			mustExec(t, d, `UPDATE item_variants SET name = 'Tiny' WHERE id = 'var'`)
		},
		"option (plain SQL)": func(t *testing.T, d *db.DB) {
			mustExec(t, d, `UPDATE item_modifier_options SET name = 'Almond' WHERE id = 'opt'`)
		},
	}
	cleared := map[string]string{
		"item (SaveItem)": AllergenItem, "item (plain SQL)": AllergenItem,
		"variant (SaveVariant)": AllergenVariant, "variant (plain SQL)": AllergenVariant,
		"option (SaveGroup)": AllergenOption, "option (plain SQL)": AllergenOption, "group (SaveGroup)": AllergenOption, "group (UpdateGroup, the till's modifier form)": AllergenOption,
	}
	for name, rename := range renames {
		t.Run(name, func(t *testing.T) {
			d := openMigratedDB(t, "till.db")
			seedAllergenShop(t, d)
			for kind, id := range allergenRecords {
				declare(t, d, kind, id, decl(t))
			}
			rename(t, d)
			kind := cleared[name]
			if got := storedDecl(t, d, kind, allergenRecords[kind]); got != nil {
				t.Errorf("renamed %s still declares %q", kind, got.Encode())
			}
			var n int
			if err := d.DB.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'allergens_cleared' AND entity_type = ? AND entity_id = ?`, kind, allergenRecords[kind]).Scan(&n); err != nil || n != 1 {
				t.Errorf("audit rows for the clear = %d, %v; want 1", n, err)
			}
		})
	}
}

// A person who renames an item and declares its allergens in the same save
// saw both together: the declaration stands. So does a replica's copy of the
// main till's row, which carries the new name and the new value together.
func TestAllergenRenameWithDeclarationKeepsIt(t *testing.T) {
	ctx := context.Background()
	d := openMigratedDB(t, "till.db")
	seedAllergenShop(t, d)
	declare(t, d, AllergenItem, "itm", decl(t))
	n := "Cheese cake"
	res, err := NewCatalogRepo(d.DB).SaveItem(ctx, ItemPatch{ID: "itm", Name: &n, Allergens: &AllergenEdit{Seen: decl(t), Next: decl(t, "milk")}})
	if err != nil || res.AllergenConflict {
		t.Fatalf("save: conflict=%v err=%v", res.AllergenConflict, err)
	}
	if got := storedDecl(t, d, AllergenItem, "itm"); !got.Equal(decl(t, "milk")) {
		t.Fatalf("renamed and declared item reads %q", got.Encode())
	}
	// The item trigger's own clause: a write with the new name and a new value.
	mustExec(t, d, `UPDATE items SET name = 'Tart', allergen_declaration = '{"allergens":["eggs"],"may_contain":[],"dietary":[]}' WHERE id = 'itm'`)
	if got := storedDecl(t, d, AllergenItem, "itm"); !got.Equal(decl(t, "eggs")) {
		t.Fatalf("an item written with its new name and value reads %q", got.Encode())
	}
	declare(t, d, AllergenVariant, "var", decl(t))
	mustExec(t, d, `UPDATE item_variants SET name = 'Huge', allergen_declaration = '{"allergens":["nuts"],"may_contain":[],"dietary":[]}' WHERE id = 'var'`)
	if got := storedDecl(t, d, AllergenVariant, "var"); !got.Equal(decl(t, "nuts")) {
		t.Fatalf("a row written with its new name and value reads %q", got.Encode())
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

	mustExec(t, replica, `DROP TRIGGER trg_allergens_item_renamed`) // an older replica has neither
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
	if _, err := r.SetAs(context.Background(), "", AllergenItem, "gone", nil, decl(t)); err == nil {
		t.Error("a record that does not exist was accepted")
	}
	if _, err := r.SetAs(context.Background(), "", "users", "x", nil, decl(t)); err == nil {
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

// Review M-B: every declaration, conflict and clear by an import or a sync
// leaves an audit row, written in the same transaction.
func TestAllergenAudit(t *testing.T) {
	ctx := context.Background()
	d := openMigratedDB(t, "till.db")
	seedAllergenShop(t, d)
	mustExec(t, d, `INSERT INTO users (id, username, display_name, role, pin_hash) VALUES ('u1', 'm', 'M', 'manager', 'x')`)
	r := NewAllergenRepo(d.DB)
	if _, err := r.SetAs(ctx, "u1", AllergenItem, "itm", nil, decl(t, "milk")); err != nil {
		t.Fatal(err)
	}
	if conflict, err := r.SetAs(ctx, "u1", AllergenItem, "itm", nil, decl(t, "eggs")); err != nil || !conflict {
		t.Fatalf("stale edit: conflict=%v err=%v", conflict, err)
	}
	declare(t, d, AllergenVariant, "var", decl(t))
	tx, err := d.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := clearStaleAllergensTx(ctx, tx, AllergenVariant, "var"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	rows, err := d.DB.Query(`SELECT COALESCE(actor_id, ''), entity_type, action, data_json FROM audit_log WHERE action LIKE 'allergens_%' ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var actor, kind, action, js string
		if err := rows.Scan(&actor, &kind, &action, &js); err != nil {
			t.Fatal(err)
		}
		conflict := strings.Contains(js, `"conflict":true`)
		got = append(got, fmt.Sprintf("%s %s %s conflict=%v", actor, kind, action, conflict))
	}
	want := []string{"u1 item allergens_declared conflict=false", "u1 item allergens_declared conflict=true",
		" variant allergens_declared conflict=false", " variant allergens_cleared conflict=false"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("audit rows\n got %q\nwant %q", got, want)
	}
}
