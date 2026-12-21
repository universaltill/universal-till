package data

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

// Findings of the independent (Fable) review of PR #3084 (ADR-0275), one
// test per finding.

func seedDemo(t *testing.T, db *sql.DB) {
	t.Helper()
	if err := NewDemoSeedRepo(db).SeedDemoCatalogue(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func itemTaxCode(t *testing.T, db *sql.DB, id string) string {
	t.Helper()
	var c string
	if err := db.QueryRow(`SELECT tax_code_id FROM items WHERE id = ?`, id).Scan(&c); err != nil {
		t.Fatalf("item %s: %v", id, err)
	}
	return c
}

func reviewHas(rs []StarterTaxCodeReview, id string) bool {
	for _, r := range rs {
		if r.ID == id {
			return true
		}
	}
	return false
}

func deRatesWithCountry(t *testing.T) StarterTaxRates {
	rates := deStarterRates(t)
	rates.Country = "DE"
	return rates
}

// S2: every GET of Catalog > Tax codes counted the sample items with a dry
// run in a rolled-back transaction, and every BeginTx is BEGIN IMMEDIATE
// (internal/db/db.go), so a page view took the till's write lock and waited
// behind any writer (a sale). The count must be plain reads.
func TestPlanStarterSampleItems_ReadOnlyWhileAnotherWriterHoldsTheLock(t *testing.T) {
	db := openStarterTaxDB(t)
	seedDemo(t, db)
	repo := NewCatalogRepo(db)
	ctx := context.Background()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`UPDATE tax_codes SET name = name WHERE id = 'tax_zero'`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	go func() {
		n, err := repo.PlanStarterSampleItems(ctx, deRatesWithCountry(t))
		done <- result{n, err}
	}()
	var got result
	select {
	case got = <-done:
		_ = tx.Rollback()
	case <-time.After(3 * time.Second):
		_ = tx.Rollback()
		<-done
		t.Fatal("PlanStarterSampleItems waited behind another writer: it must not open a write transaction")
	}
	if got.err != nil {
		t.Fatalf("plan while another connection writes: %v", got.err)
	}
	// All 37 DE rows: the planned re-rate makes tax_std 19 % and tax_red 7 %.
	if got.n != 37 {
		t.Errorf("sample items to move = %d, want 37", got.n)
	}
	if c := itemTaxCode(t, db, "itm009"); c != "tax_zero" {
		t.Errorf("the plan moved butter to %s; it must not write", c)
	}
	var audits int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action IN ('starter_rates_applied', 'sample_tax_code_applied')`).Scan(&audits); err != nil || audits != 0 {
		t.Errorf("the plan wrote %d audit rows (err %v), want 0", audits, err)
	}

	// A reduced code the shop edited to another rate is not a target: only
	// the four drinks moving to the standard code count.
	if _, err := db.Exec(`UPDATE tax_codes SET rate_basis_points = 600 WHERE id = 'tax_red'`); err != nil {
		t.Fatal(err)
	}
	if n, err := repo.PlanStarterSampleItems(ctx, deRatesWithCountry(t)); err != nil || n != 4 {
		t.Errorf("with tax_red edited to 6 %%: count = %d err=%v, want 4", n, err)
	}
	// A country with no rows in the data file moves nothing.
	other := deRatesWithCountry(t)
	other.Country = "ZZ"
	if n, err := repo.PlanStarterSampleItems(ctx, other); err != nil || n != 0 {
		t.Errorf("country without rows: count = %d err=%v, want 0", n, err)
	}
}

// S3: tax_std took whatever rate the operator typed in the wizard, with no
// fiscal rate-set check (ADR-0136 Decision 8). Only the country's built-in
// standard rate is applied; anything else is left for the manager.
func TestApplyStarterTaxCodes_StandardOnlyAtTheCountrysStandardRate(t *testing.T) {
	db := openStarterTaxDB(t)
	repo := NewCatalogRepo(db)
	ctx := context.Background()
	rates := deRatesWithCountry(t)
	rates.StandardBP = 1600 // typed in the wizard; Germany's standard rate is 19 %
	if _, err := repo.ApplyStarterTaxCodes(ctx, rates, StarterTaxApply{OnlyIfNoSales: true}); err != nil {
		t.Fatal(err)
	}
	if r := readTaxRow(t, db, "tax_std"); r.rate != 2000 {
		t.Errorf("tax_std = %d, want 2000 kept (16 %% is not the country's standard rate)", r.rate)
	}
	if r := readTaxRow(t, db, "tax_red"); r.rate != 700 {
		t.Errorf("tax_red = %d, want 700", r.rate)
	}
	review, err := repo.StarterTaxCodeNeedsReview(ctx, rates)
	if err != nil {
		t.Fatal(err)
	}
	if !reviewHas(review, "tax_std") {
		t.Errorf("tax_std must be listed for review, got %+v", review)
	}

	// The fiscal allowed-rate check runs before any write: a rate it refuses
	// is not written, and the code is listed for review.
	db2 := openStarterTaxDB(t)
	repo2 := NewCatalogRepo(db2)
	rates2 := deRatesWithCountry(t)
	rates2.RateAllowed = func(bp int) bool { return bp != 700 }
	if _, err := repo2.ApplyStarterTaxCodes(ctx, rates2, StarterTaxApply{OnlyIfNoSales: true}); err != nil {
		t.Fatal(err)
	}
	if r := readTaxRow(t, db2, "tax_red"); r.rate != 500 {
		t.Errorf("tax_red = %d, want 500 kept (7 %% refused by the rate check)", r.rate)
	}
	if r := readTaxRow(t, db2, "tax_std"); r.rate != 1900 {
		t.Errorf("tax_std = %d, want 1900", r.rate)
	}
	review2, err := repo2.StarterTaxCodeNeedsReview(ctx, rates2)
	if err != nil {
		t.Fatal(err)
	}
	if !reviewHas(review2, "tax_red") {
		t.Errorf("tax_red must be listed for review, got %+v", review2)
	}
}

// S4: a cloud-linked starter code still on the UK seed rates was skipped
// with no word, so a paid German shop on the cloud catalogue kept charging
// 20 % and saw nothing. It is never overwritten, but it is named.
func TestStarterTaxCodes_CloudLinkedSeededCodeIsListedForReview(t *testing.T) {
	db := openStarterTaxDB(t)
	repo := NewCatalogRepo(db)
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO cloud_links (entity, cloud_id, local_id, version, updated_at) VALUES ('tax_code', 'c-std', 'tax_std', 1, '2026-01-01T00:00:00Z')`); err != nil { // fixed-date:ok not read by a clock check
		t.Fatal(err)
	}
	plan, err := repo.PlanStarterTaxCodes(ctx, deRatesWithCountry(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range plan {
		if ch.ID == "tax_std" {
			t.Fatalf("a cloud-linked code must never be planned: %+v", ch)
		}
	}
	review, err := repo.StarterTaxCodeNeedsReview(ctx, deRatesWithCountry(t))
	if err != nil {
		t.Fatal(err)
	}
	if !reviewHas(review, "tax_std") {
		t.Fatalf("the cloud-linked tax_std on 20 %% must be listed for review, got %+v", review)
	}
	// Once the cloud catalogue carries the country's rate, nothing is listed.
	if _, err := db.Exec(`UPDATE tax_codes SET rate_basis_points = 1900 WHERE id = 'tax_std'`); err != nil {
		t.Fatal(err)
	}
	review, _ = repo.StarterTaxCodeNeedsReview(ctx, deRatesWithCountry(t))
	if reviewHas(review, "tax_std") {
		t.Errorf("a linked code at the country's rate must not be listed: %+v", review)
	}
}

// S5: loading sample data on a trading German till left the sample items
// on UK links, because the no-sales guard stopped the whole pass. The guard
// protects the till's own codes only; sample data follows the country.
func TestApplyStarterTaxCodes_TradingTillStillFixesSampleData(t *testing.T) {
	db := openStarterTaxDB(t)
	repo := NewCatalogRepo(db)
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO sales (id, receipt_no, subtotal, tax_total, total) VALUES ('s1', 'R-1', 100, 19, 119)`); err != nil {
		t.Fatal(err)
	}
	// The shop already put its own codes on Germany's rates.
	if _, err := db.Exec(`UPDATE tax_codes SET rate_basis_points = CASE id WHEN 'tax_std' THEN 1900 ELSE 700 END WHERE id IN ('tax_std', 'tax_red')`); err != nil {
		t.Fatal(err)
	}
	seedDemo(t, db)
	if _, err := repo.ApplyStarterTaxCodes(ctx, deRatesWithCountry(t), StarterTaxApply{OnlyIfNoSales: true, Reason: "sample_data"}); err != nil {
		t.Fatal(err)
	}
	if r := readTaxRow(t, db, "tax_demo_cafe"); r.rate != 1900 || !r.takeaway.Valid || r.takeaway.Int64 != 700 {
		t.Errorf("sample café code on a trading till = %+v, want 1900/700", r)
	}
	if c := itemTaxCode(t, db, "itm009"); c != "tax_red" {
		t.Errorf("sample butter on a trading till on %s, want tax_red", c)
	}
	if c := itemTaxCode(t, db, "itm003"); c != "tax_std" {
		t.Errorf("sample water on a trading till on %s, want tax_std", c)
	}
}

// Nit (d): a till whose sales were archived by a reset (ADR-0042) has sold;
// the automatic pass leaves its own codes alone.
func TestApplyStarterTaxCodes_ArchivedSalesCountAsSales(t *testing.T) {
	db := openStarterTaxDB(t)
	repo := NewCatalogRepo(db)
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := db.Exec(`INSERT INTO reset_batches (id, created_at) VALUES ('rb-1', ?)`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO sales_archive (id, receipt_no, status, sale_type, tender_type, offline, sync_status, sync_attempts,
  currency, subtotal, discount_total, tax_total, total, rounding, created_at, till_id, service_charge_amount, order_type, order_status, reset_batch_id)
VALUES ('sa-1', 'R-A1', 'completed', 'sale', 'cash', 0, 'synced', 0, 'EUR', 100, 0, 20, 120, 0, ?, 'till-1', 0, 'dine_in', 'done', 'rb-1')`, now); err != nil {
		t.Fatalf("insert archived sale: %v", err)
	}
	if _, err := repo.ApplyStarterTaxCodes(context.Background(), deStarterRates(t), StarterTaxApply{OnlyIfNoSales: true}); err != nil {
		t.Fatal(err)
	}
	if r := readTaxRow(t, db, "tax_std"); r.rate != 2000 {
		t.Errorf("tax_std = %d on a till with archived sales, want 2000 kept", r.rate)
	}
}

// Nit (c): the café rename to "Café dine-in / takeaway" failed the whole
// transaction when the shop already had a code of that name. The rename is
// skipped; the rates still change.
func TestApplyStarterTaxCodes_CafeRenameSkippedOnNameClash(t *testing.T) {
	db := openStarterTaxDB(t)
	repo := NewCatalogRepo(db)
	ctx := context.Background()
	seedDemo(t, db)
	if _, err := repo.CreateTaxCode(ctx, StarterDemoCafeTaxCodeName, 1900, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ApplyStarterTaxCodes(ctx, deRatesWithCountry(t), StarterTaxApply{OnlyIfNoSales: true}); err != nil {
		t.Fatalf("a name clash on the café rename must not fail the pass: %v", err)
	}
	r := readTaxRow(t, db, "tax_demo_cafe")
	if r.rate != 1900 || !r.takeaway.Valid || r.takeaway.Int64 != 700 {
		t.Errorf("tax_demo_cafe = %+v, want 1900/700", r)
	}
	if r.name != "Café dine-in 20% / takeaway 5%" {
		t.Errorf("tax_demo_cafe renamed to %q despite the clash", r.name)
	}
	if r := readTaxRow(t, db, "tax_std"); r.rate != 1900 {
		t.Errorf("tax_std = %d, want 1900", r.rate)
	}
}
