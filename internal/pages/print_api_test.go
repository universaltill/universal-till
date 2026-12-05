package pages

import (
	"bytes"
	"context"
	"fmt"
	"github.com/universaltill/universal-till/internal/httpx"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/print"
	"github.com/universaltill/universal-till/internal/settings"
)

func newPrintAPITestDeps(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	chdirRoot(t)
	db := openPagesTestDB(t)
	t.Cleanup(func() { db.Close() })
	seedForPages(t, db)
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })

	cfg := &config.Config{
		Theme:   "default",
		Locales: config.Locales{Currency: "GBP", TaxRateBP: 2000},
		Marketplace: config.MarketplaceConfig{
			EndpointURL: "http://localhost:8081",
		},
	}
	pm, err := plugins.Init(t.Context(), cfg, db)
	if err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	t.Cleanup(func() { pm.Close(context.Background()) })
	state := common.LoadState(t.Context(), settings.NewStore(db), cfg)
	dp := &common.Deps{
		Cfg:      cfg,
		Db:       db,
		State:    state,
		Menu:     []common.MenuItem{{Href: "/", Label: "Home"}},
		Pm:       pm,
		Settings: settings.NewStore(db),
	}
	mux := http.NewServeMux()
	registerPrintAPI(mux, dp)
	return mux, dp
}

// ut-docs#1728: with nothing stored, the charset is resolved from the
// store's own currency/locale instead of the hardcoded "utf8" that made
// ut-docs#1243's CP858 support opt-in. A EUR/de-DE till must default to the
// code page that can actually print "€" — this is the assertion whose
// absence let #1243 close green while real receipts still read "âÎ¬2.50".
func TestPrinterConfig_UnsetCharsetResolvesFromStoreCurrency(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	ctx := context.Background()
	if err := dp.Settings.Set(ctx, "store.currency", "EUR"); err != nil {
		t.Fatalf("set store.currency: %v", err)
	}
	if err := dp.Settings.Set(ctx, "store.locale", "de-DE"); err != nil {
		t.Fatalf("set store.locale: %v", err)
	}
	if got := printerConfig(ctx, dp).Charset; got != "cp858" {
		t.Fatalf("unset charset for a EUR/de-DE store = %q, want cp858", got)
	}

	// An explicit choice still wins over the resolved default.
	if err := dp.Settings.Set(ctx, "printer.charset", "utf8"); err != nil {
		t.Fatalf("set printer.charset: %v", err)
	}
	if got := printerConfig(ctx, dp).Charset; got != "utf8" {
		t.Fatalf("explicit charset = %q, want the operator's own utf8 to win", got)
	}
}

// A Turkish store keeps the pass-through: CP858 has neither 'ı' nor 'ş'.
func TestPrinterConfig_UnsetCharsetKeepsPassThroughForTurkishStore(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	ctx := context.Background()
	if err := dp.Settings.Set(ctx, "store.currency", "TRY"); err != nil {
		t.Fatalf("set store.currency: %v", err)
	}
	if err := dp.Settings.Set(ctx, "store.locale", "tr-TR"); err != nil {
		t.Fatalf("set store.locale: %v", err)
	}
	if got := printerConfig(ctx, dp).Charset; got != "utf8" {
		t.Fatalf("unset charset for a TRY/tr-TR store = %q, want utf8", got)
	}
}

func TestPrinterConfig_Defaults(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	cfg := printerConfig(context.Background(), dp)
	if cfg.Mode != "off" {
		t.Fatalf("expected default mode 'off', got %q", cfg.Mode)
	}
	// ut-docs#1728: "utf8" here is the resolver's ANSWER FOR THIS HARNESS,
	// not a fixed default any more — newPrintAPITestDeps never calls
	// SaveRuntimeConfig, so store.currency/store.locale are both empty and
	// DefaultCharset("", "") correctly falls back to the pass-through. A
	// real till resolves from its own configured shop; that is covered by
	// TestPrinterConfig_UnsetCharsetResolvesFromStoreCurrency above, which
	// is the assertion that would fail if the resolver regressed. Reading
	// this line as "an unconfigured till still sends UTF-8" would be wrong.
	if cfg.Charset != "utf8" {
		t.Fatalf("expected charset to fall back to 'utf8' with no store currency/locale set, got %q", cfg.Charset)
	}
	if !cfg.AutoPrint {
		t.Fatal("expected auto-print to default to true")
	}
	if cfg.Enabled() {
		t.Fatal("expected a default (unconfigured) printer to report Enabled()=false")
	}
	if cfg.DrawerPin != 2 {
		t.Fatalf("expected default drawer pin 2 (ut-docs#1136), got %d", cfg.DrawerPin)
	}
}

// ut-docs#1153: printerConfig used to discard the error from the underlying
// settings read entirely, so a genuine DB failure was indistinguishable
// from "not configured". printerConfigChecked must surface it; printerConfig
// itself (still used by 4 other call sites) must keep discarding it rather
// than changing shape or panicking.
func TestPrinterConfigChecked_SurfacesSettingsReadError(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	if _, err := dp.Db.Exec(`DROP TABLE settings`); err != nil {
		t.Fatalf("drop settings table: %v", err)
	}
	if _, err := printerConfigChecked(context.Background(), dp); err == nil {
		t.Fatal("expected printerConfigChecked to surface the settings read error, got nil")
	}
	cfg := printerConfig(context.Background(), dp)
	if cfg.Enabled() {
		t.Fatal("printerConfig on a broken settings read should fall back to defaults (Enabled()=false), not panic or report enabled")
	}
}

// ut-docs#425: printReceiptAsync/printKitchenAsync fire best-effort
// goroutines after tender that read Settings (and, on failure, write an
// audit row) through d.Db, with no caller left holding a handle to them —
// by design, checkout must never block on printer I/O. That is correct for
// callers, but a caller that closes Db and removes the directory its file
// lives in right after tender returns can race that goroutine's still-
// in-flight DB access — reproduced live with
// `go test -race -run TestSelfOrderShop_CheckoutAppliesPluginReportedTipFromAuthorizeResponse -count=N`:
// intermittent "sql: database is closed" from data.settings.get, and (via
// t.TempDir()'s RemoveAll racing SQLite's WAL sidecar files) the actual
// "directory not empty" cleanup failure this card is about.
//
// AsyncWork/WaitForAsyncWork (common.Deps) closes that gap. This test
// proves Wait genuinely blocks until BOTH goroutines have finished, not
// just started — NOT by inferring it from Close()/RemoveAll() succeeding
// (an earlier draft did exactly that and was caught by independent review:
// over 300 iterations under -race it passed every single time even with
// AsyncWork.Add/Done removed entirely, because Close()/RemoveAll() almost
// always succeed regardless — the actual "directory not empty" failure is
// a much rarer sub-case than "a goroutine is still touching a closed db",
// so asserting on the filesystem symptom instead of the goroutine's own
// effect made this a false-pass test). Instead: configure both printers
// pointing at a receipt/ticket that doesn't exist, so each goroutine is
// GUARANTEED to fail (no network I/O involved — buildReceiptDoc/
// buildKitchenTicket error out on the missing sale before ever reaching a
// transport) and write a failure-audit row. Immediately after
// WaitForAsyncWork returns, both rows must already be present — no
// polling, no retry. Pre-fix (Wait is a no-op), the goroutines have
// essentially never finished that fast, so this fails deterministically
// rather than depending on a rare filesystem race window.
func TestAsyncPrintGoroutinesFinishBeforeWaitForAsyncWorkReturns(t *testing.T) {
	for i := 0; i < 3; i++ {
		// A per-iteration clone of the once-migrated template
		// (openPagesTestDB, ut-docs#2191) — the assertion below is on the
		// goroutines' own effect (the audit rows), not on the filesystem
		// symptom, so the DB's own directory no longer needs to be hand-managed
		// here; the explicit Close at the end of each iteration stays.
		d := openPagesTestDB(t)
		dp := &common.Deps{
			Cfg:      &config.Config{Theme: "default"},
			Db:       d,
			Settings: settings.NewStore(d),
		}
		if err := dp.Settings.SetMany(context.Background(), map[string]string{
			keyPrinterMode:    "network",
			keyPrinterAddress: "unused.invalid:9100", // never dialed — the sale lookup fails first
			keyPrinterKitchen: "unused.invalid:9100",
		}); err != nil {
			t.Fatalf("iteration %d: seed printer settings: %v", i, err)
		}

		const receiptNo = "receipt-does-not-exist"
		// actorID "" -> audit_log.actor_id NULL (nullIfEmpty), so this
		// doesn't need a seeded users row to satisfy the FK.
		printReceiptAsync(dp, receiptNo, "", "")
		printKitchenAsync(dp, receiptNo, "", nil)
		dp.WaitForAsyncWork()

		var failureRows int
		if err := d.QueryRow(
			`SELECT COUNT(*) FROM audit_log WHERE entity_id = ? AND action IN ('print_failed', 'kitchen_print_failed')`,
			receiptNo,
		).Scan(&failureRows); err != nil {
			t.Fatalf("iteration %d: query audit_log: %v", i, err)
		}
		if failureRows != 2 {
			t.Fatalf("iteration %d: want 2 failure-audit rows (print_failed + kitchen_print_failed) immediately after WaitForAsyncWork, got %d — WaitForAsyncWork returned before both goroutines actually finished", i, failureRows)
		}

		if err := d.Close(); err != nil {
			t.Fatalf("iteration %d: Close: %v", i, err)
		}
	}
}

