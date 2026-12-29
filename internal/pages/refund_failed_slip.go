package pages

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/print"
)

// A refused card refund has no sale row, so nothing prints for it. Some card
// schemes and providers want the customer to get paper anyway (ut-docs#8595):
// when the plugin's refusal carries the provider's own slip (`receipt_text`),
// the till prints it once, under a heading that says no money went back.

// failedRefund is what the slip says besides the provider's text.
type failedRefund struct {
	ReceiptNo, Method, Slip string
	Amount                  money.Money
	TestMode                *bool
}

// failedRefundSlip is the provider's slip of a refusal, sanitised like an
// approval's. ok is false for every answer that is not a definitive refusal:
// on an unknown or partial outcome paper saying "not made" could be false.
func failedRefundSlip(exitErr *plugins.HandlerExitError, declineKey string) (string, bool) {
	if exitErr == nil || (declineKey != "refund.error.provider_declined" && declineKey != refundRefusedText && declineKey != refundVoidNotPossibleText) {
		return "", false
	}
	return pluginReportedReceiptText(exitErr.Stdout)
}

// printFailedRefundAsync prints the slip without holding the refund screen. It
// follows the receipt printer (off, or customer papers not allowed: nothing),
// not the "print receipts automatically" setting: nothing else offers it. A
// failed print is a Problems line; the refusal itself is on the screen.
func printFailedRefundAsync(d *common.Deps, f failedRefund) {
	d.AsyncWork.Add(1)
	go func() {
		defer logging.RecoverAndLog("pages.printFailedRefundAsync")
		defer d.AsyncWork.Done()
		ctx, cancel := context.WithTimeout(context.Background(), printAsyncTimeout)
		defer cancel()
		if customerDocumentsSuppressed(ctx, d) {
			return
		}
		cfg, err := printerConfigChecked(ctx, d)
		if err == nil {
			if !cfg.Enabled() {
				return
			}
			err = print.PrintDoc(ctx, cfg, failedRefundDoc(ctx, d, f, cfg, httpx.DefaultLocale(), time.Now()))
		}
		if err != nil {
			logging.L().Warnf("the slip of a refused refund (receipt %s) could not be printed: %v (ut-docs#8595)", f.ReceiptNo, err)
		}
	}()
}

func failedRefundDoc(ctx context.Context, d *common.Deps, f failedRefund, cfg print.Config, locale string, now time.Time) print.Doc {
	T := func(key string) string { return httpx.T(locale, key) }
	return print.Doc{
		StoreName: shopNameOrEmpty(ctx, d),
		Header:    receiptDesignFromSettings(ctx, d).Header,
		TestLine:  testLineFor(ctx, d, f.TestMode, locale),
		Meta: []string{
			T("receipt.paper.refund_not_made"),
			T("receipt.paper.refund_not_made_note"),
			fmt.Sprintf(T("receipt.paper.for_receipt"), f.ReceiptNo),
			httpx.FormatDateTimeLatin(now, locale),
		},
		Payments:    []print.KV{{Label: f.Method, Amount: httpx.FormatMoneyPrint(f.Amount.Minor(), locale, cfg.Charset)}},
		PaymentSlip: strings.Split(f.Slip, "\n"),
		Charset:     cfg.Charset,
		RTL:         httpx.IsRTL(locale),
	}
}
