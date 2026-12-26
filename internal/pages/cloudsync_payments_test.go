package pages

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Payment settings from my. (ut-docs#8963): the default method, tips and the
// fee hints of each method.

func paymentReport(t *testing.T, d *common.Deps) (out struct {
	DefaultMethod string `json:"default_method"`
	TipsEnabled   bool   `json:"tips_enabled"`
	TipPresets    string `json:"tip_presets"`
	Methods       []struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Voucher    bool   `json:"voucher"`
		PercentBP  int64  `json:"percent_bp"`
		FixedMinor int64  `json:"fixed_minor"`
	} `json:"methods"`
}) {
	t.Helper()
	b, err := json.Marshal(remotePaymentSettingsReport(t.Context(), d))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPaymentSettings8963_ReportAndChange(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	ctx := t.Context()
	r := paymentReport(t, d)
	if len(r.Methods) == 0 || r.TipsEnabled || r.TipPresets != "10,15,20" || r.DefaultMethod != "" {
		t.Fatalf("untouched till reports %+v", r)
	}
	for _, m := range r.Methods {
		if m.Name == "" || m.Name == "tender.cash" {
			t.Errorf("method %s has no readable name: %q", m.ID, m.Name)
		}
	}
	msg, err := cloudSetPaymentSettings(ctx, d, cloudsync.ShopSetupPayload{
		"default_method": "card", "tips_enabled": true, "tip_presets": "5, 12.50",
		"fees": `[{"method":"card","percent_bp":175,"fixed_minor":20}]`,
	})
	if err != nil {
		t.Fatalf("%s %v", msg, err)
	}
	r = paymentReport(t, d)
	if r.DefaultMethod != "card" || !r.TipsEnabled || r.TipPresets != "5,12.5" {
		t.Fatalf("after the change %+v", r)
	}
	for _, m := range r.Methods {
		if m.ID == "card" && (m.PercentBP != 175 || m.FixedMinor != 20) {
			t.Errorf("fee of card %+v", m)
		}
	}
	// The sale screen reads the same row the till's own form writes.
	if raw, _, _ := d.Settings.Get(ctx, "payments.fee.card"); raw != `{"bp":175,"fixed":20}` {
		t.Errorf("stored fee %s", raw)
	}
	var n int
	if err := d.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'cloud_payment_settings_set'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("audit rows %d %v", n, err)
	}
	// A partial change leaves the rest alone; "" clears the default.
	if _, err := cloudSetPaymentSettings(ctx, d, cloudsync.ShopSetupPayload{"default_method": ""}); err != nil {
		t.Fatal(err)
	}
	if r = paymentReport(t, d); r.DefaultMethod != "" || !r.TipsEnabled {
		t.Fatalf("partial change %+v", r)
	}
}

func TestPaymentSettings8963_RefusesWithoutWriting(t *testing.T) {
	for name, c := range map[string]struct {
		p   cloudsync.ShopSetupPayload
		key string
	}{
		"empty":            {cloudsync.ShopSetupPayload{}, "payment_settings.error.invalid"},
		"unknown default":  {cloudsync.ShopSetupPayload{"default_method": "nope"}, "payment_settings.error.unknown_method"},
		"external default": {cloudsync.ShopSetupPayload{"default_method": "card_external"}, "payment_settings.error.unknown_method"},
		"unknown fee":      {cloudsync.ShopSetupPayload{"tips_enabled": true, "fees": `[{"method":"nope","percent_bp":1,"fixed_minor":0}]`}, "payment_settings.error.unknown_method"},
		"fee over 100 %":   {cloudsync.ShopSetupPayload{"tips_enabled": true, "fees": `[{"method":"card","percent_bp":10001,"fixed_minor":0}]`}, "payment_settings.error.fee_range"},
		"negative fee":     {cloudsync.ShopSetupPayload{"tips_enabled": true, "fees": `[{"method":"card","percent_bp":0,"fixed_minor":-1}]`}, "payment_settings.error.fee_range"},
		"one bad tip":      {cloudsync.ShopSetupPayload{"tips_enabled": true, "tip_presets": "10,abc"}, "payment_settings.error.tip_presets"},
		"six tips":         {cloudsync.ShopSetupPayload{"tips_enabled": true, "tip_presets": "1,2,3,4,5,6"}, "payment_settings.error.tip_presets"},
		"wrong type":       {cloudsync.ShopSetupPayload{"tips_enabled": "yes"}, "payment_settings.error.invalid"},
	} {
		t.Run(name, func(t *testing.T) {
			d := newCloudSyncTestDeps(t)
			_, err := cloudSetPaymentSettings(t.Context(), d, c.p)
			var re *cloudsync.ReasonError
			if !errors.As(err, &re) || re.Key != c.key {
				t.Fatalf("err %v, want reason %s", err, c.key)
			}
			if paymentReport(t, d).TipsEnabled {
				t.Fatal("a refused change was partly written")
			}
		})
	}
	d := newCloudSyncTestDeps(t)
	_ = d.Settings.Set(t.Context(), "sync.primary_url", "https://main.local")
	if _, err := cloudSetPaymentSettings(t.Context(), d, cloudsync.ShopSetupPayload{"tips_enabled": true}); err == nil {
		t.Fatal("an additional till took a shop-wide payment setting")
	}
}