// ut-docs#513: app.Run needs to join Deps.AsyncWork into its own shutdown
// drain, but the *common.Deps app.go can see and the one printReceiptAsync/
// printKitchenAsync actually track their goroutines on are only the SAME
// instance if pages.Init hands the caller back the exact *common.Deps it
// built every handler with — not a copy, not a differently-constructed one.
// A full app.Run()-level test can't observe this cleanly (Run doesn't export
// deps, and forcing a real listen+shutdown cycle just to peek at a private
// field is a bigger, more brittle seam than this bug needs — see the
// Architect's design notes on this card). This is the honest test within
// reach instead: boot through the REAL pages.Init entrypoint (not a
// hand-built *common.Deps + registerPrintAPI like every other test in this
// file), fire a genuine tender through the resulting mux — which internally
// calls printReceiptAsync using ITS OWN dp, not a variable this test
// controls — then call WaitForAsyncWork on the *common.Deps Init returned to
// the caller. If that's a different instance than the one the handler
// closed over, the failure-audit row this test forces (device path in a
// directory that doesn't exist) would not reliably be there yet when this
// returns, and the test would flake/fail. It doesn't, deterministically,
// which is the proof this card's fix (threading Init's Deps back to app.go)
// is wired to the right object.
func TestInit_ReturnedDepsIsTheSameInstanceAsyncPrintGoroutinesTrack(t *testing.T) {
	chdirRoot(t)               // templates resolve relative to repo root
	t.Setenv("UT_AUTH", "off") // no operator session needed to hit /api/pos/*

	// A REAL migrated DB (same reason as newPrintFlagTestDeps above): the
	// resolver Init wires the cashier engine with queries items/item_barcodes
	// joined against item_images, a table this file's OTHER hand-rolled
	// seedForPages fixture doesn't define — fine for tests that hand-build
	// *common.Deps with a stub resolver, but this test needs a genuine
	// /api/pos/scan through the real Init-built mux to resolve, which means
	// the schema has to be the real one.
	dbase := &db.DB{DB: openPagesTestDB(t)}
	t.Cleanup(func() { dbase.Close() })
	// This item's own tax_code_id is unset, but pos.Service falls back to
	// the config's default tax rate for any line with a zero TaxRateBP
	// (effectiveTaxRateBP) — so the tender below reads the basket's actual
	// computed Total rather than assuming the bare item price.
	if _, err := dbase.DB.Exec(`INSERT INTO items (id, sku, name, base_price, is_active) VALUES ('itm-notax','NOTAX','No-Tax Item',500,1)`); err != nil {
		t.Fatalf("seed item: %v", err)
	}
	if _, err := dbase.DB.Exec(`INSERT INTO item_barcodes (barcode, item_id, is_primary) VALUES ('NOTAX','itm-notax',1)`); err != nil {
		t.Fatalf("seed item barcode: %v", err)
	}
	// Stock at the default location (001_init.sql seeds 'loc_main' itself) —
	// tender rejects the sale outright over insufficient stock otherwise.
	if _, err := dbase.DB.Exec(`INSERT INTO inventory (id, item_id, location_id, quantity, updated_at) VALUES ('inv-notax','itm-notax','loc_main',10,datetime('now'))`); err != nil {
		t.Fatalf("seed inventory: %v", err)
	}
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })

	// AuthDisabled mirrors the UT_AUTH=off above: Init reads it from cfg
	// (config.Init's single read), request-time handlers from the env.
	cfg := &config.Config{Theme: "default", Locales: config.Locales{Currency: "GBP", TaxRateBP: 2000}, AuthDisabled: true}
	// Cancelled on cleanup, same pattern as init_test.go's own Init caller:
	// Init starts several bgCtx-scoped background loops (StartSyncPush/
	// StartSyncPull/StartCloudSync/StartEODScheduler/
	// StartAutoUpdateScheduler) that would otherwise keep running against
	// dbase after this test's own t.Cleanup closes it.
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	pm, err := plugins.Init(ctx, cfg, dbase.DB)
	if err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	t.Cleanup(func() { pm.Close(context.Background()) })
	var wg sync.WaitGroup
	mux, dp := Init(ctx, ctx, cfg, pm, dbase.DB, nil, &wg)
	t.Cleanup(func() { httpx.InitRailVisibility(nil) }) // ut-docs#3079: Init wires a process-global checker bound to this test's DB

	// A printer that's guaranteed to fail fast (unopenable device path, no
	// network dial) so the async goroutine's effect — a print_failed audit
	// row — is deterministic, same technique as
	// TestAsyncPrintFailureSetsFlagAndSuccessClears above.
	missing := filepath.Join(t.TempDir(), "no-such-dir")
	if err := dp.Settings.SetMany(ctx, map[string]string{
		keyPrinterMode:    "device",
		keyPrinterDevice:  filepath.Join(missing, "receipt-printer"),
		keyPrinterKitchen: filepath.Join(missing, "kitchen-printer"),
	}); err != nil {
		t.Fatalf("seed failing printer settings: %v", err)
	}

	// Scan the tax-free item (barcode "NOTAX" -> itm-notax) — a real
	// completed sale through the real mux, which is what fires
	// printReceiptAsync/printKitchenAsync from inside pos_api.go's own dp,
	// not one this test constructed.
	scanReq := localRequest(http.MethodPost, "/api/pos/scan", strings.NewReader("code=NOTAX&qty=1"))
	scanReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	scanRec := httptest.NewRecorder()
	mux.ServeHTTP(scanRec, scanReq)
	if scanRec.Code != http.StatusOK {
		t.Fatalf("scan failed: code %d body %s", scanRec.Code, scanRec.Body.String())
	}

	// Tender the basket's ACTUAL total, not the item's bare price: an item
	// with no tax_code_id still falls back to the config-wide default tax
	// rate (pos.Service.effectiveTaxRateBP), so the price alone underpays.
	total := dp.Engine.Basket().Total.Minor()
	if total <= 0 {
		t.Fatalf("expected a positive basket total after scanning NOTAX, got %d", total)
	}
	tenderReq := localRequest(http.MethodPost, "/api/pos/tender", strings.NewReader(
		fmt.Sprintf(`{"payments":[{"method":"cash","amount":%d}]}`, total)))
	tenderReq.Header.Set("Content-Type", "application/json")
	tenderRec := httptest.NewRecorder()
	mux.ServeHTTP(tenderRec, tenderReq)
	if tenderRec.Code != http.StatusOK {
		t.Fatalf("tender failed: code %d body %s", tenderRec.Code, tenderRec.Body.String())
	}

	var receiptNo string
	if err := dbase.DB.QueryRowContext(ctx, `SELECT receipt_no FROM sales LIMIT 1`).Scan(&receiptNo); err != nil {
		t.Fatalf("read receipt_no: %v", err)
	}
	if receiptNo == "" {
		t.Fatal("expected a receipt number from the completed tender")
	}

	// The crux of the test: wait on the Deps INIT RETURNED TO THE CALLER,
	// not any internal reference. If this were a different *common.Deps than
	// the one pos_api.go's tender handler used, the goroutines it started
	// would be untracked here and this Wait would return immediately with
	// nothing yet written — racing the assertions below exactly the way
	// ut-docs#513 describes graceful shutdown racing them today.
	dp.WaitForAsyncWork()

	var failureRows int
	if err := dbase.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM audit_log WHERE entity_id = ? AND action IN ('print_failed', 'kitchen_print_failed')`,
		receiptNo,
	).Scan(&failureRows); err != nil {
		t.Fatalf("query audit_log: %v", err)
	}
	if failureRows != 2 {
		t.Fatalf("want 2 failure-audit rows (print_failed + kitchen_print_failed) immediately after "+
			"WaitForAsyncWork on Init's returned Deps, got %d — the returned *common.Deps is not the same "+
			"instance the tender handler's async print goroutines track", failureRows)
	}
}

// newPrintFlagTestDeps opens a REAL migrated SQLite DB (same harness shape
// as kitchen_print_test.go — the seedForPages fixture's hand-rolled sales
// table predates the migration-033/034 columns, so it can't exercise the
// print-failed flags) and seeds the two FK prerequisites seedReceiptSale
// relies on (sale_lines.item_id → items, payments.method_id →
// payment_methods).
func newPrintFlagTestDeps(t *testing.T) *common.Deps {
	t.Helper()
	dbase := &db.DB{DB: openPagesTestDB(t)}
	t.Cleanup(func() { dbase.Close() })
	// The 'cash' payment_methods row is seeded by 001_init.sql already; only
	// the item behind sale_lines.item_id needs adding.
	if _, err := dbase.DB.Exec(`INSERT INTO items (id, sku, name, base_price, is_active) VALUES ('itm1','ABC','Apple',120,1)`); err != nil {
		t.Fatalf("seed prerequisites: %v", err)
	}
	return &common.Deps{
		Cfg:      &config.Config{Theme: "default"},
		Db:       dbase.DB,
		Settings: settings.NewStore(dbase.DB),
	}
}

// findRecentOrder reads a receipt's row back through the same repo call the
// /ui/orders poll uses — the surface ut-docs#517a exists for.
func findRecentOrder(t *testing.T, dp *common.Deps, receiptNo string) data.OrderListEntry {
	t.Helper()
	orders, err := data.NewPOSRepo(dp.Db).ListRecentOrders(context.Background(), 50)
	if err != nil {
		t.Fatalf("ListRecentOrders: %v", err)
	}
	for _, o := range orders {
		if o.ReceiptNo == receiptNo {
			return o
		}
	}
	t.Fatalf("receipt %s not in recent orders: %+v", receiptNo, orders)
	return data.OrderListEntry{}
}

// ut-docs#517a: a REAL failed print attempt (device transport pointed at a
// path that cannot be opened — deterministic, no network) must set the
// sale's kitchen/receipt print-failed flags, and a subsequent REAL
// successful print (device transport writing to an ordinary temp file —
// the same code path a USB printer takes) must clear them. This drives the
// actual printReceiptAsync/printKitchenAsync goroutines against a real
// migrated DB with a real sales row — not a mocked print result.
func TestAsyncPrintFailureSetsFlagAndSuccessClears(t *testing.T) {
	dp := newPrintFlagTestDeps(t)
	seedReceiptSale(t, dp, "sale-pf", "R-PF1", "sale", "", 120, 0, 0)
	ctx := context.Background()

	missing := filepath.Join(t.TempDir(), "no-such-dir")
	if err := dp.Settings.SetMany(ctx, map[string]string{
		keyPrinterMode:    "device",
		keyPrinterDevice:  filepath.Join(missing, "receipt-printer"),
		keyPrinterKitchen: filepath.Join(missing, "kitchen-printer"),
	}); err != nil {
		t.Fatalf("seed failing printer settings: %v", err)
	}

	printReceiptAsync(dp, "R-PF1", "", "")
	printKitchenAsync(dp, "R-PF1", "", nil)
	dp.WaitForAsyncWork()

	entry := findRecentOrder(t, dp, "R-PF1")
	if entry.KitchenPrintFailedAt == "" {
		t.Fatal("failed kitchen print must set KitchenPrintFailedAt, got empty")
	}
	if entry.ReceiptPrintFailedAt == "" {
		t.Fatal("failed receipt print must set ReceiptPrintFailedAt, got empty")
	}

	// A later successful attempt clears the flags — the warning must not
	// stay stuck after the paper roll is replaced.
	okDir := t.TempDir()
	receiptDev := filepath.Join(okDir, "receipt-ok")
	kitchenDev := filepath.Join(okDir, "kitchen-ok")
	for _, p := range []string{receiptDev, kitchenDev} {
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatalf("create fake device file: %v", err)
		}
	}
	if err := dp.Settings.SetMany(ctx, map[string]string{
		keyPrinterDevice:  receiptDev,
		keyPrinterKitchen: kitchenDev,
	}); err != nil {
		t.Fatalf("seed working printer settings: %v", err)
	}

	printReceiptAsync(dp, "R-PF1", "", "")
	printKitchenAsync(dp, "R-PF1", "", nil)
	dp.WaitForAsyncWork()

	// Sanity: the "printer" files actually received bytes, so this was a
	// genuine successful print, not the disabled no-op path.
	for _, p := range []string{receiptDev, kitchenDev} {
		if fi, err := os.Stat(p); err != nil || fi.Size() == 0 {
			t.Fatalf("expected print bytes written to %s (err=%v)", p, err)
		}
	}
	entry = findRecentOrder(t, dp, "R-PF1")
	if entry.KitchenPrintFailedAt != "" {
		t.Fatalf("successful kitchen print must clear the flag, got %q", entry.KitchenPrintFailedAt)
	}
	if entry.ReceiptPrintFailedAt != "" {
		t.Fatalf("successful receipt print must clear the flag, got %q", entry.ReceiptPrintFailedAt)
	}
}

// The MANUAL kitchen reprint (POST /api/print/kitchen) participates too: an
// operator who fixes the printer and reprints from the till must see the
// warning clear, and a manual attempt that fails must set it.
func TestManualKitchenReprintSetsAndClearsPrintFailedFlag(t *testing.T) {
	dp := newPrintFlagTestDeps(t)
	mux := http.NewServeMux()
	registerKitchenPrintAPI(mux, dp)
	seedReceiptSale(t, dp, "sale-mk", "R-MK1", "sale", "", 120, 0, 0)
	ctx := context.Background()

	post := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/print/kitchen", strings.NewReader("receipt_no=R-MK1"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		mux.ServeHTTP(rec, req)
		return rec
	}

	// Failing manual print (unopenable device path) sets the flag.
	if err := dp.Settings.SetMany(ctx, map[string]string{
		keyPrinterKitchen: filepath.Join(t.TempDir(), "no-such-dir", "kitchen-printer"),
	}); err != nil {
		t.Fatal(err)
	}
	if rec := post(); rec.Code != http.StatusBadGateway {
		t.Fatalf("failing manual print: status = %d, want 502 (body %q)", rec.Code, rec.Body.String())
	}
	if entry := findRecentOrder(t, dp, "R-MK1"); entry.KitchenPrintFailedAt == "" {
		t.Fatal("failed manual kitchen print must set KitchenPrintFailedAt")
	}

	// Successful manual print (writable temp-file device) clears it.
	kitchenDev := filepath.Join(t.TempDir(), "kitchen-ok")
	if err := os.WriteFile(kitchenDev, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := dp.Settings.SetMany(ctx, map[string]string{keyPrinterKitchen: kitchenDev}); err != nil {
		t.Fatal(err)
	}
	if rec := post(); rec.Code != http.StatusOK {
		t.Fatalf("successful manual print: status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if entry := findRecentOrder(t, dp, "R-MK1"); entry.KitchenPrintFailedAt != "" {
		t.Fatalf("successful manual kitchen print must clear the flag, got %q", entry.KitchenPrintFailedAt)
	}
}

// ut-docs#2098 independent review, finding #1: a station-scoped resend
// tapped from a DISPLAY-ONLY station's own board (kitchenDisplayStation
// admits 'display' and 'both', but only 'printer'/'both' ever produce a
// target — buildKitchenTargets, kitchen_print.go) resolves to zero targets.
// Before the fix this read as a plain success: it rendered the ✓ span AND
// cleared kitchen_print_failed_at, even though nothing was ever sent and
// the sale's real failure was still real. It must instead render distinctly
// (never ✓) and leave the flag exactly as it found it.
func TestManualKitchenReprint_StationScopedNothingToSend_DoesNotFalselyClear(t *testing.T) {
	dp := newPrintFlagTestDeps(t)
	mux := http.NewServeMux()
	registerKitchenPrintAPI(mux, dp)
	ctx := context.Background()
	repo := data.NewPOSRepo(dp.Db)

	// A legacy default printer so kitchen printing overall reads as enabled
	// — a real shop with a display-only screen always has some OTHER print
	// destination too, or nothing would ever have set the flag in the first
	// place. Without this the handler would 400 before ever reaching
	// printKitchen, and the test would prove nothing about the real bug.
	if err := dp.Settings.Set(ctx, keyPrinterKitchen, filepath.Join(t.TempDir(), "kitchen.prn")); err != nil {
		t.Fatal(err)
	}
	seedReceiptSale(t, dp, "sale-disp", "R-DISP1", "sale", "", 120, 0, 0)

	screen, err := repo.CreateKitchenStation(ctx, "Pass Screen", data.KitchenDestinationDisplay, "")
	if err != nil {
		t.Fatal(err)
	}
	// itm1 (seedReceiptSale's own line) routes ONLY to the display-only
	// screen — this is the board a Pass Screen worker's tap comes from.
	if err := repo.SetItemStationRoutes(ctx, "itm1", []string{screen}); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetKitchenPrintFailed(ctx, "R-DISP1", "2026-09-11T10:00:00Z"); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/print/kitchen", strings.NewReader("receipt_no=R-DISP1&station_id="+screen))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), "✓") {
		t.Fatalf("a display-only station's own board must never report success for a resend it cannot act on, got %d %q", rec.Code, rec.Body.String())
	}
	if entry := findRecentOrder(t, dp, "R-DISP1"); entry.KitchenPrintFailedAt == "" {
		t.Fatal("a station-scoped call that sent nothing must NOT clear the sale's real still-failed kitchen warning")
	}
}

// ut-docs#2098 independent review, finding #3: the same "nothing to send"
// outcome as above, but via a station_id that doesn't resolve to anything
// for this sale at all (unknown id, or a station since disabled/deleted —
// the board simply left open) rather than a legitimately display-only one.
// Same requirement: never a false success, never a false clear.
func TestManualKitchenReprint_UnknownStationID_DoesNotFalselyClear(t *testing.T) {
	dp := newPrintFlagTestDeps(t)
	mux := http.NewServeMux()
	registerKitchenPrintAPI(mux, dp)
	ctx := context.Background()
	repo := data.NewPOSRepo(dp.Db)

	grill, err := repo.CreateKitchenStation(ctx, "Grill", data.KitchenDestinationPrinter, filepath.Join(t.TempDir(), "grill.prn"))
	if err != nil {
		t.Fatal(err)
	}
	seedReceiptSale(t, dp, "sale-unk", "R-UNK1", "sale", "", 120, 0, 0)
	if err := repo.SetItemStationRoutes(ctx, "itm1", []string{grill}); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetKitchenPrintFailed(ctx, "R-UNK1", "2026-09-11T10:00:00Z"); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/print/kitchen", strings.NewReader("receipt_no=R-UNK1&station_id=not-a-real-station"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), "✓") {
		t.Fatalf("an unknown station_id must never report success, got %d %q", rec.Code, rec.Body.String())
	}
	if entry := findRecentOrder(t, dp, "R-UNK1"); entry.KitchenPrintFailedAt == "" {
		t.Fatal("an unknown station_id must not clear a real still-failed warning")
	}
}

// ut-docs#2098 independent review, finding #2: kitchen_print_failed is a
// flag on the whole SALE (order_status_repo.go), not one per station. A
// station-scoped resend that succeeds for ITS OWN station used to clear
// that sale-wide flag unconditionally — hiding a DIFFERENT station's ticket
// that is still genuinely unsent. Only an unfiltered call may ever clear it
// clean; a station-scoped success must leave it exactly as it found it.
func TestManualKitchenReprint_StationScopedSuccess_DoesNotClearSaleWideFlag(t *testing.T) {
	dp := newPrintFlagTestDeps(t)
	mux := http.NewServeMux()
	registerKitchenPrintAPI(mux, dp)
	ctx := context.Background()
	repo := data.NewPOSRepo(dp.Db)

	seedReceiptSale(t, dp, "sale-part", "R-PART1", "sale", "", 120, 0, 0)
	// A second line for a second item, routed to a second station —
	// seedReceiptSale only ever creates the one itm1 line.
	if _, err := dp.Db.Exec(`INSERT INTO items (id, sku, name, base_price, is_active) VALUES ('itm2','DEF','Cola',250,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO sale_lines(id, sale_id, line_no, item_id, name_snapshot, sku_snapshot, quantity, unit_price, tax_rate_bp, tax_amount, total_before_tax, total_after_tax)
VALUES('sale-part-line2','sale-part',2,'itm2','Cola','DEF',1,250,0,0,250,250)`); err != nil {
		t.Fatal(err)
	}

	grillPrn := filepath.Join(t.TempDir(), "grill.prn")
	if err := os.WriteFile(grillPrn, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	grill, err := repo.CreateKitchenStation(ctx, "Grill", data.KitchenDestinationPrinter, grillPrn)
	if err != nil {
		t.Fatal(err)
	}
	// Bar's own printer address is unopenable — its ticket genuinely fails.
	bar, err := repo.CreateKitchenStation(ctx, "Bar", data.KitchenDestinationPrinter, filepath.Join(t.TempDir(), "missing-dir", "bar.prn"))
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetItemStationRoutes(ctx, "itm1", []string{grill}); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetItemStationRoutes(ctx, "itm2", []string{bar}); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetKitchenPrintFailed(ctx, "R-PART1", "2026-09-11T10:00:00Z"); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/print/kitchen", strings.NewReader("receipt_no=R-PART1&station_id="+grill))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "✓") {
		t.Fatalf("Grill-scoped resend must itself succeed (Grill's own printer is healthy), got %d %q", rec.Code, rec.Body.String())
	}
	if entry := findRecentOrder(t, dp, "R-PART1"); entry.KitchenPrintFailedAt == "" {
		t.Fatal("a Grill-scoped success must NOT clear the sale-wide warning while Bar's own ticket is still unsent")
	}
}

// Independent review, ut-docs#517a: the failure this feature exists to
// surface — an out-of-paper / unplugged / hung printer — does NOT fail fast.
// Both transports block until the print context's own deadline (deviceTransport
// selects on ctx.Done(), networkTransport hands the deadline to
// SetWriteDeadline), so printReceipt/printKitchen return their error with that
// context ALREADY EXPIRED. Recording the failure with it made database/sql drop
// the write before it reached the DB: no audit row, no ⚠ on /orders, the paid
// kiosk order silently lost — precisely the reported bug, in the precise case
// it was reported for. The failure must be written on a fresh context.
func TestAsyncPrintFailureIsRecordedWhenPrintCtxExpired(t *testing.T) {
	dp := newPrintFlagTestDeps(t)
	seedReceiptSale(t, dp, "sale-exp", "R-EXP1", "sale", "", 120, 0, 0)
	ctx := context.Background()

	// A configured, enabled printer — the settings read must succeed, so the
	// attempt is really made (this is not the "printing off" no-op path).
	if err := dp.Settings.SetMany(ctx, map[string]string{
		keyPrinterMode:    "device",
		keyPrinterDevice:  filepath.Join(t.TempDir(), "receipt-printer"),
		keyPrinterKitchen: filepath.Join(t.TempDir(), "kitchen-printer"),
	}); err != nil {
		t.Fatalf("seed printer settings: %v", err)
	}

	// Stand in for the hung printer: block until the print budget is spent,
	// then fail with the context error, exactly as the real transports do.
	// Two shapes: printKitchen's signature grew a station fan-out
	// (ut-docs#516, total/failures/err) that printReceipt never had.
	hang := func(ctx context.Context, _ *common.Deps, _, _ string) error {
		<-ctx.Done()
		return fmt.Errorf("printer write: %w", ctx.Err())
	}
	hangKitchen := func(ctx context.Context, _ *common.Deps, _, _, _ string, _ kitchenLineFilter) (int, []kitchenSendFailure, error) {
		<-ctx.Done()
		return 0, nil, fmt.Errorf("printer write: %w", ctx.Err())
	}
	restoreTimeout, restoreReceipt, restoreKitchen := printAsyncTimeout, printReceiptFn, printKitchenFn
	t.Cleanup(func() {
		printAsyncTimeout, printReceiptFn, printKitchenFn = restoreTimeout, restoreReceipt, restoreKitchen
	})
	// ut-docs#1018: 50ms flaked deterministically under `go test -race`. The
	// outer budget covers BOTH the settings read that happens before the
	// simulated hang (printerConfig/kitchenPrintingEnabled, real DB calls)
	// AND the hang itself — under -race's scheduling/instrumentation
	// overhead, the settings read alone could burn the whole 50ms, so
	// printerConfig/kitchenPrintingEnabled saw an already-expired ctx and
	// returned early via the "no attempt" path before hang/hangKitchen ever
	// ran, silently skipping the very failure this test exists to check.
	// 400ms is generous headroom for that read while still keeping the test
	// fast (WaitForAsyncWork below only waits for the slower of two
	// goroutines run in parallel, not the sum).
	printAsyncTimeout = 400 * time.Millisecond
	printReceiptFn, printKitchenFn = hang, hangKitchen

	printReceiptAsync(dp, "R-EXP1", "", "")
	printKitchenAsync(dp, "R-EXP1", "", nil)
	dp.WaitForAsyncWork()

	entry := findRecentOrder(t, dp, "R-EXP1")
	if entry.ReceiptPrintFailedAt == "" {
		t.Error("a receipt print that hung until its deadline must still flag the sale, got empty")
	}
	if entry.KitchenPrintFailedAt == "" {
		t.Error("a kitchen print that hung until its deadline must still flag the sale, got empty")
	}
	// The audit trail must survive the same expiry (it did not before).
	audits, err := data.NewPOSRepo(dp.Db).ListAudit(ctx, data.AuditFilters{Limit: 50})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	var gotReceipt, gotKitchen bool
	for _, a := range audits {
		if a.EntityID != "R-EXP1" {
			continue
		}
		switch a.Action {
		case "print_failed":
			gotReceipt = true
		case "kitchen_print_failed":
			gotKitchen = true
		}
	}
	if !gotReceipt || !gotKitchen {
		t.Errorf("both print failures must be audited (receipt=%v kitchen=%v)", gotReceipt, gotKitchen)
	}
}

// ut-docs#1153: printerConfig/kitchenPrintingEnabled used to discard the
// error from the underlying settings read, treating a genuine DB failure
// identically to "printing off" — no attempt, no audit row, no /orders
// warning. Forcing an actual read error (dropping the settings table
// entirely, not just leaving it empty) reproduces the reported gap: this
// must now be audited and flagged exactly like any other print failure.
func TestAsyncPrintFailureIsRecordedWhenSettingsReadFails(t *testing.T) {
	dp := newPrintFlagTestDeps(t)
	seedReceiptSale(t, dp, "sale-sr", "R-SR1", "sale", "", 120, 0, 0)
	ctx := context.Background()

	if _, err := dp.Db.Exec(`DROP TABLE settings`); err != nil {
		t.Fatalf("drop settings table: %v", err)
	}

	printReceiptAsync(dp, "R-SR1", "", "")
	printKitchenAsync(dp, "R-SR1", "", nil)
	dp.WaitForAsyncWork()

	entry := findRecentOrder(t, dp, "R-SR1")
	if entry.ReceiptPrintFailedAt == "" {
		t.Error("a settings-read failure must flag the sale's receipt print, not silently no-op, got empty")
	}
	if entry.KitchenPrintFailedAt == "" {
		t.Error("a settings-read failure must flag the sale's kitchen print, not silently no-op, got empty")
	}

	audits, err := data.NewPOSRepo(dp.Db).ListAudit(ctx, data.AuditFilters{Limit: 50})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	var gotReceipt, gotKitchen bool
	for _, a := range audits {
		if a.EntityID != "R-SR1" {
			continue
		}
		switch a.Action {
		case "print_failed":
			gotReceipt = true
		case "kitchen_print_failed":
			gotKitchen = true
		}
	}
	if !gotReceipt || !gotKitchen {
		t.Errorf("both settings-read failures must be audited (receipt=%v kitchen=%v)", gotReceipt, gotKitchen)
	}
}

// Regression guard for the fix above: a printer that is genuinely
// unconfigured (settings table present and readable, just no rows) must
// still take the silent "no attempt" path — the fix must not turn every
// disabled printer into a false failure flag.
func TestAsyncPrintNoFailureFlagWhenPrinterGenuinelyOff(t *testing.T) {
	dp := newPrintFlagTestDeps(t)
	seedReceiptSale(t, dp, "sale-off", "R-OFF1", "sale", "", 120, 0, 0)

	printReceiptAsync(dp, "R-OFF1", "", "")
	printKitchenAsync(dp, "R-OFF1", "", nil)
	dp.WaitForAsyncWork()

	entry := findRecentOrder(t, dp, "R-OFF1")
	if entry.ReceiptPrintFailedAt != "" {
		t.Errorf("a genuinely unconfigured printer must not set ReceiptPrintFailedAt, got %q", entry.ReceiptPrintFailedAt)
	}
	if entry.KitchenPrintFailedAt != "" {
		t.Errorf("a genuinely unconfigured printer must not set KitchenPrintFailedAt, got %q", entry.KitchenPrintFailedAt)
	}
}

// Independent review, ut-docs#517a: the receipt warning must be clearable.
// A receipt only auto-prints once (at tender), so the journal's reprint is the
// ONLY later attempt a shop can make — and the shipped manual tells them to
// make it. Without this, a receipt ⚠ set once stayed on /orders forever, and
// a permanent warning is a warning nobody reads.
func TestManualReceiptReprintSetsAndClearsPrintFailedFlag(t *testing.T) {
	dp := newPrintFlagTestDeps(t)
	mux := http.NewServeMux()
	registerPrintAPI(mux, dp)
	seedReceiptSale(t, dp, "sale-mr", "R-MR1", "sale", "", 120, 0, 0)
	ctx := context.Background()

	post := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/print/receipt/R-MR1", nil))
		return rec
	}

	// Failing reprint (unopenable device path) flags the sale.
	if err := dp.Settings.SetMany(ctx, map[string]string{
		keyPrinterMode:   "device",
		keyPrinterDevice: filepath.Join(t.TempDir(), "no-such-dir", "receipt-printer"),
	}); err != nil {
		t.Fatal(err)
	}
	if rec := post(); rec.Code != http.StatusBadGateway {
		t.Fatalf("failing reprint: status = %d, want 502 (body %q)", rec.Code, rec.Body.String())
	}
	if entry := findRecentOrder(t, dp, "R-MR1"); entry.ReceiptPrintFailedAt == "" {
		t.Fatal("failed manual reprint must set ReceiptPrintFailedAt")
	}

	// Successful reprint clears it — the operator fixed the printer.
	dev := filepath.Join(t.TempDir(), "receipt-ok")
	if err := os.WriteFile(dev, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := dp.Settings.SetMany(ctx, map[string]string{keyPrinterDevice: dev}); err != nil {
		t.Fatal(err)
	}
	if rec := post(); rec.Code != http.StatusOK {
		t.Fatalf("successful reprint: status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if entry := findRecentOrder(t, dp, "R-MR1"); entry.ReceiptPrintFailedAt != "" {
		t.Fatalf("successful manual reprint must clear the flag, got %q", entry.ReceiptPrintFailedAt)
	}
}

func TestReceiptDesignFromSettings_Defaults(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	rd := receiptDesignFromSettings(context.Background(), dp)
	if rd.Footer != "Thank you!" {
		t.Fatalf("expected the friendly default footer, got %q", rd.Footer)
	}
	if rd.ShowSKU {
		t.Fatal("expected ShowSKU to default to false")
	}
	if !rd.ShowTax {
		t.Fatal("expected ShowTax to default to true")
	}
	if !rd.ShowBarcode {
		t.Fatal("expected ShowBarcode to default to true")
	}
	if len(rd.Header) != 0 {
		t.Fatalf("expected no header lines by default, got %+v", rd.Header)
	}
}

func TestReceiptLogoRaster_NoFileReturnsNilNotError(t *testing.T) {
	rd := receiptDesign{ShowLogo: true}
	// No logo file exists at paths.Data(...) in this fresh temp dir —
	// must degrade to no logo, never block a receipt over a missing file.
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })
	if raster := receiptLogoRaster(rd); raster != nil {
		t.Fatalf("expected nil raster when no logo file exists, got %d bytes", len(raster))
	}
	if raster := receiptLogoRaster(receiptDesign{ShowLogo: false}); raster != nil {
		t.Fatal("expected nil raster when ShowLogo is false, regardless of any file")
	}
}

func seedReceiptSale(t *testing.T, dp *common.Deps, id, receiptNo, saleType, originalReceiptFor string, total, tip, changeGiven int64) {
	t.Helper()
	ctx := context.Background()
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, created_at, completed_at)
VALUES(?, ?, 'completed', ?, 'GBP', ?, 0, 0, ?, datetime('now'), datetime('now'))`, id, receiptNo, saleType, total, total); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sale_lines(id, sale_id, line_no, item_id, name_snapshot, sku_snapshot, quantity, unit_price, tax_rate_bp, tax_amount, total_before_tax, total_after_tax)
VALUES(?, ?, 1, 'itm1', 'Apple', 'ABC', 1, ?, 0, 0, ?, ?)`, id+"-line1", id, total, total, total); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO payments(id, sale_id, method_id, amount, currency, change_given, tip_amount, paid_at) VALUES(?,?,?,?,'GBP',?,?,datetime('now'))`,
		id+"-pay", id, "cash", total, changeGiven, tip); err != nil {
		t.Fatal(err)
	}
	if originalReceiptFor != "" {
		if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sale_links(id, sale_id, original_sale_id, reason) VALUES(?,?,?,'test')`, id+"-link", id, originalReceiptFor); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBuildReceiptDoc_NormalSale(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	seedReceiptSale(t, dp, "sale1", "R001", "sale", "", 120, 0, 0)

	// ut-docs#5773: an unnamed shop (no store.name yet) carries no name, never a placeholder.
	doc, err := buildReceiptDoc(context.Background(), dp, "R001")
	if err != nil {
		t.Fatal(err)
	}
	if doc.StoreName != "" {
		t.Fatalf("unnamed shop: expected an empty store name, got %q", doc.StoreName)
	}
	if err := dp.Settings.Set(context.Background(), common.KeyStoreName, "Café Linde"); err != nil {
		t.Fatal(err)
	}
	doc, err = buildReceiptDoc(context.Background(), dp, "R001")
	if err != nil {
		t.Fatal(err)
	}
	if doc.StoreName != "Café Linde" {
		t.Fatalf("expected the shop's name, got %q", doc.StoreName)
	}
	if len(doc.Lines) != 1 || doc.Lines[0].Name != "Apple" {
		t.Fatalf("expected the sale's line, got %+v", doc.Lines)
	}
	if doc.Barcode != "R001" {
		t.Fatalf("expected the receipt number as the scan-to-refund barcode (ShowBarcode defaults true), got %q", doc.Barcode)
	}
	if !doc.KickDrawer {
		t.Fatal("expected the drawer to kick for a cash payment")
	}
	for _, m := range doc.Meta {
		if strings.Contains(m, "REFUND") {
			t.Fatalf("expected no REFUND marker on a plain sale, got %+v", doc.Meta)
		}
	}
}

func TestBuildReceiptDoc_RefundReferencesOriginalReceipt(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	seedReceiptSale(t, dp, "sale1", "R001", "sale", "", 120, 0, 0)
	seedReceiptSale(t, dp, "return1", "R002", "return", "sale1", 120, 0, 0)

	doc, err := buildReceiptDoc(context.Background(), dp, "R002")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(doc.Meta, "\n")
	if !strings.Contains(joined, "REFUND") {
		t.Fatalf("expected a REFUND marker, got %+v", doc.Meta)
	}
	if !strings.Contains(joined, "R001") {
		t.Fatalf("expected the original receipt number referenced, got %+v", doc.Meta)
	}
}

func TestBuildReceiptDoc_TipAndChangeShowAsPaymentLines(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	seedReceiptSale(t, dp, "sale1", "R001", "sale", "", 1000, 150, 200)

	doc, err := buildReceiptDoc(context.Background(), dp, "R001")
	if err != nil {
		t.Fatal(err)
	}
	var change, tip *string
	for i, p := range doc.Payments {
		if p.Label == "Change" {
			change = &doc.Payments[i].Amount
		}
		if p.Label == "Tip" {
			tip = &doc.Payments[i].Amount
		}
	}
	if change == nil {
		t.Fatalf("expected a Change payment line, got %+v", doc.Payments)
	}
	if tip == nil {
		t.Fatalf("expected a Tip payment line, got %+v", doc.Payments)
	}
	// Assert the actual printed amounts, not just that a line with the
	// right label exists — a regression that mislabeled or swapped the
	// minor-unit values would still pass a label-only check.
	if *change != "£2.00" {
		t.Fatalf("expected Change £2.00 (change_given=200), got %q", *change)
	}
	if *tip != "£1.50" {
		t.Fatalf("expected Tip £1.50 (tip_amount=150), got %q", *tip)
	}
}

// ut-docs#72: a non-zero service charge shows as its own receipt line,
// distinct from Tax/Discount/TOTAL and from a payment's Tip line.
func TestBuildReceiptDoc_ServiceChargeShowsAsDistinctTotalsLine(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	ctx := context.Background()
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, service_charge_amount, created_at, completed_at)
VALUES('sale-sc', 'R-SC1', 'completed', 'sale', 'GBP', 1000, 0, 0, 1100, 100, datetime('now'), datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sale_lines(id, sale_id, line_no, item_id, name_snapshot, sku_snapshot, quantity, unit_price, tax_rate_bp, tax_amount, total_before_tax, total_after_tax)
VALUES('sale-sc-line1', 'sale-sc', 1, 'itm1', 'Apple', 'ABC', 1, 1000, 0, 0, 1000, 1000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO payments(id, sale_id, method_id, amount, currency, change_given, tip_amount, paid_at) VALUES('sale-sc-pay','sale-sc','cash',1100,'GBP',0,0,datetime('now'))`); err != nil {
		t.Fatal(err)
	}

	doc, err := buildReceiptDoc(ctx, dp, "R-SC1")
	if err != nil {
		t.Fatal(err)
	}
	var serviceCharge *string
	for i, kv := range doc.Totals {
		if kv.Label == "Service Charge" {
			serviceCharge = &doc.Totals[i].Amount
		}
	}
	if serviceCharge == nil {
		t.Fatalf("expected a Service Charge totals line, got %+v", doc.Totals)
	}
	if *serviceCharge != "£1.00" {
		t.Fatalf("expected Service Charge £1.00 (service_charge_amount=100), got %q", *serviceCharge)
	}
}

