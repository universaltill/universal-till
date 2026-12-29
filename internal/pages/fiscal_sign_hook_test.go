package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/settings"
)

// --- ut-docs#675: fiscal.sign.ask (ADR-0044 / ADR-0041 tender-phase point) --

// newFiscalSignDeps builds the tender harness for fiscal.sign.ask tests:
// same shape as newFiscalTestDeps, plus paths.Init (the wasm runtime needs a
// real plugin dir) and a shared-bus reset on cleanup (SharedBus is a
// process-global singleton — a subscriber leaked into the next test would
// break its zero-plugin assumptions).
func newFiscalSignDeps(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	t.Setenv("UT_AUTH", "off")
	initTestPaths(t)
	chdirRoot(t)
	db := openPagesTestDB(t)
	t.Cleanup(func() { db.Close() })
	seedForPages(t, db)

	resolver := stubResolver{
		"ABC": {SKU: "ABC", Name: "Apple", Qty: 1, PriceCents: 100, ItemID: "itm1", TaxRateBP: 2000},
	}
	engine := pos.NewServiceWithResolver(pos.Config{TaxRateBasisPoints: 2000, TaxInclusive: false}, resolver)

	cfg := &config.Config{Theme: "default", Locales: config.Locales{Currency: "EUR", TaxRateBP: 1900}}
	pm, err := plugins.Init(t.Context(), cfg, db)
	if err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	setStore := settings.NewStore(db)
	state := common.LoadState(t.Context(), setStore, cfg)
	dp := &common.Deps{
		Cfg:      cfg,
		Db:       db,
		State:    state,
		Menu:     []common.MenuItem{{Href: "/", Label: "Home"}},
		Engine:   engine,
		Pm:       pm,
		Settings: setStore,
	}
	// ResetSubscribers BEFORE WaitForAsyncWork in LIFO cleanup order doesn't
	// matter here; what matters is that the global bus is clean for the next
	// test in this package.
	t.Cleanup(func() { plugins.SharedBus(db).ResetSubscribers() })
	t.Cleanup(dp.WaitForAsyncWork)
	mux := http.NewServeMux()
	registerPOSAPI(mux, dp)
	return mux, dp
}

// fiscalSignTender posts one cash tender; offline mirrors the till's own
// declared offline state (the #offline-flag input / navigator.onLine signal
// the tender request already carries).
func fiscalSignTender(t *testing.T, mux *http.ServeMux, offline bool) *httptest.ResponseRecorder {
	t.Helper()
	body := fmt.Sprintf(`{"payments":[{"method":"cash","amount":120}],"offline":%v}`, offline)
	req := httptest.NewRequest(http.MethodPost, "/api/pos/tender", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// assertNoFailingSinceStamped asserts that no signing-device failing-since
// row was written (ADR-0048 Decision 1: fiscal.sign.ask never drives that
// key). Since ADR-0083 the row is per country, so both gated markets and
// the shop's own country are checked — a stamp on ANY of them is the bug.
func assertNoFailingSinceStamped(t *testing.T, dp *common.Deps, why string) {
	t.Helper()
	for _, cc := range []string{"DE", "TR", dp.CurrentState().Country} {
		k := fiscal.SigningDeviceFailingSinceKey(cc)
		if v, _, _ := dp.Settings.Get(context.Background(), k); v != "" {
			t.Fatalf("%s: %s = %q (ADR-0048 D1)", why, k, v)
		}
	}
}

// buildFiscalGuest compiles one of the wasip1 fiscal-sign test guests
// (testdata/<dir>) — same mechanics as buildTaxAskGuest.
func buildFiscalGuest(t *testing.T, dir string) []byte {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	out := filepath.Join(t.TempDir(), dir+".wasm")
	cmd := exec.Command("go", "build", "-o", out, "./testdata/"+dir)
	cmd.Dir = filepath.Dir(file)
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build wasip1 guest %s: %v\n%s", dir, err, raw)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read built guest: %v", err)
	}
	return raw
}

// seedFiscalSignPluginRows plants the DB rows for an installed wasm fiscal
// signing plugin (registry, hook on fiscal.sign.ask, events:receive grant).
func seedFiscalSignPluginRows(t *testing.T, dp *common.Deps, pluginID string, active bool) {
	t.Helper()
	ctx := context.Background()
	activeInt := 0
	if active {
		activeInt = 1
	}
	// ut-docs#1677: plugins has a composite FK to plugin_catalog(id,version)
	// in the real migrated schema (ut-docs#1676).
	if _, err := dp.Db.ExecContext(ctx, `
INSERT INTO plugin_catalog (id, version, name, description, runtime, entrypoint, package_url, sha256, author, website, tags_json, min_pos_version, api_version, published_at)
VALUES (?, '1.0.0', ?, 'desc', 'wasm', './plugin.wasm', 'url', 'sha', 'auth', 'site', '[]', '0.0.0', '1', datetime('now'))`,
		pluginID, "Fiscal Sign "+pluginID); err != nil {
		t.Fatalf("seed plugin_catalog: %v", err)
	}
	if _, err := dp.Db.ExecContext(ctx, `
INSERT INTO plugins (id, name, version, install_state, entrypoint, runtime, is_active, trust_level)
VALUES (?, ?, '1.0.0', 'installed', './plugin.wasm', 'wasm', ?, 'trusted')`,
		pluginID, "Fiscal Sign "+pluginID, activeInt); err != nil {
		t.Fatalf("seed plugins: %v", err)
	}
	if _, err := dp.Db.ExecContext(ctx, `
INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active)
VALUES (?, ?, 'fiscal.sign.ask', 'fiscal.sign', 1)`, "hook-"+pluginID, pluginID); err != nil {
		t.Fatalf("seed plugin_hooks: %v", err)
	}
	if _, err := dp.Db.ExecContext(ctx, `
INSERT INTO plugin_permissions (id, plugin_id, permission, granted)
VALUES (?, ?, 'events:receive', 1)`, "perm-"+pluginID, pluginID); err != nil {
		t.Fatalf("seed plugin_permissions: %v", err)
	}
}

// installFiscalSignWasmPlugin seeds the rows AND puts the compiled guest on
// disk where the wasm runtime expects it, then loads it for real via Sync.
func installFiscalSignWasmPlugin(t *testing.T, dp *common.Deps, pluginID, guestDir string) {
	t.Helper()
	seedFiscalSignPluginRows(t, dp, pluginID, true)
	guest := buildFiscalGuest(t, guestDir)
	dir := filepath.Join(paths.Plugins(), pluginID, "1.0.0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir plugin dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.wasm"), guest, 0o644); err != nil {
		t.Fatalf("write plugin.wasm: %v", err)
	}
	dp.Pm.Wasm.Sync(context.Background(), dp.Db)
}

// subscribeFiscalSignHandler registers an in-process Go handler as the
// fiscal.sign.ask answerer (rows seeded, no wasm) — for tests that need to
// count invocations or control timing precisely.
func subscribeFiscalSignHandler(t *testing.T, dp *common.Deps, pluginID string, h plugins.EventHandler) {
	t.Helper()
	seedFiscalSignPluginRows(t, dp, pluginID, true)
	bus := plugins.SharedBus(dp.Db)
	if _, err := bus.SubscribeWithHandler(context.Background(), pluginID, []string{fiscalSignAskEvent}, h); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
}

// seedFiscalSignStartPluginRows is seedFiscalSignPluginRows' twin for the
// ADR-0077 D1 dispatch point.
func seedFiscalSignStartPluginRows(t *testing.T, dp *common.Deps, pluginID string) {
	t.Helper()
	ctx := context.Background()
	// ut-docs#1677: plugins has a composite FK to plugin_catalog(id,version)
	// in the real migrated schema (ut-docs#1676).
	if _, err := dp.Db.ExecContext(ctx, `
INSERT INTO plugin_catalog (id, version, name, description, runtime, entrypoint, package_url, sha256, author, website, tags_json, min_pos_version, api_version, published_at)
VALUES (?, '1.0.0', ?, 'desc', 'wasm', './plugin.wasm', 'url', 'sha', 'auth', 'site', '[]', '0.0.0', '1', datetime('now'))`,
		pluginID, "Fiscal Sign Start "+pluginID); err != nil {
		t.Fatalf("seed plugin_catalog: %v", err)
	}
	if _, err := dp.Db.ExecContext(ctx, `
INSERT INTO plugins (id, name, version, install_state, entrypoint, runtime, is_active, trust_level)
VALUES (?, ?, '1.0.0', 'installed', './plugin.wasm', 'wasm', 1, 'trusted')`,
		pluginID, "Fiscal Sign Start "+pluginID); err != nil {
		t.Fatalf("seed plugins: %v", err)
	}
	if _, err := dp.Db.ExecContext(ctx, `
INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active)
VALUES (?, ?, 'fiscal.sign.start', 'fiscal.sign', 1)`, "hook-start-"+pluginID, pluginID); err != nil {
		t.Fatalf("seed plugin_hooks: %v", err)
	}
	if _, err := dp.Db.ExecContext(ctx, `
INSERT INTO plugin_permissions (id, plugin_id, permission, granted)
VALUES (?, ?, 'events:receive', 1)`, "perm-start-"+pluginID, pluginID); err != nil {
		t.Fatalf("seed plugin_permissions: %v", err)
	}
}

// subscribeFiscalSignStartHandler registers an in-process Go handler as the
// fiscal.sign.start (ADR-0077 D1) answerer — same shape as
// subscribeFiscalSignHandler, for the new dispatch point.
func subscribeFiscalSignStartHandler(t *testing.T, dp *common.Deps, pluginID string, h plugins.EventHandler) {
	t.Helper()
	seedFiscalSignStartPluginRows(t, dp, pluginID)
	bus := plugins.SharedBus(dp.Db)
	if _, err := bus.SubscribeWithHandler(context.Background(), pluginID, []string{fiscalSignStartEvent}, h); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
}

