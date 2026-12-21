package pos

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/money"
	_ "modernc.org/sqlite"
)

const (
	// Sale completion thresholds (warn/fail) on target hardware (e.g., Raspberry Pi 4/8GB or equivalent mini PC).
	defaultSaleWarnThresholdMS = 4000
	defaultSaleFailThresholdMS = 5000 // also used as legacy UT_BENCHMARK_THRESHOLD_MS fallback

	// Micro-interaction thresholds (warn/fail) for local actions like lookup/cart add.
	defaultMicroWarnThresholdMS = 150
	defaultMicroFailThresholdMS = 200
)

// getBenchmarkThreshold returns the configured sale fail threshold in milliseconds.
// Deprecated: prefer saleThresholds().
func getBenchmarkThreshold() int {
	_, fail := saleThresholds()
	return fail
}

func parsePositive(key string, def int) int {
	if val := os.Getenv(key); val != "" {
		if parsed, err := strconv.Atoi(val); err == nil && parsed > 0 {
			return parsed
		}
	}
	return def
}

func saleThresholds() (warn, fail int) {
	warn = parsePositive("UT_BENCHMARK_SALE_WARN_MS", defaultSaleWarnThresholdMS)
	fail = parsePositive("UT_BENCHMARK_SALE_FAIL_MS", defaultSaleFailThresholdMS)

	// Legacy fail override for backward compatibility.
	if val := os.Getenv("UT_BENCHMARK_THRESHOLD_MS"); val != "" {
		if parsed, err := strconv.Atoi(val); err == nil && parsed > 0 {
			fail = parsed
		}
	}
	if warn > fail {
		warn = fail
	}
	return
}

func microInteractionThresholds() (warn, fail int) {
	warn = parsePositive("UT_BENCHMARK_INTERACT_WARN_MS", defaultMicroWarnThresholdMS)
	fail = parsePositive("UT_BENCHMARK_INTERACT_FAIL_MS", defaultMicroFailThresholdMS)
	if warn > fail {
		warn = fail
	}
	return
}