// A sale with no service charge (the common case, service_charge_amount
// defaults to 0) must NOT show a Service Charge line at all.
func TestBuildReceiptDoc_NoServiceChargeLineWhenZero(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	seedReceiptSale(t, dp, "sale1", "R001", "sale", "", 120, 0, 0)

	doc, err := buildReceiptDoc(context.Background(), dp, "R001")
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range doc.Totals {
		if kv.Label == "Service Charge" {
			t.Fatalf("expected no Service Charge line when service_charge_amount is 0, got %+v", doc.Totals)
		}
	}
}

func TestBuildReceiptDoc_UnknownReceipt(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	if _, err := buildReceiptDoc(context.Background(), dp, "NO-SUCH-RECEIPT"); err == nil {
		t.Fatal("expected an error for an unknown receipt number")
	}
}

// --- HTTP handlers ---

func TestPostSettingsPrinter_ValidatesModeAndCharset(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPrintAPITestDeps(t)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/settings/printer", strings.NewReader("mode=bogus"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for an invalid mode, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/settings/printer", strings.NewReader("mode=network&address=192.168.1.50:9100&charset=weird"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for a valid mode, got %d: %s", rec.Code, rec.Body.String())
	}
	cfg := printerConfig(context.Background(), dp)
	if cfg.Mode != "network" || cfg.Address != "192.168.1.50:9100" {
		t.Fatalf("expected the settings persisted, got %+v", cfg)
	}
	// An unrecognized charset silently falls back to utf8 rather than
	// storing garbage.
	if cfg.Charset != "utf8" {
		t.Fatalf("expected charset to fall back to utf8, got %q", cfg.Charset)
	}
}

