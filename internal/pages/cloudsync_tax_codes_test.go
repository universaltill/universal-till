package pages

import (
	"encoding/json"
	"testing"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/settings"
)

// save_tax_code from my.: the takeaway rate it carries is charged, and the
// report shows saved and charged rate.
func TestCloudSaveTaxCode_ChargesTheTakeawayRate(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false) // saved 7, charged 19
	d, ctx := fx.dp.dp, t.Context()
	if r := taxCodeReport(t, fx, fx.taxID); r["takeaway_rate_bp"] != 700.0 || r["takeaway_charged_bp"] != nil || r["takeaway_switch"] != true || r["item_count"] != 1.0 {
		t.Fatalf("report before: %v", r)
	}

	// A rename leaves the charged rate alone.
	if _, err := cloudSaveTaxCode(ctx, d, cloudsync.ShopSetupPayload{"id": fx.taxID, "name": "Drinks"}); err != nil {
		t.Fatal(err)
	}
	if got := takeawayTax(t, fx); got != taxAt19 {
		t.Fatalf("a rename changed the charged rate: %d", got)
	}

	// The person saw 19 % charged and asks for 7 %.
	p := cloudsync.ShopSetupPayload{"id": fx.taxID, "takeaway_rate_bp": 700.0, "takeaway_charged_seen_bp": 1900.0}
	if _, err := cloudSaveTaxCode(ctx, d, p); err != nil {
		t.Fatal(err)
	}
	if got := takeawayTax(t, fx); got != taxAt7 {
		t.Errorf("tax = %d, want %d", got, taxAt7)
	}
	if r := taxCodeReport(t, fx, fx.taxID); r["takeaway_charged_bp"] != 700.0 {
		t.Errorf("report after: %v", r)
	}

	// The same message again (a lost answer) is no error and changes nothing.
	if _, err := cloudSaveTaxCode(ctx, d, p); err != nil {
		t.Errorf("replay: %v", err)
	}
	// A page that still shows another charged rate must not overwrite it.
	stale := cloudsync.ShopSetupPayload{"id": fx.taxID, "clear_takeaway": true, "takeaway_charged_seen_bp": 1900.0}
	if _, err := cloudSaveTaxCode(ctx, d, stale); err == nil {
		t.Error("a stale page changed the charged rate")
	}
	if got := takeawayTax(t, fx); got != taxAt7 {
		t.Errorf("after the stale save: tax = %d", got)
	}

	// 0 % cannot be charged; nothing is saved.
	if _, err := cloudSaveTaxCode(ctx, d, cloudsync.ShopSetupPayload{"id": fx.taxID, "takeaway_rate_bp": 0.0, "takeaway_charged_seen_bp": 700.0}); err == nil {
		t.Error("0 % takeaway was accepted")
	}
}

func TestCloudSaveTaxCode_KeepsWhatIsCharged(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false) // saved 7, charged 19
	if _, err := cloudSaveTaxCode(t.Context(), fx.dp.dp, cloudsync.ShopSetupPayload{"id": fx.taxID, "keep_charged_takeaway": true, "takeaway_charged_seen_bp": 1900.0}); err != nil {
		t.Fatal(err)
	}
	if r := taxCodeReport(t, fx, fx.taxID); r["takeaway_rate_bp"] != nil || r["takeaway_charged_bp"] != nil {
		t.Errorf("report: %v", r)
	}
	if got := takeawayTax(t, fx); got != taxAt19 {
		t.Errorf("tax = %d, want %d", got, taxAt19)
	}
}