func countAuditRows(t *testing.T, dp *common.Deps, action string) int {
	t.Helper()
	var n int
	if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_type='sale' AND action=?`, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// (i) A till whose installed signer answers "approved" completes the sale
// with NO unsigned_fiscal_signing marker, nothing stored under the legacy
// retry-queue key, no receipt outage notice — the happy path is invisible.
func TestFiscalSignAsk_ApprovedSaleHasNoMarker(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	installFiscalSignWasmPlugin(t, dp, "com.test.fiscal-sign-ok", "fiscalsign_guest")
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}

	rec := fiscalSignTender(t, mux, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := countSales(t, dp); got != 1 {
		t.Fatalf("expected 1 sale, got %d", got)
	}
	if n := countAuditRows(t, dp, "unsigned_fiscal_signing"); n != 0 {
		t.Fatalf("approved sale must carry no unsigned_fiscal_signing marker, got %d", n)
	}
	if strings.Contains(rec.Body.String(), "receipt.fiscal.not_signed_notice") {
		t.Fatalf("approved sale must not render the outage notice: %s", rec.Body.String())
	}
	assertNoFiscalSignRetryQueue(t, dp)
	assertNoFailingSinceStamped(t, dp, "approved sale must not mark the TSE failing")
}

// (ii) The signer declares its backend unreachable: the sale completes
// anyway, IS journaled unsigned, DOES get a receipt outage notice, DOES
// raise a Problem — permanently, with nothing queued for any later
// re-attempt (ADR-0056, ut-docs#839) — and does NOT touch
// fiscal.signing_device_failing_since (B1, review of ut-docs#675: every failure this
// card can observe is a reachability outcome, and ADR-0048 Decision 1
// reserves that key for a TSE known bad, a strictly narrower condition).
func TestFiscalSignAsk_UnreachableDeclaredProceedsAndDeclares(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	logging.ResetRecent()
	installFiscalSignWasmPlugin(t, dp, "com.test.fiscal-sign-down", "fiscalsign_unreachable_guest")
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}

	rec := fiscalSignTender(t, mux, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("sale must complete despite the signing failure, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := countSales(t, dp); got != 1 {
		t.Fatalf("expected 1 sale, got %d", got)
	}

	// (a) journal marker, attached to the real sale row.
	var saleID string
	if err := dp.Db.QueryRow(`SELECT id FROM sales`).Scan(&saleID); err != nil {
		t.Fatal(err)
	}
	var markerSaleID, markerPayload string
	if err := dp.Db.QueryRow(`SELECT entity_id, data_json FROM audit_log WHERE entity_type='sale' AND action='unsigned_fiscal_signing'`).
		Scan(&markerSaleID, &markerPayload); err != nil {
		t.Fatalf("expected a sale/unsigned_fiscal_signing audit row: %v", err)
	}
	if markerSaleID != saleID {
		t.Fatalf("marker not attached to the sale: %q != %q", markerSaleID, saleID)
	}
	if !strings.Contains(markerPayload, "unreachable") {
		t.Fatalf("marker payload should carry the failure reason, got %s", markerPayload)
	}

	// (b) receipt outage notice on the inline HTML receipt (en copy) — the
	// permanent-gap wording (ADR-0056), never a promise of later signing.
	if !strings.Contains(rec.Body.String(), "receipt.fiscal.not_signed_notice") && !strings.Contains(rec.Body.String(), "TSE not accessible") {
		t.Fatalf("expected the receipt outage notice, got: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "will not be signed later") || strings.Contains(rec.Body.String(), "receipt.fiscal.unsigned_signing") {
		t.Fatalf("legal review N7: no second outage line and no promise about the future, got: %s", rec.Body.String())
	}

	// ADR-0241 Decision 4.2: the one failed-signing notice is on the receipt.
	// Owner 2026-12-16: the receipt is the paper, where a long notice wraps
	// onto the next row: compare with the whitespace collapsed.
	if !strings.Contains(strings.Join(strings.Fields(rec.Body.String()), " "), "This receipt was not signed") {
		t.Fatalf("expected the failed-signing notice on the receipt, got: %s", rec.Body.String())
	}

	// (c) operator alert in the Problems ring.
	foundProblem := false
	for _, p := range logging.Recent() {
		if strings.Contains(p.Msg, saleID) && strings.Contains(p.Msg, "UNSIGNED") {
			foundProblem = true
		}
	}
	if !foundProblem {
		t.Fatalf("expected a Problems-ring warning naming sale %s; recent: %+v", saleID, logging.Recent())
	}

	// Nothing queued: the declaration above is the sale's permanent record
	// (ADR-0056, ut-docs#839).
	assertNoFiscalSignRetryQueue(t, dp)

	// B1: even a genuine online failure must NOT stamp signing_device_failing_since —
	// "unreachable" means "we can't reach it", not "the TSE is known bad"
	// (ADR-0048 Decision 1), and stamping it would hard-block the NEXT sale
	// in a German system-of-record shop over a mere reachability blip.
	assertNoFailingSinceStamped(t, dp, "a fiscal.sign.ask failure must never stamp failing-since")
}

// ut-docs#835, narrowed by ADR-0136 (ut-docs#3309) and ADR-0146
// (ut-docs#3408): a "cannot-sign" answer is refused on the sale tender path
// (fiscal_sign_cannot_sign_test.go) and on a refund/return where no money
// has moved yet (refund_cannot_sign_test.go). A refund whose
// payment.<key>.refund hook already sent the money back still
// proceed-and-declares (ADR-0146 Decision 3, ut-docs#3556), landing on its
// OWN audit action (never the outage one) with non-outage wording in the
// operator alert. This pins that declareUnsignedFiscalSale's cannot-sign
// branch is still live for that path.
func TestFiscalSignAsk_CannotSignOnProviderRefundStillDeclaresWithDifferentWording(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp, _ := newRefundTestDeps(t)
	t.Cleanup(func() { plugins.SharedBus(dp.Db).ResetSubscribers() })
	logging.ResetRecent()
	subscribeFiscalSignHandler(t, dp, "com.test.fiscal-sign-cannotsign", func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		return json.RawMessage(`{"status":"cannot-sign"}`), nil
	})
	refunds, _ := seedCannotSignCardPlugin(t, dp, nil)
	_, receiptNo := seedCompletedSaleForRefund(t, dp)

	req := httptest.NewRequest(http.MethodPost, "/api/refund", strings.NewReader("receipt="+receiptNo+"&qty_0=2&method=demopay"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("a provider-backed refund must still complete (proceed-and-declare), got %d: %s", rec.Code, rec.Body.String())
	}
	if n := len(refunds()); n != 1 {
		t.Fatalf("the provider's payment.demopay.refund must have run exactly once, got %d", n)
	}
	var refundSaleID string
	if err := dp.Db.QueryRow(`SELECT id FROM sales WHERE sale_type = 'return'`).Scan(&refundSaleID); err != nil {
		t.Fatalf("expected a return sale row: %v", err)
	}

	// (a) its OWN journal marker — never the shared outage one.
	if n := countAuditRows(t, dp, fiscalSignGapActionCannotSign); n != 1 {
		t.Fatalf("expected 1 %s marker, got %d", fiscalSignGapActionCannotSign, n)
	}
	if n := countAuditRows(t, dp, fiscalSignGapActionSigning); n != 0 {
		t.Fatalf("cannot-sign must not also write the outage marker, got %d", n)
	}

	// (c) operator alert fires, worded as a refusal, never an outage.
	foundProblem := false
	for _, p := range logging.Recent() {
		if strings.Contains(p.Msg, refundSaleID) && strings.Contains(p.Msg, "could not be signed as presented") {
			foundProblem = true
		}
	}
	if !foundProblem {
		t.Fatalf("expected a Problems-ring warning naming return %s as not signable; recent: %+v", refundSaleID, logging.Recent())
	}
	assertNoFiscalSignRetryQueue(t, dp)
}

// B1 (review of ut-docs#675), the consequence that makes the wiring a
// blocker: with the ADR-0048 hard gate armed (DE, system-of-record, TSE
// configured), repeated fiscal.sign.ask failures must never trip the gate —
// a shop whose signing backend is merely unreachable keeps selling
// (proceed-and-declare), it does not get hard-blocked on its next sale
// pending an owner override. Pre-fix, the first failed sale stamped
// fiscal.signing_device_failing_since and the second tender was refused outright.
func TestFiscalSignAsk_RepeatedFailuresNeverTripADR0048Gate(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	ctx := context.Background()
	dp.UpdateState(func(st *common.RuntimeState) { st.Country = "DE" })
	allowRealSigning(t, dp)
	if err := dp.Settings.Set(ctx, fiscal.KeySystemOfRecord, "true"); err != nil {
		t.Fatal(err)
	}
	if err := dp.Settings.Set(ctx, fiscal.SigningDeviceConfiguredKey("DE"), "true"); err != nil {
		t.Fatal(err)
	}
	subscribeFiscalSignHandler(t, dp, "com.test.fiscal-sign-flaky", func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		return json.RawMessage(`{"status":"unreachable"}`), nil
	})

	for i := 1; i <= 2; i++ {
		if _, err := dp.Engine.Scan("ABC"); err != nil {
			t.Fatal(err)
		}
		rec := fiscalSignTender(t, mux, false)
		if rec.Code != http.StatusOK {
			t.Fatalf("sale %d must complete despite the signing failure (never hard-block via ADR-0048), got %d: %s", i, rec.Code, rec.Body.String())
		}
		assertNoFailingSinceStamped(t, dp, fmt.Sprintf("sale %d — fiscal.sign.ask must never drive that key", i))
	}
	if got := countSales(t, dp); got != 2 {
		t.Fatalf("expected both sales completed, got %d", got)
	}
	if n := countAuditRows(t, dp, "unsigned_fiscal_signing"); n != 2 {
		t.Fatalf("both sales must still be declared unsigned, got %d markers", n)
	}
}

// (iii) Known-offline short-circuit: with a signer installed, a tender the
// till already knows is offline never dispatches to the plugin at all — but
// still proceeds-and-declares, and must NOT trip the TSE-failing state
// (ADR-0048 Decision 1: network-offline is not a failing TSE).
func TestFiscalSignAsk_KnownOfflineShortCircuits(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	var invocations atomic.Int64
	subscribeFiscalSignHandler(t, dp, "com.test.fiscal-sign-counting", func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		invocations.Add(1)
		return json.RawMessage(`{"status":"approved"}`), nil
	})
	// ut-docs#3137: only a signer that needs the network is skipped.
	grantSignerPerm(t, dp, "com.test.fiscal-sign-counting", "net:*")
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}

	rec := fiscalSignTender(t, mux, true)
	if rec.Code != http.StatusOK || countSales(t, dp) != 1 {
		t.Fatalf("offline sale must complete, code=%d sales=%d body=%s", rec.Code, countSales(t, dp), rec.Body.String())
	}
	if n := invocations.Load(); n != 0 {
		t.Fatalf("known-offline tender must never dispatch to the signer, got %d invocations", n)
	}
	if n := countAuditRows(t, dp, "unsigned_fiscal_signing"); n != 1 {
		t.Fatalf("offline sale must still be journaled unsigned, got %d markers", n)
	}
	// Permanently unsigned — nothing queued for a later re-attempt
	// (ADR-0056, ut-docs#839).
	assertNoFiscalSignRetryQueue(t, dp)
	assertNoFailingSinceStamped(t, dp, "known-offline must NEVER set signing_device_failing_since")
}

// A signer explicitly answering "not-this-terminal" is a clean decline —
// ADR-0041 Decision F semantics: same as no answer, NOT a failure.
func TestFiscalSignAsk_NotThisTerminalIsNotAFailure(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	subscribeFiscalSignHandler(t, dp, "com.test.fiscal-sign-notme", func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		return json.RawMessage(`{"status":"not-this-terminal"}`), nil
	})
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := fiscalSignTender(t, mux, false)
	if rec.Code != http.StatusOK || countSales(t, dp) != 1 {
		t.Fatalf("sale must complete, code=%d sales=%d", rec.Code, countSales(t, dp))
	}
	if n := countAuditRows(t, dp, "unsigned_fiscal_signing"); n != 0 {
		t.Fatalf("a clean not-this-terminal must not be declared as a failure, got %d markers", n)
	}
	assertNoFailingSinceStamped(t, dp, "not-this-terminal must not mark the TSE failing")
}

// A handler that blows the 3s budget (shrunk to 50ms via the test seam) is a
// failure → proceed-and-declare.
func TestFiscalSignAsk_TimeoutDeclares(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	orig := fiscalSignAskBudget
	fiscalSignAskBudget = 50 * time.Millisecond
	t.Cleanup(func() { fiscalSignAskBudget = orig })

	subscribeFiscalSignHandler(t, dp, "com.test.fiscal-sign-slow", func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := fiscalSignTender(t, mux, false)
	if rec.Code != http.StatusOK || countSales(t, dp) != 1 {
		t.Fatalf("sale must complete despite the timeout, code=%d sales=%d", rec.Code, countSales(t, dp))
	}
	if n := countAuditRows(t, dp, "unsigned_fiscal_signing"); n != 1 {
		t.Fatalf("timeout must be declared, got %d markers", n)
	}
}

// A cloud signer that answers after 3.5s (the fiskaltrust sandbox does on the
// first sale after idle) is still approved: the tender budget is 10s since the
// ADR-0041 Decision D amendment of 2026-12-11, not the old 3s that declared a
// healthy signer failed and left a permanent unsigned gap.
func TestFiscalSignAsk_SlowSignerWithinBudgetIsApproved(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	subscribeFiscalSignHandler(t, dp, "com.test.fiscal-sign-slowok", func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		select {
		case <-time.After(3500 * time.Millisecond):
			return json.RawMessage(`{"status":"approved"}`), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := fiscalSignTender(t, mux, false)
	if rec.Code != http.StatusOK || countSales(t, dp) != 1 {
		t.Fatalf("sale must complete, code=%d sales=%d", rec.Code, countSales(t, dp))
	}
	if n := countAuditRows(t, dp, "unsigned_fiscal_signing"); n != 0 {
		t.Fatalf("a signer answering at 3.5s must be approved, got %d unsigned markers", n)
	}
}

// (iv) Zero-plugin till: the dispatch fast path allocates nothing and does
// no work beyond one subscriber lookup — ADR-0041 Decision A's "a
// zero-plugin till pays nothing", asserted the falsifiable way (allocs/op).
func TestFiscalSignAsk_ZeroPluginTillAllocatesNothing(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	plugins.SharedBus(dp.Db).ResetSubscribers() // belt-and-braces: no leaked subscriber
	// HeldOriginID set: a zero-plugin till tendering a resumed held order
	// must not pay for the ADR-0138 order_id lookup either.
	in := pos.SaleInput{Currency: "EUR", Offline: false, HeldOriginID: "hold-1"}
	allocs := testing.AllocsPerRun(100, func() {
		// ADR-0077 D1: extended (not a separate test) to also cover
		// dispatchFiscalSignStart, per the ADR's own instruction — a till
		// with neither fiscal.sign.start nor fiscal.sign.ask subscribed
		// must pay for both zero-plugin fast paths combined, still zero
		// allocs/op. ADR-0138 D2 (ut-docs#3310) extends it again to the
		// fiscal.order.start dispatch both order-capture call sites make,
		// and ut-docs#3582 to the fiscal.order.cancel one Cancel order makes.
		dispatchFiscalOrderStart(context.Background(), dp, "hold-1", fiscalOrderKindHeld, false)
		dispatchFiscalOrderCancel(context.Background(), dp, "hold-1", false)
		dispatchFiscalSignStart(context.Background(), dp, &in)
		res := dispatchFiscalSignAsk(context.Background(), dp, &in, "", false)
		if res.Outcome != fiscalSignNoSigner {
			t.Fatalf("expected fiscalSignNoSigner, got %v", res.Outcome)
		}
	})
	if allocs != 0 {
		t.Fatalf("zero-plugin fast path must not allocate, got %v allocs/op", allocs)
	}
}

// Companion benchmark for the same fast path (run with -benchmem to see the
// allocs/op figure CI's test above asserts).
func BenchmarkFiscalSignAsk_NoSubscribers(b *testing.B) {
	bus := plugins.SharedBus(nil)
	bus.ResetSubscribers()
	dp := &common.Deps{}
	in := pos.SaleInput{Currency: "EUR"}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = dispatchFiscalSignAsk(context.Background(), dp, &in, "", false)
	}
}

// Zero-plugin till end-to-end: behaves exactly like today — sale completes,
// no marker, no pending list, no receipt notice.
func TestFiscalSignAsk_ZeroPluginTillUnchanged(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := fiscalSignTender(t, mux, false)
	if rec.Code != http.StatusOK || countSales(t, dp) != 1 {
		t.Fatalf("expected the sale to complete, code=%d sales=%d", rec.Code, countSales(t, dp))
	}
	if n := countAuditRows(t, dp, "unsigned_fiscal_signing"); n != 0 {
		t.Fatalf("zero-plugin till must not write signing markers, got %d", n)
	}
	assertNoFiscalSignRetryQueue(t, dp)
}

// assertNoFiscalSignRetryQueue asserts nothing is (or remains) stored under
// the legacy retry-queue settings key: retry-signing was removed outright
// (ADR-0056, ut-docs#839) and no code path may ever write that key again.
func assertNoFiscalSignRetryQueue(t *testing.T, dp *common.Deps) {
	t.Helper()
	if raw, ok, err := dp.Settings.Get(context.Background(), common.KeyPendingFiscalSignRetries); err != nil || (ok && strings.TrimSpace(raw) != "") {
		t.Fatalf("expected no fiscal-sign retry queue (ADR-0056), got %q (ok=%v err=%v)", raw, ok, err)
	}
}

// The acceptance criterion of ut-docs#839/ADR-0056, asserted directly:
// fiscal.sign.ask is dispatched EXACTLY ONCE per sale, at tender time — a
// sale that completes unsigned is never queued and never re-asked
// ("nachträgliche Signierung" is not permitted per fiskaly's SIGN DE
// guidance). If any enqueue-and-retry path is ever reintroduced, the
// invocation count or the queue-key assertion here breaks.
func TestFiscalSignAsk_NeverReDispatchesAfterTenderCompletes(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	var invocations atomic.Int64
	subscribeFiscalSignHandler(t, dp, "com.test.fiscal-sign-once", func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		invocations.Add(1)
		return json.RawMessage(`{"status":"unreachable"}`), nil
	})
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}

	rec := fiscalSignTender(t, mux, false)
	if rec.Code != http.StatusOK || countSales(t, dp) != 1 {
		t.Fatalf("sale must complete despite the signing failure, code=%d sales=%d", rec.Code, countSales(t, dp))
	}

	// 1. Exactly one dispatch for the sale — the tender-time ask, nothing else.
	if n := invocations.Load(); n != 1 {
		t.Fatalf("fiscal.sign.ask must be dispatched exactly once per sale, got %d invocations", n)
	}
	// 2. Nothing was queued for any later re-attempt.
	assertNoFiscalSignRetryQueue(t, dp)
	// 3. Nothing ever writes fiscal_signing_resolved anymore — the unsigned
	// declaration is the sale's permanent record.
	if n := countAuditRows(t, dp, "fiscal_signing_resolved"); n != 0 {
		t.Fatalf("no code path may write fiscal_signing_resolved (ADR-0056), got %d rows", n)
	}
}

// ADR-0056's one-time boot migration: a retry queue a pre-1.4.0 build left
// under common.KeyPendingFiscalSignRetries is cleared on boot — a stale
// queue must not linger as if something will still happen to it — and the
// clear is idempotent (an empty/absent key is a no-op on every later boot).
// An unparseable leftover is dropped just the same.
func TestDropStaleFiscalSignRetryQueue_ClearsPre140Queue(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	ctx := context.Background()

	// Absent key: a plain no-op.
	dropStaleFiscalSignRetryQueue(ctx, dp)
	assertNoFiscalSignRetryQueue(t, dp)

	// A pre-1.4.0 queue is dropped.
	if err := dp.Settings.Set(ctx, common.KeyPendingFiscalSignRetries, `[{"sale_id":"sale-old-1"},{"sale_id":"sale-old-2"}]`); err != nil {
		t.Fatal(err)
	}
	dropStaleFiscalSignRetryQueue(ctx, dp)
	assertNoFiscalSignRetryQueue(t, dp)

	// Idempotent: running again on the now-empty key stays a no-op.
	dropStaleFiscalSignRetryQueue(ctx, dp)
	assertNoFiscalSignRetryQueue(t, dp)

	// An unparseable leftover is dropped anyway (best-effort count only).
	if err := dp.Settings.Set(ctx, common.KeyPendingFiscalSignRetries, "not-json{"); err != nil {
		t.Fatal(err)
	}
	dropStaleFiscalSignRetryQueue(ctx, dp)
	assertNoFiscalSignRetryQueue(t, dp)
}

// --- exclusivity (ADR-0041 Decision B) -------------------------------------

// Enabling a second plugin that also declares fiscal.sign.ask while one is
// already active is refused with a 409 naming the owning plugin, and the
// second plugin stays inactive.
func TestFiscalSignExclusivity_SecondActiveSignerRefused(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	mux := http.NewServeMux()
	registerPluginAPI(mux, dp)

	seedFiscalSignPluginRows(t, dp, "com.test.signer-a", true)
	seedFiscalSignPluginRows(t, dp, "com.test.signer-b", false)

	req := httptest.NewRequest(http.MethodPost, "/api/plugins/com.test.signer-b/enable", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 enabling a second fiscal.sign.ask answerer, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "com.test.signer-a") {
		t.Fatalf("refusal must name the owning plugin, got: %s", rec.Body.String())
	}
	var active int
	if err := dp.Db.QueryRow(`SELECT is_active FROM plugins WHERE id='com.test.signer-b'`).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if active != 0 {
		t.Fatal("the refused plugin must stay inactive")
	}
}

// B2 (review of ut-docs#675): the enable-time exclusivity check must fail
// CLOSED — a DB error while checking whether the plugin declares (or who
// owns) fiscal.sign.ask refuses the enable and surfaces the error, it never
// silently skips the check and activates a second answerer on an exclusive,
// compliance-relevant point.
func TestFiscalSignExclusivity_EnableFailsClosedOnDBError(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	mux := http.NewServeMux()
	registerPluginAPI(mux, dp)

	// seedForPages' plugins table carries updated_at since ut-docs#625, so
	// the real SetPluginActive stamp (which the pre-fix, fail-open enable
	// path would need to genuinely SUCCEED) is already available -- no
	// ALTER TABLE workaround needed here anymore.
	seedFiscalSignPluginRows(t, dp, "com.test.signer-a", true)
	seedFiscalSignPluginRows(t, dp, "com.test.signer-b", false)
	// Break the hook lookup: both HasActiveHook and ActiveHookOwner read
	// plugin_hooks, so dropping it makes the exclusivity check itself error.
	if _, err := dp.Db.Exec(`DROP TABLE plugin_hooks`); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/plugins/com.test.signer-b/enable", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("a DB error during the exclusivity check must refuse the enable (fail closed), got %d: %s", rec.Code, rec.Body.String())
	}
	var active int
	if err := dp.Db.QueryRow(`SELECT is_active FROM plugins WHERE id='com.test.signer-b'`).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if active != 0 {
		t.Fatal("the plugin must stay inactive when the check could not run")
	}
}

// B4 (review of ut-docs#675): each payment's reported amount is NET of the
// change handed back — a €20.00 cash tender against a €12.00 sale reports
// €12.00 collected, exactly what netPayments/CompleteSale/the receipt all
// record for the same sale. Reporting the gross tender would corrupt the
// signed record's payment-type breakdown.
func TestFiscalSignPayload_PaymentAmountNetsChangeGiven(t *testing.T) {
	in := &pos.SaleInput{
		SaleID:   "sale-change",
		Currency: "EUR",
		Lines: []pos.SaleLineInput{
			{Name: "Thing", Qty: 1, UnitPrice: money.FromMinor(1200), TaxRateBasisPoints: 1900},
		},
		Payments: []pos.PaymentInput{{
			MethodID:    "cash",
			Amount:      money.FromMinor(2000),
			ChangeGiven: money.FromMinor(800),
		}},
	}
	payload := buildFiscalSignPayload(in, time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC))
	if len(payload.Payments) != 1 {
		t.Fatalf("expected 1 payment, got %+v", payload.Payments)
	}
	if got := payload.Payments[0].Amount; got != 1200 {
		t.Fatalf("payment amount must net ChangeGiven (2000-800=1200 minor units), got %d", got)
	}
}

// ut-docs#833 (contract 1.9.0): a tipped payment carries whose money the
// tip is (ADR-0061 D3). A TSE signer needs it to put the tip on the signed
// Beleg correctly — an employee's tip is not the business's turnover
// (DSFinV-K TrinkgeldAN, not taxable), a tip the business keeps is
// (TrinkgeldAG). An empty recipient on a tipped payment is sent as
// "employee", the same default CompleteSale persists, so the signed record
// and the stored payment can never disagree. An untipped payment omits it.
func TestFiscalSignPayload_TipRecipientOnTippedPayments(t *testing.T) {
	in := &pos.SaleInput{
		SaleID:   "sale-tips",
		Currency: "EUR",
		Lines: []pos.SaleLineInput{
			{Name: "Thing", Qty: 1, UnitPrice: money.FromMinor(1290), TaxRateBasisPoints: 1900},
		},
		Payments: []pos.PaymentInput{
			{MethodID: "card", Amount: money.FromMinor(700), TipAmount: money.FromMinor(60), TipRecipient: pos.TipRecipientBusiness},
			{MethodID: "card", Amount: money.FromMinor(390), TipAmount: money.FromMinor(50)},
			{MethodID: "cash", Amount: money.FromMinor(200)},
		},
	}
	payload := buildFiscalSignPayload(in, time.Date(2026, 9, 24, 10, 0, 0, 0, time.UTC))
	want := []string{pos.TipRecipientBusiness, pos.TipRecipientEmployee, ""}
	for i, w := range want {
		if got := payload.Payments[i].TipRecipient; got != w {
			t.Fatalf("payment %d tip_recipient = %q, want %q", i, got, w)
		}
	}
	raw, err := json.Marshal(payload.Payments)
	if err != nil {
		t.Fatal(err)
	}
	var wire []map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if wire[0]["tip_recipient"] != "business" || wire[1]["tip_recipient"] != "employee" {
		t.Fatalf("tip_recipient must be on the wire for tipped payments, got %s", raw)
	}
	if _, ok := wire[2]["tip_recipient"]; ok {
		t.Fatalf("an untipped payment must omit tip_recipient, got %s", raw)
	}
}

// ut-docs#834 (contract 1.2.0): the payload must carry an explicit
// tax_inclusive flag rather than leaving a signer to infer the pricing mode
// by testing which reading of net/tax reconciles with Total.
func TestFiscalSignPayload_TaxInclusiveFlagMirrorsSaleInput(t *testing.T) {
	cases := []struct {
		name         string
		taxInclusive bool
	}{
		{name: "exclusive pricing", taxInclusive: false},
		{name: "inclusive pricing (German norm)", taxInclusive: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := &pos.SaleInput{
				SaleID:       "sale-tax-inclusive",
				Currency:     "EUR",
				TaxInclusive: tc.taxInclusive,
				Lines: []pos.SaleLineInput{
					{Name: "Thing", Qty: 1, UnitPrice: money.FromMinor(1190), TaxRateBasisPoints: 1900},
				},
			}
			payload := buildFiscalSignPayload(in, time.Date(2026, 8, 19, 10, 0, 0, 0, time.UTC))
			if payload.TaxInclusive != tc.taxInclusive {
				t.Fatalf("payload.TaxInclusive = %v, want %v", payload.TaxInclusive, tc.taxInclusive)
			}
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			var wire map[string]any
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			if got, ok := wire["tax_inclusive"]; !ok || got != tc.taxInclusive {
				t.Fatalf("wire payload tax_inclusive = %v (present=%v), want %v", got, ok, tc.taxInclusive)
			}
		})
	}
}

// An empty SaleInput.SaleType must never reach the wire as "" — the
// contract promises exactly two values, never a third silent one. Today's
// only production dispatcher (pos_api.go's completeTender) always sets
// SaleType explicitly before dispatch, so this can't happen in practice
// yet — but pos.CompleteSale ITSELF defaults an empty SaleType to "sale"
// (internal/pos/sales.go), and buildFiscalSignPayload runs before
// CompleteSale, on the same *SaleInput. A future caller that relies on
// CompleteSale's own default (the way it's tempting to, since it's right
// there) would silently ship an empty sale_type on the signed record.
// Mirror CompleteSale's own fallback here too, defensively, so the payload
// can never disagree with what the sale is ultimately recorded as.
func TestFiscalSignPayload_EmptySaleTypeDefaultsToSale(t *testing.T) {
	in := &pos.SaleInput{
		SaleID:       "sale-type-empty",
		Currency:     "EUR",
		TaxInclusive: true,
		Lines: []pos.SaleLineInput{
			{Name: "Thing", Qty: 1, UnitPrice: money.FromMinor(240), TaxRateBasisPoints: 1900},
		},
	}
	payload := buildFiscalSignPayload(in, time.Date(2026, 9, 2, 10, 0, 0, 0, time.UTC))
	if payload.SaleType != "sale" {
		t.Fatalf("payload.SaleType = %q, want %q (CompleteSale's own default)", payload.SaleType, "sale")
	}
}

// ut-docs#1203 (contract 1.6.0): the payload carries the sale's type so a
// DSFinV-K signer can tell a return from a sale of the same absolute amount
// — mirrors pos.SaleInput.SaleType verbatim (the same two values the sibling
// plugins.SaleCompletedEvent.SaleType already puts on the wire). Never
// omitted: every sale has a type.
func TestFiscalSignPayload_SaleTypeMirrorsSaleInput(t *testing.T) {
	cases := []struct {
		name     string
		saleType string
	}{
		{name: "sale", saleType: "sale"},
		{name: "return (refund)", saleType: "return"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := &pos.SaleInput{
				SaleID:       "sale-type",
				SaleType:     tc.saleType,
				Currency:     "EUR",
				TaxInclusive: true,
				Lines: []pos.SaleLineInput{
					{Name: "Thing", Qty: 1, UnitPrice: money.FromMinor(240), TaxRateBasisPoints: 1900},
				},
			}
			payload := buildFiscalSignPayload(in, time.Date(2026, 9, 2, 10, 0, 0, 0, time.UTC))
			if payload.SaleType != tc.saleType {
				t.Fatalf("payload.SaleType = %q, want %q", payload.SaleType, tc.saleType)
			}
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			var wire map[string]any
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			if got, ok := wire["sale_type"]; !ok || got != tc.saleType {
				t.Fatalf("wire payload sale_type = %v (present=%v), want %q", got, ok, tc.saleType)
			}
		})
	}
}

// ut-docs#1203 (contract 1.6.0), dispatch-level: a refund/return-shaped
// SaleInput — built exactly the way internal/pages/refund_page.go and
// inventory_api.go build theirs (SaleType "return", OriginalSaleID set) —
// sent through the REAL dispatchFiscalSignAsk + shared bus reaches the
// subscribed signer with `sale_type: "return"` on the wire, and an
// otherwise-identical "sale" input differs from it in that one key alone.
// Before 1.6.0 the two payloads were byte-for-byte identical (the exact
// defect: a €2.40 refund signed as €2.40 of positive turnover).
//
// Deliberately stops at the dispatch function rather than driving the
// refund handlers themselves: today neither refund_page.go nor
// inventory_api.go calls dispatchFiscalSignAsk at all (pos_api.go's
// completeTender is its only caller), so there is no end-to-end refund
// path whose dispatched payload could be intercepted — that gap is a
// separate follow-up, not something this contract-field change closes.
func TestFiscalSignAsk_ReturnDispatchCarriesSaleType(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	var mu sync.Mutex
	var captured [][]byte
	subscribeFiscalSignHandler(t, dp, "com.test.fiscal-sign-spy", func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		mu.Lock()
		captured = append(captured, append([]byte(nil), ev.Payload...))
		mu.Unlock()
		return json.RawMessage(`{"status":"approved"}`), nil
	})

	// Same shape for both, pre-set SaleID so the two payloads are comparable
	// (dispatch mints one only when empty; nothing is persisted here).
	mk := func(saleType string) *pos.SaleInput {
		return &pos.SaleInput{
			SaleID:         "sale-type-probe",
			SaleType:       saleType,
			ActorID:        "cashier-1",
			Currency:       "EUR",
			TaxInclusive:   true,
			OriginalSaleID: "orig-1",
			Lines: []pos.SaleLineInput{
				{Name: "Thing", Qty: 1, UnitPrice: money.FromMinor(240), TaxRateBasisPoints: 1900},
			},
			Payments:               []pos.PaymentInput{{MethodID: "cash", Amount: money.FromMinor(240), Currency: "EUR"}},
			AllowNegativeInventory: true,
		}
	}
	ctx := context.Background()
	for _, st := range []string{"sale", "return"} {
		if res := dispatchFiscalSignAsk(ctx, dp, mk(st), "", false); res.Outcome != fiscalSignApproved {
			t.Fatalf("%s: dispatch outcome = %v (%s), want approved", st, res.Outcome, res.Reason)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(captured) != 2 {
		t.Fatalf("signer saw %d payloads, want 2", len(captured))
	}
	wires := make([]map[string]any, 2)
	for i, raw := range captured {
		if err := json.Unmarshal(raw, &wires[i]); err != nil {
			t.Fatalf("payload %d: %v\n%s", i, err, raw)
		}
	}
	if got, ok := wires[0]["sale_type"]; !ok || got != "sale" {
		t.Fatalf("sale dispatch: wire sale_type = %v (present=%v), want \"sale\"\n%s", got, ok, captured[0])
	}
	if got, ok := wires[1]["sale_type"]; !ok || got != "return" {
		t.Fatalf("return dispatch: wire sale_type = %v (present=%v), want \"return\"\n%s", got, ok, captured[1])
	}
	// Everything else must be identical — sale_type is the ONLY thing that
	// tells the two apart (tendered_at is wall-clock, so it is excluded).
	for _, w := range wires {
		delete(w, "sale_type")
		delete(w, "original_sale") // only on a return (contract 1.21.0)
		delete(w, "tendered_at")
	}
	if !reflect.DeepEqual(wires[0], wires[1]) {
		t.Fatalf("sale and return payloads differ beyond sale_type:\n sale:   %s\n return: %s", captured[0], captured[1])
	}
}

// ut-docs#834 (contract 1.2.0) as amended by ADR-0061 (contract 1.5.0): the
// sale-level discount is folded into Total but never reflected in
// VATBreakdown (a signer still apportions THAT itself); the service charge,
// since 1.5.0, IS apportioned into VATBreakdown by core (its net and its
// tax folded into the existing per-rate lines) — the flat service_charge
// field stays on the wire for display/reconciliation only. Zero amounts
// stay omitted (omitempty) so an existing signer that never reads these two
// fields sees no shape change on the common no-sale-level-adjustment sale.
func TestFiscalSignPayload_SaleDiscountAndServiceChargeBreakout(t *testing.T) {
	in := &pos.SaleInput{
		SaleID:       "sale-discount-service",
		Currency:     "EUR",
		SaleDiscount: money.FromMinor(200),
		Charges:      []pos.ChargeInput{{Key: pos.ServiceChargeKey, Amount: money.FromMinor(150)}},
		Lines: []pos.SaleLineInput{
			{Name: "Thing", Qty: 1, UnitPrice: money.FromMinor(1000), TaxRateBasisPoints: 1900},
		},
	}
	payload := buildFiscalSignPayload(in, time.Date(2026, 8, 19, 10, 0, 0, 0, time.UTC))
	if payload.SaleDiscount != 200 {
		t.Fatalf("payload.SaleDiscount = %d, want 200", payload.SaleDiscount)
	}
	if payload.ServiceCharge != 150 {
		t.Fatalf("payload.ServiceCharge = %d, want 150 (retained, display-only since 1.5.0)", payload.ServiceCharge)
	}
	// Pin the reconciliation the contract doc promises (exclusive pricing:
	// total = subtotal - sale_discount + service_charge + tax-on-subtotal +
	// tax-on-service-charge): 1000 - 200 + 150 + 190 + 29 (19% of the 150
	// charge, ADR-0061) = 1169. Catches future drift between
	// buildFiscalSignPayload and pos.computeSaleTotals (ut-docs#834's
	// review, NIT 9).
	if payload.Total != 1169 {
		t.Fatalf("payload.Total = %d, want 1169", payload.Total)
	}
	// 1.5.0: the charge's apportioned net/tax are folded into the existing
	// per-rate line, not sent as a separate band or left to the signer.
	if len(payload.VATBreakdown) != 1 {
		t.Fatalf("want 1 vat band, got %+v", payload.VATBreakdown)
	}
	if b := payload.VATBreakdown[0]; b.RateBP != 1900 || b.Net != 1150 || b.Tax != 219 {
		t.Fatalf("1900bp band must fold in the charge (net 1000+150, tax 190+29), got %+v", b)
	}
	// The non-zero amounts must actually reach the wire under their
	// contract-documented snake_case keys, not just the Go struct fields —
	// a wrong/renamed json tag would pass the Go-field assertions above but
	// silently break every real consumer (ut-docs#834's review,
	// SHOULD-FIX 6).
	rawNonZero, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var wireNonZero map[string]any
	if err := json.Unmarshal(rawNonZero, &wireNonZero); err != nil {
		t.Fatal(err)
	}
	if got := wireNonZero["sale_discount"]; got != float64(200) {
		t.Fatalf(`wire "sale_discount" = %v, want 200`, got)
	}
	if got := wireNonZero["service_charge"]; got != float64(150) {
		t.Fatalf(`wire "service_charge" = %v, want 150`, got)
	}

	// A sale with neither omits both fields on the wire.
	plain := &pos.SaleInput{
		SaleID:   "sale-no-sale-level-adjustments",
		Currency: "EUR",
		Lines: []pos.SaleLineInput{
			{Name: "Thing", Qty: 1, UnitPrice: money.FromMinor(1000), TaxRateBasisPoints: 1900},
		},
	}
	raw, err := json.Marshal(buildFiscalSignPayload(plain, time.Date(2026, 8, 19, 10, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if _, ok := wire["sale_discount"]; ok {
		t.Fatalf("expected sale_discount omitted on the wire when zero, got %v", wire["sale_discount"])
	}
	if _, ok := wire["service_charge"]; ok {
		t.Fatalf("expected service_charge omitted on the wire when zero, got %v", wire["service_charge"])
	}
}

// ADR-0061 Decision 2 / contract 1.5.0: the service charge's apportionment
// in the sign payload must come from the SAME shared function the tender
// path folds into computeSaleTotals — pinned here by asserting the merged
// per-rate lines equal the lines-only aggregate plus exactly
// pos.ApportionServiceChargeTax's bands, across both pricing modes and
// multiple rate bands (net-value weighting, largest remainder on the
// highest band).
func TestFiscalSignPayload_ServiceChargeApportionedIntoVATBreakdown(t *testing.T) {
	lines := []pos.SaleLineInput{
		{Name: "Food", Qty: 1, UnitPrice: money.FromMinor(1000), TaxRateBasisPoints: 1900},
		{Name: "Paper", Qty: 1, UnitPrice: money.FromMinor(500), TaxRateBasisPoints: 700},
	}
	for _, tc := range []struct {
		name         string
		taxInclusive bool
	}{
		{"exclusive", false},
		{"inclusive", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := &pos.SaleInput{
				SaleID:       "sale-charge-bands-" + tc.name,
				Currency:     "EUR",
				TaxInclusive: tc.taxInclusive,
				Charges:      []pos.ChargeInput{{Key: pos.ServiceChargeKey, Amount: money.FromMinor(300)}},
				Lines:        lines,
			}
			payload := buildFiscalSignPayload(in, time.Date(2026, 8, 24, 10, 0, 0, 0, time.UTC))

			// Expected: per-line aggregate + the shared function's bands.
			wantBands := map[int]fiscalSignAskVATLine{}
			var lineTax, chargeTax money.Money
			for _, l := range lines {
				net := pos.AmountForQuantity(l.UnitPrice, l.Qty)
				tax, _ := pos.ComputeTaxBasisPoints(net, l.TaxRateBasisPoints, tc.taxInclusive)
				agg := wantBands[l.TaxRateBasisPoints]
				agg.RateBP = l.TaxRateBasisPoints
				agg.Net += net.Minor()
				agg.Tax += tax.Minor()
				wantBands[l.TaxRateBasisPoints] = agg
				lineTax = lineTax.Add(tax)
			}
			for _, b := range pos.ApportionServiceChargeTax(money.FromMinor(300), pos.ChargeTaxLinesFromSale(lines), tc.taxInclusive, 0) {
				agg := wantBands[b.RateBP]
				agg.RateBP = b.RateBP
				agg.Net += b.Amount.Minor()
				agg.Tax += b.Tax.Minor()
				agg.ServiceChargeNet += b.Amount.Minor()
				agg.ServiceChargeTax += b.Tax.Minor()
				wantBands[b.RateBP] = agg
				chargeTax = chargeTax.Add(b.Tax)
			}
			if len(payload.VATBreakdown) != len(wantBands) {
				t.Fatalf("want %d bands, got %+v", len(wantBands), payload.VATBreakdown)
			}
			for _, got := range payload.VATBreakdown {
				if want := wantBands[got.RateBP]; got != want {
					t.Fatalf("band %d: got %+v, want %+v (charge must merge via the shared apportionment)", got.RateBP, got, want)
				}
			}

			// Total mirrors computeSaleTotals: inclusive is gross-in
			// gross-out; exclusive adds line AND charge tax on top.
			want := money.FromMinor(1500 + 300)
			if !tc.taxInclusive {
				want = want.Add(lineTax).Add(chargeTax)
			}
			if payload.Total != want.Minor() {
				t.Fatalf("payload.Total = %d, want %d", payload.Total, want.Minor())
			}
		})
	}
}

// --- ut-docs#585: §6 KassenSichV TSE evidence on "approved" (contract 1.1.0)

// The parsed dispatch result carries the optional `tse` evidence through to
// the tender path; a bare {"status":"approved"} (still fully valid, 1.1.0 is
// additive) carries none; an evidence object WITHOUT the signature itself is
// treated as absent (a signature-less object proves nothing worth keeping).
func TestFiscalSignAsk_ApprovedCarriesTSEEvidence(t *testing.T) {
	cases := []struct {
		name     string
		response string
		want     *fiscalTSEEvidence
	}{
		{
			name: "full evidence",
			response: `{"status":"approved","tse":{"transaction_number":4711,"signature_counter":12345,` +
				`"serial_number":"TSE-TEST-SERIAL-1","start_time":"2026-08-15T10:31:00Z",` +
				`"log_time":"2026-08-15T10:31:02Z","signature":"TESTSIGBASE64==",` +
				`"signature_algorithm":"ecdsa-plain-SHA256"}}`,
			want: &fiscalTSEEvidence{
				TransactionNumber:  4711,
				SignatureCounter:   12345,
				SerialNumber:       "TSE-TEST-SERIAL-1",
				StartTime:          "2026-08-15T10:31:00Z",
				LogTime:            "2026-08-15T10:31:02Z",
				Signature:          "TESTSIGBASE64==",
				SignatureAlgorithm: "ecdsa-plain-SHA256",
			},
		},
		{name: "bare approved", response: `{"status":"approved"}`, want: nil},
		{
			name:     "evidence without signature is ignored",
			response: `{"status":"approved","tse":{"transaction_number":1,"serial_number":"x"}}`,
			want:     nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, dp := newFiscalSignDeps(t)
			subscribeFiscalSignHandler(t, dp, "com.test.fiscal-sign-evidence", func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
				return json.RawMessage(tc.response), nil
			})
			in := pos.SaleInput{
				Currency: "EUR",
				Lines:    []pos.SaleLineInput{{Name: "Thing", Qty: 1, UnitPrice: money.FromMinor(100), TaxRateBasisPoints: 2000}},
			}
			res := dispatchFiscalSignAsk(context.Background(), dp, &in, "", false)
			if res.Outcome != fiscalSignApproved {
				t.Fatalf("expected fiscalSignApproved, got %v (%s)", res.Outcome, res.Reason)
			}
			if tc.want == nil {
				if res.Evidence != nil {
					t.Fatalf("expected no evidence, got %+v", res.Evidence)
				}
				return
			}
			if res.Evidence == nil {
				t.Fatal("expected the evidence carried through, got nil")
			}
			if *res.Evidence != *tc.want {
				t.Fatalf("evidence mismatch:\n got %+v\nwant %+v", *res.Evidence, *tc.want)
			}
		})
	}
}

// End-to-end through the REAL wazero runtime: a signer answering approved +
// TSE evidence completes the sale clean (no unsigned marker, no retry queue
// — the evidence is additive and changes no outcome), persists the evidence
// keyed on the sale id, and the rendered receipt carries the actual field
// values plus a QR code — never placeholders.
func TestFiscalSignAsk_ApprovedWithTSEEvidencePersistsAndRenders(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	installFiscalSignWasmPlugin(t, dp, "com.test.fiscal-sign-tse", "fiscalsign_tse_guest")
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}

	rec := fiscalSignTender(t, mux, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := countSales(t, dp); got != 1 {
		t.Fatalf("expected 1 sale, got %d", got)
	}
	// Additive: an approved-with-evidence sale is exactly as clean as a
	// bare-approved one.
	if n := countAuditRows(t, dp, "unsigned_fiscal_signing"); n != 0 {
		t.Fatalf("approved-with-evidence sale must carry no unsigned_fiscal_signing marker, got %d", n)
	}
	assertNoFiscalSignRetryQueue(t, dp)

	// Persisted, keyed on the real sale row's id.
	var saleID string
	if err := dp.Db.QueryRow(`SELECT id FROM sales`).Scan(&saleID); err != nil {
		t.Fatal(err)
	}
	sig, ok, err := data.NewPOSRepo(dp.Db).GetFiscalTSESignature(context.Background(), saleID)
	if err != nil || !ok {
		t.Fatalf("expected persisted TSE evidence for sale %s, ok=%v err=%v", saleID, ok, err)
	}
	if sig.TransactionNumber != 4711 || sig.SignatureCounter != 12345 ||
		sig.SerialNumber != "TSE-TEST-SERIAL-1" || sig.Signature != "TESTSIGBASE64==" ||
		sig.StartTime != "2026-08-15T10:31:00Z" || sig.LogTime != "2026-08-15T10:31:02Z" ||
		sig.SignatureAlgorithm != "ecdsa-plain-SHA256" {
		t.Fatalf("persisted evidence mismatch: %+v", sig)
	}

	// Rendered on the inline HTML receipt: real values. No QR — since
	// ut-docs#2880 the QR comes only from a signer's receipt.qr_payload.
	body := rec.Body.String()
	for _, want := range []string{"TSE-TEST-SERIAL-1", "4711", "12345", "TESTSIGBASE64==", "ecdsa-plain-SHA256"} {
		if !strings.Contains(body, want) {
			t.Fatalf("receipt must render TSE evidence value %q, got: %s", want, body)
		}
	}
}

// ut-docs#763: a sale that WAS signed but then failed to persist its §6
// evidence must not go silent — unlike the pre-fix behaviour, it now gets
// the same journal marker + Problems-ring treatment declareUnsignedFiscalSale
// gives an actual signing failure. Forces the failure by dropping the
// evidence table out from under RecordFiscalTSESignature (same DB-error
// injection technique as TestFiscalSignExclusivity_EnableFailsClosedOnDBError)
// rather than mocking the repository — real error, real path.
func TestFiscalSignAsk_EvidencePersistFailureIsObservable(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	logging.ResetRecent()
	installFiscalSignWasmPlugin(t, dp, "com.test.fiscal-sign-tse-fail", "fiscalsign_tse_guest")
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`DROP TABLE fiscal_tse_signatures`); err != nil {
		t.Fatal(err)
	}

	rec := fiscalSignTender(t, mux, false)

	// (0) Never unwinds or blocks the sale — additive observability only.
	if rec.Code != http.StatusOK {
		t.Fatalf("sale must complete despite the evidence persist failure, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := countSales(t, dp); got != 1 {
		t.Fatalf("expected 1 sale, got %d", got)
	}
	var saleID string
	if err := dp.Db.QueryRow(`SELECT id FROM sales`).Scan(&saleID); err != nil {
		t.Fatal(err)
	}
	// The evidence itself really is gone — this is what makes the failure
	// worth flagging in the first place, not just an incidental side effect.
	if n := countAuditRows(t, dp, "unsigned_fiscal_signing"); n != 0 {
		t.Fatalf("a persist failure is not a signing failure, must carry no unsigned_fiscal_signing marker, got %d", n)
	}

	// (a) journal marker, attached to the real sale row.
	var markerSaleID, markerPayload string
	if err := dp.Db.QueryRow(`SELECT entity_id, data_json FROM audit_log WHERE entity_type='sale' AND action='fiscal_evidence_persist_failed'`).
		Scan(&markerSaleID, &markerPayload); err != nil {
		t.Fatalf("expected a sale/fiscal_evidence_persist_failed audit row: %v", err)
	}
	if markerSaleID != saleID {
		t.Fatalf("marker not attached to the sale: %q != %q", markerSaleID, saleID)
	}
	if !strings.Contains(markerPayload, "no such table") {
		t.Fatalf("marker payload should carry the failure reason, got %s", markerPayload)
	}

	// (c) operator alert in the Problems ring.
	foundProblem := false
	for _, p := range logging.Recent() {
		if strings.Contains(p.Msg, saleID) && strings.Contains(p.Msg, "evidence failed to persist") {
			foundProblem = true
		}
	}
	if !foundProblem {
		t.Fatalf("expected a Problems-ring warning naming sale %s; recent: %+v", saleID, logging.Recent())
	}
}

// A till with no signer (or a signer that returns no evidence) renders
// NEITHER the TSE block NOR placeholder values — absence is absence.
func TestFiscalSignAsk_NoEvidenceRendersNoTSEBlock(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := fiscalSignTender(t, mux, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	// `receipt-tse"` (closing quote) matches the block's class attribute but
	// not the style sheet's .receipt-tse-* rules, which are always emitted.
	for _, forbidden := range []string{`receipt-tse"`, "TSE serial number", "TSE transaction no."} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("a sale with no TSE evidence must not render the TSE block (%q found): %s", forbidden, body)
		}
	}
}