// ut-docs#1733 (independent review finding): the encoder supporting a
// charset is not the same as the operator's own save endpoint actually
// accepting it — an allow-list that forgets a new value silently discards
// the operator's choice back to "utf8" with no error, which nothing here
// pinned before this test. Each of the four new values must round-trip
// (win1254 added ut-docs#1775 — Turkish, not a eurozone locale, hence the
// name below no longer says "eurozone").
func TestPostSettingsPrinter_AcceptsNewSingleBytePageCharsets(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	for _, charset := range []string{"win1250", "win1257", "win1253", "win1254"} {
		t.Run(charset, func(t *testing.T) {
			mux, dp := newPrintAPITestDeps(t)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/settings/printer",
				strings.NewReader("mode=network&address=192.168.1.50:9100&charset="+charset))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusNoContent {
				t.Fatalf("expected 204, got %d: %s", rec.Code, rec.Body.String())
			}
			if cfg := printerConfig(context.Background(), dp); cfg.Charset != charset {
				t.Fatalf("expected charset %q to persist, got %q", charset, cfg.Charset)
			}
		})
	}
}

// TestPostSettingsPrinter_DrawerPin (ut-docs#1136): the drawer-kick
// connector pin is a real setting now, persisted like mode/charset, with
// the same "reject garbage, don't silently store it" treatment as an
// unrecognized mode, plus the specific requirement that an omitted field
// (a client built before this setting existed) keeps today's pin-2
// behaviour rather than 400ing on every pre-existing form submission.
func TestPostSettingsPrinter_DrawerPin(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPrintAPITestDeps(t)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/settings/printer", strings.NewReader("mode=off&drawerPin=3"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for an invalid drawerPin, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/settings/printer", strings.NewReader("mode=off"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 when drawerPin is omitted, got %d: %s", rec.Code, rec.Body.String())
	}
	if cfg := printerConfig(context.Background(), dp); cfg.DrawerPin != 2 {
		t.Fatalf("expected an omitted drawerPin to keep pin 2, got %d", cfg.DrawerPin)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/settings/printer", strings.NewReader("mode=off&drawerPin=5"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for drawerPin=5, got %d: %s", rec.Code, rec.Body.String())
	}
	if cfg := printerConfig(context.Background(), dp); cfg.DrawerPin != 5 {
		t.Fatalf("expected drawerPin=5 to persist, got %d", cfg.DrawerPin)
	}
}

