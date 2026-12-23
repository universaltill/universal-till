package data_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// resetTestDB opens a real migrated DB and returns it with seed/count helpers.
func resetTestDB(t *testing.T, name string) (*db.DB, func(q string, args ...any), func(tbl string) int) {
	t.Helper()
	d, err := db.Open(testsupport.MigratedDBFile(t, name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	x := func(q string, args ...any) {
		t.Helper()
		if _, err := d.DB.Exec(q, args...); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	count := func(tbl string) int {
		t.Helper()
		var c int
		if err := d.DB.QueryRow("SELECT count(*) FROM " + tbl).Scan(&c); err != nil {
			t.Fatalf("count %s: %v", tbl, err)
		}
		return c
	}
	return d, x, count
}

// seedFullSale seeds one of everything reset touches: a completed sale with a
// line, a line modifier, a discount, a payment, an invoice, a linked return
// sale, plus a shift, a held sale and a stock movement tied to the sale line
// (the shape a real checkout produces — stock_movements.sale_line_id is SET,
// which also pins the child-before-parent archive/delete order).
func seedFullSale(t *testing.T, x func(q string, args ...any)) {
	t.Helper()
	x(`INSERT INTO items (id, name, base_price) VALUES ('i1','Widget',100)`)
	x(`INSERT INTO registers (id, name) VALUES ('r1','Front Till')`)
	x(`INSERT INTO users (id, username, display_name, role) VALUES ('u1','cashier1','Cashier One','cashier')`)
	x(`INSERT INTO sales (id, receipt_no, subtotal, total) VALUES ('s1','R1',100,100)`)
	x(`INSERT INTO sale_lines (id, sale_id, line_no, name_snapshot, quantity, unit_price, tax_rate_bp, tax_amount, total_before_tax, total_after_tax, item_id)
	   VALUES ('l1','s1',1,'Widget',1,100,0,0,100,100,'i1')`)
	x(`INSERT INTO sale_line_modifiers (id, sale_line_id, group_name_snapshot, option_name_snapshot, price_delta_minor)
	   VALUES ('slm1','l1','Extras','Extra shot',50)`)
	x(`INSERT INTO sale_discounts (id, sale_id, line_id, type, value, amount, reason) VALUES ('d1','s1','l1','fixed',10,10,'test')`)
	// ADR-0062/ut-docs#984: sale_charges has no ON DELETE CASCADE from
	// sales, so it must archive/clear before sales does — this row is what
	// pins that ordering in the reset/restore round-trip tests below.
	x(`INSERT INTO sale_charges (sale_id, seq, key, label, amount_minor, tax_basis_bp, base) VALUES ('s1',0,'service_charge','',10,0,'net_lines')`)
	x(`INSERT INTO payments (id, sale_id, method_id, amount) VALUES ('p1','s1','cash',100)`)
	x(`INSERT INTO invoices (id, series, invoice_no, display_no, sale_id, customer_name, seller_json, net_total, tax_total, gross_total, vat_breakdown_json, issued_at, issued_by)
	   VALUES ('inv1','A',1,'A-1','s1','Cust','{}',100,0,100,'[]','2026-01-01T00:00:00Z','u1')`)
	x(`INSERT INTO sales (id, receipt_no, subtotal, total, sale_type) VALUES ('s2','R2',-100,-100,'return')`)
	x(`INSERT INTO sale_links (id, sale_id, original_sale_id, reason) VALUES ('sl1','s2','s1','return')`)
	x(`INSERT INTO shifts (id, register_id, cashier_id, opening_cash) VALUES ('sh1','r1','u1',5000)`)
	// ut-docs#814/ADR-0054: held_sales.table_id (054_tables.sql) — seeded here
	// so its round-trip through held_sales_archive (055_held_sales_archive_
	// table_id.sql) is pinned by the same reset/restore tests as every other
	// column, not left to the reviewer's manual check alone.
	x(`INSERT INTO tables (id, label, area_zone, seat_count, shape, pos_x, pos_y, created_at, updated_at) VALUES ('tbl1','T1','Terrace',4,'rect',500,500,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`)
	// ADR-0093 (ut-docs#1920): held_sales.updated_at (030_held_sales_updated_at.sql)
	// — seeded explicitly for the same reason as table_id above, so its
	// round-trip through held_sales_archive is pinned by these tests too.
	x(`INSERT INTO held_sales (id, label, total_minor, line_count, payload, table_id, updated_at, primary_synced) VALUES ('h1','table 4',200,1,'{}','tbl1','2026-09-15 10:00:00',1)`)
	x(`INSERT INTO stock_movements (id, item_id, location_id, sale_line_id, type, quantity) VALUES ('sm1','i1','loc_main','l1','sale',-1)`)
	// ut-docs#3340 (review blocker): age_verifications.sale_id FKs sales with
	// no ON DELETE action, so one ID-check row is enough to make a reset that
	// deletes sales before archiving it fail outright — seeded here so every
	// reset/restore/purge test below pins that ordering, same as sale_charges.
	x(`INSERT INTO age_verifications (id, sale_id, item_id, item_name, outcome, cashier_id, created_at)
	   VALUES ('av1','s1','i1','Widget','accepted','u1','2026-01-01T00:00:00Z')`)
}

// Every live table reset touches (children before parents, matching the
// archive/delete order) paired with its archive counterpart.
var resetTables = []string{
	"invoices", "sale_links", "payments", "sale_discounts",
	"stock_movements", "sale_line_modifiers", "sale_lines", "sale_charges", "age_verifications", "sales",
	"held_sales", "shifts",
}

func TestResetTransactionHistoryClearsSalesKeepsCatalog(t *testing.T) {
	d, x, count := resetTestDB(t, "reset.db")
	seedFullSale(t, x)
	// ADR-0040 §9: report_archive is a retained legal record, not
	// transactional/test data -- a reset must NOT touch it.
	x(`INSERT INTO report_archive (id, kind, period, content_json) VALUES ('ra1','eod','2026-01-01','{"net":100}')`)

	itemsBefore := count("items") // fresh DB may seed a sample catalog

	n, batchID, err := data.NewPOSRepo(d.DB).ResetTransactionHistory(context.Background(), "", "")
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	if n != 2 {
		t.Fatalf("sales archived = %d, want 2", n)
	}
	if batchID == "" {
		t.Fatal("reset must return the archive batch id")
	}
	for _, tbl := range resetTables {
		if c := count(tbl); c != 0 {
			t.Fatalf("%s not cleared: %d", tbl, c)
		}
	}
	// ADR-0042: nothing is destroyed — every row moved into its archive
	// table, tagged with the batch id.
	for _, tbl := range resetTables {
		var c int
		if err := d.DB.QueryRow("SELECT count(*) FROM "+tbl+"_archive WHERE reset_batch_id = ?", batchID).Scan(&c); err != nil {
			t.Fatalf("count %s_archive: %v", tbl, err)
		}
		if c != 1 && tbl != "sales" {
			t.Fatalf("%s_archive: want 1 archived row for batch, got %d", tbl, c)
		}
		if tbl == "sales" && c != 2 {
			t.Fatalf("sales_archive: want 2 archived rows for batch, got %d", c)
		}
	}
	var batchCount, salesCount int
	if err := d.DB.QueryRow(`SELECT count(*), COALESCE(MAX(sales_count),0) FROM reset_batches WHERE id = ?`, batchID).Scan(&batchCount, &salesCount); err != nil {
		t.Fatalf("reset_batches: %v", err)
	}
	if batchCount != 1 || salesCount != 2 {
		t.Fatalf("reset_batches row: count=%d sales_count=%d, want 1/2", batchCount, salesCount)
	}
	if c := count("items"); c != itemsBefore {
		t.Fatalf("catalog must survive, items %d -> %d", itemsBefore, c)
	}
	// ADR-0040 §9: report_archive is a retained legal record and must
	// survive a transaction-history reset regardless of retention mode.
	if c := count("report_archive"); c != 1 {
		t.Fatalf("report_archive must survive a reset (retained legal record, ADR-0040 §9), got %d row(s)", c)
	}
	var action string
	if err := d.DB.QueryRow(`SELECT action FROM audit_log WHERE action='transaction_history_reset'`).Scan(&action); err != nil {
		t.Fatalf("reset not audited: %v", err)
	}
}

// TestResetTransactionHistory_ClearsHeldOrdersTableClaim (ut-docs#1704,
// independent review 2026-09-07): since that card, holding an order KEEPS
// its table_claims row alive instead of releasing it (that's what makes it
// visible cross-till) — so a genuinely-still-parked order at reset time now
// leaves a table_claims row behind unless the reset clears it too.
// table_claims is correctly never archived (it's ephemeral, not
// transactional history — sync_admin_repo.go's own doc comment), but an
// orphaned row here would otherwise strand the table reading occupied
// forever with no held_sales row left to explain why, recoverable only via
// a manager's Free table.
func TestResetTransactionHistory_ClearsHeldOrdersTableClaim(t *testing.T) {
	d, x, count := resetTestDB(t, "reset_held_claim.db")
	x(`INSERT INTO tables (id, label, created_at, updated_at) VALUES ('tbl1','T1','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`)
	x(`INSERT INTO held_sales (id, label, total_minor, line_count, payload, table_id) VALUES ('h1','Table 1',100,1,'{}','tbl1')`)
	x(`INSERT INTO table_claims (table_id, claimed_at) VALUES ('tbl1', '2026-01-01T00:00:00Z')`)

	if c := count("table_claims"); c != 1 {
		t.Fatalf("test setup: want 1 table_claims row before reset, got %d", c)
	}

	if _, _, err := data.NewPOSRepo(d.DB).ResetTransactionHistory(context.Background(), "", ""); err != nil {
		t.Fatalf("reset: %v", err)
	}

	if c := count("held_sales"); c != 0 {
		t.Fatalf("held_sales not cleared: %d", c)
	}
	if c := count("table_claims"); c != 0 {
		t.Fatalf("a reset must clear a held order's now-orphaned table_claims row too, got %d — the table would otherwise read occupied forever with no held order left to explain why", c)
	}
	if free, err := data.NewPOSRepo(d.DB).IsTableFree(context.Background(), "tbl1", ""); err != nil || !free {
		t.Fatalf("table must read free after reset, free=%v err=%v", free, err)
	}
}

func TestResetThenRestoreRoundTrip(t *testing.T) {
	d, x, count := resetTestDB(t, "restore.db")
	seedFullSale(t, x)

	repo := data.NewPOSRepo(d.DB)
	ctx := context.Background()
	n, batchID, err := repo.ResetTransactionHistory(ctx, "", "")
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	if n != 2 {
		t.Fatalf("sales archived = %d, want 2", n)
	}

	batches, err := repo.ListResetBatches(ctx)
	if err != nil {
		t.Fatalf("list batches: %v", err)
	}
	if len(batches) != 1 || batches[0].ID != batchID || batches[0].SalesCount != 2 {
		t.Fatalf("ListResetBatches = %+v, want one batch %s with 2 sales", batches, batchID)
	}

	restored, err := repo.RestoreResetBatch(ctx, batchID, "", "")
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if restored != 2 {
		t.Fatalf("sales restored = %d, want 2", restored)
	}
	// Every live table has its original row(s) back...
	wantLive := map[string]int{
		"sales": 2, "sale_lines": 1, "sale_line_modifiers": 1,
		"sale_discounts": 1, "sale_links": 1, "payments": 1, "invoices": 1,
		"held_sales": 1, "shifts": 1, "stock_movements": 1, "sale_charges": 1,
		"age_verifications": 1,
	}
	for tbl, want := range wantLive {
		if c := count(tbl); c != want {
			t.Fatalf("%s after restore: %d rows, want %d", tbl, c, want)
		}
	}
	// ...with matching data (spot-check a value per representative table).
	var total int64
	if err := d.DB.QueryRow(`SELECT total FROM sales WHERE id='s1'`).Scan(&total); err != nil || total != 100 {
		t.Fatalf("restored sale s1: total=%d err=%v, want 100", total, err)
	}
	var receiptNo string
	if err := d.DB.QueryRow(`SELECT receipt_no FROM sales WHERE id='s2'`).Scan(&receiptNo); err != nil || receiptNo != "R2" {
		t.Fatalf("restored sale s2: receipt_no=%q err=%v, want R2", receiptNo, err)
	}
	var optName string
	if err := d.DB.QueryRow(`SELECT option_name_snapshot FROM sale_line_modifiers WHERE id='slm1'`).Scan(&optName); err != nil || optName != "Extra shot" {
		t.Fatalf("restored modifier: %q err=%v, want Extra shot", optName, err)
	}
	var payload string
	if err := d.DB.QueryRow(`SELECT payload FROM held_sales WHERE id='h1'`).Scan(&payload); err != nil || payload != "{}" {
		t.Fatalf("restored held sale: payload=%q err=%v", payload, err)
	}
	// ut-docs#814/ADR-0054, 055_held_sales_archive_table_id.sql: table_id
	// must survive the archive round-trip like every other held_sales column.
	var tableID string
	if err := d.DB.QueryRow(`SELECT table_id FROM held_sales WHERE id='h1'`).Scan(&tableID); err != nil || tableID != "tbl1" {
		t.Fatalf("restored held sale: table_id=%q err=%v, want tbl1", tableID, err)
	}
	// ADR-0093 (ut-docs#1920), 030_held_sales_updated_at.sql: updated_at must
	// survive the archive round-trip too — a restored row landing back at the
	// column's '' default is exactly the silent-loss class the table_id and
	// tracking_token fixes above closed.
	var updatedAt string
	if err := d.DB.QueryRow(`SELECT updated_at FROM held_sales WHERE id='h1'`).Scan(&updatedAt); err != nil || updatedAt != "2026-09-15 10:00:00" {
		t.Fatalf("restored held sale: updated_at=%q err=%v, want 2026-09-15 10:00:00", updatedAt, err)
	}
	// primary_synced (ADR-0093 Amendment A) must survive too: a restored
	// mirror landing back at 0 would turn a since-resolved order into a
	// ghost the reconcile pass can no longer tell from an outage-taken one.
	var primarySynced int
	if err := d.DB.QueryRow(`SELECT primary_synced FROM held_sales WHERE id='h1'`).Scan(&primarySynced); err != nil || primarySynced != 1 {
		t.Fatalf("restored held sale: primary_synced=%d err=%v, want 1", primarySynced, err)
	}
	var openingCash int64
	if err := d.DB.QueryRow(`SELECT opening_cash FROM shifts WHERE id='sh1'`).Scan(&openingCash); err != nil || openingCash != 5000 {
		t.Fatalf("restored shift: opening_cash=%d err=%v, want 5000", openingCash, err)
	}
	var smLine string
	if err := d.DB.QueryRow(`SELECT sale_line_id FROM stock_movements WHERE id='sm1'`).Scan(&smLine); err != nil || smLine != "l1" {
		t.Fatalf("restored stock movement: sale_line_id=%q err=%v, want l1", smLine, err)
	}
	var chargeKey string
	var chargeAmount int64
	if err := d.DB.QueryRow(`SELECT key, amount_minor FROM sale_charges WHERE sale_id='s1' AND seq=0`).Scan(&chargeKey, &chargeAmount); err != nil || chargeKey != "service_charge" || chargeAmount != 10 {
		t.Fatalf("restored sale charge: key=%q amount=%d err=%v, want service_charge/10", chargeKey, chargeAmount, err)
	}
	// The archive is emptied for this batch, and the batch stops existing
	// (ADR-0042 §2: a restored batch cannot be restored twice).
	for _, tbl := range resetTables {
		var c int
		if err := d.DB.QueryRow("SELECT count(*) FROM "+tbl+"_archive WHERE reset_batch_id = ?", batchID).Scan(&c); err != nil {
			t.Fatalf("count %s_archive: %v", tbl, err)
		}
		if c != 0 {
			t.Fatalf("%s_archive still holds %d row(s) after restore", tbl, c)
		}
	}
	if c := count("reset_batches"); c != 0 {
		t.Fatalf("reset_batches should be empty after restore, got %d", c)
	}
	var action string
	if err := d.DB.QueryRow(`SELECT action FROM audit_log WHERE action='transaction_history_restored'`).Scan(&action); err != nil {
		t.Fatalf("restore not audited: %v", err)
	}
}

// ut-docs#543: card-present reconciliation fields (masked PAN, auth code,
// terminal/trace ID) are exactly the kind of ALTER TABLE payments column
// this migration's own header comment (040_reset_archive.sql) says must be
// mirrored onto payments_archive -- confirm they actually round-trip
// through a reset + restore, not just persist on the live table.
func TestResetThenRestoreRoundTrip_CardPresentFields(t *testing.T) {
	d, x, count := resetTestDB(t, "restore_card_present.db")
	seedFullSale(t, x)
	if _, err := d.DB.Exec(`UPDATE payments SET masked_pan=?, auth_code=?, terminal_id=?, trace_id=? WHERE id='p1'`,
		"VISA •••• 4242", "013579", "TERM-01", "TRACE-99"); err != nil {
		t.Fatalf("seed card-present fields: %v", err)
	}

	repo := data.NewPOSRepo(d.DB)
	ctx := context.Background()
	if _, batchID, err := repo.ResetTransactionHistory(ctx, "", ""); err != nil {
		t.Fatalf("reset: %v", err)
	} else {
		var maskedPAN string
		if err := d.DB.QueryRow(`SELECT masked_pan FROM payments_archive WHERE id='p1' AND reset_batch_id=?`, batchID).Scan(&maskedPAN); err != nil {
			t.Fatalf("read archived masked_pan: %v", err)
		}
		if maskedPAN != "VISA •••• 4242" {
			t.Fatalf("archived masked_pan = %q, want %q", maskedPAN, "VISA •••• 4242")
		}

		if _, err := repo.RestoreResetBatch(ctx, batchID, "", ""); err != nil {
			t.Fatalf("restore: %v", err)
		}
	}
	if c := count("payments"); c != 1 {
		t.Fatalf("payments after restore: %d rows, want 1", c)
	}
	var maskedPAN, authCode, terminalID, traceID string
	if err := d.DB.QueryRow(`SELECT masked_pan, auth_code, terminal_id, trace_id FROM payments WHERE id='p1'`).
		Scan(&maskedPAN, &authCode, &terminalID, &traceID); err != nil {
		t.Fatalf("read restored payment: %v", err)
	}
	if maskedPAN != "VISA •••• 4242" || authCode != "013579" || terminalID != "TERM-01" || traceID != "TRACE-99" {
		t.Fatalf("restored card-present fields = %q %q %q %q, want originals back", maskedPAN, authCode, terminalID, traceID)
	}
}

// ut-docs#8596: the payment plugin's slip text (payments.receipt_text,
// migration 162) is part of the receipt. It must survive a reset + restore,
// or a restored card sale reprints without its slip.
func TestResetThenRestoreRoundTrip_ReceiptText(t *testing.T) {
	d, x, _ := resetTestDB(t, "restore_receipt_text.db")
	seedFullSale(t, x)
	const slip = "MERCHANT COPY\nAPPROVED 1234"
	if _, err := d.DB.Exec(`UPDATE payments SET receipt_text=? WHERE id='p1'`, slip); err != nil {
		t.Fatalf("seed receipt_text: %v", err)
	}
	repo := data.NewPOSRepo(d.DB)
	ctx := context.Background()
	_, batchID, err := repo.ResetTransactionHistory(ctx, "", "")
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	var archived sql.NullString
	if err := d.DB.QueryRow(`SELECT receipt_text FROM payments_archive WHERE id='p1' AND reset_batch_id=?`, batchID).Scan(&archived); err != nil {
		t.Fatalf("read archived receipt_text: %v", err)
	}
	if archived.String != slip {
		t.Fatalf("archived receipt_text = %q, want %q", archived.String, slip)
	}
	if _, err := repo.RestoreResetBatch(ctx, batchID, "", ""); err != nil {
		t.Fatalf("restore: %v", err)
	}
	var restored sql.NullString
	if err := d.DB.QueryRow(`SELECT receipt_text FROM payments WHERE id='p1'`).Scan(&restored); err != nil {
		t.Fatalf("read restored receipt_text: %v", err)
	}
	if restored.String != slip {
		t.Fatalf("restored receipt_text = %q, want %q", restored.String, slip)
	}
}

// ut-docs#820 (ADR-0054 follow-on): sales.table_id (056_sale_table_id.sql)
// must round-trip through sales_archive exactly like every earlier ALTER
// this migration's own 040_reset_archive.sql header documents — the same
// reviewer finding that caught held_sales_archive missing table_id
// (055_held_sales_archive_table_id.sql) applies here, so this is pinned
// directly rather than left to a manual column-list check.
func TestResetThenRestoreRoundTrip_SaleTableID(t *testing.T) {
	d, x, count := resetTestDB(t, "restore_sale_table_id.db")
	seedFullSale(t, x)
	if _, err := d.DB.Exec(`UPDATE sales SET table_id=? WHERE id='s1'`, "tbl1"); err != nil {
		t.Fatalf("seed sale table_id: %v", err)
	}

	repo := data.NewPOSRepo(d.DB)
	ctx := context.Background()
	_, batchID, err := repo.ResetTransactionHistory(ctx, "", "")
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	var archivedTableID string
	if err := d.DB.QueryRow(`SELECT table_id FROM sales_archive WHERE id='s1' AND reset_batch_id=?`, batchID).Scan(&archivedTableID); err != nil {
		t.Fatalf("read archived table_id: %v", err)
	}
	if archivedTableID != "tbl1" {
		t.Fatalf("archived table_id = %q, want tbl1", archivedTableID)
	}

	if _, err := repo.RestoreResetBatch(ctx, batchID, "", ""); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if c := count("sales"); c != 2 {
		t.Fatalf("sales after restore: %d rows, want 2", c)
	}
	var restoredTableID string
	if err := d.DB.QueryRow(`SELECT table_id FROM sales WHERE id='s1'`).Scan(&restoredTableID); err != nil {
		t.Fatalf("read restored table_id: %v", err)
	}
	if restoredTableID != "tbl1" {
		t.Fatalf("restored table_id = %q, want tbl1", restoredTableID)
	}
}

// ut-docs#527 (independent review): sales.tracking_token (058) must
// round-trip through sales_archive for exactly the reason 056 and 055 did —
// 040_reset_archive.sql's own header says the archive is column-identical to
// the live table across every later ALTER, and ResetTransactionHistory copies
// an EXPLICIT column list, so a missed mirror silently drops the column
// instead of failing loudly. Concretely: a shop that clears transaction
// history and restores the batch would get its sales back with dead tracking
// QRs, contradicting ADR-0042's "destroys nothing". Pinned here rather than
// left to a manual column-list check.
func TestResetThenRestoreRoundTrip_SaleTrackingToken(t *testing.T) {
	d, x, count := resetTestDB(t, "restore_sale_tracking_token.db")
	seedFullSale(t, x)

	repo := data.NewPOSRepo(d.DB)
	ctx := context.Background()
	token, err := repo.EnsureOrderTrackingToken(ctx, "R1")
	if err != nil {
		t.Fatalf("EnsureOrderTrackingToken: %v", err)
	}

	_, batchID, err := repo.ResetTransactionHistory(ctx, "", "")
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	var archivedToken string
	if err := d.DB.QueryRow(`SELECT COALESCE(tracking_token,'') FROM sales_archive WHERE id='s1' AND reset_batch_id=?`, batchID).Scan(&archivedToken); err != nil {
		t.Fatalf("read archived tracking_token: %v", err)
	}
	if archivedToken != token {
		t.Fatalf("archived tracking_token = %q, want %q", archivedToken, token)
	}

	if _, err := repo.RestoreResetBatch(ctx, batchID, "", ""); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if c := count("sales"); c != 2 {
		t.Fatalf("sales after restore: %d rows, want 2", c)
	}
	// Restored, and still resolvable by the token the customer's QR carries.
	o, found, err := repo.LookupOrderByTrackingToken(ctx, token)
	if err != nil {
		t.Fatalf("LookupOrderByTrackingToken after restore: %v", err)
	}
	if !found || o.ReceiptNo != "R1" {
		t.Fatalf("restored sale must still resolve by its tracking token: found=%v %+v", found, o)
	}
}

// ut-docs#1817: sales.display_no (migration 013) must round-trip through
// sales_archive for the exact reason every earlier ALTER's own test here
// already established (055/056/007 above) — a column present on the live
// table but missing from resetArchiveTables' "sales" cols string is
// silently dropped by a Settings -> Data -> Clear/Restore cycle rather than
// erroring, which here would mean every restored sale loses its short
// customer-facing order number in favour of the column DEFAULT NULL,
// falling back to its (correct, but longer) receipt_no everywhere until a
// new sale is made.
func TestResetThenRestoreRoundTrip_SaleDisplayNo(t *testing.T) {
	d, x, count := resetTestDB(t, "restore_sale_display_no.db")
	seedFullSale(t, x)
	x(`UPDATE sales SET display_no = '7' WHERE id = 's1'`)

	repo := data.NewPOSRepo(d.DB)
	ctx := context.Background()
	_, batchID, err := repo.ResetTransactionHistory(ctx, "", "")
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	var archivedDisplayNo string
	if err := d.DB.QueryRow(`SELECT COALESCE(display_no,'') FROM sales_archive WHERE id='s1' AND reset_batch_id=?`, batchID).Scan(&archivedDisplayNo); err != nil {
		t.Fatalf("read archived display_no: %v", err)
	}
	if archivedDisplayNo != "7" {
		t.Fatalf("archived display_no = %q, want %q", archivedDisplayNo, "7")
	}

	if _, err := repo.RestoreResetBatch(ctx, batchID, "", ""); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if c := count("sales"); c != 2 {
		t.Fatalf("sales after restore: %d rows, want 2", c)
	}
	detail, ok, err := repo.GetSaleDetail(ctx, "R1")
	if err != nil {
		t.Fatalf("GetSaleDetail after restore: %v", err)
	}
	if !ok || detail.DisplayNo != "7" {
		t.Fatalf("restored sale must keep its display_no: ok=%v %+v", ok, detail)
	}
}

// ut-docs#1342 (independent review): sales.local_date/voided_local_date,
// payments.local_date and worker_allocations.local_date (migration 007) must
// round-trip through their _archive twins for exactly the reason 055/056/058
// already established above — 040_reset_archive.sql's own header says the
// archive is column-identical to the live table across every later ALTER,
// and ResetTransactionHistory copies an EXPLICIT column list, so a missed
// mirror silently drops the column instead of failing loudly. Concretely: a
// shop that clears transaction history and restores the batch would get
// every sale/payment/allocation back with local_date reset to the column
// DEFAULT ” — and every rewritten report query in dateRangeSummary/
// WorkerAllocationsSummary then drops those rows from every date-range
// filter, zeroing out restored revenue with no error. Pinned here rather
// than left to a manual column-list check, same as every earlier ALTER.
func TestResetThenRestoreRoundTrip_LocalDateColumns(t *testing.T) {
	d, x, count := resetTestDB(t, "restore_local_date.db")
	seedFullSale(t, x)
	// seedFullSale's raw INSERTs bypass InsertSale/InsertPayment (which
	// would populate local_date themselves), so it must be stamped
	// explicitly here — same as any other hand-rolled fixture in this repo
	// that needs the column a real write path would otherwise supply.
	if _, err := d.DB.Exec(`UPDATE sales SET local_date = '2026-01-01', voided_at = '2026-01-02T10:00:00Z', voided_local_date = '2026-01-02' WHERE id = 's1'`); err != nil {
		t.Fatalf("seed sale local_date/voided_local_date: %v", err)
	}
	if _, err := d.DB.Exec(`UPDATE payments SET local_date = '2026-01-01' WHERE id = 'p1'`); err != nil {
		t.Fatalf("seed payment local_date: %v", err)
	}
	if _, err := d.DB.Exec(`INSERT INTO worker_allocations (id, source_type, cashier_id, amount_minor, allocated_at, local_date) VALUES ('wa1', 'tip', 'u1', 50, '2026-01-01T12:00:00Z', '2026-01-01')`); err != nil {
		t.Fatalf("seed worker_allocations: %v", err)
	}

	repo := data.NewPOSRepo(d.DB)
	ctx := context.Background()
	_, batchID, err := repo.ResetTransactionHistory(ctx, "", "")
	if err != nil {
		t.Fatalf("reset: %v", err)
	}

	var archSaleLocalDate, archSaleVoidedLocalDate string
	if err := d.DB.QueryRow(`SELECT local_date, COALESCE(voided_local_date,'') FROM sales_archive WHERE id='s1' AND reset_batch_id=?`, batchID).
		Scan(&archSaleLocalDate, &archSaleVoidedLocalDate); err != nil {
		t.Fatalf("read archived sale local_date: %v", err)
	}
	if archSaleLocalDate != "2026-01-01" || archSaleVoidedLocalDate != "2026-01-02" {
		t.Fatalf("archived sales local_date/voided_local_date = %q/%q, want 2026-01-01/2026-01-02", archSaleLocalDate, archSaleVoidedLocalDate)
	}
	var archPayLocalDate string
	if err := d.DB.QueryRow(`SELECT local_date FROM payments_archive WHERE id='p1' AND reset_batch_id=?`, batchID).Scan(&archPayLocalDate); err != nil {
		t.Fatalf("read archived payment local_date: %v", err)
	}
	if archPayLocalDate != "2026-01-01" {
		t.Fatalf("archived payments.local_date = %q, want 2026-01-01", archPayLocalDate)
	}
	var archWALocalDate string
	if err := d.DB.QueryRow(`SELECT local_date FROM worker_allocations_archive WHERE id='wa1' AND reset_batch_id=?`, batchID).Scan(&archWALocalDate); err != nil {
		t.Fatalf("read archived worker_allocations local_date: %v", err)
	}
	if archWALocalDate != "2026-01-01" {
		t.Fatalf("archived worker_allocations.local_date = %q, want 2026-01-01", archWALocalDate)
	}

	if _, err := repo.RestoreResetBatch(ctx, batchID, "", ""); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if c := count("sales"); c != 2 {
		t.Fatalf("sales after restore: %d rows, want 2", c)
	}

	var restoredSaleLocalDate, restoredSaleVoidedLocalDate string
	if err := d.DB.QueryRow(`SELECT local_date, COALESCE(voided_local_date,'') FROM sales WHERE id='s1'`).
		Scan(&restoredSaleLocalDate, &restoredSaleVoidedLocalDate); err != nil {
		t.Fatalf("read restored sale local_date: %v", err)
	}
	if restoredSaleLocalDate != "2026-01-01" || restoredSaleVoidedLocalDate != "2026-01-02" {
		t.Fatalf("restored sales local_date/voided_local_date = %q/%q, want 2026-01-01/2026-01-02", restoredSaleLocalDate, restoredSaleVoidedLocalDate)
	}
	var restoredPayLocalDate string
	if err := d.DB.QueryRow(`SELECT local_date FROM payments WHERE id='p1'`).Scan(&restoredPayLocalDate); err != nil {
		t.Fatalf("read restored payment local_date: %v", err)
	}
	if restoredPayLocalDate != "2026-01-01" {
		t.Fatalf("restored payments.local_date = %q, want 2026-01-01", restoredPayLocalDate)
	}
	var restoredWALocalDate string
	if err := d.DB.QueryRow(`SELECT local_date FROM worker_allocations WHERE id='wa1'`).Scan(&restoredWALocalDate); err != nil {
		t.Fatalf("read restored worker_allocations local_date: %v", err)
	}
	if restoredWALocalDate != "2026-01-01" {
		t.Fatalf("restored worker_allocations.local_date = %q, want 2026-01-01", restoredWALocalDate)
	}

	// The whole point: a rewritten report query must actually find the
	// restored sale again, not just see a non-empty column value.
	rep, err := repo.EndOfDay(ctx, "2026-01-01")
	if err != nil {
		t.Fatalf("EndOfDay after restore: %v", err)
	}
	if rep.SalesCount != 1 {
		t.Fatalf("EndOfDay(2026-01-01).SalesCount after restore = %d, want 1 (the restored sale must be findable by date range again)", rep.SalesCount)
	}
}

// Independent review, ut-docs#187: seedFullSale's one invoice has no credit
// note, so the invoices self-FK two-phase archive/restore ordering
// (original_invoice_id) was previously exercised by neither existing test —
// a real gap, since credit notes are a live, GoBD-relevant document type.
func TestResetThenRestoreRoundTrip_CreditNote(t *testing.T) {
	d, x, count := resetTestDB(t, "restore-credit-note.db")
	x(`INSERT INTO items (id, name, base_price) VALUES ('i1','Widget',100)`)
	x(`INSERT INTO sales (id, receipt_no, subtotal, total) VALUES ('s1','R1',100,100)`)
	x(`INSERT INTO invoices (id, series, invoice_no, display_no, sale_id, customer_name, seller_json, net_total, tax_total, gross_total, vat_breakdown_json, issued_at, issued_by)
	   VALUES ('inv1','A',1,'A-1','s1','Cust','{}',100,0,100,'[]','2026-01-01T00:00:00Z','u1')`)
	x(`INSERT INTO invoices (id, series, invoice_no, display_no, kind, sale_id, original_invoice_id, customer_name, seller_json, net_total, tax_total, gross_total, vat_breakdown_json, issued_at, issued_by)
	   VALUES ('cn1','A',2,'A-2','credit_note','s1','inv1','Cust','{}',100,0,100,'[]','2026-01-02T00:00:00Z','u1')`)

	repo := data.NewPOSRepo(d.DB)
	ctx := context.Background()
	_, batchID, err := repo.ResetTransactionHistory(ctx, "", "")
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	if c := count("invoices"); c != 0 {
		t.Fatalf("invoices not cleared: %d", c)
	}
	var archived int
	if err := d.DB.QueryRow(`SELECT count(*) FROM invoices_archive WHERE reset_batch_id = ?`, batchID).Scan(&archived); err != nil || archived != 2 {
		t.Fatalf("invoices_archive: got %d err=%v, want 2 (original + credit note)", archived, err)
	}

	if _, err := repo.RestoreResetBatch(ctx, batchID, "", ""); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if c := count("invoices"); c != 2 {
		t.Fatalf("invoices after restore: %d, want 2", c)
	}
	var kind, orig string
	if err := d.DB.QueryRow(`SELECT kind, original_invoice_id FROM invoices WHERE id='cn1'`).Scan(&kind, &orig); err != nil {
		t.Fatalf("restored credit note: %v", err)
	}
	if kind != "credit_note" || orig != "inv1" {
		t.Fatalf("restored credit note: kind=%q original_invoice_id=%q, want credit_note/inv1", kind, orig)
	}
}

// ut-docs#1560, independent review: sale_lines.refund_of_line_id (a self-FK,
// same shape as invoices.original_invoice_id above) needs the identical
// two-phase archive/restore ordering — re-insert original lines before
// return lines so row-by-row FK enforcement can't trip on the archive
// SELECT's arbitrary row order. This was a real gap found live: the first
// version of this card's fix added the column to sale_lines and
// sale_lines_archive's schema and to the archive column list, but not the
// two-phase restore split, silently DROPPING every return line's
// refund_of_line_id on a reset/restore round-trip (it survived the row
// itself, just NULLed the one column the fix exists to make exact) — which
// would have reopened the exact under-refund bug this card fixes for any
// shop that ever used the reset/restore feature.
func TestResetThenRestoreRoundTrip_RefundOfLineID(t *testing.T) {
	d, x, count := resetTestDB(t, "restore-refund-of-line-id.db")
	x(`INSERT INTO items (id, name, base_price) VALUES ('i1','Widget',100)`)
	x(`INSERT INTO sales (id, receipt_no, subtotal, total) VALUES ('s1','R1',300,300)`)
	x(`INSERT INTO sale_lines (id, sale_id, line_no, name_snapshot, quantity, unit_price, line_discount, tax_rate_bp, tax_amount, total_before_tax, total_after_tax, item_id)
	   VALUES ('l1','s1',1,'Widget',3,100,10,0,0,290,290,'i1')`)
	x(`INSERT INTO sales (id, receipt_no, subtotal, total, sale_type) VALUES ('s2','R2',-97,-97,'return')`)
	x(`INSERT INTO sale_links (id, sale_id, original_sale_id, reason) VALUES ('sl1','s2','s1','return')`)
	x(`INSERT INTO sale_lines (id, sale_id, line_no, name_snapshot, quantity, unit_price, line_discount, tax_rate_bp, tax_amount, total_before_tax, total_after_tax, item_id, refund_of_line_id)
	   VALUES ('l2','s2',1,'Widget',1,100,3,0,0,97,97,'i1','l1')`)

	repo := data.NewPOSRepo(d.DB)
	ctx := context.Background()
	_, batchID, err := repo.ResetTransactionHistory(ctx, "", "")
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	if c := count("sale_lines"); c != 0 {
		t.Fatalf("sale_lines not cleared: %d", c)
	}
	var archivedRefundOf string
	if err := d.DB.QueryRow(`SELECT COALESCE(refund_of_line_id,'') FROM sale_lines_archive WHERE id='l2' AND reset_batch_id=?`, batchID).Scan(&archivedRefundOf); err != nil {
		t.Fatalf("read archived refund_of_line_id: %v", err)
	}
	if archivedRefundOf != "l1" {
		t.Fatalf("archived refund_of_line_id = %q, want l1", archivedRefundOf)
	}

	if _, err := repo.RestoreResetBatch(ctx, batchID, "", ""); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if c := count("sale_lines"); c != 2 {
		t.Fatalf("sale_lines after restore: %d, want 2", c)
	}
	var restoredRefundOf string
	if err := d.DB.QueryRow(`SELECT COALESCE(refund_of_line_id,'') FROM sale_lines WHERE id='l2'`).Scan(&restoredRefundOf); err != nil {
		t.Fatalf("read restored refund_of_line_id: %v", err)
	}
	if restoredRefundOf != "l1" {
		t.Fatalf("restored refund_of_line_id = %q, want l1 -- a reset/restore round-trip must not silently drop which original line a return refunded against", restoredRefundOf)
	}
}

func TestRestoreRefusesWhenShopHasTradedSinceReset(t *testing.T) {
	d, x, count := resetTestDB(t, "traded.db")
	seedFullSale(t, x)

	repo := data.NewPOSRepo(d.DB)
	ctx := context.Background()
	_, batchID, err := repo.ResetTransactionHistory(ctx, "", "")
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	// The shop trades after the reset: a new sale occupies the live table
	// (and would collide on receipt numbering — ADR-0042 §2).
	x(`INSERT INTO sales (id, receipt_no, subtotal, total) VALUES ('post1','R1',999,999)`)

	_, err = repo.RestoreResetBatch(ctx, batchID, "", "")
	if !errors.Is(err, data.ErrShopHasTradedSinceReset) {
		t.Fatalf("restore after trading: err=%v, want ErrShopHasTradedSinceReset", err)
	}
	// Refusal must touch NOTHING: the new sale stays, the archive stays.
	if c := count("sales"); c != 1 {
		t.Fatalf("post-reset sale must be untouched, sales=%d", c)
	}
	var archived int
	if err := d.DB.QueryRow(`SELECT count(*) FROM sales_archive WHERE reset_batch_id = ?`, batchID).Scan(&archived); err != nil || archived != 2 {
		t.Fatalf("archived sales must be untouched: %d err=%v, want 2", archived, err)
	}
	if c := count("reset_batches"); c != 1 {
		t.Fatalf("reset_batches must keep the refused batch, got %d", c)
	}
}

// TestRestoreRefusesWhenNewWorkerAllocationOrPoolCollectionSinceReset closes
// a gap independent review found in ut-docs#988: restoreEmptyCheckTables
// (internal/data/reset_archive_repo.go) lists worker_allocations and
// yuzde_usulu_pool_collections precisely so a restore can't silently MERGE a
// pre-reset archived batch with a real record a manager entered after the
// reset (ADR-0042 §2: restore must return to exactly the pre-reset state,
// never a merge) — but until this test, nothing actually exercised that for
// either table; deleting either entry from restoreEmptyCheckTables left the
// whole suite green. Table-driven over both, same shape as
// TestRestoreRefusesWhenShopHasTradedSinceReset above (that test already
// covers "sales" itself).
func TestRestoreRefusesWhenNewWorkerAllocationOrPoolCollectionSinceReset(t *testing.T) {
	cases := []struct {
		name        string
		archiveSeed string // inserted BEFORE reset, so there's a real batch to attempt restoring
		postReset   string // inserted AFTER reset, on the live table restoreEmptyCheckTables must catch
	}{
		{
			name:        "worker_allocations",
			archiveSeed: `INSERT INTO worker_allocations (id, source_type, source_id, cashier_id, amount_minor, allocated_at, note) VALUES ('wa1','tip','','cashier1',500,'2026-08-25T10:00:00Z','')`,
			postReset:   `INSERT INTO worker_allocations (id, source_type, source_id, cashier_id, amount_minor, allocated_at, note) VALUES ('wa2','tip','','cashier1',300,'2026-08-25T11:00:00Z','')`,
		},
		{
			name:        "yuzde_usulu_pool_collections",
			archiveSeed: `INSERT INTO yuzde_usulu_pool_collections (id, amount_minor, collected_at, basis_note, recorded_by, local_date) VALUES ('pc1',1000,'2026-08-25T10:00:00Z','','mgr1','2026-08-25')`,
			postReset:   `INSERT INTO yuzde_usulu_pool_collections (id, amount_minor, collected_at, basis_note, recorded_by, local_date) VALUES ('pc2',700,'2026-08-25T11:00:00Z','','mgr1','2026-08-25')`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, x, count := resetTestDB(t, tc.name+".db")
			x(tc.archiveSeed)

			repo := data.NewPOSRepo(d.DB)
			ctx := context.Background()
			_, batchID, err := repo.ResetTransactionHistory(ctx, "", "")
			if err != nil {
				t.Fatalf("reset: %v", err)
			}
			if c := count(tc.name); c != 0 {
				t.Fatalf("%s not cleared by reset: %d", tc.name, c)
			}

			// The shop records a new one after the reset, before anyone
			// restores — the exact scenario the review flagged: a manager
			// recording today's pool/payout after a reset, then someone
			// restoring, would otherwise silently merge the archived batch
			// with this new live row (different ids, no PK collision, so it
			// would go unnoticed).
			x(tc.postReset)

			_, err = repo.RestoreResetBatch(ctx, batchID, "", "")
			if !errors.Is(err, data.ErrShopHasTradedSinceReset) {
				t.Fatalf("restore after new %s row: err=%v, want ErrShopHasTradedSinceReset", tc.name, err)
			}
			// Refusal must touch NOTHING: the new row stays, the archive stays.
			if c := count(tc.name); c != 1 {
				t.Fatalf("post-reset %s row must be untouched, count=%d", tc.name, c)
			}
			if c := count(tc.name + "_archive"); c != 1 {
				t.Fatalf("archived %s must be untouched, count=%d", tc.name, c)
			}
		})
	}
}

// Independent review, ut-docs#187: reset empties the live sale_lines table,
// so CleanupObsoleteItems / "Remove sample data" / a future catalog action
// that decides an item is safe to delete by checking for LIVE sale_lines
// rows can legitimately remove an item an ARCHIVED batch still references —
// the archive is invisible to that check. Restoring afterward must not
// crash with a raw FK error; it must refuse cleanly, roll back, and leave
// the archive intact for a human to sort out (there is no delete-archive
// action yet to lose it to).
func TestRestoreRefusesWhenArchiveReferencesRemovedItem(t *testing.T) {
	d, x, count := resetTestDB(t, "item-removed.db")
	seedFullSale(t, x)

	repo := data.NewPOSRepo(d.DB)
	ctx := context.Background()
	_, batchID, err := repo.ResetTransactionHistory(ctx, "", "")
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	// Simulate "Remove sample data" / catalog cleanup: with sale_lines now
	// empty, nothing live references item i1 anymore, so it gets deleted —
	// exactly what those actions do today.
	x(`DELETE FROM items WHERE id = 'i1'`)

	_, err = repo.RestoreResetBatch(ctx, batchID, "", "")
	if !errors.Is(err, data.ErrArchiveReferencesRemoved) {
		t.Fatalf("restore after item removed: err=%v, want ErrArchiveReferencesRemoved", err)
	}
	// Refused, not partially applied: live tables stay empty, the archive
	// and batch header survive untouched for the next attempt (or a human).
	for _, tbl := range resetTables {
		if c := count(tbl); c != 0 {
			t.Fatalf("refused restore must leave %s empty, got %d", tbl, c)
		}
	}
	var archivedSales int
	if err := d.DB.QueryRow(`SELECT count(*) FROM sales_archive WHERE reset_batch_id = ?`, batchID).Scan(&archivedSales); err != nil || archivedSales != 2 {
		t.Fatalf("archive must survive a refused restore: %d err=%v, want 2", archivedSales, err)
	}
	if c := count("reset_batches"); c != 1 {
		t.Fatalf("reset_batches must keep the refused batch, got %d", c)
	}
}

func TestRestoreNonexistentBatchReturnsNotFound(t *testing.T) {
	d, _, _ := resetTestDB(t, "notfound.db")
	_, err := data.NewPOSRepo(d.DB).RestoreResetBatch(context.Background(), "no-such-batch", "", "")
	if !errors.Is(err, data.ErrResetBatchNotFound) {
		t.Fatalf("restore of unknown batch: err=%v, want ErrResetBatchNotFound", err)
	}
}

func TestEraseCustomer(t *testing.T) {
	d, err := db.Open(testsupport.MigratedDBFile(t, "erase.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	x := func(q string, a ...any) {
		if _, err := d.DB.Exec(q, a...); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	x(`INSERT INTO customers (id, name, phone, email) VALUES ('c1','Ada Lovelace','555','ada@x.com')`)
	x(`INSERT INTO sales (id, receipt_no, subtotal, total, customer_id) VALUES ('s1','R1',100,100,'c1')`)

	repo := data.NewPOSRepo(d.DB)
	found, err := repo.SearchCustomers(context.Background(), "ada", 10)
	if err != nil || len(found) != 1 || found[0].ID != "c1" {
		t.Fatalf("search: err=%v found=%+v", err, found)
	}
	ok, err := repo.EraseCustomer(context.Background(), "c1", "", "")
	if err != nil || !ok {
		t.Fatalf("erase: ok=%v err=%v", ok, err)
	}
	var custs int
	d.DB.QueryRow(`SELECT count(*) FROM customers WHERE id='c1'`).Scan(&custs)
	if custs != 0 {
		t.Fatalf("customer not erased")
	}
	// The sale is KEPT but anonymised (customer_id NULL).
	var cid *string
	var saleCount int
	d.DB.QueryRow(`SELECT count(*) FROM sales WHERE id='s1'`).Scan(&saleCount)
	d.DB.QueryRow(`SELECT customer_id FROM sales WHERE id='s1'`).Scan(&cid)
	if saleCount != 1 || cid != nil {
		t.Fatalf("sale should be kept + unlinked: count=%d cid=%v", saleCount, cid)
	}
	var action string
	if err := d.DB.QueryRow(`SELECT action FROM audit_log WHERE action='customer_erased'`).Scan(&action); err != nil {
		t.Fatalf("erasure not audited: %v", err)
	}
}

func TestCleanupObsoleteItems(t *testing.T) {
	d, err := db.Open(testsupport.MigratedDBFile(t, "cleanup.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	x := func(q string, a ...any) {
		if _, err := d.DB.Exec(q, a...); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	// obs: inactive + never sold -> removable.
	x(`INSERT INTO stock_locations (id, name) VALUES ('loc1','Main')`)
	x(`INSERT INTO items (id, name, base_price, is_active) VALUES ('obs','Old Test Product',100,0)`)
	x(`INSERT INTO inventory (id, item_id, location_id, quantity) VALUES ('inv1','obs','loc1',0)`)
	// sold: inactive BUT has a sale line -> must be kept.
	x(`INSERT INTO items (id, name, base_price, is_active) VALUES ('sold','Discontinued But Sold',100,0)`)
	x(`INSERT INTO sales (id, receipt_no, subtotal, total) VALUES ('s1','R1',100,100)`)
	x(`INSERT INTO sale_lines (id, sale_id, line_no, name_snapshot, quantity, unit_price, tax_rate_bp, tax_amount, total_before_tax, total_after_tax, item_id)
	   VALUES ('l1','s1',1,'Discontinued But Sold',1,100,0,0,100,100,'sold')`)
	// active: not a cleanup target.
	x(`INSERT INTO items (id, name, base_price, is_active) VALUES ('live','Current Product',100,1)`)

	repo := data.NewPOSRepo(d.DB)
	preview, err := repo.ListObsoleteItems(context.Background(), 100, false)
	if err != nil || len(preview) != 1 || preview[0].ID != "obs" {
		t.Fatalf("preview should list only 'obs': err=%v got=%+v", err, preview)
	}
	n, err := repo.CleanupObsoleteItems(context.Background(), "", "", false)
	if err != nil || n != 1 {
		t.Fatalf("cleanup: n=%d err=%v", n, err)
	}
	has := func(id string) bool {
		var c int
		d.DB.QueryRow(`SELECT count(*) FROM items WHERE id=?`, id).Scan(&c)
		return c == 1
	}
	if has("obs") {
		t.Fatal("obsolete item not removed")
	}
	if !has("sold") || !has("live") {
		t.Fatal("sold/active items must be kept")
	}
	var action string
	if err := d.DB.QueryRow(`SELECT action FROM audit_log WHERE action='catalog_cleanup'`).Scan(&action); err != nil {
		t.Fatalf("cleanup not audited: %v", err)
	}
}

// TestCleanupObsoleteItems_IncludeActiveMode (ut-docs#2281 cause B): the
// plain (includeActive=false) mode only ever considers is_active=0 items,
// so a catalog imported wrong -- every item still active -- could never be
// wiped via this path (0 removed, every time, regardless of how obviously
// unsold the catalog is). includeActive=true widens the predicate to
// never-sold ACTIVE items too, so a shop can clear a wrongly imported
// catalog before go-live; everything with real sale/stock history stays
// untouched in EITHER mode.
func TestCleanupObsoleteItems_IncludeActiveMode(t *testing.T) {
	d, err := db.Open(testsupport.MigratedDBFile(t, "cleanup-active.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	x := func(q string, a ...any) {
		if _, err := d.DB.Exec(q, a...); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	// active, never sold -- only removable with includeActive=true.
	x(`INSERT INTO items (id, name, base_price, is_active) VALUES ('active-unsold','Wrong Import',100,1)`)
	// active, WITH a sale line -- must be kept in either mode.
	x(`INSERT INTO items (id, name, base_price, is_active) VALUES ('active-sold','Sold Item',100,1)`)
	x(`INSERT INTO sales (id, receipt_no, subtotal, total) VALUES ('s1','R1',100,100)`)
	x(`INSERT INTO sale_lines (id, sale_id, line_no, name_snapshot, quantity, unit_price, tax_rate_bp, tax_amount, total_before_tax, total_after_tax, item_id)
	   VALUES ('l1','s1',1,'Sold Item',1,100,0,0,100,100,'active-sold')`)

	repo := data.NewPOSRepo(d.DB)
	ctx := context.Background()

	count, err := repo.CountObsoleteItems(ctx, false)
	if err != nil {
		t.Fatalf("CountObsoleteItems(false): %v", err)
	}
	if count != 0 {
		t.Fatalf("expected 0 obsolete items in plain mode (both seeded items are active), got %d", count)
	}
	preview, err := repo.ListObsoleteItems(ctx, 100, false)
	if err != nil || len(preview) != 0 {
		t.Fatalf("expected an empty preview in plain mode: err=%v got=%+v", err, preview)
	}

	countAll, err := repo.CountObsoleteItems(ctx, true)
	if err != nil {
		t.Fatalf("CountObsoleteItems(true): %v", err)
	}
	if countAll != 1 {
		t.Fatalf("expected 1 obsolete item with includeActive, got %d", countAll)
	}
	previewAll, err := repo.ListObsoleteItems(ctx, 100, true)
	if err != nil || len(previewAll) != 1 || previewAll[0].ID != "active-unsold" {
		t.Fatalf("expected only 'active-unsold' with includeActive: err=%v got=%+v", err, previewAll)
	}

	n, err := repo.CleanupObsoleteItems(ctx, "", "", true)
	if err != nil || n != 1 {
		t.Fatalf("CleanupObsoleteItems(includeActive=true): n=%d err=%v", n, err)
	}
	var c int
	if err := d.DB.QueryRow(`SELECT count(*) FROM items WHERE id='active-unsold'`).Scan(&c); err != nil {
		t.Fatal(err)
	}
	if c != 0 {
		t.Fatal("active never-sold item not removed with includeActive=true")
	}
	if err := d.DB.QueryRow(`SELECT count(*) FROM items WHERE id='active-sold'`).Scan(&c); err != nil {
		t.Fatal(err)
	}
	if c != 1 {
		t.Fatal("active item WITH sale history must survive even with includeActive=true")
	}
}

// TestCleanupObsoleteItems_ExcludesHeldSaleReference (ut-docs#2281 review):
// an item referenced by a currently PARKED sale is not "history" yet under
// obsoleteItemsPredicate's own sale_lines/stock_movements check, so without
// a dedicated held-sale exclusion, cleanup could delete it out from under
// the parked sale -- resuming that sale later would then reference a gone
// item. Mirrors demoItemReasonCaseSQL's own held_sales/held_sales_archive
// payload-LIKE check (demo_seed_repo.go).
func TestCleanupObsoleteItems_ExcludesHeldSaleReference(t *testing.T) {
	d, err := db.Open(testsupport.MigratedDBFile(t, "cleanup-held.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	x := func(q string, a ...any) {
		if _, err := d.DB.Exec(q, a...); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	x(`INSERT INTO items (id, name, base_price, is_active) VALUES ('held-item','Parked Item',100,0)`)
	x(`INSERT INTO held_sales (id, label, total_minor, line_count, payload) VALUES ('h1','Table 4',100,1,'{"lines":[{"item_id":"held-item","qty":1}]}')`)

	repo := data.NewPOSRepo(d.DB)
	ctx := context.Background()
	preview, err := repo.ListObsoleteItems(ctx, 100, false)
	if err != nil {
		t.Fatalf("ListObsoleteItems: %v", err)
	}
	for _, it := range preview {
		if it.ID == "held-item" {
			t.Fatal("an item referenced by a currently parked sale must not be previewed as obsolete")
		}
	}
	n, err := repo.CleanupObsoleteItems(ctx, "", "", false)
	if err != nil {
		t.Fatalf("CleanupObsoleteItems: %v", err)
	}
	if n != 0 {
		t.Fatalf("cleanup removed %d item(s), want 0 -- held-item is parked-sale-referenced", n)
	}
	var c int
	if err := d.DB.QueryRow(`SELECT count(*) FROM items WHERE id='held-item'`).Scan(&c); err != nil {
		t.Fatal(err)
	}
	if c != 1 {
		t.Fatal("item referenced by a held sale was removed")
	}
}

// An obsolete item carrying a kitchen-station override must still clean up
// (code review, ut-docs#516): item_station_routes has no pre-delete step in
// CleanupObsoleteItems, so this only works because 034_kitchen_stations.sql
// gives both routing tables ON DELETE CASCADE — without it this reproduces
// a raw "FOREIGN KEY constraint failed" for the whole batch.
func TestCleanupObsoleteItems_ItemWithKitchenStationRouteCascades(t *testing.T) {
	d, err := db.Open(testsupport.MigratedDBFile(t, "cleanup-station.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	x := func(q string, a ...any) {
		if _, err := d.DB.Exec(q, a...); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	x(`INSERT INTO items (id, name, base_price, is_active) VALUES ('obs2','Old Grill Item',100,0)`)

	repo := data.NewPOSRepo(d.DB)
	stationID, err := repo.CreateKitchenStation(context.Background(), "Grill", data.KitchenDestinationPrinter, "g:9100")
	if err != nil {
		t.Fatalf("CreateKitchenStation: %v", err)
	}
	if err := repo.SetItemStationRoutes(context.Background(), "obs2", []string{stationID}); err != nil {
		t.Fatalf("SetItemStationRoutes: %v", err)
	}

	n, err := repo.CleanupObsoleteItems(context.Background(), "", "", false)
	if err != nil {
		t.Fatalf("cleanup must not fail on an item with a station route: %v", err)
	}
	if n != 1 {
		t.Fatalf("want 1 item cleaned up, got %d", n)
	}
	var routeCount int
	d.DB.QueryRow(`SELECT count(*) FROM item_station_routes WHERE item_id='obs2'`).Scan(&routeCount)
	if routeCount != 0 {
		t.Fatalf("station route must cascade-delete with its item, got %d rows left", routeCount)
	}
}

// ut-docs#640: right after a reset-transactions run, the live sale_lines/
// stock_movements tables are empty — the real references to item 'i1' now
// sit in sale_lines_archive/stock_movements_archive instead. Deactivating
// 'i1' afterward must NOT make it look "never sold" to obsoleteItemsWhere;
// both the preview and the delete must keep it, exactly as they would if
// the reference were still live.
func TestCleanupObsoleteItems_KeepsItemReferencedOnlyByArchive(t *testing.T) {
	d, x, _ := resetTestDB(t, "cleanup-archive.db")
	seedFullSale(t, x) // archives item 'i1' via a sale_line AND a stock_movement

	repo := data.NewPOSRepo(d.DB)
	ctx := context.Background()
	if _, _, err := repo.ResetTransactionHistory(ctx, "", ""); err != nil {
		t.Fatalf("reset: %v", err)
	}
	// Live sale_lines/stock_movements are now empty; only the archive
	// references i1. Deactivate it so it would otherwise match
	// obsoleteItemsWhere.
	x(`UPDATE items SET is_active = 0 WHERE id = 'i1'`)

	preview, err := repo.ListObsoleteItems(ctx, 100, false)
	if err != nil {
		t.Fatalf("ListObsoleteItems: %v", err)
	}
	for _, it := range preview {
		if it.ID == "i1" {
			t.Fatal("item referenced only by an archived sale_line/stock_movement must not be previewed as obsolete")
		}
	}

	n, err := repo.CleanupObsoleteItems(ctx, "", "", false)
	if err != nil {
		t.Fatalf("CleanupObsoleteItems: %v", err)
	}
	if n != 0 {
		t.Fatalf("cleanup removed %d item(s), want 0 — 'i1' is archive-referenced", n)
	}
	var c int
	if err := d.DB.QueryRow(`SELECT count(*) FROM items WHERE id = 'i1'`).Scan(&c); err != nil {
		t.Fatal(err)
	}
	if c != 1 {
		t.Fatal("item referenced only by an archived sale_line/stock_movement was removed")
	}
}

// ut-docs#640 (independent review — an earlier version of this fix refused
// the erasure instead; rejected because DeleteResetBatch's 10-year default
// retention plus RestoreResetBatch's "till has traded since" refusal
// together make "restore or purge it first" almost always impossible,
// turning a GDPR Article 17 request into a multi-year dead end): EraseCustomer
// only used to NULL the LIVE sales.customer_id. Once a customer's only sale
// has gone through reset-transactions, the reference lives in
// sales_archive.customer_id instead, invisible to that UPDATE — erasing the
// customer without also anonymising the archived row would leave it
// pointing at a now-deleted customer, breaking a future RestoreResetBatch.
// Erasure must anonymise BOTH copies and still succeed.
func TestEraseCustomer_AnonymisesArchivedSaleToo(t *testing.T) {
	d, x, _ := resetTestDB(t, "erase-archive.db")
	x(`INSERT INTO customers (id, name, phone, email) VALUES ('c1','Ada Lovelace','555','ada@x.com')`)
	x(`INSERT INTO sales (id, receipt_no, subtotal, total, customer_id) VALUES ('s1','R1',100,100,'c1')`)

	repo := data.NewPOSRepo(d.DB)
	ctx := context.Background()
	if _, _, err := repo.ResetTransactionHistory(ctx, "", ""); err != nil {
		t.Fatalf("reset: %v", err)
	}
	var archived int
	if err := d.DB.QueryRow(`SELECT count(*) FROM sales_archive WHERE customer_id = 'c1'`).Scan(&archived); err != nil || archived != 1 {
		t.Fatalf("setup: sales_archive.customer_id = c1, count=%d err=%v, want 1", archived, err)
	}

	ok, err := repo.EraseCustomer(ctx, "c1", "", "")
	if err != nil || !ok {
		t.Fatalf("erase: ok=%v err=%v, want ok=true err=nil", ok, err)
	}
	var custs int
	if err := d.DB.QueryRow(`SELECT count(*) FROM customers WHERE id = 'c1'`).Scan(&custs); err != nil {
		t.Fatal(err)
	}
	if custs != 0 {
		t.Fatal("customer not erased")
	}
	// The archived sale is KEPT (still 1 row) but anonymised.
	var archivedCount int
	var cid *string
	if err := d.DB.QueryRow(`SELECT count(*), customer_id FROM sales_archive WHERE id = 's1'`).Scan(&archivedCount, &cid); err != nil {
		t.Fatal(err)
	}
	if archivedCount != 1 || cid != nil {
		t.Fatalf("archived sale should be kept + unlinked: count=%d cid=%v", archivedCount, cid)
	}

	// Now restore the batch: it must succeed (no dangling FK to the
	// deleted customer) and the restored live sale must stay anonymous.
	batches, err := repo.ListResetBatches(ctx)
	if err != nil || len(batches) != 1 {
		t.Fatalf("ListResetBatches: %+v, %v", batches, err)
	}
	if _, err := repo.RestoreResetBatch(ctx, batches[0].ID, "", ""); err != nil {
		t.Fatalf("restore after erasure: %v", err)
	}
	var liveCID *string
	if err := d.DB.QueryRow(`SELECT customer_id FROM sales WHERE id = 's1'`).Scan(&liveCID); err != nil {
		t.Fatal(err)
	}
	if liveCID != nil {
		t.Fatalf("restored sale should stay anonymous, got customer_id=%v", *liveCID)
	}
}

// ut-docs#2965: an issued invoice's buyer snapshot (name, address, VAT
// number) is a fiscal document and must survive a GDPR erasure unchanged,
// live AND archived — expected basis GDPR Art. 17(3)(b), and PT Despacho 8632/2014
// §1.11/§2.2.15 (a reprint shows the original buyer). This pins today's
// behaviour so a future "erase everywhere" change can't silently reach it.
func TestEraseCustomer_LeavesInvoiceBuyerSnapshotUntouched(t *testing.T) {
	d, x, _ := resetTestDB(t, "erase-invoices.db")
	x(`INSERT INTO customers (id, name, phone, email, address) VALUES ('c1','Test Buyer','555','buyer@example.com','1 Test Street')`)
	insertSaleAndInvoice := func(saleID, invID string, no int) {
		x(`INSERT INTO sales (id, receipt_no, subtotal, total, customer_id) VALUES ('` + saleID + `','R` + invID + `',100,100,'c1')`)
		x(`INSERT INTO invoices (id, series, invoice_no, display_no, sale_id, customer_name, customer_address, customer_vat_no,
		     seller_json, net_total, tax_total, gross_total, vat_breakdown_json, issued_at, issued_by)
		   VALUES ('` + invID + `','INV',` + fmt.Sprint(no) + `,'INV-` + invID + `','` + saleID + `','Test Buyer','1 Test Street','PT999999990',
		     '{}',83,17,100,'[]','2026-09-01T10:00:00Z','u1')`)
	}

	repo := data.NewPOSRepo(d.DB)
	ctx := context.Background()
	insertSaleAndInvoice("s1", "i1", 1)
	if _, _, err := repo.ResetTransactionHistory(ctx, "", ""); err != nil {
		t.Fatalf("reset: %v", err)
	}
	insertSaleAndInvoice("s2", "i2", 2)

	ok, err := repo.EraseCustomer(ctx, "c1", "", "")
	if err != nil || !ok {
		t.Fatalf("erase: ok=%v err=%v, want ok=true err=nil", ok, err)
	}

	for _, tc := range []struct{ table, id string }{{"invoices", "i2"}, {"invoices_archive", "i1"}} {
		var name, addr, vat string
		if err := d.DB.QueryRow(`SELECT customer_name, customer_address, customer_vat_no FROM `+tc.table+` WHERE id = ?`, tc.id).
			Scan(&name, &addr, &vat); err != nil {
			t.Fatalf("%s %s: %v", tc.table, tc.id, err)
		}
		if name != "Test Buyer" || addr != "1 Test Street" || vat != "PT999999990" {
			t.Fatalf("%s %s buyer snapshot changed by erasure: name=%q address=%q vat=%q", tc.table, tc.id, name, addr, vat)
		}
	}
	// The existing contract still holds: the sale link itself is anonymised.
	var cid *string
	if err := d.DB.QueryRow(`SELECT customer_id FROM sales WHERE id = 's2'`).Scan(&cid); err != nil {
		t.Fatal(err)
	}
	if cid != nil {
		t.Fatalf("live sale should be unlinked, got customer_id=%v", *cid)
	}
}

// ut-docs#1006 review finding 4: resetArchiveTables' column list for
// "shifts" was extended (new_float, count_protocol) alongside migration
// 067, but nothing pinned the two travelling together — reverting the
// column list alone left every other test green (a silent, ADR-0042-
// violating data-loss bug on a real go-live reset). Mirrors
// TestResetThenRestoreRoundTrip_SaleTrackingToken's shape for the shifts
// table's newest columns.
func TestResetThenRestoreRoundTrip_ShiftNewFloatCountProtocol(t *testing.T) {
	d, x, count := resetTestDB(t, "restore-shift-cash-recon.db")
	x(`INSERT INTO registers(id,name,is_active) VALUES('reg1','Front Till',1)`)
	x(`INSERT INTO users(id,username,display_name,pin_hash,role,is_active) VALUES('user1','user1','User One','','cashier',1)`)
	x(`INSERT INTO shifts(id,register_id,cashier_id,opened_at,closed_at,opening_cash,closing_cash,expected_cash,new_float,count_protocol)
	   VALUES('shift1','reg1','user1','2026-01-01T08:00:00Z','2026-01-01T17:00:00Z',10000,51110,51110,10000,'{"5000":10,"100":11,"10":1}')`)

	repo := data.NewPOSRepo(d.DB)
	ctx := context.Background()
	_, batchID, err := repo.ResetTransactionHistory(ctx, "", "")
	if err != nil {
		t.Fatalf("reset: %v", err)
	}

	var archivedNewFloat int64
	var archivedProtocol string
	if err := d.DB.QueryRow(`SELECT new_float, count_protocol FROM shifts_archive WHERE id='shift1' AND reset_batch_id=?`, batchID).
		Scan(&archivedNewFloat, &archivedProtocol); err != nil {
		t.Fatalf("read archived new_float/count_protocol: %v", err)
	}
	if archivedNewFloat != 10000 {
		t.Errorf("archived new_float = %d, want 10000", archivedNewFloat)
	}
	if archivedProtocol != `{"5000":10,"100":11,"10":1}` {
		t.Errorf("archived count_protocol = %q, want the seeded JSON", archivedProtocol)
	}

	if _, err := repo.RestoreResetBatch(ctx, batchID, "", ""); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if c := count("shifts"); c != 1 {
		t.Fatalf("shifts after restore: %d rows, want 1", c)
	}
	var restoredNewFloat int64
	var restoredProtocol string
	if err := d.DB.QueryRow(`SELECT new_float, count_protocol FROM shifts WHERE id='shift1'`).
		Scan(&restoredNewFloat, &restoredProtocol); err != nil {
		t.Fatalf("read restored new_float/count_protocol: %v", err)
	}
	if restoredNewFloat != 10000 {
		t.Errorf("restored new_float = %d, want 10000 (a missing archive-table column mirror silently drops it)", restoredNewFloat)
	}
	if restoredProtocol != `{"5000":10,"100":11,"10":1}` {
		t.Errorf("restored count_protocol = %q, want the seeded JSON", restoredProtocol)
	}
}

// TestCountObsoleteItems_NotCappedLikeList is the regression guard for
// ut-docs#1841's step-up PIN summary. That summary tells the approver how
// many products are about to be permanently deleted, and it is the only
// description of the blast radius they see before authorising it.
//
// ListObsoleteItems clamps its limit to 200 because it feeds a preview
// table; CleanupObsoleteItems has no cap and deletes every matching row. So
// deriving the summary's count from len(ListObsoleteItems(...)) would
// promise "remove 200 products" and then delete all 250 here — understating
// a destructive action in the exact sentence that exists to prevent one.
func TestCountObsoleteItems_NotCappedLikeList(t *testing.T) {
	d, err := db.Open(testsupport.MigratedDBFile(t, "count-obsolete.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })

	const total = 250 // deliberately above ListObsoleteItems' 200 clamp
	for i := 0; i < total; i++ {
		if _, err := d.DB.Exec(
			`INSERT INTO items (id, name, base_price, is_active) VALUES (?, ?, 100, 0)`,
			fmt.Sprintf("obs%03d", i), fmt.Sprintf("Obsolete %03d", i)); err != nil {
			t.Fatalf("seed item %d: %v", i, err)
		}
	}

	repo := data.NewPOSRepo(d.DB)
	ctx := context.Background()

	// The preview really is capped -- this is the trap being guarded against,
	// asserted rather than assumed so the test fails loudly if the clamp moves.
	preview, err := repo.ListObsoleteItems(ctx, 0, false)
	if err != nil {
		t.Fatalf("ListObsoleteItems: %v", err)
	}
	if len(preview) != 200 {
		t.Fatalf("ListObsoleteItems should clamp to 200, got %d", len(preview))
	}

	count, err := repo.CountObsoleteItems(ctx, false)
	if err != nil {
		t.Fatalf("CountObsoleteItems: %v", err)
	}
	if count != total {
		t.Fatalf("CountObsoleteItems = %d, want %d (the number cleanup actually deletes)", count, total)
	}

	// And the count must equal what the deletion really removes.
	deleted, err := repo.CleanupObsoleteItems(ctx, "", "", false)
	if err != nil {
		t.Fatalf("CleanupObsoleteItems: %v", err)
	}
	if deleted != int64(total) {
		t.Fatalf("CleanupObsoleteItems removed %d, want %d", deleted, total)
	}
	if deleted != count {
		t.Fatalf("summary count (%d) disagreed with what was deleted (%d)", count, deleted)
	}
}

// ADR-0101 (ut-docs#2399): modifier groups are shop-wide, so a hard item
// delete in CleanupObsoleteItems never reaches a group row — it only ever
// cascades the obsolete items' OWN link/opt-out rows. A group shared with a
// surviving item keeps that item's link untouched; a group whose only item
// was obsolete simply becomes unassigned (still listed on /modifiers, its
// options intact) rather than being deleted with the item, as the
// ADR-0090-era anchor cascade used to do.
func TestCleanupObsoleteItems_LeavesModifierGroupsUnassignedNeverDeleted(t *testing.T) {
	d, x, _ := resetTestDB(t, "cleanup-shared-group.db")
	ctx := context.Background()
	x(`INSERT INTO items (id, name, base_price, is_active) VALUES ('obs','Old Test Product',100,0)`)
	x(`INSERT INTO items (id, name, base_price, is_active) VALUES ('live','Current Product',100,1)`)

	mod := data.NewModifierRepo(d.DB)
	// Shared: linked to both the obsolete and the live item.
	if _, err := mod.CreateGroup(ctx, "g-milk", "Milk", true, 1, 1, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := mod.CreateOption(ctx, "o-oat", "g-milk", "Oat", 40, 1); err != nil {
		t.Fatal(err)
	}
	if err := mod.LinkGroupToItem(ctx, "obs", "g-milk", 0); err != nil {
		t.Fatal(err)
	}
	if err := mod.LinkGroupToItem(ctx, "live", "g-milk", 4); err != nil {
		t.Fatal(err)
	}
	// Linked only to the obsolete item: survives, unassigned.
	if _, err := mod.CreateGroup(ctx, "g-only-obs", "Only Obs", false, 0, 1, 0); err != nil {
		t.Fatal(err)
	}
	if err := mod.LinkGroupToItem(ctx, "obs", "g-only-obs", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := mod.CreateOption(ctx, "o-only", "g-only-obs", "Kept", 0, 1); err != nil {
		t.Fatal(err)
	}

	n, err := data.NewPOSRepo(d.DB).CleanupObsoleteItems(ctx, "", "", false)
	if err != nil || n != 1 {
		t.Fatalf("cleanup: n=%d err=%v", n, err)
	}

	var sort int
	if err := d.DB.QueryRow(`SELECT sort_order FROM item_modifier_group_links WHERE item_id = 'live' AND group_id = 'g-milk'`).Scan(&sort); err != nil || sort != 4 {
		t.Fatalf("live item's link must be untouched: sort=%d err=%v", sort, err)
	}
	var c int
	if err := d.DB.QueryRow(`SELECT COUNT(*) FROM item_modifier_group_links WHERE item_id = 'obs'`).Scan(&c); err != nil || c != 0 {
		t.Fatalf("obsolete item's own links must cascade away: c=%d err=%v", c, err)
	}
	if err := d.DB.QueryRow(`SELECT COUNT(*) FROM item_modifier_groups WHERE id = 'g-only-obs'`).Scan(&c); err != nil || c != 1 {
		t.Fatalf("a group whose only item was removed must SURVIVE, unassigned (ADR-0101): c=%d err=%v", c, err)
	}
	if err := d.DB.QueryRow(`SELECT COUNT(*) FROM item_modifier_options WHERE group_id = 'g-only-obs'`).Scan(&c); err != nil || c != 1 {
		t.Fatalf("the surviving group keeps its options: c=%d err=%v", c, err)
	}
	if err := d.DB.QueryRow(`SELECT COUNT(*) FROM item_modifier_group_links WHERE group_id = 'g-only-obs'`).Scan(&c); err != nil || c != 0 {
		t.Fatalf("the surviving group has no link left: c=%d err=%v", c, err)
	}

	groups, err := mod.ListGroupsForItem(ctx, "live")
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].ID != "g-milk" || groups[0].SortOrder != 4 || len(groups[0].Options) != 1 {
		t.Fatalf("live item must still list the shared group with its option, got %+v", groups)
	}
}
