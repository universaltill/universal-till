package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/catalogpull"
	"github.com/universaltill/universal-till/internal/data"
)

// A takeaway rate typed on a tax code is the rate a takeaway sale is charged
// (it was saved on the code only, and the tax plugin went on charging the
// dine-in rate). Every test sells through the real chain: the real tax-code
// screen, the wasm tax plugin, the real scan handler.

func takeawayTax(t *testing.T, fx *takeawayRealChainFixture) int64 {
	t.Helper()
	fx.engine.Reset()
	for _, step := range [][2]string{{"/api/pos/order-type", "order_type=takeaway"}, {"/api/pos/scan", "code=30005"}} {
		if rec := posPostForm(fx.posMux, step[0], step[1]); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d (%s)", step[0], rec.Code, rec.Body.String())
		}
	}
	b := fx.engine.Basket()
	if b.Total.Minor() != 380 {
		t.Fatalf("total = %d, want 380", b.Total.Minor())
	}
	return b.Tax.Minor()
}

const (
	taxAt7  = 25 // 7 % inside EUR 3.80
	taxAt19 = 61
)

func taxCodeForm(id, name, rate, takeaway string) string {
	return url.Values{"id": {id}, "name": {name}, "rate": {rate}, "takeawayRate": {takeaway}, "isActive": {"1"}}.Encode()
}

func taxCodesMux(fx *takeawayRealChainFixture) *http.ServeMux {
	mux := http.NewServeMux()
	registerTaxCodes(mux, fx.dp.dp)
	return mux
}

func postOK(t *testing.T, mux *http.ServeMux, path, body string) string {
	t.Helper()
	rec := posPostForm(mux, path, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: %d (%s)", path, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func TestTaxCodeScreen_TypedTakeawayRateIsCharged(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, true) // 19 / 7, charged 7
	mux := taxCodesMux(fx)
	if got := takeawayTax(t, fx); got != taxAt7 {
		t.Fatalf("start: tax = %d", got)
	}
	// Taking the takeaway rate off charges the dine-in rate again.
	postOK(t, mux, "/api/catalog/tax-codes/update", taxCodeForm(fx.taxID, "Drinks", "19", ""))
	if got := takeawayTax(t, fx); got != taxAt19 {
		t.Errorf("takeaway rate removed: tax = %d, want %d", got, taxAt19)
	}
	// Typing it charges it, at once and with a cached answer in place.
	postOK(t, mux, "/api/catalog/tax-codes/update", taxCodeForm(fx.taxID, "Drinks", "19", "7"))
	if got := takeawayTax(t, fx); got != taxAt7 {
		t.Errorf("takeaway rate typed: tax = %d, want %d", got, taxAt7)
	}
	// The same rate for both is no switch.
	postOK(t, mux, "/api/catalog/tax-codes/update", taxCodeForm(fx.taxID, "Food", "7", "7"))
	if got := takeawayTax(t, fx); got != taxAt7 {
		t.Errorf("7/7: tax = %d", got)
	}
}

func TestTaxCodeScreen_NewCodeWithTakeawayRateIsCharged(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false)
	postOK(t, taxCodesMux(fx), "/api/catalog/tax-codes", taxCodeForm("", "Milk drinks", "19", "7"))
	var id string
	if err := fx.dp.dp.Db.QueryRow(`SELECT id FROM tax_codes WHERE name = 'Milk drinks'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.dp.dp.Db.Exec(`UPDATE items SET tax_code_id = ? WHERE sku = '30005'`, id); err != nil {
		t.Fatal(err)
	}
	if got := takeawayTax(t, fx); got != taxAt7 {
		t.Errorf("tax = %d, want %d", got, taxAt7)
	}
}

// A shop whose saved and charged rates differ (every shop that typed a rate
// before this): nothing changes by itself, the screen says so, and one press
// settles it either way.
func TestTaxCodeScreen_DifferingRatesNeverChangeSilently(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false) // saved 7, charged 19
	mux := taxCodesMux(fx)
	ctx := t.Context()

	page := postOK(t, mux, "/api/catalog/tax-codes/update", taxCodeForm(fx.taxID, "Renamed", "19", "7"))
	if got := takeawayTax(t, fx); got != taxAt19 {
		t.Fatalf("a rename changed the charged rate: tax = %d", got)
	}
	if !strings.Contains(page, `data-takeaway-differs="`+fx.taxID+`"`) {
		t.Errorf("the table does not say that saved and charged rates differ")
	}

	// Keep what is charged: the code takes the charged rate, no price moves.
	postOK(t, mux, "/api/catalog/tax-codes/takeaway-charge", "use=charged&saved_bp=700&charged_bp=1900&id="+fx.taxID)
	v, err := data.NewCatalogRepo(fx.dp.dp.Db).GetTaxCode(ctx, fx.taxID)
	if err != nil || v.TakeawayRateBP != nil {
		t.Errorf("saved rate = %v (%v), want none", v.TakeawayRateBP, err)
	}
	if got := takeawayTax(t, fx); got != taxAt19 {
		t.Errorf("keeping the charged rate changed it: tax = %d", got)
	}

	// Charge what is saved.
	if _, err := fx.dp.dp.Db.Exec(`UPDATE tax_codes SET takeaway_rate_basis_points = 700 WHERE id = ?`, fx.taxID); err != nil {
		t.Fatal(err)
	}
	page = postOK(t, mux, "/api/catalog/tax-codes/takeaway-charge", "use=saved&saved_bp=700&charged_bp=1900&id="+fx.taxID)
	if got := takeawayTax(t, fx); got != taxAt7 {
		t.Errorf("charging the saved rate: tax = %d, want %d", got, taxAt7)
	}
	if strings.Contains(page, "data-takeaway-differs") {
		t.Errorf("the notice stays after it was settled")
	}
	// The change of the charged rate is on the audit record.
	var n int
	if err := fx.dp.dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_id = ? AND action = 'takeaway_rate_charged'`, fx.taxID).Scan(&n); err != nil || n != 1 {
		t.Errorf("audit rows = %d (%v), want 1", n, err)
	}
}

