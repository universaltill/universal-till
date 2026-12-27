package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// The full German chain with a real plugin: a flat white whose own code is
// 7 % for takeaway, with an oat option on the 19 % code. The price stays the
// same; only the tax inside it changes. Then the sale is paid, refunded and
// counted.
func TestOptionTaxCode_RealChain(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, true)
	ctx, d := t.Context(), fx.dp.dp
	d.State.TaxInclusive = true
	std, err := data.NewCatalogRepo(d.Db).CreateTaxCode(ctx, "Standard", 1900, nil)
	if err != nil {
		t.Fatal(err)
	}
	var itemID string
	if err := d.Db.QueryRow(`SELECT id FROM items WHERE sku = '30005'`).Scan(&itemID); err != nil {
		t.Fatal(err)
	}
	opts := []data.ModifierOption{{ID: "o-cow", Name: "Cow", IsActive: true}, {ID: "o-oat", Name: "Oat", IsActive: true}}
	if _, err := data.NewModifierRepo(d.Db).SaveGroup(ctx, data.ModifierGroupSave{
		ID: "g-milk", Create: true, Name: sp("Milk"), Options: &opts, AttachItemIDs: []string{itemID},
		OptionTaxCodes: map[string]string{"o-oat": std},
	}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerPOSModifiersAPI(mux, d)
	add := func(option string) {
		t.Helper()
		fx.engine.Reset()
		form := url.Values{"code": {"30005"}, "itemId": {itemID}, "mod_g-milk": {option}}
		if rec := posPostForm(mux, "/api/pos/scan-with-modifiers", form.Encode()); rec.Code != http.StatusOK {
			t.Fatalf("add with %s: %d %s", option, rec.Code, rec.Body.String())
		}
	}
	want := func(step string, tax int64) {
		t.Helper()
		if b := fx.engine.Basket(); b.Total.Minor() != 380 || b.Tax.Minor() != tax {
			t.Fatalf("%s: total %d tax %d, want 380 and %d", step, b.Total.Minor(), b.Tax.Minor(), tax)
		}
	}
	orderType := func(v string) {
		t.Helper()
		if rec := posPostForm(fx.posMux, "/api/pos/order-type", "order_type="+v); rec.Code != http.StatusOK {
			t.Fatalf("order type %q: %d", v, rec.Code)
		}
	}
	add("o-cow")
	want("cow on the premises", 61)
	orderType("takeaway")
	want("cow takeaway", 25)
	add("o-oat")
	orderType("takeaway")
	want("oat takeaway", 61)
	orderType("")
	want("oat on the premises", 61)

	pay := func() string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/pos/tender", strings.NewReader(`{"payments":[{"method":"cash","amount":380}],"offline":true,"allowNegativeInventory":true}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		rec := httptest.NewRecorder()
		fx.posMux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("tender: %d %s", rec.Code, rec.Body.String())
		}
		var receipt string
		if err := d.Db.QueryRow(`SELECT receipt_no FROM sales ORDER BY rowid DESC LIMIT 1`).Scan(&receipt); err != nil {
			t.Fatal(err)
		}
		return receipt
	}
	pay() // oat on the premises: 19 %
	add("o-oat")
	orderType("takeaway")
	oat := pay()
	add("o-cow")
	orderType("takeaway")
	pay()
	bands := func(step string, seven, nineteen int64) {
		t.Helper()
		repo := data.NewPOSRepo(d.Db)
		rep, err := repo.EndOfDay(ctx, time.Now().Format("2006-01-02"))
		if err != nil {
			t.Fatal(err)
		}
		if err := attachEODTaxBands(ctx, repo, &rep); err != nil {
			t.Fatal(err)
		}
		got := map[int64]int64{}
		for _, b := range rep.TaxBands {
			got[int64(b.RateBP)] = b.Gross
		}
		if len(got) != 2 || got[700] != seven || got[1900] != nineteen {
			t.Fatalf("%s: day report %v, want 7 %%: %d and 19 %%: %d", step, got, seven, nineteen)
		}
	}
	bands("three sales", 380, 760)
	// The oat option loses its code after the sale: the refund still gives
	// back what was charged.
	if _, err := data.NewModifierRepo(d.Db).SetOptionTaxCodes(ctx, "g-milk", map[string]string{"o-oat": ""}); err != nil {
		t.Fatal(err)
	}
	registerRefund(mux, d)
	if rec := posPostForm(mux, "/api/refund", "receipt="+oat+"&qty_0=1&method=cash"); rec.Code >= 400 {
		t.Fatalf("refund: %d %s", rec.Code, rec.Body.String())
	}
	bands("oat takeaway refunded", 380, 380)
}