// setupBenchmarkDB creates a temporary SQLite database for benchmarking.
func setupBenchmarkDB(tb testing.TB) *sql.DB {
	tb.Helper()
	path := filepath.Join(tb.TempDir(), fmt.Sprintf("bench_%d.db", time.Now().UnixNano()))
	db, err := sql.Open("sqlite", path)
	if err != nil {
		tb.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if _, err := db.Exec(`PRAGMA busy_timeout = 5000`); err != nil {
		tb.Fatalf("set busy_timeout: %v", err)
	}
	if _, err := db.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		tb.Fatalf("enable fks: %v", err)
	}

	// Create schema
	stmts := []string{
		`PRAGMA foreign_keys = ON;`,
		`CREATE TABLE stock_locations (id TEXT PRIMARY KEY, name TEXT);`,
		`CREATE TABLE items (id TEXT PRIMARY KEY, sku TEXT, name TEXT, description TEXT, category_id TEXT, brand_id TEXT, unit TEXT, base_price INTEGER NOT NULL, tax_code_id TEXT, is_active INTEGER NOT NULL DEFAULT 1, is_weighed INTEGER NOT NULL DEFAULT 0, stock_untracked INTEGER NOT NULL DEFAULT 0);`,
		`CREATE TABLE item_barcodes (id TEXT PRIMARY KEY, item_id TEXT NOT NULL, barcode TEXT NOT NULL);`,
		`CREATE TABLE item_variants (id TEXT PRIMARY KEY, item_id TEXT NOT NULL, price INTEGER NOT NULL, is_active INTEGER NOT NULL DEFAULT 1);`,
		// local_date/voided_local_date: column-identical to migration 007
		// (ut-docs#1342) -- InsertSale/UpdateSaleStatus always write them now.
		// ut-docs#6663: NextReceiptNo reads the stored counter and seeds it from
		// live + archived sales.
		`CREATE TABLE number_series (kind TEXT NOT NULL, series TEXT NOT NULL, last INTEGER NOT NULL, period TEXT NOT NULL DEFAULT '', PRIMARY KEY (kind, series))`,
		`CREATE TABLE sales_archive (id TEXT, receipt_no TEXT NOT NULL)`,
		`CREATE TABLE sales (id TEXT PRIMARY KEY, till_id TEXT NOT NULL DEFAULT '', receipt_no TEXT NOT NULL UNIQUE, status TEXT NOT NULL, sale_type TEXT NOT NULL, tender_type TEXT NOT NULL DEFAULT 'unknown', order_type TEXT NOT NULL DEFAULT '', table_id TEXT, offline INTEGER NOT NULL DEFAULT 0, sync_status TEXT NOT NULL DEFAULT 'queued', sync_attempts INTEGER NOT NULL DEFAULT 0, sync_next_attempt_at TEXT, sync_last_error TEXT, register_id TEXT, cashier_id TEXT, customer_id TEXT, currency TEXT NOT NULL, subtotal INTEGER NOT NULL, discount_total INTEGER NOT NULL, tax_total INTEGER NOT NULL, total INTEGER NOT NULL, service_charge_amount INTEGER NOT NULL DEFAULT 0, service_charge_tax_basis_bp INTEGER NOT NULL DEFAULT 0, voucher_issue_total INTEGER NOT NULL DEFAULT 0, rounding INTEGER NOT NULL DEFAULT 0, note TEXT, created_at TEXT NOT NULL, completed_at TEXT, voided_at TEXT, local_date TEXT NOT NULL DEFAULT '', voided_local_date TEXT, display_no TEXT, tax_inclusive INTEGER, test_mode INTEGER);`,
		`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL)`, // InsertSale stamps test_mode from entitlement.test_shop (ut-docs#8080)
		`CREATE TABLE sale_lines (id TEXT PRIMARY KEY, sale_id TEXT NOT NULL, line_no INTEGER NOT NULL, item_id TEXT, variant_id TEXT, name_snapshot TEXT NOT NULL, sku_snapshot TEXT, barcode_snapshot TEXT, quantity REAL NOT NULL, unit_price INTEGER NOT NULL, line_discount INTEGER NOT NULL DEFAULT 0, tax_rate_bp INTEGER NOT NULL, tax_amount INTEGER NOT NULL, total_before_tax INTEGER NOT NULL, total_after_tax INTEGER NOT NULL, order_type TEXT NOT NULL DEFAULT '', refund_of_line_id TEXT, plugin_ref TEXT, plugin_ref_by TEXT, staff_id TEXT, staff_name TEXT, FOREIGN KEY (sale_id) REFERENCES sales(id));`,
		`CREATE TABLE sale_line_modifiers (id TEXT PRIMARY KEY, sale_line_id TEXT NOT NULL, group_id TEXT, option_id TEXT, group_name_snapshot TEXT NOT NULL, option_name_snapshot TEXT NOT NULL, price_delta_minor INTEGER NOT NULL, FOREIGN KEY (sale_line_id) REFERENCES sale_lines(id));`,
		`CREATE TABLE sale_discounts (id TEXT PRIMARY KEY, sale_id TEXT NOT NULL, line_id TEXT, type TEXT NOT NULL, value INTEGER NOT NULL, amount INTEGER NOT NULL, reason TEXT);`,
		`CREATE TABLE payments (id TEXT PRIMARY KEY, sale_id TEXT NOT NULL, method_id TEXT NOT NULL, amount INTEGER NOT NULL, currency TEXT NOT NULL, reference TEXT, change_given INTEGER NOT NULL DEFAULT 0, tip_amount INTEGER NOT NULL DEFAULT 0, tip_recipient TEXT NOT NULL DEFAULT 'employee', masked_pan TEXT, auth_code TEXT, terminal_id TEXT, trace_id TEXT, receipt_text TEXT, voucher_id TEXT, paid_at TEXT NOT NULL, local_date TEXT NOT NULL DEFAULT '', FOREIGN KEY (sale_id) REFERENCES sales(id));`,
		`CREATE TABLE sale_links (id TEXT PRIMARY KEY, sale_id TEXT NOT NULL, original_sale_id TEXT NOT NULL, reason TEXT);`,
		`CREATE TABLE stock_movements (id TEXT PRIMARY KEY, item_id TEXT, variant_id TEXT, location_id TEXT NOT NULL, sale_line_id TEXT, type TEXT NOT NULL, quantity REAL NOT NULL, created_at TEXT NOT NULL);`,
		`CREATE TABLE inventory (id TEXT PRIMARY KEY, item_id TEXT, variant_id TEXT, location_id TEXT NOT NULL, quantity REAL NOT NULL, updated_at TEXT NOT NULL, UNIQUE(item_id, variant_id, location_id));`,
		`CREATE TABLE payment_methods (id TEXT PRIMARY KEY, name TEXT, type TEXT, is_active INTEGER DEFAULT 1);`,
		`CREATE TABLE audit_log (id TEXT PRIMARY KEY, actor_id TEXT, entity_type TEXT NOT NULL, entity_id TEXT NOT NULL, action TEXT NOT NULL, data_json TEXT, created_at TEXT NOT NULL, blocked_actor_id TEXT);`,
		`CREATE TABLE plugins (id TEXT PRIMARY KEY, name TEXT, version TEXT, author TEXT, is_active INTEGER DEFAULT 1);`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			tb.Fatalf("setup stmt failed: %v", err)
		}
	}

	// Seed test data
	_, _ = db.Exec(`INSERT INTO stock_locations(id,name) VALUES('loc1','Main Store')`)
	_, _ = db.Exec(`INSERT INTO items(id, sku, name, description, category_id, brand_id, unit, base_price, tax_code_id, is_active, is_weighed) VALUES('itm1','SKU001','Test Item','Benchmark item',NULL,NULL,'unit',500,NULL,1,0)`)
	_, _ = db.Exec(`INSERT INTO item_barcodes(id, item_id, barcode) VALUES('barcode1','itm1','SKU001')`)
	_, _ = db.Exec(`INSERT INTO inventory(id, item_id, variant_id, location_id, quantity, updated_at) VALUES('inv1','itm1',NULL,'loc1',10000,datetime('now'))`)
	_, _ = db.Exec(`INSERT INTO payment_methods(id,name,type,is_active) VALUES('cash','Cash','cash',1)`)

	return db
}

