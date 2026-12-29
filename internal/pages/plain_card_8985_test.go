package pages

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#8985: the plain Card button only records a card payment. Beside a
// connected card terminal one wrong tap books a sale as paid that nobody paid.

type plainCardRig struct {
	t   *testing.T
	mux *http.ServeMux
	dp  *common.Deps
}

func newPlainCardRig(t *testing.T) *plainCardRig {
	mux, dp := readerRig(t)
	registerIndex(mux, dp)
	dp.AuthSvc = auth.NewService(dp.Db)
	seedOperatorWithPIN(t, dp.AuthSvc)
	// These tests are about a shop that hides the button; the default shows it.
	if err := dp.Settings.Set(t.Context(), data.PlainCardButtonKey, "0"); err != nil {
		t.Fatal(err)
	}
	return &plainCardRig{t, mux, dp}
}

func (c *plainCardRig) screen() string {
	c.t.Helper()
	rec := httptest.NewRecorder()
	c.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		c.t.Fatalf("sale screen = %d", rec.Code)
	}
	return rec.Body.String()
}

var (
	plainCardButton = regexp.MustCompile(`data-method="card"`)
	splitCardOption = regexp.MustCompile(`<option[^>]*value="card"`)
)

func (c *plainCardRig) wantShown(name string, shown bool) {
	c.t.Helper()
	page := c.screen()
	if got := plainCardButton.MatchString(page); got != shown {
		c.t.Errorf("%s: plain Card on the pay screen = %v, want %v", name, got, shown)
	}
	if got := splitCardOption.MatchString(page); got != shown {
		c.t.Errorf("%s: plain Card in Split = %v, want %v", name, got, shown)
	}
	if got := strings.Contains(page, `data-testid="pay-card-by-hand"`); got == shown {
		c.t.Errorf("%s: the by-hand button = %v, want %v", name, got, !shown)
	}
}

func (c *plainCardRig) sales() (n int) {
	c.t.Helper()
	if err := c.dp.Db.QueryRow(`SELECT COUNT(*) FROM sales WHERE sale_type = 'sale'`).Scan(&n); err != nil {
		c.t.Fatal(err)
	}
	return n
}

func (c *plainCardRig) post(form url.Values) *httptest.ResponseRecorder {
	c.t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/pos/tender", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	c.mux.ServeHTTP(rec, req)
	return rec
}

func (c *plainCardRig) tap() *httptest.ResponseRecorder {
	return c.post(url.Values{"method": {"card"}, "amount": {"0"}})
}

// ask opens the by-hand dialog; confirm answers it with pin.
func (c *plainCardRig) ask() (tok string, body string) {
	c.t.Helper()
	rec := c.post(url.Values{"method": {"card"}, "amount": {"0"}, "by_hand": {"1"}})
	body = bodyText(rec)
	if m := regexp.MustCompile(`name="approval" value="([^"]+)"`).FindStringSubmatch(body); m != nil {
		tok = m[1]
	}
	return tok, body
}

func (c *plainCardRig) confirm(tok, pin string) *httptest.ResponseRecorder {
	return c.post(url.Values{"method": {"card"}, "amount": {"0"}, "by_hand": {"1"}, "approval": {tok}, "override_pin": {pin}})
}

func (c *plainCardRig) terminal(id, method string) *readerPlugin {
	c.t.Helper()
	rp := seedReaderPlugin(c.t, c.dp, id, method, true)
	addReader(c.t, c.dp, rp, "Front", "ref_"+method)
	return rp
}

func TestPlainCard_ShopWithoutATerminalSeesNoChange(t *testing.T) {
	c := newPlainCardRig(t)
	c.wantShown("no plugin", true)
	scan(t, c.dp)
	if rec := c.tap(); rec.Code != http.StatusOK || c.sales() != 1 {
		t.Fatalf("plain Card = %d, sales %d: %s", rec.Code, c.sales(), rec.Body.String())
	}
	seedReaderPlugin(t, c.dp, "com.example.a", "alpha", true)
	c.wantShown("plugin installed, no terminal set up", true)
}