// Once the owner is disabled, the second signer enables normally — and a
// plugin with no fiscal.sign.ask hook is never affected by the check.
func TestFiscalSignExclusivity_EnableSucceedsWithoutConflict(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	mux := http.NewServeMux()
	registerPluginAPI(mux, dp)

	// seedForPages' plugins table carries updated_at since ut-docs#625, so
	// the real SetPluginActive stamp is already available -- no ALTER TABLE
	// workaround needed here anymore.
	seedFiscalSignPluginRows(t, dp, "com.test.signer-a", false)
	seedFiscalSignPluginRows(t, dp, "com.test.signer-b", false)
	if _, err := dp.Db.Exec(`INSERT INTO plugin_catalog (id, version, name, description, runtime, entrypoint, package_url, sha256, author, website, tags_json, min_pos_version, api_version, published_at)
VALUES ('com.test.no-hook', '1.0.0', 'No Hook', 'desc', 'wasm', './plugin.wasm', 'url', 'sha', 'auth', 'site', '[]', '0.0.0', '1', datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO plugins (id, name, version, install_state, entrypoint, runtime, is_active, trust_level)
VALUES ('com.test.no-hook', 'No Hook', '1.0.0', 'installed', './plugin.wasm', 'wasm', 0, 'trusted')`); err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"com.test.signer-b", "com.test.no-hook"} {
		req := httptest.NewRequest(http.MethodPost, "/api/plugins/"+id+"/enable", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 enabling %s with no active conflict, got %d: %s", id, rec.Code, rec.Body.String())
		}
	}
}

