package pages

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#9013: typed Arabic and Persian digits in quantity fields.

func TestLineHandler_OwnDigitQuantity(t *testing.T) {
	cashier := &auth.User{ID: "cashier-1", Role: "cashier"}
	for _, c := range []struct {
		text string
		want float64
	}{{"٣", 3}, {"۳", 3}, {"١٫٥", 1.5}, {"٤٫٥", 4.5}} {
		mux, key, lines, _ := seedPricedLine(t, 1)
		rec := postFormHtmx(mux, "/api/pos/line", url.Values{"key": {key}, "qty": {c.text}}, cashier)
		if rec.Code != http.StatusOK || len(lines()) != 1 || lines()[0].Qty != c.want {
			t.Errorf("qty %q: code %d lines %+v, want qty %v", c.text, rec.Code, lines(), c.want)
		}
	}
}

// Only an explicit zero removes a line; anything unreadable is refused and
// the line stays.
func TestLineHandler_OwnDigitQuantityUnreadableKeepsTheLine(t *testing.T) {
	cashier := &auth.User{ID: "cashier-1", Role: "cashier"}
	for _, text := range []string{"١٬٠", "٣٬٠", "٫", "،", "٠،٥", "١٫٢٫٣", "-١", "-٠٫٥"} {
		mux, key, lines, shrink := seedPricedLine(t, 2)
		rec := postFormHtmx(mux, "/api/pos/line", url.Values{"key": {key}, "qty": {text}}, cashier)
		if rec.Code != http.StatusBadRequest || len(lines()) != 1 || lines()[0].Qty != 2 || shrink() != 0 {
			t.Errorf("qty %q: code %d lines %+v, want 400 and the line unchanged", text, rec.Code, lines())
		}
	}
}