// Two drinks at the same price and order type differ only in the option, and
// so in their tax: the refund page must tell the two rows apart.
func TestRefundPageShowsTheChosenOptions(t *testing.T) {
	line := func(id, option string, bp int) data.SaleDetailLine {
		return data.SaleDetailLine{ID: id, ItemID: "i", Name: "Flat white", SKU: "FW", Qty: 1, UnitPrice: 380,
			TaxRateBP: bp, OrderType: "takeaway", Modifiers: []string{option}}
	}
	lines := refundableLines(data.SaleDetail{Lines: []data.SaleDetailLine{line("l1", "Cow <milk>", 700), line("l2", "Oat", 1900)}},
		map[string]float64{}, map[string]float64{})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/refund/R-1", nil)
	httpx.Render("ui/pages/refund.html", map[string]any{"Lines": lines, "Sale": data.SaleDetail{ReceiptNo: "R-1", OrderType: "takeaway"}})(rec, req)
	_, rows, ok := strings.Cut(rec.Body.String(), "<tbody>")
	rows, _, _ = strings.Cut(rows, "</tbody>")
	cow, oat, two := strings.Cut(rows, `name="qty_0"`)
	if !ok || !two || !strings.Contains(cow, "+ Cow &lt;milk&gt;") || strings.Contains(cow, "+ Oat") || !strings.Contains(oat, "+ Oat") {
		t.Fatalf("each row must name its option:\n%s", rows)
	}
}

// The guest's phone order and the kiosk's pay-at-the-counter order build the
// line in other places than the sale screen: both must carry the code.
func TestOptionTaxCode_PhoneAndCounterOrders(t *testing.T) {
	h := newGuestHarness(t)
	execAll(t, h.d, []string{
		`INSERT INTO tax_codes (id, name, rate_basis_points) VALUES ('tx-oat', 'Oat', 1900), ('tx-milk', 'Milk drinks', 700)`,
		`UPDATE items SET tax_code_id = 'tx-milk' WHERE id = 'itm-coffee'`,
		`UPDATE item_modifier_options SET tax_code_id = 'tx-oat' WHERE id = 'o-oat'`,
	})
	check := func(where, payload string) {
		t.Helper()
		var snap pos.BasketSnapshot
		if err := json.Unmarshal([]byte(payload), &snap); err != nil {
			t.Fatal(err)
		}
		if len(snap.Lines) != 1 || snap.Lines[0].TaxCodeID != "tx-oat" || snap.Lines[0].TaxRateBP != 1900 {
			t.Fatalf("%s: lines %+v, want the option's tax code", where, snap.Lines)
		}
	}
	h.apply(h.order("g1", coffee(1, "o-oat")))
	held, ok, err := data.NewHeldSalesRepo(h.d.DB).Get(t.Context(), mustCounterID(t, h, "g1"))
	if err != nil || !ok {
		t.Fatalf("held: %v %v", ok, err)
	}
	check("phone order", held.Payload)

	counter, err := legacyCounterOrderHeldSale(t.Context(), h.dp, data.KioskCounterOrder{ID: "k", DisplayNo: "C-9",
		Lines: []data.KioskCounterOrderLine{{Name: "Flat White", Qty: 1, Modifiers: []string{"Oat"}}}})
	if err != nil {
		t.Fatal(err)
	}
	check("counter order", counter.Payload)
}