// --- ADR-0077 Decision 1: fiscal.sign.start (ut-docs#1519) -----------------

// A known-offline tender must never dispatch fiscal.sign.start at all — same
// short-circuit fiscal.sign.ask already has, extended to this second point
// per ADR-0077 D1 (called out explicitly as missing from the ADR's own first
// draft).
func TestFiscalSignStart_KnownOfflineSkipsDispatch(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	var invocations atomic.Int32
	subscribeFiscalSignStartHandler(t, dp, "com.test.fiscal-start-offline", func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		invocations.Add(1)
		return json.RawMessage(`{"status":"acknowledged","tx_id":"tx-1","tx_revision":1}`), nil
	})
	grantSignerPerm(t, dp, "com.test.fiscal-start-offline", "net:*")
	in := pos.SaleInput{Currency: "EUR", Offline: true}
	dispatchFiscalSignStart(context.Background(), dp, &in)
	dp.WaitForAsyncWork()
	if n := invocations.Load(); n != 0 {
		t.Fatalf("known-offline must never dispatch fiscal.sign.start, got %d invocations", n)
	}
}

// dispatchFiscalSignStart must return to its caller immediately — the
// dispatch (and the plugin's own handling of it) happens entirely on a
// goroutine this call never waits for. Proven by having the subscribed
// handler block on a channel this test controls: if dispatchFiscalSignStart
// waited for it, this test would time out.
func TestFiscalSignStart_NeverBlocksTheCaller(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	release := make(chan struct{})
	subscribeFiscalSignStartHandler(t, dp, "com.test.fiscal-start-slow", func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		<-release
		return json.RawMessage(`{"status":"acknowledged","tx_id":"tx-slow","tx_revision":1}`), nil
	})
	// Release the handler before this test function returns, so the
	// t.Cleanup(dp.WaitForAsyncWork) registered by newFiscalSignDeps doesn't
	// hang waiting on a goroutine stuck forever on <-release.
	defer close(release)

	in := pos.SaleInput{Currency: "EUR"}
	done := make(chan struct{})
	go func() {
		dispatchFiscalSignStart(context.Background(), dp, &in)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("dispatchFiscalSignStart must return immediately, not wait for the plugin's handler")
	}
}