// BenchmarkCompleteSale benchmarks the end-to-end sale completion flow
// This validates the SC-001 requirement: sale completion <5s on target hardware
//
// Run with: go test -bench=BenchmarkCompleteSale -benchtime=10x ./internal/pos
// Set custom threshold: UT_BENCHMARK_THRESHOLD_MS=3000 go test -bench=BenchmarkCompleteSale ./internal/pos
func BenchmarkCompleteSale(b *testing.B) {
	ctx := context.Background()
	db := setupBenchmarkDB(b)
	defer db.Close()

	// Prepare sale input
	saleInput := SaleInput{
		SaleType:     "sale",
		RegisterID:   "reg1",
		CashierID:    "cashier1",
		Currency:     "GBP",
		TaxInclusive: false,
		Lines: []SaleLineInput{
			{
				ItemID:             "itm1",
				SKU:                "SKU001",
				Name:               "Test Item",
				Qty:                2,
				UnitPrice:          500,
				TaxRateBasisPoints: 2000,
				LineDiscount:       0,
				LocationID:         "loc1",
			},
		},
		Payments: []PaymentInput{
			{MethodID: "cash", Amount: 1200, Currency: "GBP"},
		},
		AllowNegativeInventory: false,
	}

	threshold := getBenchmarkThreshold()

	b.ResetTimer()
	var totalDuration time.Duration

	for i := 0; i < b.N; i++ {
		start := time.Now()
		_, err := CompleteSale(ctx, db, saleInput)
		duration := time.Since(start)
		totalDuration += duration

		if err != nil {
			b.Fatalf("CompleteSale failed: %v", err)
		}

		// Log individual iteration if it exceeds threshold
		if duration.Milliseconds() > int64(threshold) {
			b.Logf("WARNING: Iteration %d took %v (threshold: %dms)", i+1, duration, threshold)
		}
	}

	b.StopTimer()

	// Calculate average duration
	avgDuration := totalDuration / time.Duration(b.N)
	avgMS := avgDuration.Milliseconds()

	b.ReportMetric(float64(avgMS), "ms/op")

	// Report threshold check
	if avgMS > int64(threshold) {
		b.Logf("⚠️  THRESHOLD EXCEEDED: Average %dms > %dms threshold", avgMS, threshold)
		b.Logf("Performance target: Sale completion should be <%dms on target hardware", threshold)
	} else {
		b.Logf("✓ PASSED: Average %dms <= %dms threshold", avgMS, threshold)
	}
}

