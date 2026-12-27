package pages

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// The shop's currency and where its reports are kept, from my.
// (ut-docs#8963, ADR-0295). Main till only.

func basicsRefusal(key string) error {
	return &cloudsync.ReasonError{Key: key, Message: httpx.T("en", key)}
}

// cloudSetShopCurrency changes the currency only while no sale exists and none
// is open: afterwards every recorded amount would change its meaning.
func cloudSetShopCurrency(ctx context.Context, d *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	code := strings.ToUpper(p.ID("currency"))
	if !httpx.IsKnownCurrency(code) {
		return "", basicsRefusal("shopbasics.error.currency_unknown")
	}
	shopCurrencyMu.Lock()
	defer shopCurrencyMu.Unlock()
	from := d.CurrentState().Currency
	if from == code { // a redelivery
		return "currency " + code, nil
	}
	hasSales, err := data.NewPOSRepo(d.Db).HasCompletedSales(ctx)
	if err != nil {
		return "", err
	}
	if hasSales {
		return "", basicsRefusal("shopbasics.error.has_sales")
	}
	busy, err := shopCurrencySaleInProgress(ctx, d)
	if err != nil {
		return "", err
	}
	if busy {
		return "", basicsRefusal("shopbasics.error.sale_open")
	}
	// The next check-in can still carry the cloud's earlier currency; marked
	// as adopted, it does not flip this change back (reconcileShopCurrency).
	adopted, _ := entitlement.ShopCurrency(ctx, d.Settings)
	changed, err := switchShopCurrency(ctx, d, from, code, adopted)
	if err != nil {
		return "", err
	}
	if !changed {
		return "", errors.New("the currency was changed at the till at the same moment")
	}
	auditCloudDirective(ctx, d, "settings", common.KeyCurrency, "currency_changed_from_cloud", map[string]any{"from": from, "to": code})
	return "currency " + code, nil
}

// cloudSetReportStorage: "till" is always allowed, "both" only with a plan
// that has cloud backup. "cloud" is refused: it makes the till delete its own
// reports, and the cloud keeps them for the full legal time on some plans only.
// It stays a choice at the till (ADR-0147 §1, ADR-0295).
func cloudSetReportStorage(ctx context.Context, d *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	mode := p.ID("mode")
	switch mode {
	case common.ReportRetentionModeTill, common.ReportRetentionModeBoth:
	case common.ReportRetentionModeCloud:
		return "", basicsRefusal("shopbasics.error.cloud_only_at_till")
	default:
		return "", basicsRefusal("settings.retention.err_invalid_mode")
	}
	current, err := reportStorageMode(ctx, d)
	if err != nil {
		return "", err
	}
	if current == mode {
		return "reports kept: " + mode, nil
	}
	if mode != common.ReportRetentionModeTill && !reportRetentionCloudAllowed(ctx, d, time.Now()) {
		return "", basicsRefusal("settings.retention.err_needs_subscription")
	}
	// settings-write:allow main-till only (requirePrimaryDirective above)
	if err := d.Settings.Set(ctx, common.KeyReportRetentionMode, mode); err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, "report", "-", "report_retention_mode_changed", map[string]any{"from": current, "mode": mode})
	return "reports kept: " + mode, nil
}

// reportStorageMode: unset means "till".
func reportStorageMode(ctx context.Context, d *common.Deps) (string, error) {
	v, _, err := d.Settings.Get(ctx, common.KeyReportRetentionMode)
	if v = strings.TrimSpace(v); v == "" {
		v = common.ReportRetentionModeTill
	}
	return v, err
}

type offeredCurrency struct {
	Code string `json:"code"`
	// Decimals the shop would have after choosing it.
	Decimals int `json:"decimals"`
}

type shopBasicsReport struct {
	Currency string `json:"currency"`
	// CurrencyLocked: a sale exists, so the currency stays.
	CurrencyLocked bool `json:"currency_locked"`
	// Currencies are the ones this till offers.
	Currencies    []offeredCurrency `json:"currencies"`
	ReportStorage string            `json:"report_storage"`
	// CloudStorage: the plan allows reports in the cloud.
	CloudStorage bool `json:"cloud_storage"`
}

// remoteShopBasicsReport is the main till's `shop_basics`.
func remoteShopBasicsReport(ctx context.Context, d *common.Deps) any {
	if tillFollowsMain(ctx, d) {
		return nil
	}
	hasSales, err := data.NewPOSRepo(d.Db).HasCompletedSales(ctx)
	mode, err2 := reportStorageMode(ctx, d)
	if err := errors.Join(err, err2); err != nil {
		logging.L().Warnf("cloudsync: shop basics report: %v", err)
		return nil
	}
	rep := shopBasicsReport{
		Currency: d.CurrentState().Currency, CurrencyLocked: hasSales, Currencies: []offeredCurrency{},
		ReportStorage: mode, CloudStorage: reportRetentionCloudAllowed(ctx, d, time.Now()),
	}
	for _, c := range httpx.Currencies() {
		rep.Currencies = append(rep.Currencies, offeredCurrency{c.Code, httpx.CurrencyDecimalsOnFile(c.Code)})
	}
	return rep
}
