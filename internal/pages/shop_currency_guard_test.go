package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

func lockCoffee() pos.BasketLine {
	return pos.BasketLine{SKU: "S1", Name: "Coffee", ItemID: "i1", PriceCents: 250}
}

// everyTillIdle: each joined till has just said that it has no sale.
func everyTillIdle(t *testing.T, d *common.Deps) {
	t.Helper()
	list, err := data.NewTillsRepo(d.Db).ListTills(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range list {
		d.NoteTillIdle(x.ID, true)
	}
}

// currencyDoors are the ways to change the currency on a main till.
func currencyDoors(mux *http.ServeMux, d *common.Deps) map[string]func(code string) (refusal string) {
	form := func(path string, v url.Values) string {
		rec := postForm(mux, path, v, &mgrUser)
		if rec.Code == http.StatusConflict {
			return rec.Body.String()
		}
		if rec.Code >= 300 {
			return "unexpected answer: " + rec.Body.String()
		}
		return ""
	}
	return map[string]func(string) string{
		"my.": func(code string) string {
			if err := setCurrencyFromMy(d, code); err != nil {
				return err.Error()
			}
			return ""
		},
		"settings card": func(code string) string { return form("/api/settings/save", url.Values{"currency": {code}}) },
		"settings raw table": func(code string) string {
			return form("/api/settings/upsert", url.Values{"key": {common.KeyCurrency}, "value": {code}})
		},
	}
}

func TestShopCurrencyGuard_EveryDoor(t *testing.T) {
	sale := `INSERT INTO sales (id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, created_at) VALUES ('s-g','R-g','completed','sale','GBP',100,0,0,100,datetime('now'))`
	exec := func(q string) func(*testing.T, *common.Deps) {
		return func(t *testing.T, d *common.Deps) {
			if _, err := d.Db.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
	}
	till := func(note func(d *common.Deps, id string)) func(*testing.T, *common.Deps) {
		return func(t *testing.T, d *common.Deps) {
			id, err := data.NewTillsRepo(d.Db).InsertTill(t.Context(), "Bar", "hash-1")
			if err != nil {
				t.Fatal(err)
			}
			note(d, id)
		}
	}
	defer func(w time.Duration) { tillIdleWait = w }(tillIdleWait)
	tillIdleWait = 10 * time.Millisecond
	for name, tc := range map[string]struct {
		set  func(*testing.T, *common.Deps)
		want string // "" = the change goes through
	}{
		"nothing sold":      {func(*testing.T, *common.Deps) {}, ""},
		"a sale":            {exec(sale), "already has sales"},
		"a sale held back":  {exec(`INSERT INTO sync_journal_quarantine (id, till_id, sale_id, receipt_no, reason, payload_json, quarantined_at) VALUES ('q','t','s','R','x','{}','x')`), "already has sales"},
		"an open basket":    {func(_ *testing.T, d *common.Deps) { d.Engine.AddLineWithModifiers(lockCoffee(), 1, nil) }, "A sale is open"},
		"a running payment": {func(_ *testing.T, d *common.Deps) { d.Engine.TryBeginTender() }, "A sale is open"},
		"a parked sale": {func(t *testing.T, d *common.Deps) {
			_ = data.NewHeldSalesRepo(d.Db).Upsert(t.Context(), data.HeldSale{ID: "h", Label: "x", Payload: `{}`})
		}, "A sale is open"},
		"a joined till quiet": {till(func(*common.Deps, string) {}), `"Bar"`},
		"a joined till busy":  {till(func(d *common.Deps, id string) { d.NoteTillIdle(id, false) }), `"Bar"`},
		"a joined till idle":  {till(func(d *common.Deps, id string) { d.NoteTillIdle(id, true) }), ""},
	} {
		for _, door := range []string{"my.", "settings card", "settings raw table"} {
			t.Run(name+"/"+door, func(t *testing.T) {
				defer httpx.SnapshotStateForTests()()
				mux, _, d := newFullAuthDeps(t)
				from := d.CurrentState().Currency
				tc.set(t, d)
				got := currencyDoors(mux, d)[door]("JPY")
				now, stored := d.CurrentState().Currency, settingValue(t, d, common.KeyCurrency)
				if tc.want == "" {
					if got != "" || now != "JPY" || stored != "JPY" {
						t.Fatalf("refused %q, currency %q, stored %q", got, now, stored)
					}
					return
				}
				if !strings.Contains(got, tc.want) || now != from || stored == "JPY" {
					t.Fatalf("answer %q, currency %q, stored %q", got, now, stored)
				}
			})
		}
	}
}

// Saving the currency the shop has, or anything else on the card, stays
// possible after the first sale.
func TestShopCurrencyGuard_NoChangeIsNoRefusal(t *testing.T) {
	defer httpx.SnapshotStateForTests()()
	mux, _, d := newFullAuthDeps(t)
	seedShopCurrencySale(t, d)
	for _, v := range []url.Values{{"currency": {d.CurrentState().Currency}}, {"currency_display": {"code"}}} {
		if rec := postForm(mux, "/api/settings/save", v, &mgrUser); rec.Code != http.StatusNoContent {
			t.Errorf("%v = %d %s", v, rec.Code, rec.Body.String())
		}
	}
}

// From the last check until the new currency runs, nothing can be sold: a scan
// waits, and a sale recorded by another path stops the change in its own
// transaction.
func TestShopCurrencyGuard_NothingStartsDuringTheChange(t *testing.T) {
	_, d := newShopCurrencyDeps(t, "GBP", "")
	d.KioskEngine = pos.NewServiceWithResolver(pos.Config{}, stubResolver{})
	var scanned atomic.Int32
	done := make(chan struct{}, 2)
	err := changeShopCurrency(t.Context(), d, "GBP", "JPY", func() error {
		for _, e := range []*pos.Service{d.Engine, d.KioskEngine} {
			go func() {
				e.AddLineWithModifiers(lockCoffee(), 1, nil)
				scanned.Add(1)
				done <- struct{}{}
			}()
		}
		time.Sleep(100 * time.Millisecond)
		if n := scanned.Load(); n != 0 {
			t.Errorf("%d scan(s) got through during the change", n)
		}
		return d.Settings.SetManyBeforeFirstSale(t.Context(), map[string]string{common.KeyCurrency: "JPY"})
	})
	<-done
	<-done
	if err != nil || d.CurrentState().Currency != "JPY" {
		t.Fatalf("currency %q, err %v", d.CurrentState().Currency, err)
	}

	d.Engine.Reset()
	d.KioskEngine.Reset()
	err = changeShopCurrency(t.Context(), d, "JPY", "GBP", func() error {
		seedShopCurrencySale(t, d)
		return d.Settings.SetManyBeforeFirstSale(t.Context(), map[string]string{common.KeyCurrency: "GBP"})
	})
	if err == nil || !strings.Contains(err.Error(), "already has sales") || d.CurrentState().Currency != "JPY" || settingValue(t, d, common.KeyCurrency) != "JPY" {
		t.Fatalf("currency %q, err %v", d.CurrentState().Currency, err)
	}
}

// An additional till changes the currency through its main till: the same
// rules, and it says which till stands in the way.
func TestShopCurrencyGuard_ThroughTheMainTill(t *testing.T) {
	defer httpx.SnapshotStateForTests()()
	defer func(w time.Duration) { tillIdleWait = w }(tillIdleWait)
	tillIdleWait = 10 * time.Millisecond
	main := newSyncSettingsTestDeps(t)
	apply := func() (int, string) {
		rec := postSyncSettingsApply(main.mux, settingsApplyBody(t, syncSettingsApplyRequest{Settings: one(common.KeyCurrency, "JPY"), ActorID: "m-1"}), syncSettingsBearer)
		return rec.Code, rec.Body.String()
	}
	if code, body := apply(); code != http.StatusConflict || !strings.Contains(body, `"currency_joined_till"`) || !strings.Contains(body, `"till":"`) {
		t.Errorf("a till that never said it is idle: %d %s", code, body)
	}
	if got := mustSetting(t, main.dp, common.KeyCurrency); got == "JPY" {
		t.Error("changed all the same")
	}
	msg := (&errSettingsSync{Status: 409, Code: "currency_joined_till", Till: "Bar"}).text("en")
	if !strings.Contains(msg, `"Bar"`) {
		t.Errorf("message = %q", msg)
	}
}

// A real pull of a joined till tells the main till whether it is idle.
func TestTillIdleTravelsWithThePull(t *testing.T) {
	main := newMigratedSyncDeps(t, "main.db")
	id, err := data.NewTillsRepo(main.Db).InsertTill(t.Context(), "Bar", hashBearer("tok"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerSyncAdmin(mux, main)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	_, bar := newShopCurrencyDeps(t, "GBP", "")
	for k, v := range map[string]string{"sync.primary_url": srv.URL, data.SyncBearerSettingsKey: "tok"} {
		if err := bar.Settings.Set(t.Context(), k, v); err != nil {
			t.Fatal(err)
		}
	}
	pull := func() (idle, ok bool) {
		syncPullTick(t.Context(), bar, srv.Client(), func(context.Context) {})
		return main.TillIdle(id, time.Minute)
	}
	if idle, ok := main.TillIdle(id, time.Minute); idle || ok {
		t.Error("idle before the first pull")
	}
	if idle, ok := pull(); !idle || !ok {
		t.Errorf("an idle till: %v %v", idle, ok)
	}
	if err := data.NewHeldSalesRepo(bar.Db).Upsert(t.Context(), data.HeldSale{ID: "h", Label: "x", Payload: "{}"}); err != nil {
		t.Fatal(err)
	}
	if idle, ok := pull(); idle || !ok {
		t.Errorf("a till with a parked sale: %v %v", idle, ok)
	}
}

// What a joined till says of itself with each pull.
func TestThisTillIdle(t *testing.T) {
	_, d := newShopCurrencyDeps(t, "GBP", "")
	if !thisTillIdle(t.Context(), d) {
		t.Error("an empty till is not idle")
	}
	d.Engine.AddLineWithModifiers(lockCoffee(), 1, nil)
	if thisTillIdle(t.Context(), d) {
		t.Error("idle with an open basket")
	}
	d.Engine.Reset()
	seedShopCurrencySale(t, d)
	if thisTillIdle(t.Context(), d) {
		t.Error("idle with a sale the main till has not got")
	}
	if _, err := d.Db.Exec(`UPDATE sales SET status = 'voided'`); err != nil {
		t.Fatal(err)
	}
	if thisTillIdle(t.Context(), d) {
		t.Error("idle with a voided sale the main till has not got")
	}
	if err := data.NewPOSRepo(d.Db).MarkSalesPushed(t.Context(), []string{"s-1"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !thisTillIdle(t.Context(), d) {
		t.Error("not idle although the main till has the voided sale")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if thisTillIdle(ctx, d) {
		t.Error("idle although it cannot tell")
	}
}

// A till without a name still stands in the way; the refusal shows its id.
func TestShopCurrencyGuard_TillWithoutName(t *testing.T) {
	defer func(w time.Duration) { tillIdleWait = w }(tillIdleWait)
	tillIdleWait = 10 * time.Millisecond
	_, d := newShopCurrencyDeps(t, "GBP", "")
	id, err := data.NewTillsRepo(d.Db).InsertTill(t.Context(), "", hashBearer("tok"))
	if err != nil {
		t.Fatal(err)
	}
	if err := shopCurrencyRefused(t.Context(), d, "JPY"); err == nil || !strings.Contains(err.Error(), id) {
		t.Errorf("err = %v, want a refusal naming %s", err, id)
	}
}

// A request that checked before it wrote anything waits for the tills once: the
// till that asked gives up after userSyncTimeout.
func TestShopCurrencyGuard_WaitsForTheTillsOnce(t *testing.T) {
	defer httpx.SnapshotStateForTests()()
	defer func(w time.Duration) { tillIdleWait = w }(tillIdleWait)
	tillIdleWait = 400 * time.Millisecond
	main := newSyncSettingsTestDeps(t)
	everyTillIdle(t, main.dp)
	start := time.Now()
	rec := postSyncSettingsApply(main.mux, settingsApplyBody(t, syncSettingsApplyRequest{Settings: one(common.KeyCurrency, "JPY"), ActorID: "m-1"}), syncSettingsBearer)
	took := time.Since(start)
	if rec.Code != http.StatusOK || mustSetting(t, main.dp, common.KeyCurrency) != "JPY" {
		t.Fatalf("apply: %d %s", rec.Code, rec.Body.String())
	}
	if took < tillIdleWait || took >= 2*tillIdleWait {
		t.Errorf("took %v, want one wait of %v", took, tillIdleWait)
	}
}