// BenchmarkCompleteSaleMultiLine benchmarks sale with multiple line items
// This validates performance with more complex transactions
func BenchmarkCompleteSaleMultiLine(b *testing.B) {
	ctx := context.Background()
	db := setupBenchmarkDB(b)
	defer db.Close()

	// Add more items
	_, _ = db.Exec(`INSERT INTO items(id, sku, name, description, category_id, brand_id, unit, base_price, tax_code_id, is_active, is_weighed) VALUES('itm2','SKU002','Item 2','Item 2 desc',NULL,NULL,'unit',1000,NULL,1,0)`)
	_, _ = db.Exec(`INSERT INTO items(id, sku, name, description, category_id, brand_id, unit, base_price, tax_code_id, is_active, is_weighed) VALUES('itm3','SKU003','Item 3','Item 3 desc',NULL,NULL,'unit',1500,NULL,1,0)`)
	_, _ = db.Exec(`INSERT INTO inventory(id, item_id, variant_id, location_id, quantity, updated_at) VALUES('inv2','itm2',NULL,'loc1',10000,datetime('now'))`)
	_, _ = db.Exec(`INSERT INTO inventory(id, item_id, variant_id, location_id, quantity, updated_at) VALUES('inv3','itm3',NULL,'loc1',10000,datetime('now'))`)

	// Total calculation: (2*500) + (1*1000) + (3*1500) = 1000 + 1000 + 4500 = 6500
	// Tax at 20%: 6500 * 0.20 = 1300
	// Total with tax: 6500 + 1300 = 7800
	saleInput := SaleInput{
		SaleType:     "sale",
		RegisterID:   "reg1",
		CashierID:    "cashier1",
		Currency:     "GBP",
		TaxInclusive: false,
		Lines: []SaleLineInput{
			{ItemID: "itm1", SKU: "SKU001", Name: "Item 1", Qty: 2, UnitPrice: 500, TaxRateBasisPoints: 2000, LocationID: "loc1"},
			{ItemID: "itm2", SKU: "SKU002", Name: "Item 2", Qty: 1, UnitPrice: 1000, TaxRateBasisPoints: 2000, LocationID: "loc1"},
			{ItemID: "itm3", SKU: "SKU003", Name: "Item 3", Qty: 3, UnitPrice: 1500, TaxRateBasisPoints: 2000, LocationID: "loc1"},
		},
		Payments: []PaymentInput{
			{MethodID: "cash", Amount: 7800, Currency: "GBP"},
		},
		AllowNegativeInventory: false,
	}

	threshold := getBenchmarkThreshold()

	b.ResetTimer()
	var totalDuration time.Duration

	for i := 0; i < b.N; i++ {
		start := time.Now()
		_, err := CompleteSale(ctx, db, saleInput)
		duration := time.Since(start)
		totalDuration += duration

		if err != nil {
			b.Fatalf("CompleteSale failed: %v", err)
		}
	}

	b.StopTimer()

	avgDuration := totalDuration / time.Duration(b.N)
	avgMS := avgDuration.Milliseconds()

	b.ReportMetric(float64(avgMS), "ms/op")

	if avgMS > int64(threshold) {
		b.Logf("⚠️  THRESHOLD EXCEEDED: Average %dms > %dms threshold (multi-line)", avgMS, threshold)
	} else {
		b.Logf("✓ PASSED: Average %dms <= %dms threshold (multi-line)", avgMS, threshold)
	}
}

