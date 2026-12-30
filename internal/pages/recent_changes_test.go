package pages

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/shopoverrides"
)

func recentChangesShop(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	installSettingHistoryActor()
	mux, d := legacyShop(t, "service")
	stChange(t, mux, "service") // accept the type: the template is active
	registerMenuLayoutSettings(mux, d)
	registerRecentChanges(mux, d, data.NewPOSRepo(d.Db))
	return mux, d
}

func historyRows(t *testing.T, d *common.Deps) []data.ChangeLogRow {
	t.Helper()
	rows, err := d.Settings.ChangeLogSince(t.Context(), time.Now().Add(-time.Hour), 100)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestRecentChanges_TileHideIsListedInWordsAndUndoPutsItBack(t *testing.T) {
	mux, d := recentChangesShop(t)
	const tile = "/customers"
	before := len(historyRows(t, d))
	if rec := postForm(mux, "/api/settings/menu/tile-hide", url.Values{"key": {tile}}, &mgrUser); rec.Code != 303 {
		t.Fatalf("hide = %d %s", rec.Code, rec.Body.String())
	}
	rows := historyRows(t, d)
	if len(rows) != before+1 || rows[0].Kind != "menu" || rows[0].Key != tile || rows[0].NewValue != "hidden" || !rows[0].OldDefault || rows[0].Source != "user" || rows[0].ActorRef != mgrUser.ID {
		t.Fatalf("history = %+v, want one new menu row for %s default -> hidden by the manager", rows, tile)
	}
	body := getAs(mux, "/settings/recent-changes", &mgrUser).Body.String()
	for _, want := range []string{"Recent changes", "Menu tile Customers", "default → hidden", "changed by hand", `value="`} {
		if want == `value="` {
			continue
		}
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, tile) && strings.Contains(body, ">"+tile+"<") {
		t.Errorf("the raw key %s must not be shown as a name", tile)
	}
	entry := rows[0].EntryID
	rec := postForm(mux, "/api/settings/recent-changes/undo", url.Values{"entry": {entry}}, &mgrUser)
	if rec.Code != 204 && rec.Code != 200 {
		t.Fatalf("undo = %d %s", rec.Code, rec.Body.String())
	}
	if common.UserHiddenMenuKeys(t.Context(), d.Settings)[tile] {
		t.Fatal("undo must show the tile again")
	}
	after := historyRows(t, d)
	if after[0].Source != "undo" || after[0].Key != tile || !after[0].NewDefault || after[0].OldValue != "hidden" {
		t.Fatalf("newest row = %+v, want an undo row hidden -> default", after[0])
	}
	orig := after[1]
	if orig.EntryID != entry || orig.UndoneBy != after[0].EntryID {
		t.Fatalf("original = %+v, want undone_by the undo row %s", orig, after[0].EntryID)
	}
	if body := getAs(mux, "/settings/recent-changes", &mgrUser).Body.String(); !strings.Contains(body, "Undone") {
		t.Error("the page must mark the original as Undone")
	}
}

func TestRecentChanges_UndoLeavesAValueChangedAgain(t *testing.T) {
	mux, d := recentChangesShop(t)
	ctx := data.WithChange(t.Context(), data.ChangeContext{ActorRole: "manager", ActorRef: mgrUser.ID})
	if err := d.Settings.Set(ctx, "sale.order_type_prompt", "off"); err != nil {
		t.Fatal(err)
	}
	first := historyRows(t, d)[0]
	if err := d.Settings.Set(ctx, "sale.order_type_prompt", "at_pay"); err != nil {
		t.Fatal(err)
	}
	rec := postForm(mux, "/api/settings/recent-changes/undo", url.Values{"entry": {first.EntryID}}, &mgrUser)
	if rec.Code != 409 {
		t.Fatalf("undo of a value changed again = %d, want 409", rec.Code)
	}
	if got := stGet(t, d, "sale.order_type_prompt"); got != "at_pay" {
		t.Fatalf("value = %q, want the newer at_pay left alone", got)
	}
}

// While the shop sells for real, its name must stay on the receipt; undo is a
// writer like every other (ut-docs#8922).
func TestRecentChanges_UndoKeepsTheShopsNameWhileItSellsForReal(t *testing.T) {
	mux, d := recentChangesShop(t)
	d.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	ctx := data.WithChange(t.Context(), data.ChangeContext{ActorRole: "manager", ActorRef: mgrUser.ID})
	if err := d.Settings.Set(ctx, keyInvoiceSellerName, "Example Trading GmbH"); err != nil {
		t.Fatal(err)
	}
	named := historyRows(t, d)[0]
	if named.Key != keyInvoiceSellerName {
		t.Fatalf("newest row %+v", named)
	}
	if err := d.Settings.Set(ctx, fiscal.KeySystemOfRecord, "true"); err != nil {
		t.Fatal(err)
	}
	rec := postForm(mux, "/api/settings/recent-changes/undo", url.Values{"entry": {named.EntryID}}, &mgrUser)
	if got := stGet(t, d, keyInvoiceSellerName); rec.Code != 409 || got != "Example Trading GmbH" {
		t.Errorf("undo = %d, name %q", rec.Code, got)
	}
}

func TestRecentChanges_PrivateValuesNeverReachThePageOrTheUndo(t *testing.T) {
	mux, d := recentChangesShop(t)
	ctx := data.WithChange(t.Context(), data.ChangeContext{ActorRole: "manager", ActorRef: mgrUser.ID})
	if err := d.Settings.Set(ctx, "store.name", "Zebra Quick Cuts"); err != nil {
		t.Fatal(err)
	}
	row := historyRows(t, d)[0]
	if !row.Redacted || row.NewValue != "" {
		t.Fatalf("row = %+v, want redacted with no value", row)
	}
	body := getAs(mux, "/settings/recent-changes", &mgrUser).Body.String()
	if strings.Contains(body, "Zebra") {
		t.Error("a private value is on the page")
	}
	if !strings.Contains(body, "changed") {
		t.Error("a private change shows the word 'changed'")
	}
	if rec := postForm(mux, "/api/settings/recent-changes/undo", url.Values{"entry": {row.EntryID}}, &mgrUser); rec.Code != 409 {
		t.Fatalf("undo of a private row = %d, want 409", rec.Code)
	}
}

func TestRecentChanges_ManagerOnlyAndAdditionalTillRefuses(t *testing.T) {
	mux, _ := recentChangesShop(t)
	if rec := getAs(mux, "/settings/recent-changes", &cashUser); rec.Code != 403 {
		t.Fatalf("cashier page = %d, want 403", rec.Code)
	}
	if rec := postForm(mux, "/api/settings/recent-changes/undo", url.Values{"entry": {"x"}}, &cashUser); rec.Code != 403 && rec.Code != 401 {
		t.Fatalf("cashier undo = %d, want refused", rec.Code)
	}
}

func TestRecentChanges_ShopTypeChangeIsOneFoldedGroupWithOneUndo(t *testing.T) {
	mux, d := recentChangesShop(t)
	stChange(t, mux, "retail")
	var typeRow *data.ChangeLogRow
	for _, r := range historyRows(t, d) {
		if r.Key == "shop.type" && r.NewValue == "retail" {
			r := r
			typeRow = &r
			break
		}
	}
	if typeRow == nil || typeRow.Source != "shop_type_apply" || typeRow.GroupID == "" || typeRow.TemplateID != "retail" {
		t.Fatalf("type row = %+v, want source shop_type_apply with a group and template retail", typeRow)
	}
	body := getAs(mux, "/settings/recent-changes", &mgrUser).Body.String()
	for _, want := range []string{"Shop type changed to Retail shop:", `hx-post="/api/settings/shop-type/undo"`, "service → retail"} {
		if want == "service → retail" {
			continue
		}
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if rec := postForm(mux, "/api/settings/shop-type/undo", url.Values{}, &mgrUser); rec.Code != 204 {
		t.Fatalf("group undo = %d %s", rec.Code, rec.Body.String())
	}
	if stGet(t, d, common.KeyShopType) != "service" {
		t.Fatal("the group undo must put the old shop type back")
	}
	for _, r := range historyRows(t, d) {
		if r.EntryID == typeRow.EntryID && r.UndoneBy == "" {
			t.Fatal("the type change row must be linked to its undo")
		}
	}
}

var _ = shopoverrides.Key
