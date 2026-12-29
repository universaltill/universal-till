package pages

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// Payment settings from my. (ut-docs#8963): which method comes first, tips at
// checkout, and what each method costs the shop. The rules are the Settings
// page's own. A fee is a hint for the cashier: no customer is charged it and
// no provider hears of it, so nothing here can move money.

const (
	keyPaymentsDefault   = "payments.default_method"
	keyPaymentsFeePrefix = "payments.fee."

	paymentSettingsInvalid       = "payment_settings.error.invalid"
	paymentSettingsUnknownMethod = "payment_settings.error.unknown_method"
	paymentSettingsFeeRange      = "payment_settings.error.fee_range"
	paymentSettingsTipPresets    = "payment_settings.error.tip_presets"

	paymentFeeMaxFixedMinor = 1_000_000_00
)

// paymentFee is a payments.fee.<method> row, as the sale screen reads it.
type paymentFee struct {
	BP    int64 `json:"bp"`
	Fixed int64 `json:"fixed"`
}

type paymentMethodReport struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Voucher    bool   `json:"voucher"`
	PercentBP  int64  `json:"percent_bp"`
	FixedMinor int64  `json:"fixed_minor"`
}

type paymentSettingsReport struct {
	DefaultMethod string                `json:"default_method"`
	TipsEnabled   bool                  `json:"tips_enabled"`
	TipPresets    string                `json:"tip_presets"`
	Methods       []paymentMethodReport `json:"methods"`
}

// remotePaymentSettingsReport is the check-in report of `payment_settings`:
// what the till applies, not the raw rows (unset tips follow the shop type).
func remotePaymentSettingsReport(ctx context.Context, d *common.Deps) any {
	methods, err := data.NewPOSRepo(d.Db).ListActivePaymentMethods(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: payment methods report: %v", err)
		return nil
	}
	fees, err := d.Settings.GetByPrefix(ctx, keyPaymentsFeePrefix)
	if err != nil {
		logging.L().Warnf("cloudsync: payment fees report: %v", err)
		return nil
	}
	def, _, _ := d.Settings.Get(ctx, keyPaymentsDefault)
	out := paymentSettingsReport{
		DefaultMethod: strings.TrimSpace(def), TipsEnabled: common.TipsEnabled(ctx, d.Settings),
		TipPresets: pos.FormatTipPresets(common.TipPresetBPs(ctx, d.Settings)), Methods: []paymentMethodReport{},
	}
	for _, m := range withoutExternalCardMethod(methods) {
		var f paymentFee
		_ = json.Unmarshal([]byte(fees[keyPaymentsFeePrefix+m.ID]), &f) // absent or unreadable: no hint, as on the sale screen
		out.Methods = append(out.Methods, paymentMethodReport{
			ID: m.ID, Name: httpx.T(httpx.DefaultLocale(), m.Name), PercentBP: f.BP, FixedMinor: f.Fixed,
			Voucher: strings.EqualFold(strings.TrimSpace(m.Type), "voucher"),
		})
	}
	return out
}

func paymentSettingsRefusal(key, msg string) error {
	return &cloudsync.ReasonError{Key: key, Message: msg}
}

// cloudSetPaymentSettings applies set_payment_settings: {default_method?,
// tips_enabled?, tip_presets?, fees?}; fees is a JSON array of {method,
// percent_bp, fixed_minor} in a string. All of it or nothing.
func cloudSetPaymentSettings(ctx context.Context, d *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	def, ok1 := p.Str("default_method")
	tips, ok2 := p.Bool("tips_enabled")
	presets, ok3 := p.Str("tip_presets")
	rawFees, ok4 := p.Str("fees")
	if !ok1 || !ok2 || !ok3 || !ok4 || (def == nil && tips == nil && presets == nil && rawFees == nil) {
		return "", paymentSettingsRefusal(paymentSettingsInvalid, "the payment settings change is empty or has the wrong form")
	}
	methods, err := data.NewPOSRepo(d.Db).ListActivePaymentMethods(ctx)
	if err != nil {
		return "", err
	}
	known := map[string]bool{}
	for _, m := range withoutExternalCardMethod(methods) {
		known[m.ID] = true
	}
	kv := map[string]string{}
	if def != nil {
		if *def != "" && !known[*def] {
			return "", paymentSettingsRefusal(paymentSettingsUnknownMethod, "this till has no such payment method")
		}
		kv[keyPaymentsDefault] = *def
	}
	if tips != nil {
		kv[common.KeyTipsEnabled] = "0"
		if *tips {
			kv[common.KeyTipsEnabled] = "1"
		}
	}
	if presets != nil {
		// Stricter than the local form, which drops a bad entry in front of
		// the operator: here nobody would see that one is missing.
		bps := pos.ParseTipPresetList(*presets)
		if len(bps) == 0 || len(bps) != len(strings.Split(*presets, ",")) {
			return "", paymentSettingsRefusal(paymentSettingsTipPresets, "enter one to five different tip percentages above 0 and up to 100")
		}
		kv[common.KeyTipPresets] = pos.FormatTipPresets(bps)
	}
	if rawFees != nil {
		var fees []struct {
			Method     string `json:"method"`
			PercentBP  int64  `json:"percent_bp"`
			FixedMinor int64  `json:"fixed_minor"`
		}
		if json.Unmarshal([]byte(*rawFees), &fees) != nil {
			return "", paymentSettingsRefusal(paymentSettingsInvalid, "the fees have the wrong form")
		}
		for _, f := range fees {
			if !known[f.Method] {
				return "", paymentSettingsRefusal(paymentSettingsUnknownMethod, "this till has no such payment method")
			}
			if f.PercentBP < 0 || f.PercentBP > 10000 || f.FixedMinor < 0 || f.FixedMinor > paymentFeeMaxFixedMinor {
				return "", paymentSettingsRefusal(paymentSettingsFeeRange, "a fee must be between 0 and 100 percent, and its fixed part must not be negative")
			}
			b, err := json.Marshal(paymentFee{BP: f.PercentBP, Fixed: f.FixedMinor})
			if err != nil {
				return "", err
			}
			kv[keyPaymentsFeePrefix+f.Method] = string(b)
		}
	}
	old := make(map[string]string, len(kv))
	for k := range kv {
		old[k], _, _ = d.Settings.Get(ctx, k)
	}
	// settings-write:allow set_payment_settings from my.: requirePrimaryDirective above keeps these shop-wide keys on the main till
	if err := d.Settings.SetMany(ctx, kv); err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, "settings", "payments", "cloud_payment_settings_set", map[string]any{"old": old, "new": kv, "via": "cloud"})
	return "", nil
}