func TestOptionTaxCode_Kiosk(t *testing.T) {
	h := newGuestHarness(t)
	execAll(t, h.d, []string{
		`INSERT INTO tax_codes (id, name, rate_basis_points) VALUES ('tx-oat', 'Oat', 1900), ('tx-milk', 'Milk drinks', 700)`,
		`UPDATE items SET tax_code_id = 'tx-milk' WHERE id = 'itm-coffee'`,
		`UPDATE item_modifier_options SET tax_code_id = 'tx-oat' WHERE id = 'o-oat'`,
	})
	mux := http.NewServeMux()
	registerSelfOrderShop(mux, h.dp)
	form := url.Values{"code": {"5000001"}, "itemId": {"itm-coffee"}, "mod_g-milk": {"o-oat"}}
	req := httptest.NewRequest(http.MethodPost, "/api/self-order/scan-with-modifiers", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	lines := h.dp.KioskEngine.Basket().Lines
	if rec.Code != http.StatusOK || len(lines) != 1 || lines[0].TaxCodeID != "tx-oat" {
		t.Fatalf("%d, lines %+v", rec.Code, lines)
	}
}

func optionTaxDirectiveDeps(t *testing.T) (*common.Deps, cloudsync.ShopSetupHook) {
	t.Helper()
	dp := newCloudSyncTestDeps(t)
	for _, q := range []string{
		`INSERT INTO tax_codes (id, name, rate_basis_points) VALUES ('tx-oat', 'Oat', 1900)`,
		`INSERT INTO item_modifier_groups (id, name) VALUES ('g-m', 'Milk')`,
		`INSERT INTO item_modifier_options (id, group_id, name) VALUES ('o-m', 'g-m', 'Oat'), ('o-c', 'g-m', 'Cow')`,
	} {
		if _, err := dp.Db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return dp, buildCloudHooks(dp, nil).ShopSetup[cloudsync.TypeSetOptionTaxCodes]
}

func TestCloudSetOptionTaxCodes(t *testing.T) {
	dp, hook := optionTaxDirectiveDeps(t)
	ctx := context.Background()
	reported := func(id string) any {
		t.Helper()
		_, decoded := remoteConfigReportJSON(t, dp)
		var groups []struct {
			Options []map[string]any `json:"options"`
		}
		decodeReport(t, decoded, "modifier_groups", &groups)
		for _, g := range groups {
			for _, o := range g.Options {
				if o["id"] == id {
					return o["tax_code_id"]
				}
			}
		}
		t.Fatalf("option %s is not reported", id)
		return nil
	}
	send := func(options string) (string, error) {
		return hook(ctx, cloudsync.ShopSetupPayload{"group_id": "g-m", "options": options})
	}
	// "" and not a missing key: the cloud tells "none" from "an older till".
	if got := reported("o-m"); got != "" {
		t.Fatalf("before: reported %v, want an empty string", got)
	}
	if msg, err := send(`[{"id":"o-m","tax_code_id":"tx-oat"},{"id":"o-c","tax_code_id":""}]`); err != nil || msg == "" {
		t.Fatalf("%q %v", msg, err)
	}
	if got := reported("o-m"); got != "tx-oat" {
		t.Fatalf("reported %v", got)
	}
	if n := cloudAuditCount(t, dp, "option_tax_codes_changed", "g-m"); n != 1 {
		t.Fatalf("audit rows = %d", n)
	}
	// Delivered twice: applied, nothing written.
	if _, err := send(`[{"id":"o-m","tax_code_id":"tx-oat"}]`); err != nil {
		t.Fatal(err)
	}
	if n := cloudAuditCount(t, dp, "option_tax_codes_changed", "g-m"); n != 1 {
		t.Fatalf("audit rows after a repeat = %d", n)
	}
	for _, bad := range []string{``, `{}`, `[]`, `[{"id":"o-m"}]`, `[{"tax_code_id":"tx-oat"}]`, `[{"id":"o-m","tax_code_id":"nope"}]`,
		`[{"id":"o-m","tax_code_id":""},{"id":"o-m","tax_code_id":"tx-oat"}]`} {
		if _, err := send(bad); err == nil {
			t.Errorf("%s: accepted", bad)
		}
	}
	if got := reported("o-m"); got != "tx-oat" {
		t.Fatalf("a refused message changed the code to %v", got)
	}
	// The whole option list from an older cloud keeps the code.
	opts := []data.ModifierOption{{ID: "o-m", Name: "Oat", IsActive: true}}
	if _, err := buildCloudHooks(dp, nil).SaveModifierGroup(ctx, data.ModifierGroupSave{ID: "g-m", Options: &opts}); err != nil {
		t.Fatal(err)
	}
	if got := reported("o-m"); got != "tx-oat" {
		t.Fatalf("save_modifier_group changed the code to %v", got)
	}
	setReplica(t, dp)
	if _, err := send(`[{"id":"o-m","tax_code_id":""}]`); err == nil {
		t.Fatal("an additional till must refuse it")
	}
}

// The sale page has a "Refund this line" button on every row.
func TestSalePageShowsTheChosenOptions(t *testing.T) {
	mux, d := newJournalMux(t)
	seedJournalPageSale(t, d, "sale-1", "R-100", "sale")
	if _, err := d.Db.Exec(`INSERT INTO sale_line_modifiers (id, sale_line_id, group_name_snapshot, option_name_snapshot, price_delta_minor) VALUES ('m1', 'sale-1-l1', 'Milk', 'Oat', 0)`); err != nil {
		t.Fatal(err)
	}
	if body := refundJournalGet(t, mux, "/journal/R-100"); !strings.Contains(body, "+ Oat") {
		t.Fatal("the row must name the chosen option")
	}
}