// Until a shop hides it, the button stays beside a connected terminal.
func TestPlainCard_ShownBesideATerminalUntilTheShopHidesIt(t *testing.T) {
	c := newPlainCardRig(t)
	if _, err := c.dp.Db.Exec(`DELETE FROM settings WHERE key = ?`, data.PlainCardButtonKey); err != nil {
		t.Fatal(err)
	}
	c.terminal("com.example.a", "alpha")
	c.wantShown("never chosen", true)
	scan(t, c.dp)
	if c.tap(); c.sales() != 1 {
		t.Error("the button is shown, but its payment was refused")
	}
}

const otherDevice = "Card (other device)"

var (
	plainCardLabel = regexp.MustCompile(`(?s)data-method="card".*?>([^<]*)<span class="fee-hint"`)
	splitCardLabel = regexp.MustCompile(`<option value="card"[^>]*>([^<]*)</option>`)
	kioskCardLabel = regexp.MustCompile(`(?s)value="card" class="btn primary payment-picker-method">\s*(.*?)\s*</button>`)
)

func (c *plainCardRig) wantLabel(where, page string, re *regexp.Regexp, want string) {
	c.t.Helper()
	m := re.FindStringSubmatch(page)
	if m == nil || m[1] != want {
		c.t.Errorf("%s: plain Card reads %q, want %q", where, m, want)
	}
}

func (c *plainCardRig) get(mux *http.ServeMux, path string) string {
	c.t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		c.t.Fatalf("GET %s = %d", path, rec.Code)
	}
	return rec.Body.String()
}

// Beside a connected terminal every staff tender choice says that the plain button
// is for another card machine; the self-order kiosk does not offer it. Only the choice changes: the sale is stored as card,
// and the receipt, the journal and the report to my. still say Card.
func TestPlainCard_NamedForAnotherDeviceBesideATerminal(t *testing.T) {
	for name, tc := range map[string]struct {
		terminal bool
		want     string
	}{"no terminal": {false, "Card"}, "terminal": {true, otherDevice}} {
		t.Run(name, func(t *testing.T) {
			c := newPlainCardRig(t)
			if _, err := c.dp.Db.Exec(`DELETE FROM settings WHERE key = ?`, data.PlainCardButtonKey); err != nil {
				t.Fatal(err)
			}
			if tc.terminal {
				c.terminal("com.example.a", "alpha")
			}
			page := c.screen()
			c.wantLabel("pay screen", page, plainCardLabel, tc.want)
			c.wantLabel("split", page, splitCardLabel, tc.want)

			// Only a shop that switched the kiosk's card machine rule off can
			// see plain Card there at all.
			if err := data.NewSettingsRepo(c.dp.Db).Set(t.Context(), kioskRequirePaymentPluginKey, "false"); err != nil {
				t.Fatal(err)
			}
			methods, err := kioskCheckoutMethods(t.Context(), c.dp, data.NewPOSRepo(c.dp.Db))
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			renderKioskPaymentPicker(rec, httptest.NewRequest(http.MethodGet, "/self-order/shop", nil), c.dp.Engine, methods, "")
			if !tc.terminal {
				c.wantLabel("self-order kiosk", rec.Body.String(), kioskCardLabel, tc.want)
			} else if m := kioskCardLabel.FindStringSubmatch(rec.Body.String()); m != nil {
				t.Errorf("self-order kiosk offers plain Card beside a terminal: %q", m[1])
			}

			settings := http.NewServeMux()
			registerSettings(settings, c.dp)
			c.wantLabel("preferred method", c.get(settings, "/settings"), splitCardLabel, tc.want)

			scan(t, c.dp)
			if receipt := bodyText(c.tap()); c.sales() != 1 || strings.Contains(receipt, "other device") {
				t.Errorf("sales %d, receipt: %s", c.sales(), receipt)
			}
			var method, stored, no string
			if err := c.dp.Db.QueryRow(`SELECT p.method_id, m.name, s.receipt_no FROM payments p JOIN payment_methods m ON m.id = p.method_id
				JOIN sales s ON s.id = p.sale_id`).Scan(&method, &stored, &no); err != nil {
				t.Fatal(err)
			}
			if method != "card" || stored != "Card" {
				t.Errorf("stored as %q (%q)", method, stored)
			}
			history := http.NewServeMux()
			registerJournal(history, c.dp)
			registerRefund(history, c.dp)
			if b := c.get(history, "/journal/"+no); strings.Contains(b, "other device") || !strings.Contains(b, "<strong>Card</strong>") {
				t.Error("the journal does not say Card")
			}
			c.wantLabel("refund", c.get(history, "/refund/"+no), splitCardLabel, tc.want)
			if got := receiptMethodLabel("en", "card"); got != "Card" {
				t.Errorf("printed receipt and reports say %q", got)
			}
			report, err := json.Marshal(remotePaymentSettingsReport(t.Context(), c.dp))
			if err != nil || !strings.Contains(string(report), `"name":"Card"`) || strings.Contains(string(report), "other device") {
				t.Errorf("report to my.: %s %v", report, err)
			}
		})
	}
}

