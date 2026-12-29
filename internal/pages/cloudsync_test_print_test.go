package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// A test page from my. (ut-docs#3387) is the one the till's own button prints,
// and never "printed" when nothing came out.
func TestCloudTestPrint(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPrintAPITestDeps(t)
	run := func() (string, error) {
		return buildCloudHooks(dp, func(context.Context) {}).ShopSetup[cloudsync.TypeTestPrint](t.Context(), cloudsync.ShopSetupPayload{"device_id": "dev-self"})
	}
	_, err := run()
	registerRefusal(t, err, "settings.printer.test_off")

	addr := unreachableAddr()
	setNetworkPrinter(t, dp, addr)
	_, err = run()
	registerRefusal(t, err, "settings.printer.test_failed")
	if strings.Contains(err.Error(), addr) {
		t.Fatalf("the printer's address leaves the shop: %v", err)
	}

	printer := newFakeKitchenPrinter(t)
	setNetworkPrinter(t, dp, printer.addr)
	if msg, err := run(); err != nil || msg != "printed" {
		t.Fatalf("test print = %q, %v", msg, err)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/print/test", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("the till's own button: %d %s", rec.Code, rec.Body.String())
	}
	got := printer.Settle(2)
	if len(got) != 2 {
		t.Fatalf("printed %d pages, want 2", len(got))
	}
	for _, page := range got {
		if !strings.Contains(page, "TEST PRINT") || !strings.Contains(page, "Corner Shop") {
			t.Fatalf("page = %q", page)
		}
	}
}

// The plain test page is no customer document: a shop on trial prints it too
// (ADR-0124), from my. as at the till.
func TestCloudTestPrint_ShadowShopPrints(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	dp.UpdateState(func(s *common.RuntimeState) { s.Country = "PT" })
	if !customerDocumentsSuppressed(t.Context(), dp) {
		t.Fatal("the shop is not on trial")
	}
	printer := newFakeKitchenPrinter(t)
	setNetworkPrinter(t, dp, printer.addr)
	if _, err := cloudTestPrint(t.Context(), dp, nil); err != nil {
		t.Fatal(err)
	}
	if got := printer.Settle(1); len(got) != 1 {
		t.Fatalf("printed %d pages, want 1", len(got))
	}
}
