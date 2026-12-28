package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// The self-order kiosk shares completeTender with the cashier path, so the
// DE+TR fiscal-signing-device hard gate (ADR-0048, fiscal.RequiresHardGate) blocks an anonymous kiosk checkout the
// same way — translated inline message on the payment picker pointing the
// customer to the counter, never a modal, no sale row.
func TestFiscalGate_KioskCheckoutBlocked(t *testing.T) {
	dp, d := setupSelfOrderShopDeps(t)
	seedShopItem(t, d, "itm-coffee", "COFFEE", "5000001", "Flat White", 320)
	seedStock(t, d, "itm-coffee", 10)

	ctx := context.Background()
	dp.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	allowRealSigning(t, dp)
	if err := dp.Settings.Set(ctx, fiscal.KeySystemOfRecord, "true"); err != nil {
		t.Fatal(err)
	}
	// Never-configured: the unconditional hard block.

	mux := http.NewServeMux()
	registerSelfOrderShop(mux, dp)

	post := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	post("/api/self-order/scan", "code=5000001")

	rec := post("/api/self-order/checkout", "method=card")
	if rec.Code != http.StatusConflict {
		t.Fatalf("fiscal block: want 409, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "please order at the counter") {
		t.Fatalf("expected the translated fiscal-blocked message, got: %s", rec.Body.String())
	}
	var n int
	if err := d.DB.QueryRow(`SELECT COUNT(*) FROM sales WHERE status = 'completed'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("a blocked kiosk checkout must record NO sale, got %d", n)
	}
	// The basket survives — staff can finish the order at the counter.
	if len(dp.KioskEngine.Basket().Lines) != 1 {
		t.Fatalf("kiosk basket must be untouched by the refusal, got %d lines", len(dp.KioskEngine.Basket().Lines))
	}
}

// While an override window is active, the sale screen carries a persistent
// banner (ADR-0048: everyone at the till should see sales are being
// recorded without a TSE signature) — and none outside one.
func TestFiscalGate_SaleScreenBannerDuringOverride(t *testing.T) {
	mux, dp := newFiscalTestDeps(t)
	registerIndex(mux, dp)
	seedFailingConfiguredTSE(t, dp)

	get := func() string {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET / failed: %d %s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	// Blocked (no override): no banner — the refusal itself rides the
	// tender attempt, not the page.
	if body := get(); strings.Contains(body, "fiscal-override-banner") {
		t.Fatalf("no banner expected without an active override")
	}

	// Active override: banner present.
	ctx := context.Background()
	if err := dp.Settings.Set(ctx, fiscal.KeyOverrideUntil, time.Now().Add(time.Hour).UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if body := get(); !strings.Contains(body, "fiscal-override-banner") {
		t.Fatalf("expected the override banner on the sale screen, got: %s", body)
	}

	// Expired override: banner gone again on the next render.
	if err := dp.Settings.Set(ctx, fiscal.KeyOverrideUntil, time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if body := get(); strings.Contains(body, "fiscal-override-banner") {
		t.Fatalf("expected the banner to disappear once the window expired")
	}
}

// ADR-0241 Decision 4.3 (ut-docs#7874): while the "needs recover" flag is
// stored and recover is reachable, the sale screen carries a persistent
// banner; it clears with the flag, and it never shows where recover cannot be
// reached (review H2: provider not fiskaltrust, flag off, satellite).
func TestSaleScreen_FailedModeBannerWhileReportingNeeded(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	mux := http.NewServeMux()
	registerIndex(mux, dp)
	unsignedSigner(t, dp, "com.test.signer")
	ctx := context.Background()
	get := func() string {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET / failed: %d", rec.Code)
		}
		return rec.Body.String()
	}
	const marker = "fiscal-failed-mode-banner"
	makeRecoverReachable(t, dp)
	if strings.Contains(get(), marker) {
		t.Fatal("no banner expected before any failure")
	}
	writeFiscalStatusLast(ctx, dp, providerStatusLast{NeedsRecover: true, NeedsRecoverAt: time.Now().UTC()})
	body := get()
	if !strings.Contains(body, marker) || !strings.Contains(body, `an owner must use &#34;Send recovery receipt&#34;.`) {
		t.Fatalf("expected the failed-mode banner, got: %s", body)
	}
	// Not reachable: provider flag off, other provider -> no banner.
	dp.Cfg.DETSEProviderChoice = false
	if strings.Contains(get(), marker) {
		t.Fatal("banner shown with the provider-choice flag off (recover unreachable)")
	}
	makeRecoverReachable(t, dp)
	if err := dp.Settings.SetMany(ctx, map[string]string{fiscal.SigningProviderKey("DE"): fiscal.ProviderNone}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(get(), marker) {
		t.Fatal("banner shown for a non-fiskaltrust provider")
	}
	makeRecoverReachable(t, dp)
	writeFiscalStatusLast(ctx, dp, providerStatusLast{At: time.Now().UTC(), Status: "ok", Recover: "ok"})
	if strings.Contains(get(), marker) {
		t.Fatal("banner must clear once the flag is cleared")
	}
}