// The core round trip (ADR-0077 D1/D2): a subscribed fiscal.sign.start
// handler's "acknowledged" answer is captured and persisted, THEN echoed
// into the SAME sale's later fiscal.sign.ask ("finish") request as
// started_tx_id/started_tx_revision.
func TestFiscalSignStart_CapturesTxIDAndEchoesOnAskFinish(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	subscribeFiscalSignStartHandler(t, dp, "com.test.fiscal-start-ok", func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		return json.RawMessage(`{"status":"acknowledged","tx_id":"tx-42","tx_revision":3}`), nil
	})
	var captured fiscalSignAskPayload
	subscribeFiscalSignHandler(t, dp, "com.test.fiscal-ask-capture", func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		if err := json.Unmarshal(ev.Payload, &captured); err != nil {
			t.Fatal(err)
		}
		return json.RawMessage(`{"status":"approved"}`), nil
	})

	in := pos.SaleInput{Currency: "EUR"}
	dispatchFiscalSignStart(context.Background(), dp, &in)
	// The round trip runs on a goroutine (dispatchFiscalSignStart never
	// waits for it) — wait for it to actually finish before asking
	// "finish", exactly as a real tender's authorize-loop latency would in
	// production (ADR-0077 D1: "genuinely likely to complete before finish
	// fires in the common case").
	dp.WaitForAsyncWork()

	res := dispatchFiscalSignAsk(context.Background(), dp, &in, "", false)
	if res.Outcome != fiscalSignApproved {
		t.Fatalf("expected fiscalSignApproved, got %v (%s)", res.Outcome, res.Reason)
	}
	if captured.StartedTxID != "tx-42" || captured.StartedTxRevision != 3 {
		t.Fatalf("expected started_tx_id/started_tx_revision echoed from the captured start round trip, got %+v", captured)
	}

	start, ok, err := data.NewPOSRepo(dp.Db).GetFiscalSignStart(context.Background(), in.SaleID)
	if err != nil || !ok {
		t.Fatalf("expected a persisted fiscal_sign_starts row, ok=%v err=%v", ok, err)
	}
	if start.TxID != "tx-42" || start.TxRevision != 3 {
		t.Fatalf("persisted start mismatch: %+v", *start)
	}
}