// BenchmarkCompleteSaleLargeBasket benchmarks a realistic LARGE basket
// (60 lines across 12 items, so each item repeats 5 times — exercising the
// per-key aggregation in the batched stock-movement path, ut-docs#1318).
// The earlier benchmarks only cover 1-3 lines, which hid the ~5 statements
// per line the old per-line loop issued.
func BenchmarkCompleteSaleLargeBasket(b *testing.B) {
	ctx := context.Background()
	db := setupBenchmarkDB(b)
	defer db.Close()

	const (
		distinctItems = 12
		basketLines   = 60
	)
	// Seed the extra items with deep stock so b.N iterations never run out.
	for i := 2; i <= distinctItems; i++ {
		id := fmt.Sprintf("itm%d", i)
		_, _ = db.Exec(`INSERT INTO items(id, sku, name, description, category_id, brand_id, unit, base_price, tax_code_id, is_active, is_weighed) VALUES(?,?,?,?,NULL,NULL,'unit',500,NULL,1,0)`,
			id, fmt.Sprintf("SKU%03d", i), fmt.Sprintf("Item %d", i), "Benchmark item")
		_, _ = db.Exec(`INSERT INTO inventory(id, item_id, variant_id, location_id, quantity, updated_at) VALUES(?,?,NULL,'loc1',1000000000,datetime('now'))`,
			fmt.Sprintf("inv%d", i), id)
	}
	_, _ = db.Exec(`UPDATE inventory SET quantity = 1000000000 WHERE item_id = 'itm1'`)

	lines := make([]SaleLineInput, 0, basketLines)
	for i := 0; i < basketLines; i++ {
		itemNo := (i % distinctItems) + 1
		line := SaleLineInput{
			ItemID:             fmt.Sprintf("itm%d", itemNo),
			SKU:                fmt.Sprintf("SKU%03d", itemNo),
			Name:               fmt.Sprintf("Item %d", itemNo),
			Qty:                2,
			UnitPrice:          500,
			TaxRateBasisPoints: 2000,
			LocationID:         "loc1",
		}
		// A few lines carry modifiers and a line discount so those batch
		// paths are exercised too.
		if i%10 == 0 {
			line.Modifiers = []data.SelectedModifier{
				{GroupName: "Size", OptionName: "Large", PriceDeltaMinor: 50},
			}
		}
		if i%15 == 0 {
			line.LineDiscount = 25
		}
		lines = append(lines, line)
	}

	saleInput := SaleInput{
		SaleType:     "sale",
		RegisterID:   "reg1",
		CashierID:    "cashier1",
		Currency:     "GBP",
		TaxInclusive: false,
		Lines:        lines,
		Payments: []PaymentInput{
			// Generous overpayment — coverage is all completion requires.
			{MethodID: "cash", Amount: 100000, Currency: "GBP"},
		},
		AllowNegativeInventory: false,
	}

	threshold := getBenchmarkThreshold()

	b.ResetTimer()
	var totalDuration time.Duration
	for i := 0; i < b.N; i++ {
		start := time.Now()
		if _, err := CompleteSale(ctx, db, saleInput); err != nil {
			b.Fatalf("CompleteSale failed: %v", err)
		}
		totalDuration += time.Since(start)
	}
	b.StopTimer()

	avgDuration := totalDuration / time.Duration(b.N)
	avgMS := avgDuration.Milliseconds()
	b.ReportMetric(float64(avgMS), "ms/op")

	// Rough statement-count comparison for the batched line/stock path
	// (ut-docs#1318): the old per-line loop issued ~1 stock check + 1 line
	// insert + 1 exec per modifier + 1 discount insert + 3-4 movement
	// statements per line; the batched path is one SELECT plus a handful of
	// chunked multi-row INSERTs and one prepared per-distinct-key UPDATE.
	mods, discounts := basketLines/10, basketLines/15
	oldStmts := basketLines*5 + mods + discounts
	newStmts := 1 /*qty select*/ + 2 /*sale_lines chunks (60x15 cols)*/ +
		1 /*modifiers*/ + 1 /*discounts*/ + 1 /*movements*/ +
		distinctItems /*prepared inventory update per distinct key*/ + 1 /*audit*/
	b.Logf("statement-count estimate for %d lines: ~%d (old per-line loop) vs ~%d (batched)", basketLines, oldStmts, newStmts)

	if avgMS > int64(threshold) {
		b.Logf("⚠️  THRESHOLD EXCEEDED: Average %dms > %dms threshold (large basket)", avgMS, threshold)
	} else {
		b.Logf("✓ PASSED: Average %dms <= %dms threshold (large basket)", avgMS, threshold)
	}
}