// ٠ is 0: the same manager gate, reason and audit row.
func TestLineHandler_OwnDigitZeroIsGatedAsZero(t *testing.T) {
	for i, text := range []string{"0", "٠", "۰"} {
		mux, dp := newPOSMuxRealSession(t)
		mgrID, blockedID := newElevationTestPrincipals(t, dp, "mgr-zero-9013", "cashier-zero-9013", "445566")
		if _, err := dp.Engine.ScanQty("ABC", 2); err != nil {
			t.Fatal(err)
		}
		key := dp.Engine.Basket().Lines[0].LineKey
		cashier := &auth.User{ID: blockedID, Role: "cashier"}
		prompt := postFormHtmx(mux, "/api/pos/line", url.Values{"key": {key}, "qty": {text}}, cashier)
		if !isElevationPrompt(prompt) || len(dp.Engine.Basket().Lines) != 1 {
			t.Fatalf("case %d qty %q: want a manager prompt and an untouched line, got %d", i, text, prompt.Code)
		}
		retry := promptHiddenFields(t, prompt.Body.String())
		retry.Set("override_pin", "445566")
		rec := postFormHtmx(mux, "/api/pos/line", retry, cashier)
		if rec.Code != http.StatusOK || len(dp.Engine.Basket().Lines) != 0 {
			t.Fatalf("qty %q approved: code %d lines %+v", text, rec.Code, dp.Engine.Basket().Lines)
		}
		var qty float64
		var reason, approver string
		if err := dp.Db.QueryRow(`SELECT reason_category, approver_id, quantity FROM shrinkage_events`).Scan(&reason, &approver, &qty); err != nil {
			t.Fatalf("qty %q: shrinkage row: %v", text, err)
		}
		if reason != "void" || approver != mgrID || qty != 2 {
			t.Errorf("qty %q: shrinkage %s/%s/%v, want void/%s/2", text, reason, approver, qty, mgrID)
		}
		var n int
		if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_type='pos_line' AND blocked_actor_id=?`, blockedID).Scan(&n); err != nil || n != 1 {
			t.Errorf("qty %q: %d elevated audit rows (%v), want 1", text, n, err)
		}
	}
}

func TestStockReceipt_OwnDigitQuantity(t *testing.T) {
	for _, c := range []struct {
		kind, text string
		want       float64
	}{{"receive", "٤٥", 45}, {"adjust", "-٤٥", -45}, {"receive", "٤٫٥", 4.5}, {"adjust", "-۴۵", -45}} {
		mux, dp := newInventoryAPITestDeps(t)
		form := url.Values{"type": {c.kind}, "item_id": {"itm1"}, "location_id": {"loc_main"}, "quantity": {c.text}, "reason": {"r"}}
		rec := postInvForm(t, mux, "/api/inventory/receipt", form.Encode(), "")
		if rec.Code != http.StatusOK {
			t.Errorf("%s %q: %d %s", c.kind, c.text, rec.Code, rec.Body.String())
			continue
		}
		var qty float64
		if err := dp.Db.QueryRow(`SELECT quantity FROM stock_movements WHERE item_id = 'itm1'`).Scan(&qty); err != nil || qty != c.want {
			t.Errorf("%s %q: stored %v (%v), want %v", c.kind, c.text, qty, err, c.want)
		}
	}
}

func TestStockReceipt_UnreadableQuantityIsRefused(t *testing.T) {
	for _, text := range []string{"١٬٠", "٤٥،٠", "٫", "NaN", "Inf", "-inf"} {
		mux, dp := newInventoryAPITestDeps(t)
		form := url.Values{"type": {"adjust"}, "item_id": {"itm1"}, "location_id": {"loc_main"}, "quantity": {text}, "reason": {"r"}}
		rec := postInvForm(t, mux, "/api/inventory/receipt", form.Encode(), "")
		var n int
		if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM stock_movements WHERE item_id = 'itm1'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusBadRequest || n != 0 {
			t.Errorf("quantity %q: code %d, %d movements; want 400 and none", text, rec.Code, n)
		}
	}
}

// A plugin setting of kind number is read in own digits; money and percent
// go to their own readers untouched (٫ must become the locale's mark there).
func TestParseSettingNumber_OwnDigits(t *testing.T) {
	for _, c := range []struct {
		kind, text, locale string
		decimals           int
		want               int64
	}{
		{plugins.SettingTypeNumber, "٤٥", "ar", 2, 45},
		{plugins.SettingTypeNumber, "-۴۵", "fa", 2, -45},
		{plugins.SettingTypeMoney, "٤٥٫٠٠", "ar", 2, 4500},
		{plugins.SettingTypeMoney, "١٫٢٥٠", "tr", 3, 1250},
		{plugins.SettingTypeMoney, "١٫٢٥٠", "fr", 3, 1250},
		{plugins.SettingTypePercent, "٧٫٥", "tr", 2, 750},
	} {
		got, err := parseSettingNumber(c.kind, c.text, c.decimals, c.locale)
		if err != nil || got != c.want {
			t.Errorf("%s %q (%s): %d, %v; want %d", c.kind, c.text, c.locale, got, err, c.want)
		}
	}
	for _, text := range []string{"١٬٢٣٤", "٤٫٥", "٤٥،٠", "٫"} {
		if got, err := parseSettingNumber(plugins.SettingTypeNumber, text, 2, "ar"); err == nil {
			t.Errorf("number %q = %d, want a refusal", text, got)
		}
	}
}

// ut-docs#9013: no silent default. A scan quantity that cannot be read is
// refused, never read as 1.
func TestScanHandler_OwnDigitQuantity(t *testing.T) {
	for _, c := range []struct {
		text string
		code int
		want float64 // 0: nothing added
	}{
		{"", http.StatusOK, 1}, {"٣", http.StatusOK, 3}, {"۱٫۵", http.StatusOK, 1.5},
		{"١٬٠", http.StatusBadRequest, 0}, {"٠", http.StatusBadRequest, 0}, {"0", http.StatusBadRequest, 0},
		{"-٢", http.StatusBadRequest, 0}, {"abc", http.StatusBadRequest, 0},
	} {
		mux, dp := newPOSMuxRealSession(t)
		deactivateSeededVariant(t, dp) // else the scan asks which variant
		rec := postFormHtmx(mux, "/api/pos/scan", url.Values{"code": {"ABC"}, "qty": {c.text}}, &auth.User{ID: "cashier-1", Role: "cashier"})
		var got float64
		if ls := dp.Engine.Basket().Lines; len(ls) == 1 {
			got = ls[0].Qty
		}
		if rec.Code != c.code || got != c.want {
			t.Errorf("scan qty %q: code %d, line qty %v; want %d, %v", c.text, rec.Code, got, c.code, c.want)
		}
	}
}

// An unreadable line discount is refused; it must not clear the discount the
// line already has.
func TestLineHandler_OwnDigitDiscount(t *testing.T) {
	cashier := &auth.User{ID: "mgr-disc-9013", Role: "manager"}
	for _, c := range []struct {
		text string
		code int
		want int64
	}{
		{"٥", http.StatusOK, 5}, {"۷", http.StatusOK, 7}, {"", http.StatusOK, 0},
		{"١٬٠", http.StatusBadRequest, 20}, {"٤٫٥", http.StatusBadRequest, 20},
		{"-١", http.StatusBadRequest, 20}, {"abc", http.StatusBadRequest, 20}, {"،", http.StatusBadRequest, 20},
	} {
		mux, key, lines, _ := seedPricedLine(t, 1)
		first := postFormHtmx(mux, "/api/pos/line", url.Values{"key": {key}, "qty": {"1"}, "discount": {"20"}}, cashier)
		if first.Code != http.StatusOK || lines()[0].LineDiscount.Minor() != 20 {
			t.Fatalf("seed discount: %d %+v", first.Code, lines())
		}
		rec := postFormHtmx(mux, "/api/pos/line", url.Values{"key": {key}, "qty": {"1"}, "discount": {c.text}}, cashier)
		if rec.Code != c.code || lines()[0].LineDiscount.Minor() != c.want {
			t.Errorf("discount %q: code %d, discount %v; want %d, %d", c.text, rec.Code, lines()[0].LineDiscount, c.code, c.want)
		}
	}
}

// The refusal says what was wrong: the basket comes back with the number
// message, not a bare 400 the page can only show as "something went wrong".
func TestLineHandler_UnreadableNumberSaysWhy(t *testing.T) {
	initAuthTestI18n(t)
	cashier := &auth.User{ID: "mgr-why-9013", Role: "manager"}
	for _, field := range []string{"qty", "discount"} {
		mux, key, _, _ := seedPricedLine(t, 1)
		rec := postFormHtmx(mux, "/api/pos/line", url.Values{"key": {key}, field: {"١٬٠"}}, cashier)
		body := rec.Body.String()
		if rec.Code != http.StatusBadRequest || !strings.Contains(body, `id="basket"`) ||
			!strings.Contains(body, httpx.T("en", "osk.invalid_number")) {
			t.Errorf("%s: code %d, want 400 with the basket and the number message: %s", field, rec.Code, body)
		}
	}
}