// A start answer that never reaches "acknowledged" (still a valid, honest
// non-failure per the point's own best-effort framing — see
// fiscalSignStartResponse's doc comment) must leave the later finish
// dispatch's started_tx_id/started_tx_revision omitted, and must persist
// nothing — the degraded case, not an error.
func TestFiscalSignStart_UnacknowledgedAnswerLeavesAskFieldsOmitted(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	subscribeFiscalSignStartHandler(t, dp, "com.test.fiscal-start-pending", func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		return json.RawMessage(`{"status":"pending"}`), nil
	})
	var captured fiscalSignAskPayload
	subscribeFiscalSignHandler(t, dp, "com.test.fiscal-ask-capture2", func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		_ = json.Unmarshal(ev.Payload, &captured)
		return json.RawMessage(`{"status":"approved"}`), nil
	})

	in := pos.SaleInput{Currency: "EUR"}
	dispatchFiscalSignStart(context.Background(), dp, &in)
	dp.WaitForAsyncWork()
	dispatchFiscalSignAsk(context.Background(), dp, &in, "", false)

	if captured.StartedTxID != "" || captured.StartedTxRevision != 0 {
		t.Fatalf("expected no echoed identifier for a non-acknowledged start answer, got %+v", captured)
	}
	if _, ok, err := data.NewPOSRepo(dp.Db).GetFiscalSignStart(context.Background(), in.SaleID); ok || err != nil {
		t.Fatalf("expected no persisted fiscal_sign_starts row for a non-acknowledged answer, ok=%v err=%v", ok, err)
	}
}