// BenchmarkMergeResolvedManyModifierLines exercises the in-memory Service's
// mergeResolved hot path (ut-docs#1359, perf audit finding A.3) at a
// realistic modifier-bearing basket size: a till with dozens of distinct
// customized lines already rung up, ringing up one more each tap. Before
// caching the per-line modifier signature, every add re-sorted and
// re-joined EVERY existing line's Modifiers OptionIDs from scratch — a
// till with 40 modifier-bearing lines redid 40 fresh signature computations
// on every subsequent add, growing quadratically with basket size. This
// never shows up in BenchmarkCompleteSale* above, which exercise the
// DB-backed CompleteSale path, not the basket-building
// Service.AddLineWithModifiers/mergeResolved path directly.
//
// Line/modifier construction is precomputed OUTSIDE the timed loop so the
// benchmark measures mergeResolved's own scan-and-compare cost, not
// fmt.Sprintf/slice-allocation noise that's identical before and after the
// fix and would otherwise dilute the signal.
func BenchmarkMergeResolvedManyModifierLines(b *testing.B) {
	const (
		basketLines = 80
		modsPerLine = 4
	)
	resolver := mapResolver{}

	bases := make([]BasketLine, basketLines)
	mods := make([][]data.SelectedModifier, basketLines)
	for j := 0; j < basketLines; j++ {
		bases[j] = BasketLine{
			SKU:        fmt.Sprintf("SKU%03d", j),
			ItemID:     fmt.Sprintf("item-%03d", j),
			Name:       fmt.Sprintf("Item %d", j),
			PriceCents: 320,
		}
		// Every line carries its own distinct set of modifiers, so none of
		// the basketLines adds ever merge with each other — each add must
		// scan every line already in the basket and compare signatures,
		// the exact shape the audit finding describes.
		line := make([]data.SelectedModifier, modsPerLine)
		for k := 0; k < modsPerLine; k++ {
			line[k] = data.SelectedModifier{
				OptionID:   fmt.Sprintf("opt-%d-%d", j, k),
				OptionName: fmt.Sprintf("Option %d", k),
			}
		}
		mods[j] = line
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s := NewServiceWithResolver(Config{TaxRateBasisPoints: 2000}, resolver)
		for j := 0; j < basketLines; j++ {
			s.AddLineWithModifiers(bases[j], 1, mods[j])
		}
		if got := len(s.Basket().Lines); got != basketLines {
			b.StopTimer()
			b.Fatalf("setup: expected %d distinct lines, got %d", basketLines, got)
		}
	}
}

// TestBenchmarkThresholdConfiguration tests that threshold can be configured
func TestBenchmarkThresholdConfiguration(t *testing.T) {
	// Test default
	os.Unsetenv("UT_BENCHMARK_THRESHOLD_MS")
	os.Unsetenv("UT_BENCHMARK_SALE_FAIL_MS")
	if threshold := getBenchmarkThreshold(); threshold != defaultSaleFailThresholdMS {
		t.Errorf("expected default threshold %d, got %d", defaultSaleFailThresholdMS, threshold)
	}

	// Test custom value
	os.Setenv("UT_BENCHMARK_THRESHOLD_MS", "3000")
	defer os.Unsetenv("UT_BENCHMARK_THRESHOLD_MS")
	if threshold := getBenchmarkThreshold(); threshold != 3000 {
		t.Errorf("expected custom threshold 3000, got %d", threshold)
	}

	// Test invalid value falls back to default
	os.Setenv("UT_BENCHMARK_THRESHOLD_MS", "invalid")
	if threshold := getBenchmarkThreshold(); threshold != defaultSaleFailThresholdMS {
		t.Errorf("expected default threshold on invalid input, got %d", threshold)
	}
}