// TestPostSettingsPrinter_BlockedSessionGetsElevationPrompt (ut-docs#866): a
// denied session used to get a flat 403 (TestPostSettingsPrinter_
// RequiresManager, pre-#866); this endpoint is now wired onto the #557
// manager-override elevation mechanism, same as settings_page.go's own
// sites — a blocked cashier gets an in-place PIN prompt instead, and the
// setting is NOT changed until it's approved.
func TestPostSettingsPrinter_BlockedSessionGetsElevationPrompt(t *testing.T) {
	mux, dp := newPrintAPITestDeps(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/settings/printer",
		strings.NewReader("mode=network&address=192.168.1.50:9100&charset=ascii"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "elevation-dialog") ||
		!strings.Contains(rec.Body.String(), `name="override_pin"`) {
		t.Fatalf("blocked printer save = %d, want 200 with the elevation prompt: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-UT-Response"); got != "elevation-prompt" {
		t.Fatalf("blocked printer save: X-UT-Response = %q, want \"elevation-prompt\"", got)
	}
	// Hidden fields must replay the submitted form so the dialog's retry
	// resubmits the SAME values, not blank ones.
	if !strings.Contains(rec.Body.String(), `name="mode" value="network"`) ||
		!strings.Contains(rec.Body.String(), `name="address" value="192.168.1.50:9100"`) ||
		!strings.Contains(rec.Body.String(), `name="charset" value="ascii"`) {
		t.Fatalf("expected mode/address/charset to round-trip via Hidden fields, got: %s", rec.Body.String())
	}
	cfg := printerConfig(context.Background(), dp)
	if cfg.Mode == "network" {
		t.Fatal("printer settings must not have been changed without approval")
	}
}

func TestPostPrintTest_FailsCleanlyWithNoPrinterConfigured(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newPrintAPITestDeps(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/print/test", nil)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 with printer off, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPostPrintTest_RequiresManager(t *testing.T) {
	mux, _ := newPrintAPITestDeps(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/print/test", nil)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without a manager session, got %d", rec.Code)
	}
}

func TestPostPrintLabels_NoItemIDFails(t *testing.T) {
	mux, _ := newPrintAPITestDeps(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/print/labels", strings.NewReader("item_id=does-not-exist"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for an unknown item, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestClampCopies(t *testing.T) {
	cases := []struct{ in, want int }{
		{0, 1}, {-5, 1}, {1, 1}, {50, 50}, {51, 50}, {999, 50}, {3, 3},
	}
	for _, c := range cases {
		if got := clampCopies(c.in); got != c.want {
			t.Errorf("clampCopies(%d) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestPostPrintLabels_HandlesOutOfRangeCopiesGracefully(t *testing.T) {
	// The real clamped value is only observable on the success path (needs
	// a working print transport, not available here) — clampCopies itself
	// is directly unit-tested above. This just confirms an out-of-range
	// copies value never crashes or short-circuits validation before the
	// item-not-found check runs.
	mux, _ := newPrintAPITestDeps(t)
	for _, copies := range []string{"0", "-5", "999", "3"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/print/labels", strings.NewReader("item_id=does-not-exist&copies="+copies))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("copies=%s: expected 404 (item not found), got %d: %s", copies, rec.Code, rec.Body.String())
		}
	}
}

// ut-docs#585: a sale with recorded TSE evidence (fiscal_tse_signatures,
// written at tender time from the fiscal.sign.ask v1.1.0 approved response)
// prints the §6 KassenSichV field values as plain-text Meta lines on the
// ESC/POS path — real values, no QR (raster QR on that path is a declared
// non-goal for #585). A sale with no recorded evidence prints no TSE
// evidence lines at all, never placeholders.
func TestBuildReceiptDoc_TSESignatureLinesWhenRecorded(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	seedReceiptSale(t, dp, "sale1", "R001", "sale", "", 120, 0, 0)
	ctx := context.Background()

	// No evidence recorded: no TSE evidence lines (and no placeholders).
	doc, err := buildReceiptDoc(ctx, dp, "R001")
	if err != nil {
		t.Fatal(err)
	}
	if meta := strings.Join(doc.Meta, "\n"); strings.Contains(meta, "TSE serial") || strings.Contains(meta, "TSE transaction") {
		t.Fatalf("no recorded evidence must mean no TSE evidence lines, got %+v", doc.Meta)
	}
	// ut-docs#1245: no recorded evidence also means no printable QR raster.
	if len(doc.TSEQR) != 0 {
		t.Fatalf("no recorded evidence must mean no TSE QR raster, got %d bytes", len(doc.TSEQR))
	}

	if err := data.NewPOSRepo(dp.Db).RecordFiscalTSESignature(ctx, data.FiscalTSESignature{
		SaleID:             "sale1",
		TransactionNumber:  4711,
		SignatureCounter:   12345,
		SerialNumber:       "TSE-TEST-SERIAL-1",
		StartTime:          "2026-08-15T10:31:00Z",
		LogTime:            "2026-08-15T10:31:02Z",
		Signature:          "TESTSIGBASE64==",
		SignatureAlgorithm: "ecdsa-plain-SHA256",
	}); err != nil {
		t.Fatal(err)
	}

	doc, err = buildReceiptDoc(ctx, dp, "R001")
	if err != nil {
		t.Fatal(err)
	}
	meta := strings.Join(doc.Meta, "\n")
	for _, want := range []string{"TSE-TEST-SERIAL-1", "4711", "12345", "TESTSIGBASE64==", "ecdsa-plain-SHA256", "2026-08-15T10:31:00Z", "2026-08-15T10:31:02Z"} {
		if !strings.Contains(meta, want) {
			t.Fatalf("ESC/POS Meta must carry TSE evidence value %q, got %+v", want, doc.Meta)
		}
	}
	// ut-docs#2880: TSE evidence alone no longer yields a QR — core stopped
	// inventing a payload; the QR comes only from the signer's own stored
	// receipt.qr_payload (TestBuildReceiptDoc_FiscalReceiptQRFromStoredPayload).
	if len(doc.TSEQR) != 0 {
		t.Fatalf("TSE evidence without a receipt object must print no QR, got %d bytes", len(doc.TSEQR))
	}
}

// ut-docs#2880: the ESC/POS reprint rasters the QR from the signer's stored
// receipt.qr_payload (fiscal_receipt_evidence) — the exact bytes, never
// re-derived — and prints the signer's lines as Meta lines.
func TestBuildReceiptDoc_FiscalReceiptQRFromStoredPayload(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	seedReceiptSale(t, dp, "sale1", "R001", "sale", "", 120, 0, 0)
	ctx := context.Background()
	const payload = "V0;ut-till-1;Kassenbeleg-V1;Beleg^0.00_1.20_0.00_0.00_0.00^1.20:Bar;7;12;2026-09-26T10:00:00.000Z;2026-09-26T10:00:01.000Z;ecdsa-plain-SHA384;unixTime;SIG==;PUB=="
	if err := data.NewPOSRepo(dp.Db).RecordFiscalReceiptEvidence(ctx, data.FiscalReceiptEvidence{
		SaleID: "sale1", QRPayload: payload, Lines: []string{"Signer line one", "Signer line two"},
	}); err != nil {
		t.Fatal(err)
	}
	doc, err := buildReceiptDoc(ctx, dp, "R001")
	if err != nil {
		t.Fatal(err)
	}
	png, err := qrcode.Encode(payload, qrcode.Medium, 240)
	if err != nil {
		t.Fatal(err)
	}
	if want := print.RasterLogo(png); len(doc.TSEQR) == 0 || !bytes.Equal(doc.TSEQR, want) {
		t.Fatalf("printed QR must be the raster of the stored payload (got %d bytes, want %d)", len(doc.TSEQR), len(want))
	}
	meta := strings.Join(doc.Meta, "\n")
	for _, want := range []string{"Signer line one", "Signer line two"} {
		if !strings.Contains(meta, want) {
			t.Fatalf("ESC/POS Meta must carry signer line %q, got %+v", want, doc.Meta)
		}
	}
}

func TestPostPrintReceipt_ReprintFailsCleanlyWithNoPrinter(t *testing.T) {
	mux, dp := newPrintAPITestDeps(t)
	seedReceiptSale(t, dp, "sale1", "R001", "sale", "", 120, 0, 0)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/print/receipt/R001", nil)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 with no printer configured, got %d: %s", rec.Code, rec.Body.String())
	}

	// An audit entry is recorded either way (ok=false here).
	var count int
	if err := dp.Db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM audit_log WHERE entity_id = 'R001' AND action = 'receipt_reprint'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("expected exactly one receipt_reprint audit entry, got %d", count)
	}
}

// Review of ut-docs#675 (smaller finding alongside B1-B4): a sale whose
// signing gap was RESOLVED by a pre-1.4.0 build's background retry
// (a historical fiscal_signing_resolved audit row for the same sale — no
// current code path writes that row, ADR-0056/ut-docs#839) must reprint
// clean — the outage notice derives from the unsigned_fiscal_signing marker
// ONLY while no resolution row exists. An old sale whose recovery was
// already recorded back then must not claim on reprint that it is unsigned.
func TestBuildReceiptDoc_ResolvedSigningGapPrintsClean(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	seedReceiptSale(t, dp, "sale1", "R001", "sale", "", 120, 0, 0)
	ctx := context.Background()
	repo := data.NewPOSRepo(dp.Db)
	now := "2026-08-15T10:00:00Z"
	if err := repo.InsertAudit(ctx, nil, "", "sale", "sale1", "unsigned_fiscal_signing", map[string]any{
		"reason": "signing backend declared unreachable by the plugin",
	}, now, ""); err != nil {
		t.Fatal(err)
	}

	// Unresolved: the notice line prints.
	doc, err := buildReceiptDoc(ctx, dp, "R001")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(doc.Meta, "\n"), "not reachable or failed") {
		t.Fatalf("unresolved signing gap must print the outage notice, got %+v", doc.Meta)
	}

	// Resolved by a pre-1.4.0 build's background retry (historical row):
	// reprints are clean.
	if err := repo.InsertAudit(ctx, nil, "", "sale", "sale1", "fiscal_signing_resolved", map[string]any{
		"resolved_at": "2026-08-15T10:02:00Z",
	}, "2026-08-15T10:02:00Z", ""); err != nil {
		t.Fatal(err)
	}
	doc, err = buildReceiptDoc(ctx, dp, "R001")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(doc.Meta, "\n"), "not reachable or failed") {
		t.Fatalf("a resolved sale must reprint clean (no outage notice), got %+v", doc.Meta)
	}
}