// ADR-0077 D1's shared-id requirement holds even when ONLY fiscal.sign.start
// has a subscriber (a till mid-rollout of the two-phase dispatch, or a
// signer that hasn't yet added the "finish" hook): SaleID is still minted so
// a later fiscal.sign.start-only signer's own state (plugin_storage,
// keyed by sale_id) has something stable to key against.
func TestFiscalSignStart_MintsSaleIDWhenAskHasNoSubscriber(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	subscribeFiscalSignStartHandler(t, dp, "com.test.fiscal-start-only", func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		return json.RawMessage(`{"status":"acknowledged","tx_id":"tx-only","tx_revision":1}`), nil
	})
	in := pos.SaleInput{Currency: "EUR"}
	if in.SaleID != "" {
		t.Fatal("precondition: SaleID must start empty")
	}
	dispatchFiscalSignStart(context.Background(), dp, &in)
	if in.SaleID == "" {
		t.Fatal("expected fiscal.sign.start (with a subscriber) to mint SaleID even with no fiscal.sign.ask subscriber")
	}
	dp.WaitForAsyncWork()

	res := dispatchFiscalSignAsk(context.Background(), dp, &in, "", false)
	if res.Outcome != fiscalSignNoSigner {
		t.Fatalf("expected fiscalSignNoSigner (no ask subscriber installed), got %v", res.Outcome)
	}
}