func TestPlainCard_HiddenAndRefusedBesideATerminalOfAnyPlugin(t *testing.T) {
	for _, m := range []string{"alpha", "beta"} {
		t.Run(m, func(t *testing.T) {
			c := newPlainCardRig(t)
			c.terminal("com.example."+m, m)
			c.wantShown("terminal set up", false)
			scan(t, c.dp)
			for name, post := range map[string]func() *httptest.ResponseRecorder{
				"stale page": c.tap,
				"split": func() *httptest.ResponseRecorder {
					req := httptest.NewRequest(http.MethodPost, "/api/pos/tender", strings.NewReader(tenderBody(leg("card", 120, ""))))
					req.Header.Set("Content-Type", "application/json")
					rec := httptest.NewRecorder()
					c.mux.ServeHTTP(rec, req)
					return rec
				},
			} {
				if rec := post(); c.sales() != 0 || !strings.Contains(bodyText(rec), enText(t, "pos.toast.plain_card_hidden")) {
					t.Errorf("%s = %d, sales %d: want refused with its text: %s", name, rec.Code, c.sales(), rec.Body.String())
				}
			}
			if len(c.dp.Engine.Lines()) == 0 {
				t.Error("the basket was lost")
			}
		})
	}
}

// A plugin that reaches its terminal at an address typed into its settings.
func TestPlainCard_TerminalByAddress(t *testing.T) {
	c := newPlainCardRig(t)
	rp := seedReaderPlugin(t, c.dp, "com.example.lan", "lan", true)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := c.dp.Db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO plugin_permissions (id, plugin_id, permission, granted) VALUES ('p-lan-tcp', ?, 'tcp:@setting:host:port', 1)`, rp.PluginID)
	c.wantShown("no address yet", true)
	exec(`INSERT INTO plugin_settings (id, plugin_id, key, value_json, scope, scope_id) VALUES ('s-lan', ?, 'host', '"192.0.2.10"', 'register', 'reg1')`, rp.PluginID)
	c.wantShown("address set", false)
	exec(`UPDATE plugin_settings SET value_json = '" "' WHERE id = 's-lan'`)
	c.wantShown("address removed", true)
	exec(`UPDATE plugin_settings SET value_json = '"192.0.2.10"' WHERE id = 's-lan'`)
	exec(`UPDATE plugin_permissions SET granted = 0 WHERE id = 'p-lan-tcp'`)
	c.wantShown("connection not allowed", true)
}

func TestPlainCard_BackWhenTheTerminalIsGoneOrTheShopWantsIt(t *testing.T) {
	c := newPlainCardRig(t)
	rp := c.terminal("com.example.a", "alpha")
	if err := c.dp.Settings.Set(t.Context(), data.PlainCardButtonKey, "1"); err != nil {
		t.Fatal(err)
	}
	c.wantShown("switched on by the shop", true)
	scan(t, c.dp)
	if c.tap(); c.sales() != 1 {
		t.Error("the shop switched it on, but it was refused")
	}
	if err := c.dp.Settings.Set(t.Context(), data.PlainCardButtonKey, "0"); err != nil {
		t.Fatal(err)
	}
	c.wantShown("switched off again", false)
	if _, err := c.dp.Db.Exec(`UPDATE plugins SET is_active = 0 WHERE id = ?`, rp.PluginID); err != nil {
		t.Fatal(err)
	}
	if _, err := c.dp.Db.Exec(`UPDATE plugin_entries SET is_active = 0 WHERE plugin_id = ?`, rp.PluginID); err != nil {
		t.Fatal(err)
	}
	c.wantShown("plugin off", true)
}

func TestPlainCard_ByHandNeedsAManagerForEverySale(t *testing.T) {
	c := newPlainCardRig(t)
	rp := c.terminal("com.example.a", "alpha")
	scan(t, c.dp)
	tok, body := c.ask()
	if tok == "" || c.sales() != 0 || !strings.Contains(body, "Has the customer paid") {
		t.Fatalf("dialog: token %q, sales %d: %s", tok, c.sales(), body)
	}
	if c.confirm(tok, "9999"); c.sales() != 0 {
		t.Fatal("a wrong PIN recorded the sale")
	}
	if c.post(url.Values{"method": {"card"}, "amount": {"0"}, "by_hand": {"1"}, "override_pin": {"2468"}}); c.sales() != 0 {
		t.Fatal("a PIN without the dialog recorded the sale")
	}
	tok, _ = c.ask()
	rec := c.confirm(tok, "2468")
	if rec.Code != http.StatusOK || c.sales() != 1 {
		t.Fatalf("by hand = %d, sales %d: %s", rec.Code, c.sales(), rec.Body.String())
	}
	if got := rec.Header().Get("HX-Retarget"); got != "#basket" {
		t.Errorf("the receipt goes to %q, want #basket", got)
	}
	if len(rp.authCalls()) != 0 {
		t.Error("the terminal was asked")
	}
	var ref, manager, receipt string
	if err := c.dp.Db.QueryRow(`SELECT COALESCE(p.reference, ''), a.data_json, s.receipt_no FROM payments p JOIN sales s ON s.id = p.sale_id
		JOIN audit_log a ON a.entity_type = 'sale' AND a.entity_id = s.receipt_no AND a.action = 'card_by_hand'
		WHERE p.method_id = 'card'`).Scan(&ref, &manager, &receipt); err != nil {
		t.Fatalf("mark and audit row: %v", err)
	}
	if ref != "" {
		t.Errorf("reference = %q, want none", ref)
	}
	if !c.journalSaysByHand(receipt) {
		t.Error("the journal does not say it")
	}
	scan(t, c.dp)
	if c.confirm(tok, "2468"); c.sales() != 1 {
		t.Error("one approval paid two sales")
	}
}

// The approver confirmed one amount: a changed basket needs a new approval.
func TestPlainCard_ByHandIsBoundToTheSale(t *testing.T) {
	c := newPlainCardRig(t)
	c.terminal("com.example.a", "alpha")
	scan(t, c.dp)
	tok, _ := c.ask()
	scan(t, c.dp)
	if c.confirm(tok, "2468"); c.sales() != 0 {
		t.Error("an approval for one article paid two")
	}
}

// A card payment that may have gone through is settled first.
func TestPlainCard_ByHandNotWhileAPaymentIsUnclear(t *testing.T) {
	c := newPlainCardRig(t)
	rp := c.terminal("com.example.a", "alpha")
	rp.answer = func(int) string { return "UNKNOWN" }
	scan(t, c.dp)
	c.post(url.Values{"method": {"alpha"}, "amount": {"0"}})
	if c.dp.Engine.TenderLock() == "" {
		t.Fatal("set-up: the basket is not locked")
	}
	tok, body := c.ask()
	if tok != "" || c.sales() != 0 || !strings.Contains(body, enText(t, "pos.toast.card_by_hand_unclear")) {
		t.Errorf("by hand beside an unclear payment: token %q, sales %d: %s", tok, c.sales(), body)
	}
}

// Without a hidden Card button there is no by-hand way either.
func TestPlainCard_ByHandOnlyWhereTheButtonIsHidden(t *testing.T) {
	c := newPlainCardRig(t)
	scan(t, c.dp)
	if tok, _ := c.ask(); tok != "" || c.sales() != 0 {
		t.Errorf("token %q, sales %d", tok, c.sales())
	}
}

func TestPlainCard_SettingIsInTheRegistryForTheCloud(t *testing.T) {
	s, ok := data.LookupAgentSetting(data.PlainCardButtonKey)
	if !ok || !s.RemoteWritable || s.Default != "1" || s.On != "1" || s.Off != "0" || s.MinTillVersion != "0.47.0" {
		t.Fatalf("%s = %+v, %v", data.PlainCardButtonKey, s, ok)
	}
	if shopWideLockRegions[s.Region] != data.PlainCardButtonKey {
		t.Errorf("region %q is not locked with its key", s.Region)
	}
}

func (c *plainCardRig) journalSaysByHand(receipt string) bool {
	c.t.Helper()
	mux := http.NewServeMux()
	registerJournal(mux, c.dp)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/journal/"+receipt, nil))
	if rec.Code != http.StatusOK {
		c.t.Fatalf("journal %s = %d", receipt, rec.Code)
	}
	return strings.Contains(rec.Body.String(), `data-testid="journal-payment-by-hand"`)
}

// The journal names a manager only for a payment a manager confirmed. The Split
// reference is free text, so nothing typed there may look like it: it is shown
// as what it is, a reference.
func TestPlainCard_NothingTypedLooksConfirmed(t *testing.T) {
	c := newPlainCardRig(t)
	for i, typed := range []string{"entered_by_hand", "card_by_hand", enText(t, "journal.detail.card_by_hand")} {
		scan(t, c.dp)
		body, _ := json.Marshal(map[string]any{"by_hand": true, "payments": []map[string]any{
			{"method": "card", "amount": 120, "reference": typed, "by_hand": true}}})
		req := httptest.NewRequest(http.MethodPost, "/api/pos/tender", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		c.mux.ServeHTTP(rec, req)
		if c.sales() != i+1 {
			t.Fatalf("%q: %d %s", typed, rec.Code, rec.Body.String())
		}
		var receipt string
		if err := c.dp.Db.QueryRow(`SELECT s.receipt_no FROM sales s JOIN payments p ON p.sale_id = s.id WHERE p.reference = ?`, typed).Scan(&receipt); err != nil {
			t.Fatal(err)
		}
		if c.journalSaysByHand(receipt) {
			t.Errorf("%q: the journal says a manager confirmed it", typed)
		}
	}
	if n := countRows(t, c.dp, `SELECT COUNT(*) FROM audit_log WHERE action = 'card_by_hand'`); n != 0 {
		t.Errorf("%d audit rows", n)
	}
}

// A sale of an additional till keeps the mark on the main till; a typed text
// does not become one on the way.
func TestPlainCard_ByHandReachesTheMainTill(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	repo := data.NewPOSRepo(dp.Db)
	for id, byHand := range map[string]bool{"r-hand": true, "r-typed": false} {
		j := seedJournalSale(id, "T2-"+id, "sale", "", "itm1", 1, 100)
		j.Sale.Payments = []data.SaleDetailPayment{{Method: "card", Amount: 100, ByHand: byHand}}
		if !byHand {
			j.Sale.Payments[0].Reference = "entered_by_hand"
		}
		wire, err := json.Marshal(j)
		if err != nil {
			t.Fatal(err)
		}
		var got journalSale
		if err := json.Unmarshal(wire, &got); err != nil {
			t.Fatal(err)
		}
		if applied, why, err := applyJournal(t.Context(), dp, "till-1", got); err != nil || !applied {
			t.Fatalf("%s: applied=%v %s %v", id, applied, why, err)
		}
		d, ok, err := repo.GetSaleDetailByID(t.Context(), id)
		if err != nil || !ok || len(d.Payments) != 1 || d.Payments[0].ByHand != byHand {
			t.Errorf("%s on the main till: %+v %v %v", id, d.Payments, ok, err)
		}
	}
}