// TestSalePerformanceThresholds runs a short sale flow and enforces warn/fail thresholds for CI.
func TestSalePerformanceThresholds(t *testing.T) {
	ctx := context.Background()
	db := setupBenchmarkDB(t)
	defer db.Close()

	saleInput := SaleInput{
		SaleType:     "sale",
		RegisterID:   "reg1",
		CashierID:    "cashier1",
		Currency:     "GBP",
		TaxInclusive: false,
		Lines: []SaleLineInput{
			{
				ItemID:             "itm1",
				SKU:                "SKU001",
				Name:               "Test Item",
				Qty:                2,
				UnitPrice:          500,
				TaxRateBasisPoints: 2000,
				LineDiscount:       0,
				LocationID:         "loc1",
			},
		},
		Payments: []PaymentInput{
			{MethodID: "cash", Amount: 1200, Currency: "GBP"},
		},
		AllowNegativeInventory: false,
	}

	warn, fail := saleThresholds()
	const iterations = 3
	var totalDuration time.Duration

	for i := 0; i < iterations; i++ {
		start := time.Now()
		if _, err := CompleteSale(ctx, db, saleInput); err != nil {
			t.Fatalf("CompleteSale failed: %v", err)
		}
		totalDuration += time.Since(start)
	}

	avg := totalDuration / iterations
	avgMS := avg.Milliseconds()

	if avgMS > int64(fail) {
		t.Fatalf("sale performance: average %dms exceeds fail threshold %dms (warn %dms)", avgMS, fail, warn)
	}
	if avgMS > int64(warn) {
		t.Logf("⚠️ sale performance warning: average %dms exceeds warn threshold %dms (fail %dms)", avgMS, warn, fail)
	}
}

// TestMicroInteractionLatency validates local interaction latency (e.g., item lookup/cart add).
func TestMicroInteractionLatency(t *testing.T) {
	ctx := context.Background()
	db := setupBenchmarkDB(t)
	defer db.Close()

	warn, fail := microInteractionThresholds()
	searcher := data.NewPOSRepo(db)
	resolver := &staticResolver{
		lines: map[string]BasketLine{
			"SKU001": {
				SKU:        "SKU001",
				Name:       "Test Item",
				PriceCents: 500,
				Qty:        1,
				ItemID:     "itm1",
				TaxRateBP:  2000,
			},
		},
	}
	svc := NewServiceWithResolver(Config{TaxRateBasisPoints: 2000}, resolver)

	const iterations = 25
	var totalDuration time.Duration

	for i := 0; i < iterations; i++ {
		start := time.Now()
		results, err := searcher.SearchActiveItems(ctx, "SKU001", 0, 5)
		if err != nil {
			t.Fatalf("lookup failed: %v", err)
		}
		if len(results) == 0 {
			t.Fatalf("lookup returned no results")
		}
		if _, err := svc.Scan("SKU001"); err != nil {
			t.Fatalf("scan failed: %v", err)
		}
		totalDuration += time.Since(start)
		svc.Reset()
	}

	avg := totalDuration / iterations
	avgMS := avg.Milliseconds()

	if avgMS > int64(fail) {
		t.Fatalf("micro interaction performance: average %dms exceeds fail threshold %dms (warn %dms)", avgMS, fail, warn)
	}
	if avgMS > int64(warn) {
		t.Logf("⚠️ micro interaction performance warning: average %dms exceeds warn threshold %dms (fail %dms)", avgMS, warn, fail)
	}
}

// TestScanTotalsLatency validates scan+totals update latency on low-end baseline.
func TestScanTotalsLatency(t *testing.T) {
	warn, fail := microInteractionThresholds()
	resolver := &staticResolver{
		lines: map[string]BasketLine{
			"SKU001": {
				SKU:        "SKU001",
				Name:       "Test Item",
				PriceCents: 500,
				Qty:        1,
				ItemID:     "itm1",
				TaxRateBP:  2000,
			},
		},
	}
	svc := NewServiceWithResolver(Config{TaxRateBasisPoints: 2000}, resolver)

	const iterations = 50
	var totalDuration time.Duration

	for i := 0; i < iterations; i++ {
		start := time.Now()
		if _, err := svc.Scan("SKU001"); err != nil {
			t.Fatalf("scan failed: %v", err)
		}
		_ = svc.Basket()
		totalDuration += time.Since(start)
		svc.Reset()
	}

	avg := totalDuration / iterations
	avgMS := avg.Milliseconds()

	if testing.Short() {
		t.Skip("skipping scan perf guard in -short")
	}
	if avgMS > int64(fail) {
		t.Fatalf("scan+totals performance: average %dms exceeds fail threshold %dms (warn %dms)", avgMS, fail, warn)
	}
	if avgMS > int64(warn) {
		t.Logf("⚠️ scan+totals performance warning: average %dms exceeds warn threshold %dms (fail %dms)", avgMS, warn, fail)
	}
}