// ADR-0077 D1/D2, ut-docs#1519, review finding: completeTender's own
// dispatchFiscalSignStart(ctx, d, &saleInput) → dispatchFiscalSignAsk(ctx,
// d, &saleInput) call-site wiring (pos_api.go) shares one SaleID through
// the REAL HTTP tender path — not just proven at the dispatch-function
// level (the tests above call dispatchFiscalSignStart/dispatchFiscalSignAsk
// directly). The persisted sale's own id must equal the fiscal_sign_starts
// row's sale_id.
func TestFiscalSignStart_SharesSaleIDWithFinishThroughTender(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	subscribeFiscalSignStartHandler(t, dp, "com.test.fiscal-start-tender", func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		return json.RawMessage(`{"status":"acknowledged","tx_id":"tx-tender-1","tx_revision":1}`), nil
	})
	var captured fiscalSignAskPayload
	subscribeFiscalSignHandler(t, dp, "com.test.fiscal-ask-tender", func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		_ = json.Unmarshal(ev.Payload, &captured)
		return json.RawMessage(`{"status":"approved"}`), nil
	})
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}

	rec := fiscalSignTender(t, mux, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	dp.WaitForAsyncWork()

	var saleID string
	if err := dp.Db.QueryRow(`SELECT id FROM sales`).Scan(&saleID); err != nil {
		t.Fatal(err)
	}
	if captured.SaleID != saleID {
		t.Fatalf("fiscal.sign.ask saw sale_id %q but the persisted sale is %q — the two dispatches disagree on which sale they cover", captured.SaleID, saleID)
	}
	// NOT asserting captured.StartedTxID/StartedTxRevision here: within one
	// real HTTP request, dispatchFiscalSignStart's goroutine and
	// dispatchFiscalSignAsk's own dispatch run back to back with nothing in
	// between them waiting on the goroutine — ADR-0077 D1 says the round
	// trip is "genuinely likely to complete before finish fires in the
	// common case" because start has the whole (real, network-latency-bound)
	// authorize loop's duration to answer, but an in-process test handler
	// with no real latency can run either order. The isolated
	// TestFiscalSignStart_CapturesTxIDAndEchoesOnAskFinish test already
	// proves the echo itself works, by deliberately waiting for the
	// goroutine (dp.WaitForAsyncWork) BEFORE calling dispatchFiscalSignAsk.
	// This test's own job is narrower: prove the two dispatches agree on
	// SaleID through the real handler wiring (just checked above), and that
	// the goroutine's own persisted row (checked below, itself awaited) is
	// keyed on that same id — the exact regression a dropped SaleID-carrier
	// thread (review finding, ut-docs#1519) would produce.
	var startSaleID, startTxID string
	var startTxRevision int64
	if err := dp.Db.QueryRow(`SELECT sale_id, tx_id, tx_revision FROM fiscal_sign_starts WHERE sale_id = ?`, saleID).
		Scan(&startSaleID, &startTxID, &startTxRevision); err != nil {
		t.Fatalf("expected a fiscal_sign_starts row keyed on the sale's own id %q: %v", saleID, err)
	}
	if startSaleID != saleID || startTxID != "tx-tender-1" || startTxRevision != 1 {
		t.Fatalf("unexpected fiscal_sign_starts row: sale_id=%q tx_id=%q tx_revision=%d", startSaleID, startTxID, startTxRevision)
	}
}

// ADR-0062 step 2 (ut-docs#985): vat_breakdown folds EVERY charge through
// pos.ApportionChargesTax (each at its own basis), the flat service_charge
// field is the charges' sum, and the total includes every charge. No
// contract shape change (the `charges` array is ut-docs#986).
func TestFiscalSignPayload_MultiChargeFoldedPerCharge(t *testing.T) {
	// 1000 @19% (tax 190). Charges: 100 per-line (all at 19% -> 19) and
	// 50 at a flat 7% (4, half-up of 3.5). Exclusive total:
	// 1000 + 150 + 190 + 19 + 4 = 1363.
	in := &pos.SaleInput{
		SaleID:   "sale-multi-charge",
		Currency: "EUR",
		Charges: []pos.ChargeInput{
			{Key: pos.ServiceChargeKey, Amount: money.FromMinor(100)},
			{Key: "levy", Label: "Levy", Amount: money.FromMinor(50), TaxBasisBP: 700},
		},
		Lines: []pos.SaleLineInput{{Name: "Thing", Qty: 1, UnitPrice: money.FromMinor(1000), TaxRateBasisPoints: 1900}},
	}
	p := buildFiscalSignPayload(in, time.Date(2026, 9, 26, 10, 0, 0, 0, time.UTC))
	if p.ServiceCharge != 150 || p.Total != 1363 {
		t.Fatalf("service_charge %d total %d, want 150/1363", p.ServiceCharge, p.Total)
	}
	want := []fiscalSignAskVATLine{{RateBP: 700, Net: 50, Tax: 4, ServiceChargeNet: 50, ServiceChargeTax: 4}, {RateBP: 1900, Net: 1100, Tax: 209, ServiceChargeNet: 100, ServiceChargeTax: 19}}
	if !reflect.DeepEqual(p.VATBreakdown, want) {
		t.Fatalf("vat_breakdown = %+v, want %+v", p.VATBreakdown, want)
	}
}

// ut-docs#4300 (contract 1.16.0): every vat_breakdown entry names the part
// of its net/tax that is the charges' apportioned share, so a signer can
// take it out before splitting the sale discount the way pos.VATBandsForSale
// does (discount on the goods, charge folded in afterwards). The parts are
// exactly what ApportionChargesTax folded in, and absent without a charge.
func TestFiscalSignPayload_ChargePartPerRate(t *testing.T) {
	lines := []pos.SaleLineInput{
		{Name: "Food", Qty: 1, UnitPrice: money.FromMinor(1000), TaxRateBasisPoints: 1900},
		{Name: "Paper", Qty: 1, UnitPrice: money.FromMinor(500), TaxRateBasisPoints: 700},
	}
	for _, inclusive := range []bool{false, true} {
		charges := []pos.ChargeInput{
			{Key: pos.ServiceChargeKey, Amount: money.FromMinor(301)},
			{Key: "levy", Label: "Levy", Amount: money.FromMinor(50), TaxBasisBP: 700},
		}
		in := &pos.SaleInput{SaleID: "sale-charge-part", Currency: "EUR", TaxInclusive: inclusive, Charges: charges, Lines: lines}
		p := buildFiscalSignPayload(in, time.Date(2026, 10, 14, 10, 0, 0, 0, time.UTC))
		want := map[int][2]int64{}
		for _, b := range pos.ApportionChargesTax(charges, pos.ChargeTaxLinesFromSale(lines), inclusive) {
			want[b.RateBP] = [2]int64{b.Amount.Minor(), b.Tax.Minor()}
		}
		if len(p.VATBreakdown) != 2 {
			t.Fatalf("inclusive=%v: vat_breakdown = %+v", inclusive, p.VATBreakdown)
		}
		for _, v := range p.VATBreakdown {
			if got := [2]int64{v.ServiceChargeNet, v.ServiceChargeTax}; got != want[v.RateBP] || got[0] == 0 {
				t.Fatalf("inclusive=%v rate %d: charge part %v, want %v", inclusive, v.RateBP, got, want[v.RateBP])
			}
		}
	}

	in := &pos.SaleInput{SaleID: "sale-no-charge", Currency: "EUR", Lines: lines}
	raw, err := json.Marshal(buildFiscalSignPayload(in, time.Date(2026, 10, 14, 10, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "service_charge_") {
		t.Fatalf("a sale without a charge must not send the charge parts: %s", raw)
	}
}

// ut-docs#6910: Asked is true only when the ask was really sent; a parent
// ctx cancelled inside the handler does not turn an approval into a failure.
func TestDispatchFiscalSignAsk_AskedOnlyWhenDispatched(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	in := pos.SaleInput{Currency: "EUR"}
	if res := dispatchFiscalSignAsk(context.Background(), dp, &in, "", false); res.Asked {
		t.Fatalf("no signer installed: Asked must be false, got %+v", res)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	subscribeFiscalSignHandler(t, dp, "com.test.fiscal-sign-6910-unit", func(_ context.Context, _ plugins.Event) (json.RawMessage, error) {
		cancel()
		return json.RawMessage(`{"status":"approved"}`), nil
	})
	res := dispatchFiscalSignAsk(ctx, dp, &in, "", false)
	if !res.Asked || res.Outcome != fiscalSignApproved {
		t.Fatalf("answered ask: want Asked && approved even though the parent ctx was cancelled mid-ask, got %+v", res)
	}
}

// ut-docs#6910: a known-offline tender is never sent, so Asked stays false
// (the cancellable SkippedOffline path) and the sale proceeds-and-declares.
func TestDispatchFiscalSignAsk_KnownOfflineNotAsked(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	var calls atomic.Int32
	subscribeFiscalSignHandler(t, dp, "com.test.fiscal-sign-6910-offline", func(_ context.Context, _ plugins.Event) (json.RawMessage, error) {
		calls.Add(1)
		return json.RawMessage(`{"status":"approved"}`), nil
	})
	grantSignerPerm(t, dp, "com.test.fiscal-sign-6910-offline", "net:*")
	off := pos.SaleInput{Currency: "EUR", Offline: true}
	if res := dispatchFiscalSignAsk(context.Background(), dp, &off, "", false); res.Asked || res.Outcome != fiscalSignSkippedOffline {
		t.Fatalf("known-offline: want Asked=false and SkippedOffline, got %+v", res)
	}
	if calls.Load() != 0 {
		t.Fatalf("known-offline must not dispatch, got %d calls", calls.Load())
	}
}

// Review H3 (ut-docs#7874): the TENDER path raises the "needs recover" flag
// when a sale completes unsigned and recover is reachable. Removing the
// noteFiscalSigningFailed call in completeTender fails this test. The
// provider is never asked.
func TestFiscalSignAsk_UnsignedTenderRaisesNeedsRecover(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	asks := unsignedSigner(t, dp, "com.test.signer")
	makeRecoverReachable(t, dp)
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	if rec := fiscalSignTender(t, mux, false); rec.Code != http.StatusOK {
		t.Fatalf("sale must complete, got %d: %s", rec.Code, rec.Body.String())
	}
	last, ok := fiscalStatusLast(context.Background(), dp)
	if !ok || !last.NeedsRecover {
		t.Fatalf("unsigned sale did not raise the needs-recover flag: %+v", last)
	}
	if !last.At.IsZero() {
		t.Fatalf("raising invented a test result: %+v", last)
	}
	if asks.Load() != 0 {
		t.Fatal("the provider must not be asked after an unsigned sale")
	}
}
