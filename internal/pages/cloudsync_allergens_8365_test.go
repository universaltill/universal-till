package pages

import (
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/allergens"
	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8365: an edit made in the cloud against a declaration the till has
// changed since keeps neither; the person who sent it is told.
func TestCloudSaveItem_AllergenConflictIsReported(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	repo := data.NewAllergenRepo(dp.Db)
	milk, _ := allergens.New([]string{"milk"}, nil, nil)
	none, _ := allergens.New(nil, nil, nil)
	if _, err := repo.SetAs(t.Context(), "", data.AllergenItem, "itm1", nil, milk); err != nil {
		t.Fatal(err)
	}
	msg, err := cloudSaveItem(t.Context(), dp, data.ItemPatch{ID: "itm1", Allergens: &data.AllergenEdit{Next: none}})
	// ut-cloud reads this part of the result (claims.tillAllergenConflict)
	// to tell the person in my. (review M-B): it is a contract.
	if err != nil || !strings.Contains(msg, "; its allergens were changed on the till as well") {
		t.Fatalf("msg %q err %v", msg, err)
	}
	var stored any
	if err := dp.Db.QueryRowContext(t.Context(), `SELECT allergen_declaration FROM items WHERE id = 'itm1'`).Scan(&stored); err != nil || stored != nil {
		t.Fatalf("stored %v err %v, want not declared", stored, err)
	}
}