// ut-docs#835: a sale whose signer declared "cannot-sign" carries its OWN
// ESC/POS notice line, worded so it never implies a connectivity outage —
// and, same as the outage marker above, prints clean when a historical
// fiscal_signing_resolved row shows a pre-1.4.0 build's background retry
// signed it back then (no current code writes that row — ADR-0056,
// ut-docs#839). Regression test for a gap the independent review of this card
// caught: the ESC/POS path had no coverage at all — deleting its
// cannot-sign case passed the full suite silently, which on this path means
// a printed customer receipt that looks identical to a signed sale.
func TestBuildReceiptDoc_CannotSignPrintsDistinctNoticeAndResolvesClean(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	seedReceiptSale(t, dp, "sale1", "R001", "sale", "", 120, 0, 0)
	ctx := context.Background()
	repo := data.NewPOSRepo(dp.Db)
	now := "2026-08-15T10:00:00Z"
	if err := repo.InsertAudit(ctx, nil, "", "sale", "sale1", "unsigned_fiscal_cannot_sign", map[string]any{
		"reason": "signing plugin declared this sale cannot be signed as presented",
	}, now, ""); err != nil {
		t.Fatal(err)
	}

	// Unresolved: the cannot-sign notice prints — and the outage wording
	// must NOT also appear (the two are mutually exclusive).
	doc, err := buildReceiptDoc(ctx, dp, "R001")
	if err != nil {
		t.Fatal(err)
	}
	meta := strings.Join(doc.Meta, "\n")
	if !strings.Contains(meta, "could not be signed as presented") {
		t.Fatalf("unresolved cannot-sign gap must print its own notice, got %+v", doc.Meta)
	}
	if strings.Contains(meta, "TSE unreachable") {
		t.Fatalf("cannot-sign must not also print the outage wording, got %+v", doc.Meta)
	}

	// Resolved by a pre-1.4.0 build's background retry (historical row):
	// reprints are clean.
	if err := repo.InsertAudit(ctx, nil, "", "sale", "sale1", "fiscal_signing_resolved", map[string]any{
		"resolved_at": "2026-08-15T10:02:00Z",
	}, "2026-08-15T10:02:00Z", ""); err != nil {
		t.Fatal(err)
	}
	doc, err = buildReceiptDoc(ctx, dp, "R001")
	if err != nil {
		t.Fatal(err)
	}
	meta = strings.Join(doc.Meta, "\n")
	if strings.Contains(meta, "could not be signed as presented") || strings.Contains(meta, "not reachable or failed") {
		t.Fatalf("a resolved cannot-sign sale must reprint clean (no notice), got %+v", doc.Meta)
	}
}