// The tax plugin cannot charge 0 % takeaway (it reads 0 as "no rate"), so the
// screen refuses it instead of saving a rate nobody is charged.
func TestTaxCodeScreen_ZeroTakeawayRateIsRefusedWithARateSwitch(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, true)
	rec := posPostForm(taxCodesMux(fx), "/api/catalog/tax-codes/update", taxCodeForm(fx.taxID, "Drinks", "19", "0"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if got := takeawayTax(t, fx); got != taxAt7 {
		t.Errorf("a refused save changed the charged rate: tax = %d", got)
	}
}

// A takeaway rate changed in the cloud catalogue is charged too, but only
// where the till charged the rate the code had before.
func TestPulledTaxCode_ChargedRateFollowsOnlyWhenInStep(t *testing.T) {
	for _, tc := range []struct {
		name    string
		inStep  bool
		pulled  any // takeaway_rate_basis_points
		wantTax int64
	}{
		{"in step, rate removed: charged as dine-in", true, nil, taxAt19},
		{"in step, other fields only", true, 700, taxAt7},
		{"differed already: the charge stays", false, 550, taxAt19},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newTakeawayRealChainFixture(t, tc.inStep)
			takeawayTax(t, fx) // the plugin's answer is cached now
			pullTaxCode(t, fx, map[string]any{"name": "From the cloud", "rate_basis_points": 1900, "takeaway_rate_basis_points": tc.pulled, "active": true})
			if got := takeawayTax(t, fx); got != tc.wantTax {
				t.Errorf("tax = %d, want %d", got, tc.wantTax)
			}
		})
	}
}

// A plugin entry equal to the dine-in rate is no takeaway rate of its own. A
// new dine-in rate from the cloud must not wake it up.
func TestPulledTaxCode_NewDineInRateIsChargedOnTakeawayToo(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false)
	if _, err := fx.dp.dp.Db.Exec(`UPDATE tax_codes SET rate_basis_points = 700, takeaway_rate_basis_points = NULL WHERE id = ?`, fx.taxID); err != nil {
		t.Fatal(err)
	}
	setEntry(t, fx, 700)
	pullTaxCode(t, fx, map[string]any{"name": "From the cloud", "rate_basis_points": 1900, "takeaway_rate_basis_points": nil, "active": true})
	if got := takeawayTax(t, fx); got != taxAt19 {
		t.Errorf("tax = %d, want %d: takeaway kept the old rate", got, taxAt19)
	}
}

// pullTaxCode pulls one tax code row for the fixture's code, linked under its
// own id: a row the cloud learned from this till.
func pullTaxCode(t *testing.T, fx *takeawayRealChainFixture, fields map[string]any) {
	t.Helper()
	hooks := buildCloudHooks(fx.dp.dp, nil)
	row, _ := json.Marshal(fields)
	fetch := func(_ context.Context, since int64, _ int) (catalogpull.Page, error) {
		if since >= 5 {
			return catalogpull.Page{Next: since, HighWater: 5}, nil
		}
		return catalogpull.Page{Rows: []catalogpull.Row{{Kind: "tax_code", CloudID: fx.taxID, Version: 5, Data: row}}, Next: 5, HighWater: 5}, nil
	}
	res, err := catalogpull.Run(t.Context(), fx.dp.dp.Db, fetch, catalogpull.Options{
		TaxRateRefused: hooks.CatalogTaxRateRefused, TakeawayRateMoved: hooks.CatalogTakeawayRateMoved,
		TakeawayChargeChanged: hooks.CatalogTakeawayChargeChanged,
	})
	if err != nil || res.Applied != 1 {
		t.Fatalf("pull: %+v, %v", res, err)
	}
}

// The tax code, what it charges and the audit row are saved together or not
// at all.
func TestTaxCodeScreen_AFailedWriteUndoesTheRest(t *testing.T) {
	for name, trigger := range map[string]string{
		"audit":    `BEFORE INSERT ON audit_log WHEN NEW.action = 'takeaway_rate_charged'`,
		"setting":  `BEFORE UPDATE ON plugin_settings`,
		"tax code": `BEFORE UPDATE ON tax_codes`,
	} {
		t.Run(name, func(t *testing.T) {
			fx := newTakeawayRealChainFixture(t, true)
			db := fx.dp.dp.Db
			if _, err := db.Exec(`CREATE TRIGGER fail ` + trigger + ` BEGIN SELECT RAISE(ABORT, 'no'); END`); err != nil {
				t.Fatal(err)
			}
			if rec := posPostForm(taxCodesMux(fx), "/api/catalog/tax-codes/update", taxCodeForm(fx.taxID, "Drinks", "19", "5")); rec.Code == http.StatusOK {
				t.Fatal("saved")
			}
			v, err := data.NewCatalogRepo(db).GetTaxCode(t.Context(), fx.taxID)
			if err != nil || v.TakeawayRateBP == nil || *v.TakeawayRateBP != 700 {
				t.Errorf("saved rate = %v (%v), want 700", v.TakeawayRateBP, err)
			}
			if got := storedTakeawayOverrides(t, fx.dp); got[fx.taxID] != 700 {
				t.Errorf("charged = %v, want 700", got)
			}
			if got := takeawayTax(t, fx); got != taxAt7 {
				t.Errorf("tax = %d, want %d", got, taxAt7)
			}
		})
	}
}
