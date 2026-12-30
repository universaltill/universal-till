package data

import (
	"context"
	"errors"
	"testing"

	"github.com/universaltill/universal-till/internal/db"
)

func seedOptionTaxShop(t *testing.T, d *db.DB) {
	t.Helper()
	mustExec(t, d, `INSERT INTO tax_codes (id, name, rate_basis_points) VALUES ('std', '19 %', 1900), ('milk', 'Milk drinks', 1900)`)
	mustExec(t, d, `INSERT INTO item_modifier_groups (id, name, max_select) VALUES ('grp', 'Milk', 2)`)
	mustExec(t, d, `INSERT INTO item_modifier_options (id, group_id, name) VALUES ('oat', 'grp', 'Oat'), ('cow', 'grp', 'Cow')`)
	mustExec(t, d, `INSERT INTO items (id, sku, name, base_price) VALUES ('itm', 'FW', 'Flat white', 400)`)
	mustExec(t, d, `INSERT INTO item_modifier_group_links (item_id, group_id) VALUES ('itm', 'grp')`)
}

func optionTax(t *testing.T, d *db.DB, optionID string) string {
	t.Helper()
	groups, err := NewModifierRepo(d.DB).ResolveGroupsForItem(context.Background(), "itm")
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range groups {
		for _, o := range g.Options {
			if o.ID == optionID {
				if (o.TaxCodeID == "") != (o.TaxRateBP == 0) {
					t.Fatalf("option %s: code %q with rate %d", o.ID, o.TaxCodeID, o.TaxRateBP)
				}
				return o.TaxCodeID
			}
		}
	}
	t.Fatalf("option %s is gone", optionID)
	return ""
}

func TestSetOptionTaxCodes(t *testing.T) {
	ctx := context.Background()
	d := openMigratedDB(t, "till.db")
	seedOptionTaxShop(t, d)
	repo := NewModifierRepo(d.DB)
	if got := optionTax(t, d, "oat"); got != "" {
		t.Fatalf("an option starts with tax code %q", got)
	}
	changed, err := repo.SetOptionTaxCodes(ctx, "grp", map[string]string{"oat": "std", "cow": ""})
	if err != nil || len(changed) != 1 || changed[0] != (OptionTaxCodeChange{OptionID: "oat", To: "std"}) {
		t.Fatalf("set: %+v %v", changed, err)
	}
	if again, err := repo.SetOptionTaxCodes(ctx, "grp", map[string]string{"oat": "std"}); err != nil || len(again) != 0 {
		t.Fatalf("applied again: %+v %v", again, err)
	}
	// All or nothing, and only codes and options this till has.
	mustExec(t, d, `INSERT INTO tax_codes (id, name, rate_basis_points, is_active) VALUES ('off', 'Off', 500, 0)`)
	for name, codes := range map[string]map[string]string{
		"unknown code":   {"cow": "milk", "oat": "nope"},
		"code is off":    {"cow": "milk", "oat": "off"},
		"unknown option": {"cow": "milk", "other": "std"},
	} {
		if _, err := repo.SetOptionTaxCodes(ctx, "grp", codes); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if optionTax(t, d, "cow") != "" || optionTax(t, d, "oat") != "std" {
			t.Errorf("%s: half applied", name)
		}
	}
	if _, err := repo.SetOptionTaxCodes(ctx, "nope", nil); !errors.Is(err, ErrModifierGroupNotFound) {
		t.Errorf("unknown group: %v", err)
	}
	// A code switched off later still charges, and saving it again is no error.
	mustExec(t, d, `UPDATE tax_codes SET is_active = 0 WHERE id = 'std'`)
	if _, err := repo.SetOptionTaxCodes(ctx, "grp", map[string]string{"oat": "std"}); err != nil || optionTax(t, d, "oat") != "std" {
		t.Errorf("a code that was switched off: %v", err)
	}
	if _, err := repo.SetOptionTaxCodes(ctx, "grp", map[string]string{"oat": ""}); err != nil || optionTax(t, d, "oat") != "" {
		t.Errorf("clear: %v", err)
	}
}

// Every save that does not name the tax code keeps it: an older cloud, an
// older main till and the plain option edit all send options without it.
func TestOptionTaxCodeSurvivesSavesThatDoNotSendIt(t *testing.T) {
	ctx := context.Background()
	d := openMigratedDB(t, "till.db")
	seedOptionTaxShop(t, d)
	repo := NewModifierRepo(d.DB)
	if _, err := repo.SetOptionTaxCodes(ctx, "grp", map[string]string{"oat": "std"}); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateOption(ctx, "oat", "Oat drink", 50, 1, true); err != nil || optionTax(t, d, "oat") != "std" {
		t.Fatalf("option edit lost the tax code: %v", err)
	}
	opts := []ModifierOption{{ID: "cow", Name: "Cow", IsActive: true}, {ID: "oat", Name: "Oat", PriceDeltaMinor: 60, IsActive: true}}
	if _, err := repo.SaveGroup(ctx, ModifierGroupSave{ID: "grp", Options: &opts}); err != nil || optionTax(t, d, "oat") != "std" {
		t.Fatalf("saving the whole option list lost the tax code: %v", err)
	}
	// The catalogue feed does name it, together with the option list.
	res, err := repo.SaveGroup(ctx, ModifierGroupSave{ID: "grp", Options: &opts, OptionTaxCodes: map[string]string{"cow": "milk", "oat": ""}})
	if err != nil || optionTax(t, d, "cow") != "milk" || optionTax(t, d, "oat") != "" || len(res.Changed) == 0 {
		t.Fatalf("named codes: %+v %v", res, err)
	}
}

// Additional tills copy the code; a main till that does not know the field
// leaves the copy alone.
func TestOptionTaxCodeLANSync(t *testing.T) {
	ctx := context.Background()
	primary, replica := openMigratedDB(t, "primary.db"), openReplicaDB(t, "replica.db")
	seedOptionTaxShop(t, primary)
	set := func(code string) {
		t.Helper()
		if _, err := NewModifierRepo(primary.DB).SetOptionTaxCodes(ctx, "grp", map[string]string{"oat": code}); err != nil {
			t.Fatal(err)
		}
	}
	apply := func(old bool) {
		t.Helper()
		b, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		b = wireTrip(t, b)
		if old {
			for _, row := range b.Tables["item_modifier_options"] {
				delete(row, "tax_code_id")
			}
		}
		if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range []struct {
		name, set string
		old       bool
		want      string
	}{{"first", "std", false, "std"}, {"older main till", "std", true, "std"}, {"changed", "milk", false, "milk"}, {"cleared", "", false, ""}} {
		set(step.set)
		apply(step.old)
		if got := optionTax(t, replica, "oat"); got != step.want {
			t.Errorf("%s: replica has %q, want %q", step.name, got, step.want)
		}
	}
	// An additional till that does not know the field still takes the option.
	mustExec(t, replica, `ALTER TABLE item_modifier_options DROP COLUMN tax_code_id`)
	set("std")
	mustExec(t, primary, `UPDATE item_modifier_options SET name = 'Oat milk' WHERE id = 'oat'`)
	apply(false)
	var name string
	if err := replica.QueryRow(`SELECT name FROM item_modifier_options WHERE id = 'oat'`).Scan(&name); err != nil || name != "Oat milk" {
		t.Fatalf("older additional till: %q %v", name, err)
	}
}
