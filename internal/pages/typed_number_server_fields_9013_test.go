package pages

import (
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/catalog"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pluginview"
)

// typed9013 writes s as an Arabic keyboard would: own digits and ٫.
func typed9013(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= '0' && r <= '9':
			return '٠' + (r - '0')
		case r == '.':
			return '٫'
		}
		return r
	}, s)
}

// stored9013 reads what a post left behind.
func stored9013(t *testing.T, dp *common.Deps, query string, args ...any) string {
	t.Helper()
	var v string
	if err := dp.Db.QueryRow(query, args...).Scan(&v); err != nil {
		return "nothing stored: " + err.Error()
	}
	return v
}

func catalogMux9013(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	t.Setenv("UT_AUTH", "off")
	chdirRoot(t)
	initPagesI18n(t)
	db := openPagesTestDB(t)
	t.Cleanup(func() { db.Close() })
	seedForPages(t, db)
	dp := &common.Deps{Db: db, State: common.RuntimeState{Theme: "default", Currency: "GBP"}}
	mux := http.NewServeMux()
	catalog.Register(mux, dp)
	return mux, dp
}

// Every registry row read by the server: the field posted in own digits stores
// what the same value in Latin digits stores.
func TestTypedNumberFields_ServerFieldsReadOwnDigits(t *testing.T) {
	// in returns the Latin value as this run types it.
	type post = func(t *testing.T, in func(string) string) string
	settingPost := func(key, value, stored string) post {
		return func(t *testing.T, in func(string) string) string {
			f := setupV2Plugin(t, nil)
			form := validV2Form()
			form.Set(key, in(value))
			f.post(t, form, true)
			return f.raw(t, stored)
		}
	}
	pluginScreen := func(kind, value string) post {
		return func(t *testing.T, in func(string) string) string {
			s, err := pluginview.DecodeForm(map[string][]string{"_action": {"save"}, "_kind.n": {kind}, "n": {in(value)}}, 2, "GBP", "en")
			if err != nil || len(s.Invalid) != 0 {
				return fmt.Sprintf("invalid: %v %v", s.Invalid, err)
			}
			return fmt.Sprintf("%v", s.Values["n"])
		}
	}
	promotion := func(kind, field, value string) post {
		return func(t *testing.T, in func(string) string) string {
			mux, dp := newPromotionsTestMux(t)
			postForm(mux, "/api/promotions", url.Values{"code": {"OWN9013"}, "type": {kind}, field: {in(value)}}, &mgrUser)
			return stored9013(t, dp, `SELECT value FROM promotions WHERE code = 'OWN9013'`)
		}
	}
	fee := func(field, value string) post {
		return func(t *testing.T, in func(string) string) string {
			mux, _, dp := newFullAuthDeps(t)
			form := url.Values{"method": {"card"}, "percent": {"1"}, "fixed": {"0.10"}}
			form.Set(field, in(value))
			postForm(mux, "/api/settings/payments-fee", form, &mgrUser)
			raw, _, _ := dp.Settings.Get(t.Context(), "payments.fee.card")
			return raw
		}
	}
	taxCode := func(field, column, value string) post {
		return func(t *testing.T, in func(string) string) string {
			t.Setenv("UT_AUTH", "off")
			mux, dp := newTaxCodesTestDeps(t)
			form := url.Values{"name": {"Own 9013"}, "rate": {"20"}, "takeawayRate": {"5"}}
			form.Set(field, in(value))
			postForm(mux, "/api/catalog/tax-codes", form, &mgrUser)
			return stored9013(t, dp, `SELECT `+column+` FROM tax_codes WHERE name = 'Own 9013'`)
		}
	}
	const itemCost = `SELECT cost_price FROM items WHERE id = 'itm1'`

	cases := map[string]post{
		"pages/catalog.html|netQuantityValue": func(t *testing.T, in func(string) string) string {
			mux, dp := catalogMux9013(t)
			postForm(mux, "/api/catalog/item", url.Values{"name": {"Own 9013"}, "price": {"200"}, "netQuantityValue": {in("45")}, "netQuantityUnit": {"g"}}, nil)
			return stored9013(t, dp, `SELECT net_quantity_value FROM items WHERE name = 'Own 9013'`)
		},
		"pages/country_settings.html|tax_rate_pct": func(t *testing.T, in func(string) string) string {
			t.Setenv("UT_AUTH", "off")
			mux, repo, _ := newCountrySettingsTestMux(t)
			postForm(mux, "/api/country-settings", url.Values{"code": {"ZZ"}, "currency": {"GBP"}, "currency_symbol": {"£"},
				"tax_rate_pct": {in("7.5")}, "archive_min_days": {fmt.Sprint(data.GlobalArchiveMinDays)}}, nil)
			row, ok, err := repo.Get(t.Context(), "ZZ")
			if err != nil || !ok {
				return fmt.Sprintf("nothing stored: %v", err)
			}
			return fmt.Sprint(row.TaxRateBP)
		},
		"pages/inventory.html|quantity": func(t *testing.T, in func(string) string) string {
			mux, dp := newInventoryAPITestDeps(t)
			form := url.Values{"type": {"adjust"}, "item_id": {"itm1"}, "location_id": {"loc_main"}, "quantity": {"-" + in("4.5")}, "reason": {"r"}}
			postInvForm(t, mux, "/api/inventory/receipt", form.Encode(), "")
			return stored9013(t, dp, `SELECT quantity FROM stock_movements WHERE item_id = 'itm1'`)
		},
		"pages/modifiers.html|priceDeltaMajor": func(t *testing.T, in func(string) string) string {
			mux, dp := catalogMux9013(t)
			if _, err := data.NewModifierRepo(dp.Db).CreateGroup(t.Context(), "g9013", "Milk", false, 0, 1, 0); err != nil {
				t.Fatal(err)
			}
			postForm(mux, "/api/catalog/modifier-option", url.Values{"groupId": {"g9013"}, "name": {"Oat"}, "priceDeltaMajor": {in("45.00")}, "isActive": {"1"}}, nil)
			return stored9013(t, dp, `SELECT price_delta_minor FROM item_modifier_options WHERE group_id = 'g9013'`)
		},
		"pages/plugin_settings.html|takeaway_pct_{{ .TaxCodeID }}": func(t *testing.T, in func(string) string) string {
			t.Setenv("UT_AUTH", "off")
			mux, dp := newPluginSettingsTestDeps(t)
			seedTaxCode(t, dp, "tax_19", "Standard VAT", 1900, nil)
			seedPluginSetting(t, dp, "p1", "takeaway_rate_overrides", `{}`, "global")
			postFormHtmx(mux, "/api/plugins/p1/settings", url.Values{"setting_takeaway_typed": {"1"}, "takeaway_pct_tax_19": {in("7.5")}}, nil)
			return stored9013(t, dp, `SELECT value_json FROM plugin_settings WHERE key = 'takeaway_rate_overrides'`)
		},
		// One key, three kinds: percent, money and number settings.
		"pages/plugin_settings.html|setting_{{ .Key }}": func(t *testing.T, in func(string) string) string {
			return settingPost("setting_discount", "7.5", "discount")(t, in) + " " +
				settingPost("setting_fee", "45.00", "fee")(t, in) + " " +
				settingPost("setting_max_items", "45", "max_items")(t, in)
		},
		"pages/promotions.html|value_amount":  promotion("amount", "value_amount", "45.00"),
		"pages/promotions.html|value_percent": promotion("percent", "value_percent", "7.5"),
		"pages/refund.html|hand_total": func(t *testing.T, in func(string) string) string {
			m := newMoneyRig(t, 2, "GBP")
			code, body := m.byHand(1, "0042", url.Values{"hand_total": {in(minorToDecimal(120, 2))}})
			if code != http.StatusOK {
				return fmt.Sprintf("refused: %d %s", code, body)
			}
			return fmt.Sprint(m.booked("demopay"))
		},
		"pages/settings.html|percent":       fee("percent", "1.75"),
		"pages/settings.html|fixed":         fee("fixed", "45.00"),
		"pages/tax_codes.html|rate":         taxCode("rate", "rate_basis_points", "7.5"),
		"pages/tax_codes.html|takeawayRate": taxCode("takeawayRate", "takeaway_rate_basis_points", "7.5"),
		"pages/voucher_detail.html|new_balance": func(t *testing.T, in func(string) string) string {
			mux, dp := newVoucherImportTestMux(t)
			repo := data.NewPOSRepo(dp.Db)
			vSeed(t, repo, data.Voucher{ID: "GS-1", OriginalAmountMinor: 9000, CreatedAt: "2026-10-01T10:00:00Z"})
			postFormAt(mux, "/vouchers/GS-1/adjust", adjForm("6f1c1b2e-6a43-4c55-9d4e-0d3f3a1d9013", "9000", in("45.00"), "typo"), &vManager, true)
			return fmt.Sprint(vBalance(t, repo, "GS-1").BalanceMinor)
		},
		"pages/voucher_detail.html|amount": func(t *testing.T, in func(string) string) string {
			mux, dp := newTopUpTestDeps(t)
			topUpSeedVoucher(t, dp, "GS-1", 1000)
			postFormAt(mux, "/vouchers/GS-1/top-up", url.Values{"amount": {in("45.00")}}, &vManager, true)
			lines := dp.Engine.Lines()
			if len(lines) != 1 {
				return "no line"
			}
			return fmt.Sprint(lines[0].PriceCents.Minor())
		},
		"partials/basket.html|discount": func(t *testing.T, in func(string) string) string {
			mux, key, lines, _ := seedPricedLine(t, 1)
			postFormHtmx(mux, "/api/pos/line", url.Values{"key": {key}, "discount": {in("45")}}, &mgrUser)
			return fmt.Sprint(lines()[0].LineDiscount.Minor())
		},
		"partials/basket.html|qty": func(t *testing.T, in func(string) string) string {
			mux, key, lines, _ := seedPricedLine(t, 1)
			postFormHtmx(mux, "/api/pos/line", url.Values{"key": {key}, "qty": {in("45")}}, &mgrUser)
			return fmt.Sprint(lines()[0].Qty)
		},
		"partials/cash_given.html|given": func(t *testing.T, in func(string) string) string {
			mux, dp := newFiscalSignDeps(t)
			t.Cleanup(plugins.SharedBus(dp.Db).ResetSubscribers)
			if _, err := dp.Engine.Scan("ABC"); err != nil {
				t.Fatal(err)
			}
			postTenderForm(t, mux, url.Values{"method": {"cash"}, "given": {in("45.00")}}.Encode())
			return stored9013(t, dp, `SELECT amount || '/' || change_given FROM payments`)
		},
		"partials/catalog_variants.html|cost": func(t *testing.T, in func(string) string) string {
			mux, dp := catalogMux9013(t)
			postForm(mux, "/api/catalog/item-cost", url.Values{"panelItem": {"itm1"}, "cost": {in("45.00")}}, nil)
			return stored9013(t, dp, itemCost)
		},
		"partials/payment_attention.html|provider_total": func(t *testing.T, in func(string) string) string {
			m, _, unknown := unknownRefundRig(t)
			leg := m.lastLeg(t, unknown.RequestID)
			pic, err := refundPictureOf(t.Context(), m.dp, leg)
			if err != nil {
				t.Fatal(err)
			}
			var totals []string
			for i, p := range pic.Payments {
				total := p.Recorded
				if i == 0 {
					total += pic.Loose
				}
				if i == pic.This.On {
					total += leg.AmountMinor
				} else if pic.This.On < 0 {
					total += pic.Split[i]
				}
				totals = append(totals, in(minorToDecimal(total, saleCurrencyDecimals(leg.Currency))))
			}
			send := func(extra url.Values) string {
				form := url.Values{"request_id": {unknown.RequestID}, "decision": {"total"}, "provider_total": totals}
				for k, v := range extra {
					form[k] = v
				}
				req := httptest.NewRequest(http.MethodPost, "/api/pay/legs/resolve", strings.NewReader(form.Encode()))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				rec := httptest.NewRecorder()
				m.mux.ServeHTTP(rec, req)
				return html.UnescapeString(rec.Body.String())
			}
			seen := regexp.MustCompile(`name="total_seen" value="([^"]+)"`).FindStringSubmatch(send(nil))
			if seen == nil {
				return "no confirmation: totals were not read"
			}
			send(url.Values{"total_seen": {seen[1]}, "override_pin": {"2468"}})
			var booked int64
			if err := m.dp.Db.QueryRow(`SELECT COALESCE(SUM(p.amount), 0) FROM payments p JOIN sales s ON s.id = p.sale_id WHERE s.sale_type = 'return' AND s.status = 'completed'`).Scan(&booked); err != nil {
				t.Fatal(err)
			}
			if m.returns(t) != 1 {
				return "no return booked"
			}
			return fmt.Sprintf("booked=%d seen=%s", booked, seen[1])
		},
		"partials/pluginview/controls.html|{{ .Name }}":               pluginScreen("money", "45.00"),
		"partials/pluginview/controls.html|{{ .Name }}|qtypattern":    pluginScreen("number", "45"),
		"partials/pluginview/controls.html|{{ .Name }}|numberpattern": pluginScreen("number", "4.5"),
	}

	for key, row := range typedNumberFields {
		if row.reader == readServer && cases[key] == nil {
			t.Errorf("server-read field %q has no posting case", key)
		}
	}
	for key, run := range cases {
		if typedNumberFields[key].reader != readServer {
			t.Errorf("posting case %q is not a server row of the registry", key)
		}
		t.Run(key, func(t *testing.T) {
			t.Cleanup(func() { httpx.InitCurrency("GBP") })
			var latin, own string
			t.Run("latin", func(t *testing.T) { latin = run(t, func(s string) string { return s }) })
			t.Run("own", func(t *testing.T) { own = run(t, typed9013) })
			t.Logf("stored: %s", latin)
			if latin != own || strings.HasPrefix(latin, "nothing") || strings.HasPrefix(latin, "invalid") || strings.HasPrefix(latin, "refused") || strings.HasPrefix(latin, "no ") {
				t.Errorf("Latin stored %q, own digits stored %q", latin, own)
			}
		})
	}
}