type staticResolver struct {
	lines map[string]BasketLine
}

func (s *staticResolver) Resolve(code string) (BasketLine, bool) {
	line, ok := s.lines[code]
	return line, ok
}

// BenchmarkComputeTotals benchmarks computeTotals in isolation at realistic
// basket sizes — the exact hot path ut-docs#1358 (2026-08-30 performance
// audit, section A finding 1) flagged: every basket mutation walked the
// whole line slice twice, plus allocated fresh VATLine/ChargeTaxLine scratch
// slices on every call. No taxAsker/chargeAsker is installed here, so this
// exercises recomputeTotals' fast (never-unlocked) path only — production
// always installs both (internal/pages/init.go) and runs the optimistic
// unlocked path instead (ut-docs#1317), where a cache-miss plugin ask can
// cost ~100ms and dwarfs anything measured here. This benchmark's saving is
// real but only shows up on a cache hit; it says nothing about the
// asker-installed cost. Run with:
//
//	go test -bench=BenchmarkComputeTotals -benchmem ./internal/pos
func BenchmarkComputeTotals(b *testing.B) {
	for _, n := range []int{10, 50, 100} {
		b.Run(fmt.Sprintf("%dLines", n), func(b *testing.B) {
			lines := make([]BasketLine, n)
			for i := range lines {
				lines[i] = BasketLine{
					SKU:        fmt.Sprintf("SKU%03d", i),
					Qty:        1,
					PriceCents: money.FromMinor(int64(100 + i)),
					TaxRateBP:  2000,
				}
			}
			snap := totalsSnapshot{
				lines: lines,
				cfg:   Config{TaxRateBasisPoints: 2000},
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				_ = computeTotals(snap)
			}
		})
	}
}

// BenchmarkBuildBasketFromScratch benchmarks building an N-line basket one
// ScanQty call at a time — the real shape of a cashier ringing items up one
// tap at a time, which is what actually pays the audit's "one line built at
// a time triggers a full recompute of every line added so far" cost, not
// just the new one. Comparing the 50- and 100-line sub-benchmarks' ns/op
// shows whether that per-basket cost grows worse than linearly.
func BenchmarkBuildBasketFromScratch(b *testing.B) {
	for _, n := range []int{50, 100} {
		b.Run(fmt.Sprintf("%dLines", n), func(b *testing.B) {
			resolver := make(mapResolver, n)
			for i := 0; i < n; i++ {
				sku := fmt.Sprintf("SKU%03d", i)
				resolver[sku] = BasketLine{
					SKU: sku,
					// ItemID must be distinct per line (review finding
					// ut-docs#1358 F1): mergeResolved's merge test is
					// `SKU match OR (ItemID match AND VariantID match)` —
					// leaving ItemID/VariantID at their zero value made the
					// second clause trivially true for every pair
					// regardless of SKU, so every ScanQty call below
					// collapsed into a single line instead of building N
					// distinct ones, and the benchmark silently measured a
					// 1-line basket's cost N times over.
					ItemID:     sku,
					PriceCents: money.FromMinor(int64(100 + i)),
					TaxRateBP:  2000,
				}
			}
			svc := NewServiceWithResolver(Config{TaxRateBasisPoints: 2000}, resolver)
			// Sanity-check the fixture once, outside the timed loop: a
			// basket that silently merges into fewer than n lines makes
			// this benchmark structurally incapable of showing the
			// per-mutation cost it exists to measure (exactly how the
			// bug above went unnoticed until review).
			for j := 0; j < n; j++ {
				if _, err := svc.ScanQty(fmt.Sprintf("SKU%03d", j), 1); err != nil {
					b.Fatalf("fixture scan: %v", err)
				}
			}
			if got := len(svc.Lines()); got != n {
				b.Fatalf("fixture built %d lines, want %d — mergeResolved collapsed the basket", got, n)
			}
			svc.Reset()

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				svc.Reset()
				for j := 0; j < n; j++ {
					if _, err := svc.ScanQty(fmt.Sprintf("SKU%03d", j), 1); err != nil {
						b.Fatalf("scan: %v", err)
					}
				}
			}
		})
	}
}