// seedMixedRateSale seeds a tax-inclusive GBP sale with a zero-rated food
// line (2 x Bread, £3.00, 0%) and a standard-rated line (3 x Wine, £36.00
// incl. £6.00 VAT, 20%) — the ut-docs#3337 mixed-rate scenario.
func seedMixedRateSale(t *testing.T, dp *common.Deps, id, receiptNo, createdAt string) {
	t.Helper()
	ctx := context.Background()
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, created_at, completed_at)
VALUES(?, ?, 'completed', 'sale', 'GBP', 3900, 0, 600, 3900, ?, ?)`, id, receiptNo, createdAt, createdAt); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sale_lines(id, sale_id, line_no, item_id, name_snapshot, sku_snapshot, quantity, unit_price, tax_rate_bp, tax_amount, total_before_tax, total_after_tax)
VALUES(?, ?, 1, 'itm1', 'Bread', 'BRD', 2, 150, 0, 0, 300, 300),
      (?, ?, 2, 'itm1', 'Wine', 'WIN', 3, 1200, 2000, 600, 3000, 3600)`,
		id+"-l1", id, id+"-l2", id); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO payments(id, sale_id, method_id, amount, currency, change_given, tip_amount, paid_at) VALUES(?,?,?,?,'GBP',0,0,?)`,
		id+"-pay", id, "cash", 3900, createdAt); err != nil {
		t.Fatal(err)
	}
}

// ut-docs#3337: with a seller VAT number configured, the receipt carries
// the VAT number and one row per VAT rate — even with receipt.show_tax off,
// which keeps gating only the lump Subtotal/Tax rows.
func TestBuildReceiptDoc_SellerVATNoAndPerRateBands(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	ctx := context.Background()
	setSeller(t, dp)
	if err := dp.Settings.Set(ctx, keyReceiptShowTax, "false"); err != nil {
		t.Fatal(err)
	}
	seedMixedRateSale(t, dp, "sale-mix", "R-MIX", "2026-09-30T10:00:00Z")

	doc, err := buildReceiptDoc(ctx, dp, "R-MIX")
	if err != nil {
		t.Fatal(err)
	}
	meta := strings.Join(doc.Meta, "\n")
	if !strings.Contains(meta, "VAT No: GB123456789") {
		t.Fatalf("expected the seller VAT number in Meta, got %q", doc.Meta)
	}
	if !strings.Contains(meta, "1 High Street") {
		t.Fatalf("expected the seller address in Meta (not in the receipt header), got %q", doc.Meta)
	}
	want := map[string]string{
		"Total incl. VAT 0.00%":  "£3.00",
		"Total incl. VAT 20.00%": "£36.00",
	}
	for label, amount := range want {
		found := false
		for _, kv := range doc.Totals {
			if kv.Label == label {
				found = true
				if kv.Amount != amount {
					t.Fatalf("%s: got %q, want %q", label, kv.Amount, amount)
				}
			}
		}
		if !found {
			t.Fatalf("expected a %q totals row, got %+v", label, doc.Totals)
		}
	}
	for _, kv := range doc.Totals {
		if kv.Label == "Subtotal" || kv.Label == "Tax" {
			t.Fatalf("show_tax=false must still hide the lump %s row, got %+v", kv.Label, doc.Totals)
		}
	}
}

// The seller address is not repeated when the receipt header already
// prints it.
func TestBuildReceiptDoc_SellerAddressNotDuplicatedWhenInHeader(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	ctx := context.Background()
	setSeller(t, dp)
	if err := dp.Settings.Set(ctx, keyReceiptHeader1, "1 High Street"); err != nil {
		t.Fatal(err)
	}
	seedMixedRateSale(t, dp, "sale-mix", "R-MIX", "2026-09-30T10:00:00Z")
	doc, err := buildReceiptDoc(ctx, dp, "R-MIX")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range doc.Meta {
		if m == "1 High Street" {
			t.Fatalf("seller address already in the header must not repeat in Meta, got %q", doc.Meta)
		}
	}
}

// The seller VAT number is not repeated when the receipt header already
// prints it, even as free text that isn't byte-identical to the "VAT No: "
// Meta line (review finding S1, ut-docs#3337).
func TestBuildReceiptDoc_SellerVATNoNotDuplicatedWhenInHeader(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	ctx := context.Background()
	setSeller(t, dp)
	if err := dp.Settings.Set(ctx, keyReceiptHeader1, "VAT No: GB123456789"); err != nil {
		t.Fatal(err)
	}
	seedMixedRateSale(t, dp, "sale-mix", "R-MIX", "2026-09-30T10:00:00Z")
	doc, err := buildReceiptDoc(ctx, dp, "R-MIX")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range doc.Meta {
		if strings.Contains(m, "GB123456789") {
			t.Fatalf("seller VAT number already in the header must not repeat in Meta, got %q", doc.Meta)
		}
	}
}

// Regression guard (ut-docs#3337): with NO seller VAT number configured —
// even with a seller name/address set for invoicing — the receipt is
// exactly the pre-change document: same Meta, same Totals, same bytes.
func TestBuildReceiptDoc_NoSellerVATNoUnchanged(t *testing.T) {
	for _, showTax := range []string{"true", "false"} {
		t.Run("show_tax="+showTax, func(t *testing.T) {
			_, dp := newPrintAPITestDeps(t)
			ctx := context.Background()
			if err := dp.Settings.Set(ctx, keyReceiptShowTax, showTax); err != nil {
				t.Fatal(err)
			}
			seedMixedRateSale(t, dp, "sale-mix", "R-MIX", "2026-09-30T10:00:00Z")
			before, err := buildReceiptDoc(ctx, dp, "R-MIX")
			if err != nil {
				t.Fatal(err)
			}
			wantDate := httpx.FormatDateTimeLatin(time.Date(2026, 9, 30, 10, 0, 0, 0, time.UTC).Local(), httpx.DefaultLocale())
			if got := strings.Join(before.Meta, "|"); got != "Receipt R-MIX|"+wantDate {
				t.Fatalf("Meta changed: got %q", got)
			}
			var labels []string
			for _, kv := range before.Totals {
				labels = append(labels, kv.Label+"="+kv.Amount)
			}
			wantTotals := "TOTAL=£39.00"
			if showTax == "true" {
				wantTotals = "Subtotal=£39.00,Tax=£6.00,TOTAL=£39.00"
			}
			if got := strings.Join(labels, ","); got != wantTotals {
				t.Fatalf("Totals changed: got %q, want %q", got, wantTotals)
			}
			for _, l := range before.Lines {
				if l.Sub != "" {
					t.Fatalf("receipt lines must never carry a Sub row, got %+v", l)
				}
			}
			// A seller name/address (invoicing on) without a VAT number
			// still changes nothing, byte for byte.
			for k, v := range map[string]string{keyInvoiceSellerName: "Task Runner Ltd", keyInvoiceSellerAddress: "1 High Street"} {
				if err := dp.Settings.Set(ctx, k, v); err != nil {
					t.Fatal(err)
				}
			}
			after, err := buildReceiptDoc(ctx, dp, "R-MIX")
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(print.Render(before), print.Render(after)) {
				t.Fatalf("receipt bytes changed with no seller VAT number:\nbefore %+v\nafter  %+v", before, after)
			}
		})
	}
}

// ut-docs#4224: the printed receipt carries every voucher the sale issued —
// value, holder, code (as a CODE128 symbol unless void) — read back from
// the vouchers table, so a reprint prints the same block.
func TestBuildReceiptDoc_IssuedVouchers(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	ctx := context.Background()
	seedReceiptSale(t, dp, "sale1", "R001", "sale", "", 3500, 0, 0)
	seedReceiptSale(t, dp, "sale2", "R002", "sale", "", 120, 0, 0)
	repo := data.NewPOSRepo(dp.Db)
	for _, v := range []data.Voucher{
		{ID: "GV-100", HolderLabel: "Anna", OriginalAmountMinor: 2500, BalanceMinor: 2500, Currency: "GBP", IssuedSaleID: "sale1", CreatedAt: "2026-10-13T10:00:00Z"},
		{ID: "GV-101", OriginalAmountMinor: 1000, BalanceMinor: 1000, Currency: "GBP", IssuedSaleID: "sale1", CreatedAt: "2026-10-13T10:00:00Z"},
	} {
		if err := repo.CreateVoucher(ctx, nil, v); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := dp.Db.ExecContext(ctx, `UPDATE vouchers SET status = 'void', balance = 0 WHERE id = 'GV-101'`); err != nil {
		t.Fatal(err)
	}

	doc, err := buildReceiptDoc(ctx, dp, "R001")
	if err != nil {
		t.Fatal(err)
	}
	if doc.VoucherHeading == "" || len(doc.Vouchers) != 2 {
		t.Fatalf("voucher block = %q %+v, want a heading and 2 vouchers", doc.VoucherHeading, doc.Vouchers)
	}
	a, b := doc.Vouchers[0], doc.Vouchers[1]
	if a.Code != "GV-100" || !strings.Contains(a.Holder, "Anna") || !strings.Contains(a.Amount, "25.00") || a.Void != "" || a.Label == "" {
		t.Fatalf("first voucher = %+v", a)
	}
	if b.Code != "GV-101" || b.Holder != "" || b.Void == "" {
		t.Fatalf("void voucher = %+v, want no holder and a void notice", b)
	}
	if out := print.Render(doc); !bytes.Contains(out, []byte("{BGV-100")) || bytes.Contains(out, []byte("{BGV-101")) {
		t.Fatal("rendered receipt must carry GV-100 as a barcode and never the void GV-101")
	}

	other, err := buildReceiptDoc(ctx, dp, "R002")
	if err != nil {
		t.Fatal(err)
	}
	if len(other.Vouchers) != 0 || other.VoucherHeading != "" {
		t.Fatalf("a sale that issued nothing printed a voucher block: %+v", other.Vouchers)
	}
}

// ut-docs#5748: printed receipt dates use the shop's order, same as the screen.
func TestBuildReceiptDoc_DateFollowsShopOrder_5748(t *testing.T) {
	defer httpx.SnapshotStateForTests()()
	_, dp := newPrintAPITestDeps(t)
	seedReceiptSale(t, dp, "sale1", "R001", "sale", "", 120, 0, 0)
	at := time.Date(2025, 11, 6, 21, 33, 0, 0, time.Local)
	if _, err := dp.Db.ExecContext(context.Background(), `UPDATE sales SET created_at=? WHERE id='sale1'`, at.UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	for shop, want := range map[string]string{"en-US": "11/06/2025 21:33", "en-GB": "06/11/2025 21:33"} {
		httpx.SetDefaultLocale(shop)
		doc, err := buildReceiptDoc(context.Background(), dp, "R001")
		if err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(doc.Meta, "\n")
		if !strings.Contains(joined, want) {
			t.Errorf("shop %s: meta %+v lacks %q", shop, doc.Meta, want)
		}
		if screen := httpx.FormatDateTime(at, "en"); screen != want {
			t.Errorf("shop %s: screen (bare en) %q != paper %q", shop, screen, want)
		}
	}
}

func TestCustomerReceiptDoc_BareEnKeepsShopOrder_5748(t *testing.T) {
	defer httpx.SnapshotStateForTests()()
	_, dp := newPrintAPITestDeps(t)
	seedReceiptSale(t, dp, "sale1", "R001", "sale", "", 120, 0, 0)
	at := time.Date(2025, 11, 6, 21, 33, 0, 0, time.Local)
	if _, err := dp.Db.ExecContext(context.Background(), `UPDATE sales SET created_at=? WHERE id='sale1'`, at.UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	httpx.SetDefaultLocale("en-US")
	doc, err := customerReceiptDoc(context.Background(), dp, "R001", "en")
	if err != nil {
		t.Fatal(err)
	}
	if joined := strings.Join(doc.Meta, "\n"); !strings.Contains(joined, "11/06/2025 21:33") {
		t.Errorf("customer en receipt on en-US shop not month-first: %+v", doc.Meta)
	}
}

// ADR-0241 4.2 / 5.3 (ut-docs#7874): exactly ONE signing notice line per
// unsigned sale on the ESC/POS path, whatever the cause.
func TestBuildReceiptDoc_OneSigningNoticePerUnsignedSale(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	ctx := context.Background()
	repo := data.NewPOSRepo(dp.Db)
	now := "2026-08-15T10:00:00Z"
	cases := []struct {
		receipt, sale string
		actions       []string
		want          int
	}{
		{"R101", "s-out", []string{"unsigned_fiscal_signing"}, 1},
		{"R102", "s-cant", []string{"unsigned_fiscal_cannot_sign"}, 1},
		{"R103", "s-ovr", []string{"unsigned_override"}, 1},
		{"R104", "s-ovr-out", []string{"unsigned_override", "unsigned_fiscal_signing"}, 1},
		{"R105", "s-signed", nil, 0},
	}
	for _, c := range cases {
		seedReceiptSale(t, dp, c.sale, c.receipt, "sale", "", 120, 0, 0)
		for _, a := range c.actions {
			if err := repo.InsertAudit(ctx, nil, "", "sale", c.sale, a, map[string]any{"reason": "x"}, now, ""); err != nil {
				t.Fatal(err)
			}
		}
		doc, err := buildReceiptDoc(ctx, dp, c.receipt)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, m := range doc.Meta {
			for _, key := range []string{"This receipt was not signed", "owner override", "could not be signed as presented"} {
				if strings.Contains(m, key) {
					n++
				}
			}
		}
		if n != c.want {
			t.Errorf("%s: %d signing notice lines, want %d: %+v", c.receipt, n, c.want, doc.Meta)
		}
	}
}
