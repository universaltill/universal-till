package pages

import (
	"context"
	"errors"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/print"
)

// errPrinterOff: a test page is never called printed when none came out.
var errPrinterOff = errors.New("the printer is off")

// printTestPage prints the plain test page on this till's receipt printer. It
// has no prices, so it is no customer document: a shop on trial prints it too
// (ADR-0124).
func printTestPage(ctx context.Context, d *common.Deps) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cfg, err := printerConfigChecked(ctx, d)
	if err != nil {
		return err
	}
	if !cfg.Enabled() {
		return errPrinterOff
	}
	return print.PrintDoc(ctx, cfg, print.Doc{
		StoreName: shopNameOrEmpty(ctx, d),
		Meta:      []string{"TEST PRINT", httpx.FormatDateTimeLatin(time.Now(), httpx.DefaultLocale())},
		Totals:    []print.KV{{Label: "Printer", Amount: "OK", Strong: true}},
		Footer:    []string{"Universal Till"},
		Charset:   cfg.Charset,
	})
}

// cloudTestPrint is test_print from my. (ut-docs#3387), the page of the till's
// own button. "printed" means the printer took it, nothing more. The printer's
// address and the raw error stay on this till.
func cloudTestPrint(ctx context.Context, d *common.Deps, _ cloudsync.ShopSetupPayload) (string, error) {
	switch err := printTestPage(ctx, d); {
	case errors.Is(err, errPrinterOff):
		return "", &cloudsync.ReasonError{Key: "settings.printer.test_off", Message: "the printer is off on this till", Cause: err}
	case err != nil:
		return "", &cloudsync.ReasonError{Key: "settings.printer.test_failed", Message: "the printer did not take the test page", Cause: err}
	}
	auditCloudDirective(ctx, d, "settings", "printer", "test_print", map[string]any{"via": "cloud"})
	return "printed", nil
}