func TestCloudSaveTaxCode_CreateAndRefusals(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false)
	d, ctx := fx.dp.dp, t.Context()
	const id = "3f0f5c0e-3c53-4c8e-9f0e-0a5a4c1f7a11"
	if _, err := cloudSaveTaxCode(ctx, d, cloudsync.ShopSetupPayload{"id": id, "create": true, "name": "Milk drinks", "rate_bp": 1900.0, "takeaway_rate_bp": 700.0}); err != nil {
		t.Fatal(err)
	}
	if _, err := cloudSetItemsTaxCode(ctx, d, cloudsync.ShopSetupPayload{"tax_code_id": id, "item_ids": itemIDsJSON(t, fx, "30005")}); err != nil {
		t.Fatal(err)
	}
	if got := takeawayTax(t, fx); got != taxAt7 {
		t.Errorf("new code: tax = %d, want %d", got, taxAt7)
	}
	st := d.CurrentState()
	st.Country = "DE"
	d.State = st
	for name, p := range map[string]cloudsync.ShopSetupPayload{
		"a rate Germany does not have": {"id": id, "rate_bp": 1800.0},
		"a takeaway rate it has not":   {"id": id, "takeaway_rate_bp": 600.0, "takeaway_charged_seen_bp": 700.0},
		"unknown code":                 {"id": "nope", "name": "X"},
		"a name another code has":      {"id": id, "name": "Imported 19% (takeaway 7%)"},
		"a rate that is no number":     {"id": id, "rate_bp": "19"},
		"set and cleared":              {"id": id, "takeaway_rate_bp": 700.0, "clear_takeaway": true},
		"nothing to change":            {"id": id},
		"kept beside a new rate":       {"id": id, "rate_bp": 2000.0, "keep_charged_takeaway": true},
		"a new code without a rate":    {"id": "0b7a3c86-5e0f-4f0e-8a71-2f3b6f5f9d01", "create": true, "name": "No rate"},
	} {
		if _, err := cloudSaveTaxCode(ctx, d, p); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if got := takeawayTax(t, fx); got != taxAt7 {
		t.Errorf("a refused save changed the charged rate: tax = %d", got)
	}
}

// On an additional till the main till's data wins.
func TestCloudSaveTaxCode_OnlyOnTheMainTill(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false)
	d := fx.dp.dp
	d.Settings = settings.NewStore(d.Db)
	if err := d.Settings.Set(t.Context(), "sync.primary_url", "http://192.0.2.1:8080"); err != nil {
		t.Fatal(err)
	}
	if _, err := cloudSaveTaxCode(t.Context(), d, cloudsync.ShopSetupPayload{"id": fx.taxID, "name": "X"}); err == nil {
		t.Error("save_tax_code was applied")
	}
}

// The audit row says who changed what: name and both charged rates, before and
// after. Without it nothing is saved.
func TestCloudSaveTaxCode_Audit(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false) // saved 7, charged 19
	d, ctx := fx.dp.dp, t.Context()
	p := cloudsync.ShopSetupPayload{"id": fx.taxID, "name": "Milk drinks", "takeaway_rate_bp": 700.0, "takeaway_charged_seen_bp": 1900.0}
	if _, err := cloudSaveTaxCode(ctx, d, p); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := d.Db.QueryRow(`SELECT data_json FROM audit_log WHERE action = 'cloud_tax_code_saved' AND entity_id = ?`, fx.taxID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var got struct{ From, To auditRates }
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.From.RateBP != 1900 || got.From.TakeawayBP != 1900 || got.From.Name == "" || got.To != (auditRates{Name: "Milk drinks", RateBP: 1900, TakeawayBP: 700}) {
		t.Errorf("audit row = %s", raw)
	}
	if _, err := d.Db.Exec(`CREATE TRIGGER fail BEFORE INSERT ON audit_log WHEN NEW.action = 'cloud_tax_code_saved' BEGIN SELECT RAISE(ABORT, 'no'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := cloudSaveTaxCode(ctx, d, cloudsync.ShopSetupPayload{"id": fx.taxID, "clear_takeaway": true, "takeaway_charged_seen_bp": 700.0}); err == nil {
		t.Error("saved without an audit row")
	}
	if got := takeawayTax(t, fx); got != taxAt7 {
		t.Errorf("tax = %d, want %d", got, taxAt7)
	}
}

// Two changes in a row: the second one's person saw the rate of the first.
func TestCloudSaveTaxCode_TwoInARow(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false) // saved 7, charged 19
	d, ctx := fx.dp.dp, t.Context()
	for _, p := range []cloudsync.ShopSetupPayload{
		{"id": fx.taxID, "takeaway_rate_bp": 700.0, "takeaway_charged_seen_bp": 1900.0},
		{"id": fx.taxID, "clear_takeaway": true, "takeaway_charged_seen_bp": 700.0},
		{"id": fx.taxID, "takeaway_rate_bp": 700.0, "takeaway_charged_seen_bp": 1900.0},
	} {
		if _, err := cloudSaveTaxCode(ctx, d, p); err != nil {
			t.Fatal(err)
		}
	}
	if got := takeawayTax(t, fx); got != taxAt7 {
		t.Errorf("tax = %d, want %d", got, taxAt7)
	}
}
